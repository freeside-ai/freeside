package wardstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func marshalCodexReview(value any) ([]byte, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal Codex review journal: %w", err)
	}
	return body, nil
}

func decodeCodexReview[T any](body []byte) (T, error) {
	var value T
	if err := strictjson.Decode(body, &value, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return value, errors.New("decode Codex review journal: trailing JSON value")
		}
		return value, fmt.Errorf("decode Codex review journal: %w", err)
	}
	return value, nil
}

func classifyCodexReviewMutation(err error) error {
	if errors.Is(err, store.ErrImmutableConflict) {
		return errors.Join(runnerio.ErrConformance, err)
	}
	return err
}

func verifyCodexReviewBody(record store.CodexReviewOpaqueRecord) error {
	bodyDigest := contentaddr.Sum(record.Body)
	if record.BodyDigest != bodyDigest {
		return fmt.Errorf(
			"persisted body digest %q does not match %q", record.BodyDigest, bodyDigest)
	}
	return nil
}

func verifyCodexReviewStateBody(record store.CodexReviewOpaqueRecord) error {
	authority := make([]byte, 0, len(record.State)+1+len(record.Body))
	authority = append(authority, record.State...)
	authority = append(authority, 0)
	authority = append(authority, record.Body...)
	bodyDigest := contentaddr.Sum(authority)
	if record.BodyDigest != bodyDigest {
		return fmt.Errorf(
			"persisted state/body digest %q does not match %q", record.BodyDigest, bodyDigest)
	}
	return nil
}

type Adapters struct {
	Journal    *Journal
	Leaser     *Leaser
	AuthState  *AuthState
	Enrollment *Enrollment
	Claude     *credential.EnrollmentStore
	Adoption   *Adoption
}

type Journal struct {
	store *store.Store
}

type (
	Leaser     = credential.StoreLeaser
	AuthState  = credential.CodexAuthStore
	Enrollment = credential.CodexEnrollmentJournal
)

func New(st *store.Store) (*Adapters, error) {
	if st == nil {
		return nil, errors.New("ward store adapters: nil store")
	}
	authState := credential.NewCodexAuthStore(st, time.Now)
	claude := credential.NewEnrollmentStore(st)
	return &Adapters{
		Journal:    &Journal{store: st},
		Leaser:     credential.NewStoreLeaser(st),
		AuthState:  authState,
		Enrollment: credential.NewCodexEnrollmentJournal(st, authState),
		Claude:     claude,
		Adoption:   &Adoption{EnrollmentStore: claude, store: st},
	}, nil
}

func (a *Journal) PutCodexReviewWorkspaceBinding(
	ctx context.Context, binding ward.CodexReviewWorkspaceBinding,
) error {
	body, err := marshalCodexReview(binding)
	if err != nil {
		return err
	}
	var existing store.CodexReviewOpaqueRecord
	err = a.store.Read(ctx, func(tx *store.ReadTx) error {
		var readErr error
		existing, readErr = tx.GetCodexReviewWorkspace(ctx, binding.SourceRunID)
		return readErr
	})
	if errors.Is(err, store.ErrNotFound) {
		return classifyCodexReviewMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordCodexReviewWorkspace(ctx, binding.SourceRunID, binding.Volume, body)
		}))
	}
	if err != nil {
		return err
	}
	if err := verifyCodexReviewBody(existing); err != nil {
		return errors.Join(runnerio.ErrConformance, err)
	}
	prior, err := decodeCodexReview[ward.CodexReviewWorkspaceBinding](existing.Body)
	if err != nil {
		return errors.Join(runnerio.ErrConformance, err)
	}
	if prior == binding {
		return nil
	}
	if prior.SourceRunID != binding.SourceRunID || prior.Volume != binding.Volume ||
		prior.OwnershipToken != binding.OwnershipToken || prior.CreationFingerprint != "" ||
		binding.CreationFingerprint == "" {
		return errors.Join(runnerio.ErrConformance, store.ErrImmutableConflict)
	}
	return classifyCodexReviewMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.FinalizeCodexReviewWorkspace(ctx, binding.SourceRunID, existing.Body, body)
	}))
}

