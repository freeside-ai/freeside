package ward

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

type RecoveryOutcome string

const (
	RecoveryExported RecoveryOutcome = "exported"
	RecoveryFailed   RecoveryOutcome = "failed"
	RecoveryCanceled RecoveryOutcome = "canceled"
	RecoveryLoss     RecoveryOutcome = "loss"
)

var AllRecoveryOutcomes = []RecoveryOutcome{
	RecoveryExported, RecoveryCanceled, RecoveryFailed, RecoveryLoss,
}

func (o RecoveryOutcome) valid() bool {
	switch o {
	case RecoveryExported, RecoveryCanceled, RecoveryFailed, RecoveryLoss:
		return true
	default:
		return false
	}
}

type RecoveryResult struct {
	Outcome           RecoveryOutcome
	Admission         exec.Admission
	LossCause         string
	LossCheck         *domain.HandoffCheckFailure
	FailureStatus     int
	MemoryLimitKill   bool
	FailureEvidence   *FailureEvidence
	ExportDir         string
	Manifest          export.Manifest
	Evidence          export.EvidenceManifest
	EvidencePresent   bool
	CommitPlanPresent bool
	Workspace         WorkspaceObservation
	AuthStore         AuthStoreObservation
}

func (b *Backend) Recover(ctx context.Context, runID string, hs HandoffSpec) (result *RecoveryResult, err error) {
	ctx, cancel := context.WithTimeout(ctx, b.cfg.HandoffTimeout)
	defer cancel()
	if b.cfg.Journal == nil {
		return nil, failf(CheckRecovery, "no journal is configured; recovery has nothing durable to commit to")
	}
	rec, err := b.cfg.Journal.Get(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("journal get %q: %w", runID, err)
	}
	if rec.RunID != runID {
		return nil, fmt.Errorf("%w: journal returned record for run %q, asked for %q", ErrInvalidJournalRecord, rec.RunID, runID)
	}
	if err := rec.Validate(); err != nil {
		return nil, err
	}
	hs = clonePromptSpec(hs)
	hs.Agent.Command = slices.Clone(hs.Agent.Command)
	hs.Agent.Env = slices.Clone(hs.Agent.Env)
	hs.Agent.CredentialMounts = slices.Clone(hs.Agent.CredentialMounts)
	hs.Agent.VendorInstructions.Body = slices.Clone(hs.Agent.VendorInstructions.Body)
	hs.Agent.InstructionPolicy.Boundaries = slices.Clone(
		hs.Agent.InstructionPolicy.Boundaries,
	)
	hs.RegistryHosts = slices.Clone(hs.RegistryHosts)
	if err := hs.validate(); err != nil {
		return nil, err
	}
	if hs.RunID != rec.RunID {
		return nil, fmt.Errorf("%w: re-supplied spec names run %q, record names %q", ErrInvalidJournalRecord, hs.RunID, rec.RunID)
	}
	digest, err := specDigest(hs)
	if err != nil {
		return nil, err
	}
	if digest != rec.SpecDigest {
		return b.recoverUnmatchedSpec(ctx, rec)
	}
	if (hs.AuthStoreLease == nil) != (rec.Lease == nil && rec.ReadHold == nil) {
		return nil, fmt.Errorf("%w: record and spec disagree on the auth-store lease", ErrInvalidJournalRecord)
	}
	if rec.ReadHold != nil && hs.leasedCredentialWritable() {
		return nil, fmt.Errorf("%w: record holds a shared read hold for a writable credential mount", ErrInvalidJournalRecord)
	}
	if rec.ReadHold != nil &&
		(rec.ReadHold.AuthIdentityID != hs.AuthStoreLease.AuthIdentityID || rec.ReadHold.Holder != hs.AuthStoreLease.Holder) {
		return nil, fmt.Errorf("%w: record's read hold does not name the spec's claimed identity and holder", ErrInvalidJournalRecord)
	}
	if rec.ReadHold != nil {
		if _, err := b.readHolder(*hs.AuthStoreLease); err != nil {
			return nil, failf(CheckRecovery, "record holds an auth-store read hold but no read holder is configured")
		}
	}
	if rec.ReadHold != nil && rec.WriterComplete && rec.CredentialPreDigest == "" {
		return nil, fmt.Errorf("%w: writer-complete read-held record carries no credential pre-digest", ErrInvalidJournalRecord)
	}
	if rec.Lease != nil &&
		(rec.Lease.AuthIdentityID != hs.AuthStoreLease.AuthIdentityID || rec.Lease.Holder != hs.AuthStoreLease.Holder) {
		return nil, fmt.Errorf("%w: record's lease does not name the spec's claimed identity and holder", ErrInvalidJournalRecord)
	}
	if rec.Lease != nil && b.cfg.AuthStoreLeaser == nil {
		return nil, failf(CheckRecovery, "record holds an auth-store lease but no leaser is configured")
	}
	if rec.Lease != nil && rec.WriterComplete && rec.CredentialPreDigest == "" {
		return nil, fmt.Errorf("%w: writer-complete leased record carries no credential pre-digest", ErrInvalidJournalRecord)
	}
	if rec.WriterComplete && hs.Seed.Mode == SeedBaseCheckout && rec.ObservedBaseSHA == "" {
		return nil, fmt.Errorf("%w: writer-complete seeded record carries no observed base", ErrInvalidJournalRecord)
	}
	postPreparation := rec.CredentialPreDigest != "" ||
		rec.WriterComplete || rec.WriterFailureStatus != nil
	if rec.State != nil {
		if hs.Agent.PromptFile == nil {
			if rec.State.PromptFingerprint != "" || rec.State.PromptDigest != "" {
				return nil, fmt.Errorf("%w: argument delivery carries prompt-file proof", ErrInvalidJournalRecord)
			}
		} else if rec.State.PromptFingerprint == "" ||
			rec.State.PromptDigest != contentaddr.Hex(string(hs.Agent.PromptFile.Digest)) {
			return nil, fmt.Errorf("%w: prepared prompt proof does not bind its input", ErrInvalidJournalRecord)
		}
		if len(hs.Agent.Inputs) == 0 {
			if rec.State.InputsFingerprint != "" || rec.State.InputsDigest != "" {
				return nil, fmt.Errorf("%w: handoff without inputs carries an input proof", ErrInvalidJournalRecord)
			}
		} else if rec.State.InputsFingerprint == "" ||
			rec.State.InputsDigest != inputListingDigest(hs.Agent.Inputs) {
			return nil, fmt.Errorf("%w: prepared input proof does not bind its manifest", ErrInvalidJournalRecord)
		}
	}
	if hs.Agent.LaunchState == LaunchStateClaudeClean &&
		rec.State != nil && rec.Instructions == nil {
		return nil, fmt.Errorf(
			"%w: Claude state binding precedes no prepared instruction binding",
			ErrInvalidJournalRecord,
		)
	}
	if hs.Agent.LaunchState == LaunchStateClaudeClean &&
		postPreparation && rec.State == nil {
		return nil, fmt.Errorf(
			"%w: post-preparation Claude record carries no prepared state binding",
			ErrInvalidJournalRecord,
		)
	}
	if hs.Agent.LaunchState == LaunchStateClaudeClean &&
		postPreparation && rec.Instructions == nil {
		return nil, fmt.Errorf(
			"%w: post-preparation Claude record carries no prepared instruction binding",
			ErrInvalidJournalRecord,
		)
	}
	if hs.Agent.LaunchState == LaunchStateNone &&
		(rec.State != nil || rec.Instructions != nil) {
		return nil, fmt.Errorf(
			"%w: state-free spec carries prepared Claude launch bindings",
			ErrInvalidJournalRecord,
		)
	}
	if rec.ObservedBaseSHA != "" &&
		(hs.Seed.Mode != SeedBaseCheckout || rec.ObservedBaseSHA != hs.Seed.Base.BaseSHA) {
		return nil, fmt.Errorf("%w: record's observed base does not match the spec's declared base", ErrInvalidJournalRecord)
	}
	if rec.Lease != nil || rec.ReadHold != nil {
		id := hs.AuthStoreLease.AuthIdentityID
		boundVolume, verr := b.cfg.AuthStoreLeaser.AuthStoreVolume(ctx, id, hs.AuthStoreLease.Holder)
		if verr != nil {
			return nil, fmt.Errorf("re-gate auth-store volume for identity %q: %w", id, verr)
		}
		if mounted := hs.leasedCredentialVolume(); boundVolume != mounted {
			return nil, fmt.Errorf(
				"%w: identity %q is bound to auth-store volume %q, not the record's credential mount %q",
				ErrInvalidJournalRecord, id, boundVolume, mounted)
		}
	}
	adm, err := exec.CheckCapabilities(b, requiredCapabilities)
	if err != nil {
		return nil, err
	}
	if rec.Outcome != nil {
		switch *rec.Outcome {
		case HandoffLoss:
			return &RecoveryResult{Outcome: RecoveryLoss, Admission: adm}, nil
		case HandoffFailed:
			if rec.WriterFailureStatus == nil {
				return nil, fmt.Errorf("%w: failed record lacks writer status",
					ErrInvalidJournalRecord)
			}
			out, err := b.failedRecoveryResult(ctx, hs, rec)
			if out != nil {
				out.Admission = adm
			}
			return out, err
		case HandoffCanceled:
			if !rec.CancellationRequested {
				return nil, fmt.Errorf("%w: canceled record lacks cancellation intent",
					ErrInvalidJournalRecord)
			}
			return &RecoveryResult{Outcome: RecoveryCanceled, Admission: adm}, nil
		case HandoffCompleted:
			if !rec.WriterComplete || rec.ExportDir == "" {
				return nil, fmt.Errorf(
					"%w: completed record lacks writer completion or export location",
					ErrInvalidJournalRecord,
				)
			}
			if err := validateMaterializedExportPath(
				b.cfg.ExportRoot, rec.RunID, rec.ExportDir,
			); err != nil {
				return nil, err
			}
			out, err := b.verifyMaterializedExport(ctx, rec.ExportDir)
			if err != nil {
				return nil, fmt.Errorf("re-verify completed handoff: %w", err)
			}
			return &RecoveryResult{
				Outcome:           RecoveryExported,
				Admission:         adm,
				ExportDir:         out.Dir,
				Manifest:          out.Manifest,
				Evidence:          out.Evidence,
				EvidencePresent:   out.EvidencePresent,
				CommitPlanPresent: out.CommitPlanPresent,
				Workspace: WorkspaceObservation{
					Volume:          namesFor(rec.RunID).Workspace,
					Seeded:          rec.ObservedBaseSHA != "",
					ObservedBaseSHA: rec.ObservedBaseSHA,
				},
			}, nil
		}
	}

	names := namesFor(rec.RunID)
	st := &runState{ownershipLabel: Label{Key: ownershipLabelKey, Value: rec.OwnershipToken}}
	for _, r := range handoffRoles {
		if r.feature == featureAuthStoreLease || r.feature == featureBuildCache || r.feature.enabledBy(hs) {
			r.claim(st).attempted = true
		}
	}
	if featureClaudeClean.enabledBy(hs) {
		if rec.State != nil {
			st.preparedState = rec.State
			st.configRoot.fingerprint = rec.State.ConfigRootFingerprint
			st.continuity.fingerprint = rec.State.ContinuityFingerprint
			st.sessionScratch.fingerprint = rec.State.SessionScratchFingerprint
		}
		st.preparedInstructions = rec.Instructions
	}
	if featurePromptFile.enabledBy(hs) && rec.State != nil {
		st.prompt.fingerprint = rec.State.PromptFingerprint
	}
	if featureOperatorInputs.enabledBy(hs) && rec.State != nil {
		st.inputs.fingerprint = rec.State.InputsFingerprint
	}
	if err := b.regateRecordedWindow(ctx, rec, st); err != nil {
		return nil, err
	}

	defer func() {
		result, err = b.finishRecovery(ctx, rec.RunID, names, st, result, err)
	}()

	if rec.CancellationRequested {
		return &RecoveryResult{Outcome: RecoveryCanceled, Admission: adm}, nil
	}
	if rec.WriterFailureStatus != nil {
		if hs.Agent.FailureTranscript != nil && rec.FailureEvidenceDigest == "" && !rec.FailureEvidenceUnavailable {
			if err := b.reapRecoveredContainer(ctx, names.Agent, &st.agent, st.ownershipLabel); err != nil {
				return nil, err
			}
			ours, err := b.workspaceOurs(ctx, names.Workspace, st)
			if err != nil {
				return nil, err
			}
			if ours {
				if err := b.reapRecoveredContainer(ctx, names.WriterObserver, &st.writerObserver, st.ownershipLabel); err != nil {
					return nil, err
				}
				observed, err := b.observeWriterOutcome(ctx, hs, names, st)
				if err != nil {
					return nil, err
				}
				if observed != *rec.WriterFailureStatus {
					return nil, fmt.Errorf("%w: writer status changed during failure recovery", ErrInvalidJournalRecord)
				}
			} else if err := b.cfg.Journal.MarkFailureEvidence(ctx, rec.RunID, "", true); err != nil {
				return nil, err
			}
			rec, err = b.refreshFailureRecord(ctx, rec)
			if err != nil {
				return nil, err
			}
		}
		out, err := b.failedRecoveryResult(ctx, hs, rec)
		if out != nil {
			out.Admission = adm
		}
		return out, err
	}
	if !rec.WriterComplete {
		if hs.Agent.OutcomeMarkerPath != "" {
			if err := b.reapRecoveredAgent(ctx, rec.RunID, names.Agent, &st.agent, st.ownershipLabel); err != nil {
				return nil, err
			}
			ours, werr := b.workspaceOurs(ctx, names.Workspace, st)
			if werr != nil {
				return nil, werr
			}
			if ours {
				if err := b.reapRecoveredContainer(
					ctx, names.WriterObserver, &st.writerObserver, st.ownershipLabel,
				); err != nil {
					return nil, err
				}
				status, oerr := b.observeWriterOutcome(ctx, hs, names, st)
				if oerr == nil && status != 0 {
					if jerr := b.cfg.Journal.MarkWriterFailed(
						ctx, rec.RunID, status,
					); jerr != nil {
						return nil, fmt.Errorf("journal recovered writer failure: %w", jerr)
					}
					current, err := b.refreshFailureRecord(ctx, rec)
					if err != nil {
						return nil, err
					}
					out, err := b.failedRecoveryResult(ctx, hs, current)
					if out != nil {
						out.Admission = adm
					}
					return out, err
				}
				if oerr != nil {
					var cf *ConformanceFailure
					if !errors.As(oerr, &cf) {
						return nil, oerr
					}
				}
			}
		}
		return &RecoveryResult{Outcome: RecoveryLoss, Admission: adm}, nil
	}

	if err := b.verifyRecordedWriterAbsent(ctx, names.Agent, st.agent, st.ownershipLabel); err != nil {
		return nil, err
	}
	ours, err := b.workspaceOurs(ctx, names.Workspace, st)
	if err != nil {
		return nil, err
	}
	if !ours {
		return &RecoveryResult{
			Outcome: RecoveryLoss, Admission: adm,
			LossCause: "writer completed but the workspace is no longer provably this run's",
		}, nil
	}
	for _, r := range handoffRecoveryReapOrder() {
		if err := b.reapRecoveredContainer(ctx, *r.name(&names), r.claim(st), st.ownershipLabel); err != nil {
			return nil, err
		}
	}
	if err := b.verifyNoTokenStrayContainers(ctx, st.ownershipLabel); err != nil {
		return nil, err
	}

	adoptionFailure := func(stage string, aerr error) (*RecoveryResult, error) {
		if ctx.Err() == nil && errors.Is(aerr, errContentEvidence) {
			return &RecoveryResult{
				Outcome: RecoveryLoss, Admission: adm,
				LossCause: fmt.Sprintf("adoption failed at the %s: %v", stage, aerr),
				LossCheck: HandoffCheckFailureOf(aerr),
			}, nil
		}
		return nil, fmt.Errorf("adoption failed at the %s: %w", stage, aerr)
	}
	var credPostDigest string
	postAttested := false
	if rec.Lease != nil || rec.ReadHold != nil {
		covered := st.leaseHeld && st.windowExpiresAt().After(b.cfg.Now().Add(b.cfg.HandoffTimeout))
		if covered {
			credPostDigest, err = b.observeCredentialStore(ctx, hs, names.CredObsPost, st, &st.credObsPost)
			if err != nil {
				return nil, fmt.Errorf("adoption failed at the credential observation: %w", err)
			}
			postAttested = true
		}
	}
	tarPath, merr := b.materializeExport(ctx, hs, names, st)
	if merr != nil {
		return nil, fmt.Errorf("adoption failed materializing the export: %w", merr)
	}
	out, err := b.verifyExport(ctx, tarPath, st.exportDir)
	if err != nil {
		return adoptionFailure("export verification", err)
	}
	if merr := b.cfg.Journal.MarkExportMaterialized(ctx, rec.RunID, out.Dir); merr != nil {
		return nil, fmt.Errorf("journal export location: %w", merr)
	}
	st.succeeded = true
	authStore := AuthStoreObservation{}
	if rec.ReadHold != nil {
		authStore = AuthStoreObservation{
			Leased:         true,
			Shared:         true,
			AuthIdentityID: rec.ReadHold.AuthIdentityID,
			Holder:         rec.ReadHold.Holder,
			AcquiredAt:     rec.ReadHold.AcquiredAt,
			ExpiresAt:      rec.ReadHold.ExpiresAt,
			PreDigest:      rec.CredentialPreDigest,
			PostDigest:     credPostDigest,
			PostAttested:   postAttested,
			Mutated:        postAttested && rec.CredentialPreDigest != credPostDigest,
		}
	}
	if rec.Lease != nil {
		authStore = AuthStoreObservation{
			Leased:         true,
			AuthIdentityID: rec.Lease.AuthIdentityID,
			Holder:         rec.Lease.Holder,
			Fence:          rec.Lease.Fence,
			AcquiredAt:     rec.Lease.AcquiredAt,
			ExpiresAt:      rec.Lease.ExpiresAt,
			PreDigest:      rec.CredentialPreDigest,
			PostDigest:     credPostDigest,
			PostAttested:   postAttested,
			Mutated:        postAttested && rec.CredentialPreDigest != credPostDigest,
		}
	}
	return &RecoveryResult{
		Outcome:           RecoveryExported,
		Admission:         adm,
		ExportDir:         out.Dir,
		Manifest:          out.Manifest,
		Evidence:          out.Evidence,
		EvidencePresent:   out.EvidencePresent,
		CommitPlanPresent: out.CommitPlanPresent,
		Workspace: WorkspaceObservation{
			Volume:          names.Workspace,
			Seeded:          rec.ObservedBaseSHA != "",
			ObservedBaseSHA: rec.ObservedBaseSHA,
		},
		AuthStore: authStore,
	}, nil
}

