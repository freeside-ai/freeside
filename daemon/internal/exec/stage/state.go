package stage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// phase is one invocation's durable lifecycle position.
type phase string

const (
	// phaseSeeding: the intent is committed but the gate has not been called,
	// so no ward object and no journal record exist yet. Nothing external has
	// happened, which makes this window plainly rerun-safe.
	phaseSeeding phase = "seeding"
	// phaseRunning: the gate is mid-handoff, so its journal record is open
	// and ward's own recovery is what adopts or loses the run.
	phaseRunning phase = "running"
	// phaseExported: the gate returned a released export and closed its
	// journal record, but the live path has not yet started its current-policy
	// import. Ward recovery refuses a closed record by design, so a restart
	// finishes this crash-only window from immutable admission policy.
	phaseExported phase = "exported"
	// phaseImportPending: the live path or running recovery started the import
	// sequence under current policy. Every retry must re-apply that policy; it
	// must never fall back to phaseExported's admission-bound crash recovery.
	phaseImportPending phase = "import_pending"
	// phaseCommitted: a terminal StageResult is durable and collectable.
	phaseCommitted phase = "committed"
	// phaseLost: recovery proved every runtime object absent with no export.
	// Collect reports ErrNoResult, and the engine reruns from the admission.
	phaseLost phase = "lost"
)

// intent is the driver's durable per-invocation record. It pins every value
// a replayed pipeline must reproduce byte-identically (Export.RecordedAt for
// the export row and CommitDate for the importer's commit), because a crash between the export write and the
// result commit replays the pipeline and the write-once store rows must
// converge rather than collide.
type intent struct {
	InvocationID domain.InvocationID `json:"invocation_id"`
	RunID        string              `json:"run_id"`
	Phase        phase               `json:"phase"`
	Spec         exec.StartSpec      `json:"spec"`
	// Seed is the daemon-owned checkout the gate seeded from; kept so
	// recovery rebuilds the identical handoff spec.
	Seed   string `json:"seed"`
	Prompt string `json:"prompt"`
	// PromptDelivery is the launch protocol the provider selected at start;
	// recovery rebuilds the launch command from it.
	PromptDelivery PromptDelivery `json:"prompt_delivery"`
	// Inputs are the immutable bodies used to render Prompt. Their
	// digests are re-checked against Spec on every reconstruction, so the
	// exported state file cannot substitute a prompt or policy while the
	// daemon is down.
	Inputs durableInputs `json:"inputs"`
	// Instructions is the materialized vendor-instruction role as ward
	// received it. Recovery rebuilds the handoff from this record rather than
	// re-reading the host file: a host CLAUDE.md edited while the daemon was
	// down must not silently re-target an in-flight run, and the admission
	// snapshot carries only the digest, not the bytes the gate re-hashes.
	Instructions ward.VendorInstructions `json:"instructions"`
	// Preparation is the project-image workspace-hydration argv captured from
	// composition at start, so recovery rebuilds the launch command from the
	// record rather than from mutable composition state. agentCommand folds it
	// into Agent.Command, which ward binds into SpecDigest, so a recovery that
	// re-derived it from the current d.prepare would diverge whenever
	// composition changed (a deploy that adds hydration to an in-flight run, an
	// attended restart) and strand the run on an unrecoverable digest mismatch.
	// Persisting it here is the same byte-identical-replay reason the image is
	// sourced from Spec.ImageRef and the prompt from Prompt. Empty on the
	// attended path (omitempty keeps those records byte-identical) and on any
	// record written before this field existed, so an old intent reproduces its
	// original no-prepare command.
	Preparation []string `json:"preparation,omitempty"`
	// RegistryHosts is the provider_registry writer's registry set captured at
	// start: the declared hosts plus those adopted for the run's repository
	// then. Ward binds RegistryHosts into SpecDigest, so recovery replays this
	// record rather than re-reading adoptions, the same byte-identical-replay
	// reason as Preparation. handoffRegistryHosts re-gates it on every
	// rebuild, which refuses an empty set under provider_registry. Empty under
	// provider_only, and on a start refused for its registry set, which commits
	// before any launch.
	RegistryHosts []string `json:"registry_hosts,omitempty"`
	// Export carries what the gate released, recorded the moment Handoff
	// returns. The gate closes its journal at that point and refuses to
	// recover a closed record, so without this the whole import-and-record
	// window would be unrecoverable.
	Export     *releasedExport   `json:"export,omitempty"`
	RecordedAt time.Time         `json:"recorded_at"`
	CommitDate time.Time         `json:"commit_date"`
	Result     *exec.StageResult `json:"result,omitempty"`
	// PendingUsage bridges the record-outcome-before-result crash window for
	// non-completed terminals. The public outcome remains the status authority;
	// these private measurements only complete its reconstructed StageResult.
	PendingUsage []exec.UsageMeasurement `json:"pending_usage,omitempty"`
	// HandoffCheck is the handoff check the live handoff last failed on,
	// screened. A failed handoff leaves the running phase to ward recovery,
	// which may later prove the run lost from a journal that kept no reason;
	// this is what that lost outcome then names. Diagnostic only: it decides
	// nothing about recovery, and omitempty keeps every intent written
	// without one byte-identical.
	HandoffCheck *domain.HandoffCheckFailure `json:"handoff_check,omitempty"`
	// HandedOver records that a cordoned launch of this intent was about to
	// be handed to its host's gate. It is never cleared, even when recovery
	// returns the intent to seeding because the host had no directory for
	// the run: a host that answered that before the launch reached it may
	// hold the run afterward. Only a host declared lost reads it, to end the
	// attempt lost instead of refused (lost_host.go).
	HandedOver bool `json:"handed_over,omitempty"`
}