func (a *Journal) PutCodexReviewRequest(
	ctx context.Context, id string, request exec.ReviewRequest,
) error {
	if err := request.Validate(); err != nil {
		return err
	}
	body, err := marshalCodexReview(request)
	if err != nil {
		return err
	}
	return classifyCodexReviewMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCodexReviewRequest(ctx, id, body)
	}))
}

func (a *Journal) GetCodexReviewRequest(
	ctx context.Context, id string,
) (exec.ReviewRequest, error) {
	var record store.CodexReviewOpaqueRecord
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetCodexReviewRequest(ctx, id)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return exec.ReviewRequest{}, exec.ErrUnknownInvocation
	}
	if err != nil {
		return exec.ReviewRequest{}, err
	}
	if err := verifyCodexReviewBody(record); err != nil {
		return exec.ReviewRequest{}, errors.Join(reviewjournal.ErrCodexReviewRequestRejected, err)
	}
	request, err := decodeCodexReview[exec.ReviewRequest](record.Body)
	if err != nil {
		return exec.ReviewRequest{}, errors.Join(reviewjournal.ErrCodexReviewRequestRejected, err)
	}
	if err := request.Validate(); err != nil {
		return exec.ReviewRequest{}, errors.Join(reviewjournal.ErrCodexReviewRequestRejected, err)
	}
	return request, nil
}

func (a *Journal) PutCodexReviewOutcome(
	ctx context.Context, id string, outcome reviewjournal.CodexReviewSourceOutcome,
) error {
	if err := outcome.Validate(); err != nil {
		return err
	}
	if outcome.InvocationID != domain.InvocationID(id) {
		return domain.ErrParentKeyMismatch
	}
	body, err := marshalCodexReview(outcome)
	if err != nil {
		return err
	}
	return classifyCodexReviewMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCodexReviewOutcome(ctx, id, body)
	}))
}

func (a *Journal) GetCodexReviewOutcome(
	ctx context.Context, id string,
) (reviewjournal.CodexReviewSourceOutcome, bool, error) {
	var record store.CodexReviewOpaqueRecord
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetCodexReviewOutcome(ctx, id)
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return reviewjournal.CodexReviewSourceOutcome{}, false, reviewjournal.ErrCodexReviewOutcomeNotFound
		}
		return reviewjournal.CodexReviewSourceOutcome{}, false, err
	}
	if err := verifyCodexReviewStateBody(record); err != nil {
		return reviewjournal.CodexReviewSourceOutcome{}, false, errors.Join(
			reviewjournal.ErrCodexReviewOutcomeRejected, err)
	}
	outcome, err := decodeCodexReview[reviewjournal.CodexReviewSourceOutcome](record.Body)
	if err != nil {
		return reviewjournal.CodexReviewSourceOutcome{}, false,
			errors.Join(reviewjournal.ErrCodexReviewOutcomeRejected, err)
	}
	if err := outcome.Validate(); err != nil {
		return reviewjournal.CodexReviewSourceOutcome{}, false,
			errors.Join(reviewjournal.ErrCodexReviewOutcomeRejected, err)
	}
	if outcome.InvocationID != domain.InvocationID(id) {
		return reviewjournal.CodexReviewSourceOutcome{}, false,
			errors.Join(reviewjournal.ErrCodexReviewOutcomeRejected, domain.ErrParentKeyMismatch)
	}
	return outcome, record.State == "ready", nil
}

func (a *Journal) ListCodexReviewOutcomeIDs(ctx context.Context) ([]string, error) {
	var ids []string
	if err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		ids, err = tx.ListCodexReviewOutcomeIDs(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	return ids, nil
}

func (a *Journal) MarkCodexReviewOutcomeReady(ctx context.Context, id string) error {
	return classifyCodexReviewMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkCodexReviewOutcomeReady(ctx, id)
	}))
}