func validateMaterializedExportPath(exportRoot, runID, dir string) error {
	clean := filepath.Clean(dir)
	prefix := "freeside-handoff-" + runID + "-out-"
	if clean != dir || filepath.Dir(clean) != filepath.Clean(exportRoot) ||
		!strings.HasPrefix(filepath.Base(clean), prefix) ||
		len(filepath.Base(clean)) == len(prefix) {
		return fmt.Errorf("%w: completed record export location is not a gate-owned path",
			ErrInvalidJournalRecord)
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return fmt.Errorf("%w: completed record export location is unavailable",
			ErrInvalidJournalRecord)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: completed record export location is not a directory",
			ErrInvalidJournalRecord)
	}
	return nil
}

func (b *Backend) workspaceOurs(ctx context.Context, name string, st *runState) (bool, error) {
	vols, err := b.rt.ListVolumes(ctx)
	if err != nil {
		return false, failw(CheckRecovery, err, "list volumes: %v", err)
	}
	v, found, ferr := uniqueVolume(vols, name)
	if ferr != nil {
		return false, failw(CheckRecovery, ferr, "%v", ferr)
	}
	if !found {
		return false, nil
	}
	ev, eerr := b.volumeEvidence(ctx, v, st.workspace, st.ownershipLabel)
	if eerr != nil {
		return false, failw(CheckRecovery, eerr, "%v", eerr)
	}
	switch ev {
	case evidenceOurs:
		return true, nil
	case evidenceForeign:
		return false, nil
	case evidenceUnprovable:
		return false, failf(CheckRecovery, "workspace %q ownership unprovable; neither adoption nor loss can proceed", name)
	}
	return false, failf(CheckRecovery, "workspace %q evidence unclassified", name)
}