type durableInputs struct {
	Specification           []byte   `json:"specification"`
	PromptPackage           []byte   `json:"prompt_package"`
	Policy                  []byte   `json:"policy"`
	PriorArtifacts          [][]byte `json:"prior_artifacts,omitempty"`
	PriorArtifactsPersisted bool     `json:"prior_artifacts_persisted,omitempty"`
	// ProtectedPaths is the writer's protected-path list captured at start, so
	// reconstruction re-renders the prompt the writer received rather than a
	// list derived from a trust profile approved since. It is advice, not an
	// authority: import derives its own patterns, so nothing re-gates it.
	// Absent on an intent recorded before the list existed (omitempty keeps
	// that encoding), which renders no section.
	ProtectedPaths []string `json:"protected_paths,omitempty"`
}

func durableInputsFrom(inputs exec.StageInputs) durableInputs {
	prior := inputs.PriorArtifacts()
	priorBodies := make([][]byte, len(prior))
	for i := range prior {
		priorBodies[i] = prior[i].Bytes()
	}
	return durableInputs{
		Specification:           inputs.Specification().Bytes(),
		PromptPackage:           inputs.PromptPackage().Bytes(),
		Policy:                  inputs.Policy().Bytes(),
		PriorArtifacts:          priorBodies,
		PriorArtifactsPersisted: true,
	}
}

// providerPromptInputsFrom reads attachment metadata from the admitted spec,
// not from materialized bytes, so a stored intent re-renders the prompt it
// started with; the materializer proved the bytes against that metadata.
func providerPromptInputsFrom(inputs durableInputs, spec exec.StartSpec) ProviderPromptInputs {
	prompt := ProviderPromptInputs{
		Specification:  slices.Clone(inputs.Specification),
		PromptPackage:  slices.Clone(inputs.PromptPackage),
		Policy:         slices.Clone(inputs.Policy),
		PriorArtifacts: cloneBodies(inputs.PriorArtifacts),
		ProtectedPaths: slices.Clone(inputs.ProtectedPaths),
	}
	if spec.StageInputs != nil {
		prompt.Attachments = slices.Clone(spec.StageInputs.Attachments)
	}
	return prompt
}

func cloneBodies(in [][]byte) [][]byte {
	out := make([][]byte, len(in))
	for i := range in {
		out[i] = slices.Clone(in[i])
	}
	return out
}

func providerHandoffInputFrom(in intent) ProviderHandoffInput {
	instructions := in.Instructions
	instructions.Body = slices.Clone(instructions.Body)
	return ProviderHandoffInput{
		InvocationID:   in.InvocationID,
		RunID:          in.RunID,
		Spec:           in.Spec.Clone(),
		Seed:           in.Seed,
		Prompt:         in.Prompt,
		PromptDelivery: in.PromptDelivery,
		Instructions:   instructions,
		Preparation:    slices.Clone(in.Preparation),
	}
}

func (i intent) validate() error {
	switch {
	case !i.PromptDelivery.valid():
		return fmt.Errorf("driver intent has invalid prompt delivery %q", i.PromptDelivery)
	case i.InvocationID == "":
		return fmt.Errorf("driver intent invocation_id: %w", domain.ErrEmptyID)
	case i.RunID == "":
		return fmt.Errorf("driver intent run_id: %w", domain.ErrEmptyID)
	case !i.Phase.valid():
		return fmt.Errorf("driver intent phase %q is invalid", i.Phase)
	case (i.Phase == phaseExported || i.Phase == phaseImportPending) && i.Export == nil:
		return fmt.Errorf("driver intent %q is exported without its released facts", i.InvocationID)
	case i.Export != nil && i.Export.RecordedAt.IsZero():
		return fmt.Errorf("driver intent %q export has no recorded_at", i.InvocationID)
	case i.RecordedAt.IsZero() || i.CommitDate.IsZero():
		return fmt.Errorf("driver intent %q: pinned instants are required", i.InvocationID)
	case i.Phase == phaseCommitted && i.Result == nil:
		return fmt.Errorf("driver intent %q is committed without a result", i.InvocationID)
	case i.Phase != phaseCommitted && i.Result != nil:
		return fmt.Errorf("driver intent %q carries a result in phase %q", i.InvocationID, i.Phase)
	case (i.Phase == phaseCommitted || i.Phase == phaseLost) && len(i.PendingUsage) > 0:
		return fmt.Errorf("driver intent %q carries pending usage in terminal phase %q", i.InvocationID, i.Phase)
	case i.Export != nil && i.Export.Replay != nil &&
		i.Export.CommitPlanPresent != (i.Export.Replay.CommitPlanDigest != nil):
		return fmt.Errorf("driver intent %q replay disagrees with commit-plan presence", i.InvocationID)
	case len(i.Preparation) > 0 &&
		!slices.Equal(i.Preparation, []string{projectimage.PreparationPath}):
		// A decoded record is a reconstruction trust boundary: Preparation
		// reaches the root launch argv, so the same gate New and composition
		// apply is re-run here and fails closed on a tampered non-helper argv.
		return fmt.Errorf(
			"driver intent %q preparation must be empty or the fixed project-image helper",
			i.InvocationID)
	case len(i.RegistryHosts) > 0 && i.Spec.EgressProfile != domain.EgressProviderRegistry:
		return fmt.Errorf("driver intent %q records a registry set under egress profile %q",
			i.InvocationID, i.Spec.EgressProfile)
	}
	if len(i.RegistryHosts) > 0 {
		// Shape only; handoffRegistryHosts applies the policy check.
		if _, err := domain.NewRegistrySet(i.RegistryHosts); err != nil {
			return fmt.Errorf("driver intent %q registry set: %w", i.InvocationID, err)
		}
	}
	if i.Export != nil && i.Export.Replay != nil && i.Export.Replay.CommitPlanDigest != nil &&
		!contentaddr.Valid(string(*i.Export.Replay.CommitPlanDigest)) {
		return fmt.Errorf("driver intent %q replay commit-plan digest is invalid", i.InvocationID)
	}
	if i.HandoffCheck != nil {
		if err := i.HandoffCheck.Validate(); err != nil {
			return fmt.Errorf("driver intent %q: %w", i.InvocationID, err)
		}
	}
	if i.Result != nil {
		return i.Result.Validate()
	}
	for index, measurement := range i.PendingUsage {
		if err := measurement.Validate(); err != nil {
			return fmt.Errorf("driver intent %q pending usage %d: %w", i.InvocationID, index, err)
		}
	}
	return nil
}