func (a *Journal) GetCodexReviewWorkspaceBinding(
	ctx context.Context, sourceRunID string,
) (ward.CodexReviewWorkspaceBinding, error) {
	var record store.CodexReviewOpaqueRecord
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetCodexReviewWorkspace(ctx, sourceRunID)
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ward.CodexReviewWorkspaceBinding{}, ward.ErrCodexReviewWorkspaceNotFound
		}
		return ward.CodexReviewWorkspaceBinding{}, err
	}
	if err := verifyCodexReviewBody(record); err != nil {
		return ward.CodexReviewWorkspaceBinding{}, errors.Join(runnerio.ErrConformance, err)
	}
	binding, err := decodeCodexReview[ward.CodexReviewWorkspaceBinding](record.Body)
	if err != nil {
		return ward.CodexReviewWorkspaceBinding{}, errors.Join(runnerio.ErrConformance, err)
	}
	if binding.SourceRunID != sourceRunID || binding.Volume != record.Key {
		return ward.CodexReviewWorkspaceBinding{},
			errors.Join(runnerio.ErrConformance, domain.ErrParentKeyMismatch)
	}
	return binding, nil
}

func (a *Journal) ListCodexReviewWorkspaceIDs(ctx context.Context) ([]string, error) {
	var ids []string
	if err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		ids, err = tx.ListCodexReviewWorkspaceIDs(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	return ids, nil
}

func (a *Journal) DeleteCodexReviewWorkspaceBinding(
	ctx context.Context, binding ward.CodexReviewWorkspaceBinding,
) error {
	body, err := marshalCodexReview(binding)
	if err != nil {
		return err
	}
	return classifyCodexReviewMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.DeleteCodexReviewWorkspace(ctx, binding.SourceRunID, binding.Volume, body)
	}))
}

func (a *Journal) BeginCodexReviewIntent(
	ctx context.Context, intent ward.CodexReviewLaunchIntent,
) error {
	body, err := marshalCodexReview(intent)
	if err != nil {
		return err
	}
	return classifyCodexReviewMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.BeginCodexReviewIntent(ctx, intent.RunID, string(intent.State), body)
	}))
}

func (a *Journal) GetCodexReviewIntent(
	ctx context.Context, runID string,
) (ward.CodexReviewLaunchIntent, error) {
	var record store.CodexReviewOpaqueRecord
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetCodexReviewIntent(ctx, runID)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return ward.CodexReviewLaunchIntent{}, ward.ErrCodexReviewIntentNotFound
	}
	if err != nil {
		return ward.CodexReviewLaunchIntent{}, err
	}
	if err := verifyCodexReviewStateBody(record); err != nil {
		return ward.CodexReviewLaunchIntent{}, errors.Join(runnerio.ErrConformance, err)
	}
	intent, err := decodeCodexReview[ward.CodexReviewLaunchIntent](record.Body)
	if err != nil {
		return ward.CodexReviewLaunchIntent{}, errors.Join(runnerio.ErrConformance, err)
	}
	if string(intent.State) != record.State || intent.RunID != runID {
		return ward.CodexReviewLaunchIntent{}, errors.Join(runnerio.ErrConformance, domain.ErrParentKeyMismatch)
	}
	return intent, nil
}

func (a *Journal) ListCodexReviewIntentIDs(ctx context.Context) ([]string, error) {
	var ids []string
	if err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		ids, err = tx.ListCodexReviewIntentIDs(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	return ids, nil
}

func (a *Journal) updateCodexReviewIntent(
	ctx context.Context,
	runID string,
	requireOutcomeAbsent bool,
	mutate func(*ward.CodexReviewLaunchIntent) error,
) error {
	return classifyCodexReviewMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		record, err := tx.GetCodexReviewIntent(ctx, runID)
		if err != nil {
			return err
		}
		if err := verifyCodexReviewStateBody(record); err != nil {
			return errors.Join(runnerio.ErrConformance, err)
		}
		intent, err := decodeCodexReview[ward.CodexReviewLaunchIntent](record.Body)
		if err != nil {
			return errors.Join(runnerio.ErrConformance, err)
		}
		if intent.RunID != runID || string(intent.State) != record.State {
			return errors.Join(runnerio.ErrConformance, domain.ErrParentKeyMismatch)
		}
		if requireOutcomeAbsent && intent.State == ward.CodexReviewIntentPreparing {
			if _, outcomeErr := tx.GetCodexReviewOutcome(ctx, runID); outcomeErr == nil {
				return errors.Join(runnerio.ErrConformance, store.ErrImmutableConflict)
			} else if !errors.Is(outcomeErr, store.ErrNotFound) {
				return outcomeErr
			}
		}
		before := append([]byte(nil), record.Body...)
		beforeState := intent.State
		if err := mutate(&intent); err != nil {
			if errors.Is(err, store.ErrImmutableConflict) ||
				errors.Is(err, domain.ErrParentKeyMismatch) {
				return errors.Join(runnerio.ErrConformance, err)
			}
			return err
		}
		after, err := marshalCodexReview(intent)
		if err != nil {
			return err
		}
		return tx.UpdateCodexReviewIntent(ctx, runID, string(beforeState), string(intent.State), before, after)
	}))
}

