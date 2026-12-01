package ward

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

// unmatchedSpecLossCause names the loss a mismatched spec digest forces.
const unmatchedSpecLossCause = "the rebuilt handoff spec no longer matches the journal record"

// recoverUnmatchedSpec ends a run whose re-supplied spec does not match the
// record's spec digest. The caller rebuilds that spec through the current
// build, so a build that changed the launcher's argv, environment, or mounts
// while the record was open can never match it, and refusing would leave the
// run retrying forever (#385). The spec is no longer trusted for anything:
// this path reads only the record, Recover's run-ID and record checks having
// already passed.
//
// Nothing is adopted or delivered. Adoption and failure evidence need the
// spec, and the digest is what bound the work to the admission the caller
// rebuilt from; with that binding broken, nothing the run made is released,
// not even an export a closed completed record names, though re-verifying
// that export would not read the spec. A mismatch ends as a loss, or
// canceled when the daemon recorded cancellation. A closed record makes no
// runtime call and its recorded export path is never read, moved, or
// removed. An open record
// is torn down through finishRecovery exactly as a pre-writer-complete loss
// is: the persisted ownership token and the run's deterministic names steer
// every delete, the full-token audit must pass, and only then is a recorded
// window released, and only after the same exact-window re-gate against the
// live store row.
func (b *Backend) recoverUnmatchedSpec(
	ctx context.Context, rec HandoffJournalRecord,
) (result *RecoveryResult, err error) {
	if rec.Lease != nil && b.cfg.AuthStoreLeaser == nil {
		return nil, failf(CheckRecovery, "record holds an auth-store lease but no leaser is configured")
	}
	if rec.ReadHold != nil {
		if _, err := b.readHolder(recordedReadHoldClaim(rec)); err != nil {
			return nil, failf(CheckRecovery, "record holds an auth-store read hold but no read holder is configured")
		}
	}
	adm, err := exec.CheckCapabilities(b, requiredCapabilities)
	if err != nil {
		return nil, err
	}
	loss := &RecoveryResult{Outcome: RecoveryLoss, Admission: adm, LossCause: unmatchedSpecLossCause}
	if rec.Outcome != nil {
		switch *rec.Outcome {
		case HandoffLoss:
			return &RecoveryResult{Outcome: RecoveryLoss, Admission: adm}, nil
		case HandoffCanceled:
			if !rec.CancellationRequested {
				return nil, fmt.Errorf("%w: canceled record lacks cancellation intent", ErrInvalidJournalRecord)
			}
			return &RecoveryResult{Outcome: RecoveryCanceled, Admission: adm}, nil
		case HandoffCompleted, HandoffFailed:
			// The spec this export or failure was made under no longer binds
			// to the admission, so neither is delivered.
			return loss, nil
		}
	}

	names := namesFor(rec.RunID)
	st := &runState{ownershipLabel: Label{Key: ownershipLabelKey, Value: rec.OwnershipToken}}
	// The spec can no longer say which roles the run created, so every
	// role's claim is marked. A claim for an object the run never made only
	// costs teardown an inspection, since it reaps on ownership evidence
	// alone; the fingerprints the record persisted only narrow that evidence.
	for _, r := range handoffRoles {
		r.claim(st).attempted = true
	}
	if rec.State != nil {
		st.configRoot.fingerprint = rec.State.ConfigRootFingerprint
		st.continuity.fingerprint = rec.State.ContinuityFingerprint
		st.sessionScratch.fingerprint = rec.State.SessionScratchFingerprint
		st.prompt.fingerprint = rec.State.PromptFingerprint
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
	return loss, nil
}