// valid reports whether p is a registered phase. Being a validity
// predicate it uses default; the behaviour-dispatch switches over phase omit
// it so a new member must be handled.
func (p phase) valid() bool {
	switch p {
	case phaseSeeding, phaseRunning, phaseExported, phaseImportPending, phaseCommitted, phaseLost:
		return true
	default:
		return false
	}
}

// releasedExport is the durable form of one gate release: enough to finish
// the pipeline after a restart without calling the gate again.
type releasedExport struct {
	// RecordedAt pins the first attempt to persist the gate's return; retries
	// retain this stamp.
	RecordedAt        time.Time               `json:"recorded_at"`
	Dir               string                  `json:"dir"`
	Manifest          export.Manifest         `json:"manifest"`
	Evidence          export.EvidenceManifest `json:"evidence"`
	EvidencePresent   bool                    `json:"evidence_present"`
	CommitPlanPresent bool                    `json:"commit_plan_present"`
	ObservedBaseSHA   string                  `json:"observed_base_sha"`
	Replay            *executionReplay        `json:"replay,omitempty"`
}

// executionReplay marks that every byte needed to reconstruct an imported
// candidate has crossed into the durable blob store. The manifest already
// carries every repository blob address; only the optional commit plan needs
// an additional address. This record is replay data, never publication
// authority: consumers re-import it and require the resulting head to match
// the immutable ExecutionExport.
type executionReplay struct {
	CommitPlanDigest *domain.Digest `json:"commit_plan_digest,omitempty"`
}

// ExecutionReplay is the authenticated, directory-free description of one
// completed provider export. It deliberately returns content addresses rather
// than bytes: the production composer materializes them through the same
// durable blob store and re-runs the hostile importer before verification.
type ExecutionReplay struct {
	InvocationID           domain.InvocationID
	ObservedBaseSHA        string
	HeadSHA                string
	Manifest               export.Manifest
	ManifestDigest         domain.Digest
	Evidence               export.EvidenceManifest
	EvidenceManifestDigest *domain.Digest
	CommitPlanDigest       *domain.Digest
	ImportOptions          importer.Options
	// Usage is the telemetry extracted from the export's authenticated
	// evidence, handed to the recorder so it lands in the same write as the
	// export: an unattended export mints its publication task there and is
	// never collected, so no later step would record it. It is set only on
	// the recording path; LoadExecutionReplay leaves it empty.
	Usage []exec.UsageMeasurement
	// ClaudeUsage is the writer turn's Claude usage capture, handed to the
	// recorder for the same reason as Usage: an unattended export is never
	// collected, so the recorder reports it once the export commits. It is
	// set only on the recording path; LoadExecutionReplay leaves it nil.
	ClaudeUsage *exec.ClaudeUsageCapture
}

func (r releasedExport) outcome() exportOutcome {
	return exportOutcome{
		dir: r.Dir, manifest: r.Manifest, evidence: r.Evidence,
		evidencePresent: r.EvidencePresent, commitPlanPresent: r.CommitPlanPresent,
		observedBaseSHA: r.ObservedBaseSHA,
	}
}

func releasedFrom(out exportOutcome) *releasedExport {
	return &releasedExport{
		Dir: out.dir, Manifest: out.manifest, Evidence: out.evidence,
		EvidencePresent: out.evidencePresent, CommitPlanPresent: out.commitPlanPresent,
		ObservedBaseSHA: out.observedBaseSHA,
	}
}

// intentPath joins a run ID only after the caller validates it against the
// ward-safe provider contract; it never accepts invocation or provider output
// directly.
func (d *Driver) intentPath(runID string) string {
	return filepath.Join(d.dir, runID+".json")
}

// loadIntent reads one durable intent. Absence returns ErrUnknownInvocation,
// which is the engine's reconciliation vocabulary for "this driver never
// started it".
func (d *Driver) loadIntent(ctx context.Context, id domain.InvocationID) (intent, error) {
	return d.loadIntentRegated(ctx, id, true)
}