func (b *Backend) verifyRecordedWriterAbsent(ctx context.Context, id string, claim objectClaim, ownershipLabel Label) error {
	ctrs, err := b.rt.ListContainers(ctx)
	if err != nil {
		return failw(CheckRecovery, err, "list containers: %v", err)
	}
	candidate, found, ferr := uniqueContainer(ctrs, id)
	if ferr != nil {
		return failw(CheckRecovery, ferr, "%v", ferr)
	}
	if !found {
		return nil
	}
	ev, eerr := b.containerEvidence(ctx, candidate, claim, ownershipLabel)
	if eerr != nil {
		return failw(CheckRecovery, eerr, "%v", eerr)
	}
	switch ev {
	case evidenceOurs:
		return failf(CheckRecovery, "record claims writer completion but this run's writer container still exists")
	case evidenceForeign:
		return nil
	case evidenceUnprovable:
		return failf(CheckRecovery, "writer container %q unprovable against the record's completion claim", id)
	}
	return failf(CheckRecovery, "writer container %q evidence unclassified", id)
}

func (b *Backend) reapRecoveredContainer(ctx context.Context, id string, claim *objectClaim, ownershipLabel Label) error {
	return b.reapRecovered(ctx, id, claim, ownershipLabel, nil)
}

func (b *Backend) reapRecoveredAgent(
	ctx context.Context, runID, id string, claim *objectClaim, ownershipLabel Label,
) error {
	return b.reapRecovered(ctx, id, claim, ownershipLabel, func(candidate ContainerSummary) error {
		if candidate.State != StateStopped && b.rt.StopContainer(ctx, candidate.ID) == nil {
			candidate.State = StateStopped
		}
		if candidate.State != StateStopped || !b.runtimeOps.memoryLimitKilled(ctx, candidate.ID).memoryLimitKill {
			return nil
		}
		if err := b.cfg.Journal.MarkWriterMemoryLimitKill(ctx, runID); err != nil {
			return fmt.Errorf("journal recovered writer memory-limit kill: %w", err)
		}
		return nil
	})
}

