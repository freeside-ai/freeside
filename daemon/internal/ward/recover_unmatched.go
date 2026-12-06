package ward

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

const unmatchedSpecLossCause = "the rebuilt handoff spec no longer matches the journal record"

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
			return loss, nil
		}
	}

	names := namesFor(rec.RunID)
	st := &runState{ownershipLabel: Label{Key: ownershipLabelKey, Value: rec.OwnershipToken}}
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