// recordedPhase reads the phase id's intent file records and authenticates
// nothing, so it may only end a refusal Inspect keeps, never permit anything.
func (d *Driver) recordedPhase(id domain.InvocationID) (phase, error) {
	runID, err := d.validatedProviderRunID(id)
	if err != nil {
		return "", err
	}
	body, err := os.ReadFile(d.intentPath(runID))
	if err != nil {
		return "", err
	}
	in, err := decodeIntent(body)
	if err != nil {
		return "", err
	}
	return in.Phase, nil
}

// loadIntentAdmission reconstructs an intent against its immutable admission
// without re-applying mutable start policy. It is reserved for stopping an
// already-admitted writer, committing a terminal fact, and reading a prompt
// for display (InvocationPrompt): policy drift must prevent new or recovered
// work, but it must not make existing work uncancelable, its terminal outcome
// permanently unrecordable, or its history unreadable.
func (d *Driver) loadIntentAdmission(
	ctx context.Context, id domain.InvocationID,
) (intent, error) {
	return d.loadIntentRegated(ctx, id, false)
}

// InvocationPrompt returns the prompt this driver rendered for an invocation,
// for the operator to read beside its transcript. It re-checks the intent
// through loadIntentAdmission, which authenticates the record against its
// immutable admission and refuses a prompt that disagrees with a re-render of
// the admitted inputs; the prompt is never served from an unchecked file.
// found is false when the driver holds no intent for the invocation, or the
// start was refused before a prompt existed. Any other error, including a
// reconstruction refusal, is returned for the caller to classify.
//
// It is read-only and takes no lock: the gate only reads the intent file and
// durable records, and intents are replaced atomically, so a read never sees
// a partial file and never waits behind a running handoff's transition.
func (d *Driver) InvocationPrompt(
	ctx context.Context, id domain.InvocationID,
) (prompt string, found bool, err error) {
	in, err := d.loadIntentAdmission(ctx, id)
	if errors.Is(err, exec.ErrUnknownInvocation) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return in.Prompt, in.Prompt != "", nil
}

func (d *Driver) loadIntentRegated(
	ctx context.Context, id domain.InvocationID, applyCurrentPolicy bool,
) (intent, error) {
	runID, err := d.validatedProviderRunID(id)
	if err != nil {
		return intent{}, err
	}
	return d.loadIntentRegatedForRunID(ctx, id, runID, applyCurrentPolicy)
}

func (d *Driver) loadIntentRegatedForRunID(
	ctx context.Context,
	id domain.InvocationID,
	runID string,
	applyCurrentPolicy bool,
) (intent, error) {
	body, err := os.ReadFile(d.intentPath(runID))
	if errors.Is(err, os.ErrNotExist) {
		return intent{}, fmt.Errorf("invocation %s: %w", id, exec.ErrUnknownInvocation)
	}
	if err != nil {
		return intent{}, fmt.Errorf("read driver intent %s: %w", id, err)
	}
	in, err := decodeIntent(body)
	if err != nil {
		return intent{}, fmt.Errorf("decode driver intent %s: %w", id, err)
	}
	// A decoded record is a reconstruction boundary, not trusted state: the
	// daemon convention is to re-run the policy gate on read, and the
	// alternative here is a tampered or corrupted file retargeting a
	// recovered run's image, base, identity, or runtime objects.
	if in.InvocationID != id {
		return intent{}, fmt.Errorf("driver intent file for %s names %s: %w",
			id, in.InvocationID, domain.ErrParentKeyMismatch)
	}
	in, _, err = d.restoreDurableOutcome(ctx, in)
	if err != nil {
		return intent{}, err
	}
	if applyCurrentPolicy {
		err = d.regate(ctx, in, false)
	} else {
		err = d.regateAdmission(ctx, in)
	}
	if err != nil {
		return intent{}, err
	}
	return in, nil
}

