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
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type phase string

const (
	phaseSeeding       phase = "seeding"
	phaseRunning       phase = "running"
	phaseExported      phase = "exported"
	phaseImportPending phase = "import_pending"
	phaseCommitted     phase = "committed"
	phaseLost          phase = "lost"
)

type intent struct {
	FormatVersion  int                         `json:"format_version,omitempty"`
	InvocationID   domain.InvocationID         `json:"invocation_id"`
	RunID          string                      `json:"run_id"`
	Harness        domain.HarnessClientKind    `json:"harness,omitempty"`
	Phase          phase                       `json:"phase"`
	Spec           exec.StartSpec              `json:"spec"`
	Seed           string                      `json:"seed"`
	Prompt         string                      `json:"prompt"`
	PromptDelivery PromptDelivery              `json:"prompt_delivery"`
	Inputs         durableInputs               `json:"inputs"`
	Instructions   runnerio.VendorInstructions `json:"instructions"`
	Preparation    []string                    `json:"preparation,omitempty"`
	RegistryHosts  []string                    `json:"registry_hosts,omitempty"`
	Export         *releasedExport             `json:"export,omitempty"`
	RecordedAt     time.Time                   `json:"recorded_at"`
	CommitDate     time.Time                   `json:"commit_date"`
	Result         *exec.StageResult           `json:"result,omitempty"`
	PendingUsage   []exec.UsageMeasurement     `json:"pending_usage,omitempty"`
	HandoffCheck   *domain.HandoffCheckFailure `json:"handoff_check,omitempty"`
	HandedOver     bool                        `json:"handed_over,omitempty"`
	Continuation   *domain.SessionContinuation `json:"continuation,omitempty"`
}