func (b *Backend) reapRecovered(
	ctx context.Context, id string, claim *objectClaim, ownershipLabel Label,
	beforeDelete func(ContainerSummary) error,
) error {
	ctrs, err := b.rt.ListContainers(ctx)
	if err != nil {
		return failw(CheckRecovery, err, "list containers: %v", err)
	}
	candidate, found, ferr := uniqueContainer(ctrs, id)
	if ferr != nil {
		return failw(CheckRecovery, ferr, "%v", ferr)
	}
	if !found {
		*claim = objectClaim{}
		return nil
	}
	ev, eerr := b.containerEvidence(ctx, candidate, *claim, ownershipLabel)
	if eerr != nil {
		return failw(CheckRecovery, eerr, "%v", eerr)
	}
	switch ev {
	case evidenceOurs:
		if beforeDelete != nil {
			if err := beforeDelete(candidate); err != nil {
				return err
			}
		}
		if rerr := b.reapContainer(ctx, candidate); rerr != nil {
			return failw(CheckRecovery, rerr, "remove leftover %q: %v", id, rerr)
		}
		if aerr := b.verifyContainerAbsent(ctx, id, *claim, ownershipLabel, CheckRecovery); aerr != nil {
			return aerr
		}
		*claim = objectClaim{}
		return nil
	case evidenceForeign:
		return failf(CheckRecovery, "name %q is held by a foreign object; adoption cannot rerun the role", id)
	case evidenceUnprovable:
		return failf(CheckRecovery, "leftover %q ownership unprovable; not deleting", id)
	}
	return failf(CheckRecovery, "leftover %q evidence unclassified", id)
}