// restoreDurableOutcome closes the record-outcome-before-save crash window.
// The write-once store record is consulted after immutable admission
// authentication but before regate can apply mutable current policy to the
// stale preterminal phase.
func (d *Driver) restoreDurableOutcome(
	ctx context.Context, in intent,
) (intent, bool, error) {
	if in.Phase == phaseCommitted || in.Phase == phaseLost {
		return in, false, nil
	}
	if err := d.authority.AuthenticateAdmission(ctx, in.InvocationID, in.Spec); err != nil {
		return intent{}, false, fmt.Errorf("authenticate outcome recovery %s: %w",
			in.InvocationID, err)
	}
	stored, found, err := d.outcomes.LookupExecutionOutcomeRecord(ctx, in.InvocationID)
	if err != nil {
		return intent{}, false, fmt.Errorf("%w: lookup outcome recovery %s: %w",
			ErrRecoveryRetryable, in.InvocationID, err)
	}
	if !found {
		return in, false, nil
	}
	if err := stored.Validate(); err != nil {
		return intent{}, false, fmt.Errorf("%w: outcome recovery %s: %w",
			ErrUnsupportedStart, in.InvocationID, err)
	}
	if stored.InvocationID != in.InvocationID || stored.AdmissionID != in.Spec.AdmissionID {
		return intent{}, false, fmt.Errorf(
			"%w: outcome recovery %s disagrees with its immutable admission",
			ErrUnsupportedStart, in.InvocationID,
		)
	}
	in.Export = nil
	usage := slices.Clone(in.PendingUsage)
	in.PendingUsage = nil
	switch stored.Status {
	case domain.ExecutionOutcomeFailed:
		claims, _, err := d.artifacts.LookupClaims(ctx, in.InvocationID)
		if err != nil {
			return intent{}, false, fmt.Errorf("%w: recover failure claims: %w", ErrRecoveryRetryable, err)
		}
		artifacts := make([]domain.Digest, 0, len(claims))
		for _, claim := range claims {
			if err := claim.Validate(); err != nil || claim.Provenance.ProducerInvocationID != in.InvocationID {
				return intent{}, false, fmt.Errorf("%w: invalid recovered failure claim", ErrUnsupportedStart)
			}
			artifacts = append(artifacts, claim.Digest)
		}
		in.Phase = phaseCommitted
		in.Result = &exec.StageResult{
			InvocationID: in.InvocationID,
			Status:       exec.StatusFailed,
			Summary:      stored.Summary,
			Cause:        stored.Cause,
			CheckFailure: stored.CheckFailure,
			Usage:        usage,
			Artifacts:    artifacts,
		}
	case domain.ExecutionOutcomeCanceled:
		in.Phase = phaseCommitted
		in.Result = &exec.StageResult{
			InvocationID: in.InvocationID,
			Status:       exec.StatusCanceled,
			Summary:      stored.Summary,
			Usage:        usage,
		}
	case domain.ExecutionOutcomeBlocked:
		claims, found, err := d.artifacts.LookupClaims(ctx, in.InvocationID)
		if err != nil {
			return intent{}, false, fmt.Errorf("%w: outcome recovery %s claims: %w",
				ErrRecoveryRetryable, in.InvocationID, err)
		}
		artifacts := make([]domain.Digest, 0, len(claims))
		blockedClaims := 0
		for _, claim := range claims {
			if claim.Provenance.ProducerInvocationID != in.InvocationID {
				return intent{}, false, fmt.Errorf(
					"%w: outcome recovery %s claim belongs to %s",
					ErrUnsupportedStart, in.InvocationID, claim.Provenance.ProducerInvocationID)
			}
			if claim.Label == export.BlockedEvidenceLabel {
				blockedClaims++
			}
			artifacts = append(artifacts, claim.Digest)
		}
		if !found || blockedClaims != 1 {
			return intent{}, false, fmt.Errorf(
				"%w: outcome recovery %s has %d blocked claims",
				ErrUnsupportedStart, in.InvocationID, blockedClaims)
		}
		in.Phase = phaseCommitted
		in.Result = &exec.StageResult{
			InvocationID: in.InvocationID,
			Status:       exec.StatusBlocked,
			Artifacts:    artifacts,
			Summary:      stored.Summary,
			Usage:        usage,
		}
	case domain.ExecutionOutcomeLost:
		in.Phase = phaseLost
		in.Result = nil
	}
	if err := in.validate(); err != nil {
		return intent{}, false, fmt.Errorf("%w: outcome recovery %s: %w",
			ErrUnsupportedStart, in.InvocationID, err)
	}
	return in, true, nil
}

// decodeIntent strictly reconstructs one private state record. The file is a
// recovery authority, not a permissive interchange format: accepting unknown,
// duplicate, or trailing fields would let a stale or future schema be
// interpreted under today's authorization checks.
func decodeIntent(body []byte) (intent, error) {
	if err := ward.RejectDuplicateJSONKeys(body); err != nil {
		return intent{}, err
	}
	var in intent
	if err := strictjson.Decode(body, &in, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return intent{}, errors.New("trailing JSON value")
		}
		return intent{}, err
	}
	if err := in.validate(); err != nil {
		return intent{}, err
	}
	return in, nil
}

// regate re-checks the immutable admission and containment facts carried by a
// reconstructed record. Work that can start or resume a provider additionally
// requires current conformance; authenticated released output uses current
// import policy without re-authorizing the completed provider execution.
// Terminal history authenticates its durable export or outcome without being
// made unreadable by a later conformance lapse or configuration change.
func (d *Driver) regate(ctx context.Context, i intent, forceCurrent bool) error {
	return d.regateWithCurrentPolicy(ctx, i, forceCurrent, true)
}

func (d *Driver) regateAdmission(ctx context.Context, i intent) error {
	return d.regateWithCurrentPolicy(ctx, i, false, false)
}