func (a *Journal) MarkCodexReviewIntentResource(
	ctx context.Context, runID string, resource ward.CodexReviewIntentResource,
) error {
	return a.updateCodexReviewIntent(ctx, runID, false, func(intent *ward.CodexReviewLaunchIntent) error {
		if intent.State != ward.CodexReviewIntentPreparing {
			return store.ErrImmutableConflict
		}
		for i := range intent.Resources {
			if intent.Resources[i].Name == resource.Name {
				intent.Resources[i] = resource
				return nil
			}
		}
		return domain.ErrParentKeyMismatch
	})
}

func (a *Journal) transitionCodexReviewIntent(
	ctx context.Context, runID string,
	from []ward.CodexReviewIntentState, to ward.CodexReviewIntentState,
	requireOutcomeAbsent bool,
) error {
	return a.updateCodexReviewIntent(ctx, runID, requireOutcomeAbsent, func(intent *ward.CodexReviewLaunchIntent) error {
		for _, allowed := range from {
			if intent.State == allowed {
				intent.State = to
				return nil
			}
		}
		if intent.State == to {
			return nil
		}
		return store.ErrImmutableConflict
	})
}

func (a *Journal) MarkCodexReviewIntentPrepared(ctx context.Context, runID string) error {
	return a.transitionCodexReviewIntent(ctx, runID,
		[]ward.CodexReviewIntentState{ward.CodexReviewIntentPreparing}, ward.CodexReviewIntentPrepared, true)
}

func (a *Journal) MarkCodexReviewIntentStarting(ctx context.Context, runID string) error {
	return a.transitionCodexReviewIntent(ctx, runID,
		[]ward.CodexReviewIntentState{ward.CodexReviewIntentPrepared}, ward.CodexReviewIntentStarting, false)
}

func (a *Journal) MarkCodexReviewIntentStarted(ctx context.Context, runID string) error {
	return a.transitionCodexReviewIntent(ctx, runID,
		[]ward.CodexReviewIntentState{ward.CodexReviewIntentStarting}, ward.CodexReviewIntentStarted, false)
}

func (a *Journal) CloseCodexReviewIntent(ctx context.Context, runID string) error {
	return a.transitionCodexReviewIntent(ctx, runID,
		[]ward.CodexReviewIntentState{
			ward.CodexReviewIntentPreparing, ward.CodexReviewIntentPrepared,
			ward.CodexReviewIntentStarting, ward.CodexReviewIntentStarted,
		}, ward.CodexReviewIntentClosed, false)
}

func (a *Journal) PutCodexReviewBinding(
	ctx context.Context, binding ward.CodexReviewJournalBinding,
) error {
	body, err := marshalCodexReview(binding)
	if err != nil {
		return err
	}
	return classifyCodexReviewMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCodexReviewBinding(ctx, binding.RunID, body)
	}))
}

func (a *Journal) GetCodexReviewBinding(
	ctx context.Context, runID string,
) (ward.CodexReviewJournalBinding, error) {
	var record store.CodexReviewOpaqueRecord
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetCodexReviewBinding(ctx, runID)
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ward.CodexReviewJournalBinding{}, ward.ErrCodexReviewBindingNotFound
		}
		return ward.CodexReviewJournalBinding{}, err
	}
	if err := verifyCodexReviewBody(record); err != nil {
		return ward.CodexReviewJournalBinding{}, errors.Join(runnerio.ErrConformance, err)
	}
	binding, err := decodeCodexReview[ward.CodexReviewJournalBinding](record.Body)
	if err != nil {
		return ward.CodexReviewJournalBinding{}, errors.Join(runnerio.ErrConformance, err)
	}
	if binding.RunID != runID {
		return ward.CodexReviewJournalBinding{},
			errors.Join(runnerio.ErrConformance, domain.ErrParentKeyMismatch)
	}
	return binding, nil
}