func (b *Backend) verifyNoTokenStrayContainers(ctx context.Context, ownershipLabel Label) error {
	ctrs, err := b.rt.ListContainers(ctx)
	if err != nil {
		return failw(CheckRecovery, err, "list containers: %v", err)
	}
	for _, c := range ctrs {
		labels, observed := c.Labels, c.LabelsObserved
		if !observed {
			rep, ierr := b.rt.Inspect(ctx, c.ID)
			if ierr == nil && rep.ID == c.ID && rep.LabelsObserved {
				labels, observed = rep.Labels, true
			}
		}
		switch {
		case !observed:
			return failf(CheckRecovery, "container %q labels unobservable before adoption", c.ID)
		case slices.Contains(labels, ownershipLabel):
			return failf(CheckRecovery, "container %q still carries this run's ownership token before adoption", c.ID)
		}
	}
	return nil
}

func (b *Backend) regateRecordedWindow(ctx context.Context, rec HandoffJournalRecord, st *runState) error {
	if rec.Lease != nil {
		current, gerr := b.cfg.AuthStoreLeaser.Get(ctx, rec.Lease.AuthIdentityID)
		if gerr != nil {
			return fmt.Errorf("re-gate recorded lease for identity %q: %w", rec.Lease.AuthIdentityID, gerr)
		}
		if verr := current.Validate(); verr != nil {
			return fmt.Errorf("re-gate recorded lease for identity %q: store row is malformed: %w", rec.Lease.AuthIdentityID, verr)
		}
		if current.AuthIdentityID != rec.Lease.AuthIdentityID {
			return fmt.Errorf("re-gate recorded lease for identity %q: store row names identity %q",
				rec.Lease.AuthIdentityID, current.AuthIdentityID)
		}
		if current.Holder == rec.Lease.Holder && current.Fence == rec.Lease.Fence &&
			current.AcquiredAt.Equal(rec.Lease.AcquiredAt) && current.ExpiresAt.Equal(rec.Lease.ExpiresAt) &&
			current.HeldAt(b.cfg.Now()) {
			st.lease = current
			st.leaseHeld = true
		}
	}
	if rec.ReadHold != nil {
		st.sharedWindow = true
		readHolder, herr := b.readHolder(recordedReadHoldClaim(rec))
		if herr != nil {
			return herr
		}
		current, gerr := readHolder.GetRead(ctx, rec.ReadHold.AuthIdentityID, rec.ReadHold.Holder)
		if gerr != nil {
			return fmt.Errorf("re-gate recorded read hold for identity %q: %w", rec.ReadHold.AuthIdentityID, gerr)
		}
		if verr := current.Validate(); verr != nil {
			return fmt.Errorf("re-gate recorded read hold for identity %q: store row is malformed: %w",
				rec.ReadHold.AuthIdentityID, verr)
		}
		if current.AuthIdentityID != rec.ReadHold.AuthIdentityID || current.Holder != rec.ReadHold.Holder {
			return fmt.Errorf("re-gate recorded read hold for identity %q: store row names identity %q holder %q",
				rec.ReadHold.AuthIdentityID, current.AuthIdentityID, current.Holder)
		}
		recorded := domain.AuthStoreReadHold{
			AuthIdentityID: rec.ReadHold.AuthIdentityID, Holder: rec.ReadHold.Holder,
			AcquiredAt: rec.ReadHold.AcquiredAt, ExpiresAt: rec.ReadHold.ExpiresAt,
		}
		if sameReadWindow(current, recorded) && current.HeldAt(b.cfg.Now()) {
			st.readHold = current
			st.leaseHeld = true
		}
	}
	return nil
}