func (d *Driver) regateWithCurrentPolicy(
	ctx context.Context, i intent, forceCurrent, applyCurrentPolicy bool,
) error {
	runID, err := d.validatedProviderRunID(i.InvocationID)
	if err != nil {
		return err
	}
	cordoned, err := runnerClassOf(i.Spec)
	if err != nil {
		return fmt.Errorf("intent %s: %w", i.InvocationID, err)
	}
	switch {
	case i.RunID != runID:
		return fmt.Errorf("%w: intent %s names run %q, derivation gives %q",
			ErrUnsupportedStart, i.InvocationID, i.RunID, runID)
	case i.Spec.CredentialMode != domain.CredentialSubscriptionContained:
		return fmt.Errorf("%w: intent %s carries credential mode %q",
			ErrUnsupportedStart, i.InvocationID, i.Spec.CredentialMode)
	// A cordoned writer has the host's network, which admission records as
	// host_open; a warded one has only the profiles ward enforces.
	case !egressFitsClass(cordoned, i.Spec.EgressProfile):
		return fmt.Errorf("%w: intent %s carries egress profile %q",
			ErrUnsupportedStart, i.InvocationID, i.Spec.EgressProfile)
	case i.Spec.AuthIdentityID == "":
		return fmt.Errorf("%w: intent %s names no auth identity",
			ErrUnsupportedStart, i.InvocationID)
	case i.Spec.Workspace != d.provider.Workspace(i.InvocationID):
		return fmt.Errorf("%w: intent %s names workspace %q, derivation gives %q",
			ErrUnsupportedStart, i.InvocationID, i.Spec.Workspace, d.provider.Workspace(i.InvocationID))
	case i.Seed != filepath.Join(d.seedRoot, runID):
		return fmt.Errorf("%w: intent %s names seed %q, derivation gives %q",
			ErrUnsupportedStart, i.InvocationID, i.Seed,
			filepath.Join(d.seedRoot, runID))
	}
	if err := i.Spec.Base.Validate(); err != nil {
		return fmt.Errorf("intent %s base: %w", i.InvocationID, err)
	}
	if err := d.authority.AuthenticateAdmission(ctx, i.InvocationID, i.Spec); err != nil {
		return fmt.Errorf("authenticate intent %s: %w", i.InvocationID, err)
	}
	if i.Export != nil {
		// This release proof also gates marked current-policy import recovery
		// below. Exported phases require nonnil Export in intent.validate.
		if err := d.authenticateReleasedExport(ctx, i, i.Export.Dir); err != nil {
			return classifyReleasedExportAuthentication(err)
		}
	}
	if i.Spec.StageInputs == nil {
		return fmt.Errorf("%w: intent %s carries no stage-input snapshot",
			ErrUnsupportedStart, i.InvocationID)
	}
	snapshot := i.Spec.StageInputs
	if err := snapshot.Validate(); err != nil {
		return fmt.Errorf("intent %s stage inputs: %w", i.InvocationID, err)
	}
	if snapshot.InputDigest != i.Spec.InputDigest ||
		snapshot.SpecificationDigest != i.Spec.SpecDigest ||
		snapshot.PolicyDigest != i.Spec.PolicyDigest {
		return fmt.Errorf("intent %s stage inputs disagree with start spec: %w",
			i.InvocationID, domain.ErrParentKeyMismatch)
	}
	checks := []struct {
		name   string
		body   []byte
		digest domain.Digest
	}{
		{"specification", i.Inputs.Specification, snapshot.SpecificationDigest},
		{"prompt package", i.Inputs.PromptPackage, snapshot.PromptPackageDigest},
		{"policy", i.Inputs.Policy, snapshot.PolicyDigest},
	}
	for _, check := range checks {
		sum := sha256.Sum256(check.body)
		got := domain.Digest(contentaddr.Format(sum[:]))
		if got != check.digest {
			return fmt.Errorf("%w: intent %s %s hashes to %s, admission names %s",
				ErrUnsupportedStart, i.InvocationID, check.name, got, check.digest)
		}
	}
	// Every start persists the prior-artifact bodies with the marker, so an
	// intent without it was written before the bodies were persisted and
	// cannot reproduce the prompt its writer received.
	if !i.Inputs.PriorArtifactsPersisted {
		return fmt.Errorf("%w: intent %s does not carry its prior artifact bodies",
			ErrUnsupportedStart, i.InvocationID)
	}
	if len(i.Inputs.PriorArtifacts) != len(snapshot.PriorArtifactDigests) {
		return fmt.Errorf("%w: intent %s materialized %d prior artifacts, admission names %d",
			ErrUnsupportedStart, i.InvocationID, len(i.Inputs.PriorArtifacts), len(snapshot.PriorArtifactDigests))
	}
	for index, body := range i.Inputs.PriorArtifacts {
		sum := sha256.Sum256(body)
		got := domain.Digest(contentaddr.Format(sum[:]))
		if got != snapshot.PriorArtifactDigests[index] {
			return fmt.Errorf("%w: intent %s prior artifact %d hashes to %s, admission names %s",
				ErrUnsupportedStart, i.InvocationID, index, got, snapshot.PriorArtifactDigests[index])
		}
	}
	vendor := snapshot.VendorInstructions
	if vendor == nil || vendor.Vendor != i.Instructions.Vendor {
		return fmt.Errorf("%w: intent %s vendor instructions disagree with admission",
			ErrUnsupportedStart, i.InvocationID)
	}
	if vendor.Delivery != i.Instructions.Delivery {
		return fmt.Errorf("%w: intent %s vendor-instruction delivery disagrees with admission",
			ErrUnsupportedStart, i.InvocationID)
	}
	switch {
	case vendor.Digest == nil:
		if i.Instructions.Present || i.Instructions.Digest != "" ||
			len(i.Instructions.Body) != 0 {
			return fmt.Errorf("%w: intent %s materialized absent vendor instructions",
				ErrUnsupportedStart, i.InvocationID)
		}
	case !i.Instructions.Present || i.Instructions.Digest != *vendor.Digest:
		return fmt.Errorf("%w: intent %s vendor-instruction digest disagrees with admission",
			ErrUnsupportedStart, i.InvocationID)
	default:
		sum := sha256.Sum256(i.Instructions.Body)
		got := domain.Digest(contentaddr.Format(sum[:]))
		if got != *vendor.Digest {
			return fmt.Errorf("%w: intent %s vendor instructions hash to %s, admission names %s",
				ErrUnsupportedStart, i.InvocationID, got, *vendor.Digest)
		}
	}
	promptInputs := providerPromptInputsFrom(i.Inputs, i.Spec)
	promptInputs.Delivery = i.PromptDelivery
	wantPrompt, promptErr := d.provider.RenderPrompt(promptInputs)
	if promptErr != nil {
		if i.Phase != phaseCommitted || i.Result == nil ||
			i.Result.Status != exec.StatusFailed || i.Prompt != "" ||
			i.Result.Summary != truncateFailureSummary(promptErr.Error()) {
			return fmt.Errorf("%w: intent %s does not carry the authenticated refusal",
				ErrUnsupportedStart, i.InvocationID)
		}
		// A new deterministic refusal is authenticated by the current
		// admission here, then its outcome is recorded before saveIntent.
		// Reconstruction must find that independent terminal authority.
		if forceCurrent {
			return nil
		}
		return d.authenticateOutcome(ctx, i, *i.Result)
	}
	if i.Prompt != wantPrompt {
		return fmt.Errorf("%w: intent %s prompt disagrees with admitted inputs",
			ErrUnsupportedStart, i.InvocationID)
	}
	requireCurrent := forceCurrent && applyCurrentPolicy
	switch i.Phase {
	case phaseCommitted:
		record, found, err := d.exports.LookupExecutionExportRecord(ctx, i.InvocationID)
		if err != nil {
			return fmt.Errorf("authenticate committed result %s: %w", i.InvocationID, err)
		}
		if i.Result.Status == exec.StatusCompleted {
			if !found || i.Export == nil {
				return fmt.Errorf("%w: completed intent %s has no durable export",
					ErrUnsupportedStart, i.InvocationID)
			}
			artifacts, err := validateReleasedExportRecord(
				d.releasedExportRoots(), i, i.Export.outcome(), record,
			)
			if err != nil {
				return err
			}
			if i.Result.HeadSHA != record.HeadSHA ||
				!slices.Equal(i.Result.Artifacts, artifacts) {
				return fmt.Errorf("%w: completed intent %s disagrees with durable export",
					ErrUnsupportedStart, i.InvocationID)
			}
		} else {
			if found {
				return fmt.Errorf("%w: non-completed intent %s has a durable export",
					ErrUnsupportedStart, i.InvocationID)
			}
			if err := d.authenticateOutcome(ctx, i, *i.Result); err != nil {
				return err
			}
		}
	case phaseLost:
		_, found, err := d.exports.LookupExecutionExportRecord(ctx, i.InvocationID)
		if err != nil {
			return fmt.Errorf("authenticate lost result %s: %w", i.InvocationID, err)
		}
		if found {
			return fmt.Errorf("%w: lost intent %s has a durable export",
				ErrUnsupportedStart, i.InvocationID)
		}
		if err := d.authenticateLost(ctx, i); err != nil {
			return err
		}
	case phaseExported, phaseImportPending:
		// Immutable admission and the released export were authenticated above.
		// A durable export record is terminal authority and needs no mutable
		// policy. Without one, the independent import-start record distinguishes
		// a current-policy retry from admission-bound legacy or crash-only replay;
		// the decoded private phase never supplies that authority.
		requireCurrent = false
		record, found, err := d.exports.LookupExecutionExportRecord(ctx, i.InvocationID)
		if err != nil {
			return fmt.Errorf("%w: authenticate exported result %s: %w",
				ErrRecoveryRetryable, i.InvocationID, err)
		}
		if found {
			if _, err := validateReleasedExportRecord(
				d.releasedExportRoots(), i, i.Export.outcome(), record,
			); err != nil {
				return fmt.Errorf("%w: %w", errExportAuthorityConflict, err)
			}
		} else {
			current, err := d.currentImportStarted(ctx, i)
			if err != nil {
				return fmt.Errorf("%w: authenticate current import start %s: %w",
					ErrRecoveryRetryable, i.InvocationID, err)
			}
			if current && applyCurrentPolicy {
				// Ward authenticated the released export above; private phase
				// alone cannot select this terminal-only authority.
				if err := d.authority.AuthenticateImport(ctx, i.InvocationID, i.Spec); err != nil {
					return currentAuthorityFailure(
						fmt.Errorf("authenticate current import %s: %w", i.InvocationID, err))
				}
			}
		}
	case phaseSeeding, phaseRunning:
		requireCurrent = applyCurrentPolicy
	}
	if requireCurrent {
		// A cordoned run the driver handed over is authenticated for reading
		// its end, not for a start: its host's build may have changed under
		// it (#3855). If the host turns out to show no start, recoverIntent
		// authenticates the start before anything launches.
		authenticate := d.authority.AuthenticateStart
		if cordoned && i.Phase == phaseRunning {
			authenticate = d.authority.AuthenticateCollect
		}
		if err := authenticate(ctx, i.InvocationID, i.Spec); err != nil {
			return currentAuthorityFailure(
				fmt.Errorf("authenticate current intent %s: %w", i.InvocationID, err))
		}
	}
	return nil
}