func (a *Journal) Begin(ctx context.Context, rec ward.HandoffJournalRecord) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.BeginHandoffJournal(ctx, toStoreRecord(rec))
	})
}

func (a *Journal) BeginLeased(
	ctx context.Context,
	rec ward.HandoffJournalRecord,
	claim runnerio.AuthStoreLeaseClaim,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	if err := rec.Validate(); err != nil {
		return domain.AuthStoreMutationLease{}, err
	}
	var lease domain.AuthStoreMutationLease
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		lease, err = tx.BeginLeasedHandoffJournal(
			ctx, toStoreRecord(rec), claim.AuthIdentityID, claim.Holder, now, expiresAt,
		)
		return err
	})
	if err != nil {
		return domain.AuthStoreMutationLease{}, err
	}
	return lease, nil
}

func (a *Journal) BeginReadHeld(
	ctx context.Context,
	rec ward.HandoffJournalRecord,
	claim runnerio.AuthStoreLeaseClaim,
	now, expiresAt time.Time,
) (domain.AuthStoreReadHold, error) {
	if err := rec.Validate(); err != nil {
		return domain.AuthStoreReadHold{}, err
	}
	var hold domain.AuthStoreReadHold
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		hold, err = tx.BeginReadHeldHandoffJournal(
			ctx, toStoreRecord(rec), claim.AuthIdentityID, claim.Holder, now, expiresAt,
		)
		return err
	})
	if err != nil {
		return domain.AuthStoreReadHold{}, err
	}
	return hold, nil
}

func (a *Journal) Get(
	ctx context.Context, runID string,
) (ward.HandoffJournalRecord, error) {
	var rec store.HandoffJournalRecord
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		rec, err = tx.GetHandoffJournal(ctx, runID)
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ward.HandoffJournalRecord{}, fmt.Errorf(
				"%w: %w", runnerio.ErrJournalRecordNotFound, err)
		}
		return ward.HandoffJournalRecord{}, err
	}
	converted := fromStoreRecord(rec)
	if err := converted.Validate(); err != nil {
		return ward.HandoffJournalRecord{}, err
	}
	return converted, nil
}

func (a *Journal) MarkSeedObserved(ctx context.Context, runID, observedBaseSHA string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffSeedObserved(ctx, runID, observedBaseSHA)
	})
}

func (a *Journal) MarkCredentialObserved(ctx context.Context, runID, preDigest string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffCredentialObserved(ctx, runID, preDigest)
	})
}

func (a *Journal) MarkStatePrepared(
	ctx context.Context,
	runID string,
	state ward.HandoffJournalState,
) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffStatePrepared(ctx, runID, toStoreJournalState(state))
	})
}

func (a *Journal) MarkInstructionsPrepared(
	ctx context.Context,
	runID string,
	instructions runnerio.HandoffJournalInstructions,
) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffInstructionsPrepared(ctx, runID, toStoreJournalInstructions(instructions))
	})
}

func (a *Journal) MarkWriterComplete(ctx context.Context, runID string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffWriterComplete(ctx, runID)
	})
}

func (a *Journal) MarkCancellationRequested(ctx context.Context, runID string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffCancellationRequested(ctx, runID)
	})
}

func (a *Journal) MarkWriterMemoryLimitKill(ctx context.Context, runID string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffWriterMemoryLimitKill(ctx, runID)
	})
}

func (a *Journal) MarkWriterFailed(ctx context.Context, runID string, status int) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffWriterFailed(ctx, runID, status)
	})
}

func (a *Journal) MarkFailureEvidence(ctx context.Context, runID, digest string, unavailable bool) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffFailureEvidence(ctx, runID, digest, unavailable)
	})
}