func recordedReadHoldClaim(rec HandoffJournalRecord) AuthStoreLeaseClaim {
	return AuthStoreLeaseClaim{AuthIdentityID: rec.ReadHold.AuthIdentityID, Holder: rec.ReadHold.Holder}
}

func (b *Backend) finishRecovery(
	ctx context.Context, runID string, names handoffNames, st *runState,
	result *RecoveryResult, err error,
) (*RecoveryResult, error) {
	if result == nil {
		for _, dir := range []string{
			st.archiveDir,
			st.baseArchiveDir,
			st.instructionArchiveDir,
			st.stateArchiveDir,
			st.credArchiveDir,
			st.writerArchiveDir,
			st.exportDir,
		} {
			if dir != "" {
				_ = os.RemoveAll(dir)
			}
		}
		return result, err
	}
	recoveredLease := st.leaseHeld
	st.leaseHeld = false
	terr := b.teardown(ctx, names, st)
	if terr != nil {
		result = nil
		if err == nil {
			err = terr
		} else {
			err = errors.Join(err, terr)
		}
	} else if aerr := b.auditRunAbsent(ctx, st.ownershipLabel); aerr != nil {
		result = nil
		if err == nil {
			err = aerr
		} else {
			err = errors.Join(err, aerr)
		}
	} else if recoveredLease {
		st.leaseHeld = true
		if problems := b.releaseAuthStoreLease(ctx, st); len(problems) > 0 {
			result = nil
			rerr := failf(CheckRecovery, "%s", strings.Join(problems, "; "))
			if err == nil {
				err = rerr
			} else {
				err = errors.Join(err, rerr)
			}
		}
	}
	if err == nil && result != nil {
		outcome := HandoffLoss
		switch result.Outcome {
		case RecoveryExported:
			outcome = HandoffCompleted
		case RecoveryCanceled:
			outcome = HandoffCanceled
		case RecoveryFailed:
			outcome = HandoffFailed
		case RecoveryLoss:
		}
		jctx, jcancel := context.WithTimeout(context.WithoutCancel(ctx), b.cfg.TeardownTimeout)
		if cerr := b.cfg.Journal.Close(jctx, runID, outcome); cerr != nil {
			result = nil
			err = fmt.Errorf("journal close %s: %w", outcome, cerr)
		}
		jcancel()
		if err == nil {
			b.releaseHandoffNamespace(ctx, runID)
		}
	}
	if st.archiveDir != "" {
		_ = os.RemoveAll(st.archiveDir)
	}
	if st.baseArchiveDir != "" {
		_ = os.RemoveAll(st.baseArchiveDir)
	}
	if st.instructionArchiveDir != "" {
		_ = os.RemoveAll(st.instructionArchiveDir)
	}
	if st.stateArchiveDir != "" {
		_ = os.RemoveAll(st.stateArchiveDir)
	}
	if st.credArchiveDir != "" {
		_ = os.RemoveAll(st.credArchiveDir)
	}
	if st.writerArchiveDir != "" {
		_ = os.RemoveAll(st.writerArchiveDir)
	}
	if st.exportDir != "" && (!st.succeeded || err != nil) {
		_ = os.RemoveAll(st.exportDir)
	}
	return result, err
}