// currentAuthorityFailure marks a current-policy check that couldn't reach
// its authority as retryable, so restart recovery holds the intent and
// Inspect's check asks again, instead of reading an unknown verdict as a
// refusal and quarantining it for the life of the process. Every other
// failure stays a refusal.
func currentAuthorityFailure(err error) error {
	if errors.Is(err, ErrAuthorityUnavailable) {
		return fmt.Errorf("%w: %w", ErrRecoveryRetryable, err)
	}
	return err
}

// saveIntent writes one intent durably, so a crash mid-write leaves the
// previous record rather than a truncated one.
func (d *Driver) saveIntent(in intent) error {
	if err := in.validate(); err != nil {
		return err
	}
	if err := validateRunID(in.RunID); err != nil {
		return fmt.Errorf("intent %s run ID: %w", in.InvocationID, err)
	}
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("encode driver intent %s: %w", in.InvocationID, err)
	}
	if err := atomicfile.WriteFile(d.intentPath(in.RunID), body, 0o600); err != nil {
		return fmt.Errorf("save driver intent %s: %w", in.InvocationID, err)
	}
	return nil
}

// intentListingFailure is one intent-directory entry listIntents could not
// return: its file name, the invocation its record names when decoding got
// that far, why it failed, and the error exactly as a whole-listing failure
// used to return it.
type intentListingFailure struct {
	entry      string
	invocation domain.InvocationID
	cause      QuarantineCause
	err        error
}