func (a *Journal) MarkExportMaterialized(ctx context.Context, runID, exportDir string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffExportMaterialized(ctx, runID, exportDir)
	})
}

func (a *Journal) Close(
	ctx context.Context, runID string, outcome ward.HandoffJournalOutcome,
) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.CloseHandoffJournal(ctx, runID, store.HandoffJournalOutcome(outcome))
	})
}

func toStoreRecord(rec ward.HandoffJournalRecord) store.HandoffJournalRecord {
	converted := store.HandoffJournalRecord{
		FailureEvidenceDigest:      rec.FailureEvidenceDigest,
		FailureEvidenceUnavailable: rec.FailureEvidenceUnavailable,
		RunID:                      rec.RunID,
		OwnershipToken:             rec.OwnershipToken,
		SpecDigest:                 rec.SpecDigest,
		ObservedBaseSHA:            rec.ObservedBaseSHA,
		CredentialPreDigest:        rec.CredentialPreDigest,
		WriterComplete:             rec.WriterComplete,
		CancellationRequested:      rec.CancellationRequested,
		WriterFailureStatus:        rec.WriterFailureStatus,
		WriterMemoryLimitKill:      rec.WriterMemoryLimitKill,
		ExportDir:                  rec.ExportDir,
		OpenedAt:                   rec.OpenedAt.UTC(),
	}
	if rec.Lease != nil {
		converted.Lease = &store.HandoffJournalLease{
			AuthIdentityID: rec.Lease.AuthIdentityID,
			Holder:         rec.Lease.Holder,
			Fence:          rec.Lease.Fence,
			AcquiredAt:     rec.Lease.AcquiredAt.UTC(),
			ExpiresAt:      rec.Lease.ExpiresAt.UTC(),
		}
	}
	if rec.ReadHold != nil {
		converted.ReadHold = &store.HandoffJournalReadHold{
			AuthIdentityID: rec.ReadHold.AuthIdentityID,
			Holder:         rec.ReadHold.Holder,
			AcquiredAt:     rec.ReadHold.AcquiredAt.UTC(),
			ExpiresAt:      rec.ReadHold.ExpiresAt.UTC(),
		}
	}
	if rec.State != nil {
		state := toStoreJournalState(*rec.State)
		converted.State = &state
	}
	if rec.Instructions != nil {
		instructions := toStoreJournalInstructions(*rec.Instructions)
		converted.Instructions = &instructions
	}
	if rec.Outcome != nil {
		outcome := store.HandoffJournalOutcome(*rec.Outcome)
		converted.Outcome = &outcome
	}
	return converted
}

func fromStoreRecord(rec store.HandoffJournalRecord) ward.HandoffJournalRecord {
	converted := ward.HandoffJournalRecord{
		FailureEvidenceDigest:      rec.FailureEvidenceDigest,
		FailureEvidenceUnavailable: rec.FailureEvidenceUnavailable,
		RunID:                      rec.RunID,
		OwnershipToken:             rec.OwnershipToken,
		SpecDigest:                 rec.SpecDigest,
		ObservedBaseSHA:            rec.ObservedBaseSHA,
		CredentialPreDigest:        rec.CredentialPreDigest,
		WriterComplete:             rec.WriterComplete,
		CancellationRequested:      rec.CancellationRequested,
		WriterFailureStatus:        rec.WriterFailureStatus,
		WriterMemoryLimitKill:      rec.WriterMemoryLimitKill,
		ExportDir:                  rec.ExportDir,
		OpenedAt:                   rec.OpenedAt,
	}
	if rec.Lease != nil {
		converted.Lease = &ward.HandoffJournalLease{
			AuthIdentityID: rec.Lease.AuthIdentityID,
			Holder:         rec.Lease.Holder,
			Fence:          rec.Lease.Fence,
			AcquiredAt:     rec.Lease.AcquiredAt,
			ExpiresAt:      rec.Lease.ExpiresAt,
		}
	}
	if rec.ReadHold != nil {
		converted.ReadHold = &ward.HandoffJournalReadHold{
			AuthIdentityID: rec.ReadHold.AuthIdentityID,
			Holder:         rec.ReadHold.Holder,
			AcquiredAt:     rec.ReadHold.AcquiredAt,
			ExpiresAt:      rec.ReadHold.ExpiresAt,
		}
	}
	if rec.State != nil {
		state := fromStoreJournalState(*rec.State)
		converted.State = &state
	}
	if rec.Instructions != nil {
		instructions := fromStoreJournalInstructions(*rec.Instructions)
		converted.Instructions = &instructions
	}
	if rec.Outcome != nil {
		outcome := ward.HandoffJournalOutcome(*rec.Outcome)
		converted.Outcome = &outcome
	}
	return converted
}