func (b *Backend) auditRunAbsent(ctx context.Context, ownershipLabel Label) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.cfg.TeardownTimeout)
	defer cancel()
	var problems []string
	carries := func(labels []Label) bool { return slices.Contains(labels, ownershipLabel) }

	if ctrs, err := b.rt.ListContainers(ctx); err != nil {
		problems = append(problems, fmt.Sprintf("audit list containers: %v", err))
	} else {
		for _, c := range ctrs {
			labels, observed := c.Labels, c.LabelsObserved
			if !observed {
				rep, ierr := b.rt.Inspect(ctx, c.ID)
				if ierr == nil && rep.ID == c.ID && rep.LabelsObserved {
					labels, observed = rep.Labels, true
				}
			}
			switch {
			case !observed:
				problems = append(problems, fmt.Sprintf("container %q labels unobservable during audit", c.ID))
			case carries(labels):
				problems = append(problems, fmt.Sprintf("container %q still carries this run's ownership token", c.ID))
			}
		}
	}
	if vols, err := b.rt.ListVolumes(ctx); err != nil {
		problems = append(problems, fmt.Sprintf("audit list volumes: %v", err))
	} else {
		for _, v := range vols {
			labels, observed := v.Labels, v.LabelsObserved
			if !observed {
				sum, ierr := b.rt.InspectVolume(ctx, v.Name)
				if ierr == nil && sum.Name == v.Name && sum.LabelsObserved {
					labels, observed = sum.Labels, true
				}
			}
			switch {
			case !observed:
				problems = append(problems, fmt.Sprintf("volume %q labels unobservable during audit", v.Name))
			case carries(labels):
				problems = append(problems, fmt.Sprintf("volume %q still carries this run's ownership token", v.Name))
			}
		}
	}
	if nets, err := b.rt.ListNetworks(ctx); err != nil {
		problems = append(problems, fmt.Sprintf("audit list networks: %v", err))
	} else {
		for _, n := range nets {
			labels, observed := n.Labels, n.LabelsObserved
			if !observed {
				rep, ierr := b.rt.InspectNetwork(ctx, n.Name)
				if ierr == nil && rep.Name == n.Name && rep.LabelsObserved {
					labels, observed = rep.Labels, true
				}
			}
			switch {
			case !observed:
				problems = append(problems, fmt.Sprintf("network %q labels unobservable during audit", n.Name))
			case carries(labels):
				problems = append(problems, fmt.Sprintf("network %q still carries this run's ownership token", n.Name))
			}
		}
	}
	if len(problems) > 0 {
		return failf(CheckRecovery, "%s", strings.Join(problems, "; "))
	}
	return nil
}