// listIntents returns every durable intent that passes the reconstruction
// gate against its admission, for restart reconciliation, and one failure per
// entry that does not. That gate reaches no network, so the caller can list
// under the driver's lock; the caller runs the current-policy gate (regate)
// on each preterminal intent before recovering it. A bad entry never hides
// the entries after it: recovery isolates each intent (#386). Only a
// directory that cannot be listed fails the whole call.
func (d *Driver) listIntents(ctx context.Context) ([]intent, []intentListingFailure, error) {
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		return nil, nil, fmt.Errorf("list driver intents: %w", err)
	}
	out := make([]intent, 0, len(entries))
	var failures []intentListingFailure
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		in, failure := d.listIntent(ctx, entry)
		if failure != nil {
			failures = append(failures, *failure)
			continue
		}
		out = append(out, in)
	}
	return out, failures, nil
}

// listIntent runs one directory entry through every check listIntents makes,
// in order, and reports the first that fails.
func (d *Driver) listIntent(ctx context.Context, entry os.DirEntry) (intent, *intentListingFailure) {
	unreadable := func(invocation domain.InvocationID, err error) (intent, *intentListingFailure) {
		return intent{}, &intentListingFailure{
			entry: entry.Name(), invocation: invocation, cause: QuarantineUnreadable, err: err,
		}
	}
	info, err := entry.Info()
	if err != nil {
		return unreadable("", fmt.Errorf("inspect driver intent %s: %w", entry.Name(), err))
	}
	if !info.Mode().IsRegular() {
		return unreadable("", fmt.Errorf("%w: driver intent %s is not a regular file",
			ErrUnsupportedStart, entry.Name()))
	}
	body, err := os.ReadFile(filepath.Join(d.dir, entry.Name()))
	if err != nil {
		return unreadable("", fmt.Errorf("read driver intent %s: %w", entry.Name(), err))
	}
	in, err := decodeIntent(body)
	if err != nil {
		return unreadable("", fmt.Errorf("decode driver intent %s: %w", entry.Name(), err))
	}
	if err := validateRunID(in.RunID); err != nil {
		return unreadable(in.InvocationID, fmt.Errorf("driver intent %s run ID: %w", entry.Name(), err))
	}
	if entry.Name() != filepath.Base(d.intentPath(in.RunID)) {
		return unreadable(in.InvocationID, fmt.Errorf(
			"%w: driver intent %s names invocation %s whose canonical file is %s",
			ErrUnsupportedStart, entry.Name(), in.InvocationID,
			filepath.Base(d.intentPath(in.RunID))))
	}
	unauthenticated := func(err error) (intent, *intentListingFailure) {
		return intent{}, &intentListingFailure{
			entry: entry.Name(), invocation: in.InvocationID,
			cause: unauthenticatedCause(err), err: err,
		}
	}
	// The same fail-closed reconstruction gate loadIntent runs, against the
	// admission only. Recovery hands this record's RunID straight to the ward
	// gate, so an enumeration path that skipped the gate would let a corrupted
	// or tampered file retarget recovery at another run's objects. The
	// current-policy check can reach GitHub, so Reconcile runs it per intent
	// with the lock released. For a terminal phase the two gates check the
	// same things.
	in, restored, err := d.restoreDurableOutcome(ctx, in)
	if err != nil {
		return unauthenticated(err)
	}
	if err := d.regateAdmission(ctx, in); err != nil {
		return unauthenticated(err)
	}
	if restored {
		if err := d.saveIntent(in); err != nil {
			return unauthenticated(fmt.Errorf("%w: persist recovered outcome %s: %w",
				ErrRecoveryRetryable, in.InvocationID, err))
		}
	}
	return in, nil
}

// unauthenticatedCause names why an intent that failed reconstruction is
// quarantined: a released export that conflicts with durable authority, or
// any other refusal.
func unauthenticatedCause(err error) QuarantineCause {
	if errors.Is(err, errExportAuthorityConflict) {
		return QuarantineExportConflict
	}
	return QuarantineUnauthenticated
}