type durableInputs struct {
	Specification           []byte   `json:"specification"`
	PromptPackage           []byte   `json:"prompt_package"`
	Policy                  []byte   `json:"policy"`
	PriorArtifacts          [][]byte `json:"prior_artifacts,omitempty"`
	PriorArtifactsPersisted bool     `json:"prior_artifacts_persisted,omitempty"`
	ProtectedPaths          []string `json:"protected_paths,omitempty"`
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

func providerPromptInputsFrom(
	inputs durableInputs, instructions runnerio.VendorInstructions, spec exec.StartSpec,
) ProviderPromptInputs {
	instructions.Body = slices.Clone(instructions.Body)
	prompt := ProviderPromptInputs{
		RunnerClass:    spec.BackendClass,
		Specification:  slices.Clone(inputs.Specification),
		PromptPackage:  slices.Clone(inputs.PromptPackage),
		Policy:         slices.Clone(inputs.Policy),
		PriorArtifacts: cloneBodies(inputs.PriorArtifacts),
		ProtectedPaths: slices.Clone(inputs.ProtectedPaths),
		Instructions:   instructions,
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
	case i.FormatVersion != 0 && (i.FormatVersion < IntentFormatReadMin || i.FormatVersion > IntentFormatReadMax):
		return fmt.Errorf("driver intent format_version %d is outside supported range [%d, %d]",
			i.FormatVersion, IntentFormatReadMin, IntentFormatReadMax)
	case !i.PromptDelivery.valid():
		return fmt.Errorf("driver intent has invalid prompt delivery %q", i.PromptDelivery)
	case i.InvocationID == "":
		return fmt.Errorf("driver intent invocation_id: %w", domain.ErrEmptyID)
	case i.RunID == "":
		return fmt.Errorf("driver intent run_id: %w", domain.ErrEmptyID)
	case i.Harness != "" && !slices.Contains(domain.AllHarnessClientKinds, i.Harness):
		return fmt.Errorf("driver intent harness %q is invalid", i.Harness)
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
		!slices.Equal(i.Preparation, []string{preparationPath}):
		return fmt.Errorf(
			"driver intent %q preparation must be empty or the fixed project-image helper",
			i.InvocationID)
	case len(i.RegistryHosts) > 0 && i.Spec.EgressProfile != domain.EgressProviderRegistry:
		return fmt.Errorf("driver intent %q records a registry set under egress profile %q",
			i.InvocationID, i.Spec.EgressProfile)
	}
	if len(i.RegistryHosts) > 0 {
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
	if err := i.validateContinuation(); err != nil {
		return err
	}
	if err := i.validateACPPairing(); err != nil {
		return err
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

func (p phase) valid() bool {
	switch p {
	case phaseSeeding, phaseRunning, phaseExported, phaseImportPending, phaseCommitted, phaseLost:
		return true
	default:
		return false
	}
}

type releasedExport struct {
	RecordedAt        time.Time               `json:"recorded_at"`
	Dir               string                  `json:"dir"`
	Manifest          export.Manifest         `json:"manifest"`
	Evidence          export.EvidenceManifest `json:"evidence"`
	EvidencePresent   bool                    `json:"evidence_present"`
	CommitPlanPresent bool                    `json:"commit_plan_present"`
	ObservedBaseSHA   string                  `json:"observed_base_sha"`
	Replay            *executionReplay        `json:"replay,omitempty"`
}

type executionReplay struct {
	CommitPlanDigest *domain.Digest `json:"commit_plan_digest,omitempty"`
}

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
	Usage                  []exec.UsageMeasurement
	ClaudeUsage            *exec.ClaudeUsageCapture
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

func (d *Driver) intentPath(runID string) string {
	return filepath.Join(d.dir, runID+".json")
}

func (d *Driver) loadIntent(ctx context.Context, id domain.InvocationID) (intent, error) {
	return d.loadIntentRegated(ctx, id, true)
}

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

func (d *Driver) loadIntentAdmission(
	ctx context.Context, id domain.InvocationID,
) (intent, error) {
	return d.loadIntentRegated(ctx, id, false)
}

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
	if in.InvocationID != id {
		return intent{}, fmt.Errorf("driver intent file for %s names %s: %w",
			id, in.InvocationID, domain.ErrParentKeyMismatch)
	}
	in, _, err = d.restoreDurableOutcome(ctx, in)
	if err != nil {
		return intent{}, err
	}
	in, err = d.regateWithCurrentPolicy(ctx, in, false, applyCurrentPolicy)
	if err != nil {
		return intent{}, err
	}
	return in, nil
}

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

func decodeIntent(body []byte) (intent, error) {
	if err := strictjson.RejectDuplicateJSONKeys(body); err != nil {
		return intent{}, err
	}
	var header struct {
		FormatVersion json.RawMessage `json:"format_version"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(body, &header, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return intent{}, errors.New("trailing JSON value")
		}
		return intent{}, err
	}
	version := 1
	if len(header.FormatVersion) > 0 {
		var parsed *int
		if err := strictjson.Decode(header.FormatVersion, &parsed, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
			return intent{}, fmt.Errorf("driver intent format_version: %w", err)
		}
		if parsed == nil {
			return intent{}, errors.New("driver intent format_version must not be null")
		}
		version = *parsed
	}
	if version < IntentFormatReadMin || version > IntentFormatReadMax {
		return intent{}, fmt.Errorf("driver intent format_version %d is outside supported range [%d, %d]",
			version, IntentFormatReadMin, IntentFormatReadMax)
	}
	var in intent
	if err := strictjson.Decode(body, &in, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return intent{}, errors.New("trailing JSON value")
		}
		return intent{}, err
	}
	if in.FormatVersion == 0 {
		in.FormatVersion = version
	}
	in.Spec = withStoredIntentClass(in.Spec)
	if err := in.validate(); err != nil {
		return intent{}, err
	}
	return in, nil
}

func (d *Driver) regate(ctx context.Context, i intent, forceCurrent bool) error {
	_, err := d.regateWithCurrentPolicy(ctx, i, forceCurrent, true)
	return err
}

func (d *Driver) regateAdmission(ctx context.Context, i intent) error {
	_, err := d.regateWithCurrentPolicy(ctx, i, false, false)
	return err
}

func (d *Driver) providerFor(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) (Provider, domain.HarnessClientKind, error) {
	if len(d.providers) == 0 {
		return d.provider, domain.HarnessClientClaudeCode, nil
	}
	ha, ok := d.authority.(HarnessAuthority)
	if !ok {
		return nil, "", fmt.Errorf("%w: stage authority cannot authenticate the admitted harness", ErrUnsupportedStart)
	}
	harness, err := ha.AdmittedHarness(ctx, id, spec)
	if err != nil {
		return nil, "", fmt.Errorf("authenticate admitted harness %s: %w", id, err)
	}
	if harness == "" {
		harness = domain.HarnessClientClaudeCode
	}
	if p, ok := d.providers[harness]; ok {
		return p, harness, nil
	}
	if harness == domain.HarnessClientClaudeCode {
		return d.provider, harness, nil
	}
	return nil, "", fmt.Errorf("%w: no stage provider is registered for harness %q", ErrUnsupportedStart, harness)
}

func (d *Driver) providerForIntent(in intent) (Provider, error) {
	harness := in.Harness
	if harness == "" {
		harness = domain.HarnessClientClaudeCode
	}
	if p, ok := d.providers[harness]; ok {
		return p, nil
	}
	if harness == domain.HarnessClientClaudeCode {
		return d.provider, nil
	}
	return nil, fmt.Errorf("%w: no stage provider is registered for harness %q", ErrUnsupportedStart, harness)
}

func (d *Driver) providerDisplayName(in intent) string {
	if p, err := d.providerForIntent(in); err == nil {
		if named, ok := p.(NamedProvider); ok && named.DisplayName() != "" {
			return named.DisplayName()
		}
	}
	return d.displayName
}

func (d *Driver) regateWithCurrentPolicy(
	ctx context.Context, i intent, forceCurrent, applyCurrentPolicy bool,
) (intent, error) {
	runID, err := d.validatedProviderRunID(i.InvocationID)
	if err != nil {
		return intent{}, err
	}
	port, err := d.portOf(i.Spec)
	if err != nil {
		return intent{}, fmt.Errorf("intent %s: %w", i.InvocationID, err)
	}
	if err := i.Spec.Base.Validate(); err != nil {
		return intent{}, fmt.Errorf("intent %s base: %w", i.InvocationID, err)
	}
	if err := d.authority.AuthenticateAdmission(ctx, i.InvocationID, i.Spec); err != nil {
		return intent{}, fmt.Errorf("authenticate intent %s: %w", i.InvocationID, err)
	}
	provider, admittedHarness, err := d.providerFor(ctx, i.InvocationID, i.Spec)
	if err != nil {
		return intent{}, fmt.Errorf("intent %s: %w", i.InvocationID, err)
	}
	intentHarness := i.Harness
	if intentHarness == "" {
		intentHarness = domain.HarnessClientClaudeCode
	}
	if intentHarness != admittedHarness {
		return intent{}, fmt.Errorf("%w: intent %s names harness %q, admission names %q",
			ErrUnsupportedStart, i.InvocationID, intentHarness, admittedHarness)
	}
	switch {
	case i.RunID != runID || provider.RunID(i.InvocationID) != runID:
		return intent{}, fmt.Errorf("%w: intent %s names run %q, derivation gives %q",
			ErrUnsupportedStart, i.InvocationID, i.RunID, runID)
	case i.Spec.CredentialMode != domain.CredentialSubscriptionContained:
		return intent{}, fmt.Errorf("%w: intent %s carries credential mode %q",
			ErrUnsupportedStart, i.InvocationID, i.Spec.CredentialMode)
	case !port.fitsEgress(i.Spec.EgressProfile):
		return intent{}, fmt.Errorf("%w: intent %s carries egress profile %q",
			ErrUnsupportedStart, i.InvocationID, i.Spec.EgressProfile)
	case i.Spec.AuthIdentityID == "":
		return intent{}, fmt.Errorf("%w: intent %s names no auth identity",
			ErrUnsupportedStart, i.InvocationID)
	case i.Spec.Workspace != provider.Workspace(i.InvocationID):
		return intent{}, fmt.Errorf("%w: intent %s names workspace %q, derivation gives %q",
			ErrUnsupportedStart, i.InvocationID, i.Spec.Workspace, provider.Workspace(i.InvocationID))
	case i.Seed != filepath.Join(d.seedRoot, runID):
		return intent{}, fmt.Errorf("%w: intent %s names seed %q, derivation gives %q",
			ErrUnsupportedStart, i.InvocationID, i.Seed,
			filepath.Join(d.seedRoot, runID))
	}
	if i.Export != nil {
		if err := d.authenticateReleasedExport(ctx, i, i.Export.Dir); err != nil {
			return intent{}, classifyReleasedExportAuthentication(err)
		}
	}
	if i.Spec.StageInputs == nil {
		return intent{}, fmt.Errorf("%w: intent %s carries no stage-input snapshot",
			ErrUnsupportedStart, i.InvocationID)
	}
	snapshot := i.Spec.StageInputs
	if err := snapshot.Validate(); err != nil {
		return intent{}, fmt.Errorf("intent %s stage inputs: %w", i.InvocationID, err)
	}
	if snapshot.InputDigest != i.Spec.InputDigest ||
		snapshot.SpecificationDigest != i.Spec.SpecDigest ||
		snapshot.PolicyDigest != i.Spec.PolicyDigest {
		return intent{}, fmt.Errorf("intent %s stage inputs disagree with start spec: %w",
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
			return intent{}, fmt.Errorf("%w: intent %s %s hashes to %s, admission names %s",
				ErrUnsupportedStart, i.InvocationID, check.name, got, check.digest)
		}
	}
	if !i.Inputs.PriorArtifactsPersisted {
		return intent{}, fmt.Errorf("%w: intent %s does not carry its prior artifact bodies",
			ErrUnsupportedStart, i.InvocationID)
	}
	if len(i.Inputs.PriorArtifacts) != len(snapshot.PriorArtifactDigests) {
		return intent{}, fmt.Errorf("%w: intent %s materialized %d prior artifacts, admission names %d",
			ErrUnsupportedStart, i.InvocationID, len(i.Inputs.PriorArtifacts), len(snapshot.PriorArtifactDigests))
	}
	for index, body := range i.Inputs.PriorArtifacts {
		sum := sha256.Sum256(body)
		got := domain.Digest(contentaddr.Format(sum[:]))
		if got != snapshot.PriorArtifactDigests[index] {
			return intent{}, fmt.Errorf("%w: intent %s prior artifact %d hashes to %s, admission names %s",
				ErrUnsupportedStart, i.InvocationID, index, got, snapshot.PriorArtifactDigests[index])
		}
	}
	vendor := snapshot.VendorInstructions
	if vendor == nil || vendor.Vendor != i.Instructions.Vendor {
		return intent{}, fmt.Errorf("%w: intent %s vendor instructions disagree with admission",
			ErrUnsupportedStart, i.InvocationID)
	}
	if vendor.Delivery != i.Instructions.Delivery {
		return intent{}, fmt.Errorf("%w: intent %s vendor-instruction delivery disagrees with admission",
			ErrUnsupportedStart, i.InvocationID)
	}
	switch {
	case vendor.Digest == nil:
		if i.Instructions.Present || i.Instructions.Digest != "" ||
			len(i.Instructions.Body) != 0 {
			return intent{}, fmt.Errorf("%w: intent %s materialized absent vendor instructions",
				ErrUnsupportedStart, i.InvocationID)
		}
	case !i.Instructions.Present || i.Instructions.Digest != *vendor.Digest:
		return intent{}, fmt.Errorf("%w: intent %s vendor-instruction digest disagrees with admission",
			ErrUnsupportedStart, i.InvocationID)
	default:
		sum := sha256.Sum256(i.Instructions.Body)
		got := domain.Digest(contentaddr.Format(sum[:]))
		if got != *vendor.Digest {
			return intent{}, fmt.Errorf("%w: intent %s vendor instructions hash to %s, admission names %s",
				ErrUnsupportedStart, i.InvocationID, got, *vendor.Digest)
		}
	}
	if err := i.validateACPPairing(); err != nil {
		return intent{}, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	promptBound := false
	if i.Phase != phaseSeeding {
		binding, found, err := d.launchPrompts.LookupLaunchPromptBinding(ctx, i.InvocationID)
		if err != nil {
			return intent{}, fmt.Errorf("%w: lookup launch prompt binding %s: %w",
				ErrRecoveryRetryable, i.InvocationID, err)
		}
		if found {
			if err := binding.Validate(); err != nil || binding.InvocationID != i.InvocationID {
				return intent{}, fmt.Errorf("%w: launch prompt binding %s is invalid",
					ErrUnsupportedStart, i.InvocationID)
			}
			if promptDigest(i.Prompt) != binding.PromptDigest {
				return intent{}, fmt.Errorf("%w: intent %s prompt disagrees with launch prompt binding",
					ErrUnsupportedStart, i.InvocationID)
			}
			promptBound = true
		}
	}
	if !promptBound {
		promptInputs := providerPromptInputsFrom(i.Inputs, i.Instructions, i.Spec)
		promptInputs.Delivery = i.PromptDelivery
		wantPrompt, promptErr := provider.RenderPrompt(promptInputs)
		if promptErr != nil {
			if i.Phase != phaseCommitted || i.Result == nil ||
				i.Result.Status != exec.StatusFailed || i.Prompt != "" ||
				i.Result.Summary != truncateFailureSummary(promptErr.Error()) {
				return intent{}, fmt.Errorf("%w: intent %s does not carry the authenticated refusal",
					ErrUnsupportedStart, i.InvocationID)
			}
			if forceCurrent {
				return i, nil
			}
			if err := d.authenticateOutcome(ctx, i, *i.Result); err != nil {
				return intent{}, err
			}
			return i, nil
		}
		if i.Phase == phaseSeeding {
			i.Prompt = wantPrompt
		} else if i.Prompt != wantPrompt {
			return intent{}, fmt.Errorf("%w: intent %s prompt disagrees with admitted inputs",
				ErrUnsupportedStart, i.InvocationID)
		}
	}
	requireCurrent := forceCurrent && applyCurrentPolicy
	switch i.Phase {
	case phaseCommitted:
		record, found, err := d.exports.LookupExecutionExportRecord(ctx, i.InvocationID)
		if err != nil {
			return intent{}, fmt.Errorf("authenticate committed result %s: %w", i.InvocationID, err)
		}
		if i.Result.Status == exec.StatusCompleted {
			if !found || i.Export == nil {
				return intent{}, fmt.Errorf("%w: completed intent %s has no durable export",
					ErrUnsupportedStart, i.InvocationID)
			}
			artifacts, err := d.validateReleasedExportRecord(
				i, i.Export.outcome(), record,
			)
			if err != nil {
				return intent{}, err
			}
			if i.Result.HeadSHA != record.HeadSHA ||
				!slices.Equal(i.Result.Artifacts, artifacts) {
				return intent{}, fmt.Errorf("%w: completed intent %s disagrees with durable export",
					ErrUnsupportedStart, i.InvocationID)
			}
		} else {
			if found {
				return intent{}, fmt.Errorf("%w: non-completed intent %s has a durable export",
					ErrUnsupportedStart, i.InvocationID)
			}
			if err := d.authenticateOutcome(ctx, i, *i.Result); err != nil {
				return intent{}, err
			}
		}
	case phaseLost:
		_, found, err := d.exports.LookupExecutionExportRecord(ctx, i.InvocationID)
		if err != nil {
			return intent{}, fmt.Errorf("authenticate lost result %s: %w", i.InvocationID, err)
		}
		if found {
			return intent{}, fmt.Errorf("%w: lost intent %s has a durable export",
				ErrUnsupportedStart, i.InvocationID)
		}
		if err := d.authenticateLost(ctx, i); err != nil {
			return intent{}, err
		}
	case phaseExported, phaseImportPending:
		requireCurrent = false
		record, found, err := d.exports.LookupExecutionExportRecord(ctx, i.InvocationID)
		if err != nil {
			return intent{}, fmt.Errorf("%w: authenticate exported result %s: %w",
				ErrRecoveryRetryable, i.InvocationID, err)
		}
		if found {
			if _, err := d.validateReleasedExportRecord(
				i, i.Export.outcome(), record,
			); err != nil {
				return intent{}, fmt.Errorf("%w: %w", errExportAuthorityConflict, err)
			}
		} else {
			current, err := d.currentImportStarted(ctx, i)
			if err != nil {
				return intent{}, fmt.Errorf("%w: authenticate current import start %s: %w",
					ErrRecoveryRetryable, i.InvocationID, err)
			}
			if current && applyCurrentPolicy {
				if err := d.authority.AuthenticateImport(ctx, i.InvocationID, i.Spec); err != nil {
					return intent{}, currentAuthorityFailure(
						fmt.Errorf("authenticate current import %s: %w", i.InvocationID, err))
				}
			}
		}
	case phaseSeeding, phaseRunning:
		requireCurrent = applyCurrentPolicy
	}
	if requireCurrent {
		authenticate := d.authority.AuthenticateStart
		if port.runsOutliveDaemon() && i.Phase == phaseRunning {
			authenticate = d.authority.AuthenticateCollect
		}
		if err := authenticate(ctx, i.InvocationID, i.Spec); err != nil {
			return intent{}, currentAuthorityFailure(
				fmt.Errorf("authenticate current intent %s: %w", i.InvocationID, err))
		}
	}
	return i, nil
}

func currentAuthorityFailure(err error) error {
	if errors.Is(err, ErrAuthorityUnavailable) {
		return fmt.Errorf("%w: %w", ErrRecoveryRetryable, err)
	}
	return err
}

func (d *Driver) saveIntent(in intent) error {
	in.FormatVersion = IntentFormatWrite
	if err := in.validate(); err != nil {
		return err
	}
	if err := validateRunID(in.RunID); err != nil {
		return fmt.Errorf("intent %s run ID: %w", in.InvocationID, err)
	}
	in.Spec = asStoredIntentClass(in.Spec)
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("encode driver intent %s: %w", in.InvocationID, err)
	}
	if err := atomicfile.WriteFile(d.intentPath(in.RunID), body, 0o600); err != nil {
		return fmt.Errorf("save driver intent %s: %w", in.InvocationID, err)
	}
	return nil
}

type intentListingFailure struct {
	entry      string
	invocation domain.InvocationID
	cause      QuarantineCause
	err        error
}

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
	in, restored, err := d.restoreDurableOutcome(ctx, in)
	if err != nil {
		return unauthenticated(err)
	}
	updated, err := d.regateWithCurrentPolicy(ctx, in, false, false)
	if err != nil {
		return unauthenticated(err)
	}
	in = updated
	if restored {
		if err := d.saveIntent(in); err != nil {
			return unauthenticated(fmt.Errorf("%w: persist recovered outcome %s: %w",
				ErrRecoveryRetryable, in.InvocationID, err))
		}
	}
	return in, nil
}

func unauthenticatedCause(err error) QuarantineCause {
	if errors.Is(err, errExportAuthorityConflict) {
		return QuarantineExportConflict
	}
	return QuarantineUnauthenticated
}