func toStoreJournalState(state ward.HandoffJournalState) store.HandoffJournalState {
	return store.HandoffJournalState{
		ConfigRootFingerprint:     state.ConfigRootFingerprint,
		ContinuityFingerprint:     state.ContinuityFingerprint,
		SessionScratchFingerprint: state.SessionScratchFingerprint,
		ConfigRootTarget:          state.ConfigRootTarget,
		ContinuityTarget:          state.ContinuityTarget,
		SessionScratchTarget:      state.SessionScratchTarget,
		ConfigRootReadOnly:        state.ConfigRootReadOnly,
		ContinuityReadOnly:        state.ContinuityReadOnly,
		SessionScratchReadOnly:    state.SessionScratchReadOnly,
		ConfigRootDigest:          state.ConfigRootDigest,
		ContinuityDigest:          state.ContinuityDigest,
		SessionScratchDigest:      state.SessionScratchDigest,
		PromptFingerprint:         state.PromptFingerprint,
		PromptDigest:              state.PromptDigest,
		InputsFingerprint:         state.InputsFingerprint,
		InputsDigest:              state.InputsDigest,
	}
}

func fromStoreJournalState(state store.HandoffJournalState) ward.HandoffJournalState {
	return ward.HandoffJournalState{
		ConfigRootFingerprint:     state.ConfigRootFingerprint,
		ContinuityFingerprint:     state.ContinuityFingerprint,
		SessionScratchFingerprint: state.SessionScratchFingerprint,
		ConfigRootTarget:          state.ConfigRootTarget,
		ContinuityTarget:          state.ContinuityTarget,
		SessionScratchTarget:      state.SessionScratchTarget,
		ConfigRootReadOnly:        state.ConfigRootReadOnly,
		ContinuityReadOnly:        state.ContinuityReadOnly,
		SessionScratchReadOnly:    state.SessionScratchReadOnly,
		ConfigRootDigest:          state.ConfigRootDigest,
		ContinuityDigest:          state.ContinuityDigest,
		SessionScratchDigest:      state.SessionScratchDigest,
		PromptFingerprint:         state.PromptFingerprint,
		PromptDigest:              state.PromptDigest,
		InputsFingerprint:         state.InputsFingerprint,
		InputsDigest:              state.InputsDigest,
	}
}

func toStoreJournalInstructions(instructions runnerio.HandoffJournalInstructions) store.HandoffJournalInstructions {
	return store.HandoffJournalInstructions{
		CompositionVersion:       instructions.CompositionVersion,
		HostDigest:               instructions.HostDigest,
		RepositoryManifestDigest: instructions.RepositoryManifestDigest,
		BundleDigest:             instructions.BundleDigest,
	}
}

func fromStoreJournalInstructions(instructions store.HandoffJournalInstructions) runnerio.HandoffJournalInstructions {
	return runnerio.HandoffJournalInstructions{
		CompositionVersion:       instructions.CompositionVersion,
		HostDigest:               instructions.HostDigest,
		RepositoryManifestDigest: instructions.RepositoryManifestDigest,
		BundleDigest:             instructions.BundleDigest,
	}
}

var (
	_ ward.AuthStoreLeaser       = (*Leaser)(nil)
	_ ward.AuthStoreReadHolder   = (*Leaser)(nil)
	_ ward.CodexAuthState        = (*AuthState)(nil)
	_ ward.HandoffJournal        = (*Journal)(nil)
	_ ward.LeasedHandoffOpener   = (*Journal)(nil)
	_ ward.ReadHeldHandoffOpener = (*Journal)(nil)

	_ credential.AuthAdoptionStore = (*Adoption)(nil)
)
