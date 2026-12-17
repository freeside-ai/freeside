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
	Journal     *Journal
	Leaser      *Leaser
	AuthState   *AuthState
	Enrollment  *Enrollment
	Claude      *credential.EnrollmentStore
	Antigravity *AntigravityEnrollment
	Adoption    *Adoption
}

type Journal struct {
	store *store.Store
}

type Leaser struct {
	store *store.Store
}

type AuthState struct {
	store *store.Store
	now   func() time.Time
}

type Enrollment struct {
	store     *store.Store
	authState *AuthState
}

func New(st *store.Store) (*Adapters, error) {
	if st == nil {
		return nil, errors.New("ward store adapters: nil store")
	}
	authState := &AuthState{store: st, now: time.Now}
	claude := credential.NewEnrollmentStore(st)
	return &Adapters{
		Journal:     &Journal{store: st},
		Leaser:      &Leaser{store: st},
		AuthState:   authState,
		Enrollment:  &Enrollment{store: st, authState: authState},
		Claude:      claude,
		Antigravity: &AntigravityEnrollment{store: st},
		Adoption:    &Adoption{EnrollmentStore: claude, store: st},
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

func (a *Leaser) GetIdentity(
	ctx context.Context, id domain.AuthIdentityID,
) (domain.AuthIdentity, error) {
	var identity domain.AuthIdentity
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		identity, err = tx.GetAuthIdentity(ctx, id)
		return err
	})
	if err != nil {
		return domain.AuthIdentity{}, fmt.Errorf("auth identity %q: %w", id, err)
	}
	return identity, nil
}

func (a *Leaser) AuthStoreVolume(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
) (string, error) {
	var volume string
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		admission, found, err := tx.LookupExecutionAdmission(ctx, holder)
		if err != nil {
			return err
		}
		if found && admission.AgentBinding != nil {
			if admission.AuthIdentityID == nil || *admission.AuthIdentityID != id {
				return fmt.Errorf("holder %q was admitted under another identity: %w",
					holder, domain.ErrAdmissionDerivationMismatch)
			}
			binding := admission.AgentBinding
			generation, err := tx.GetEnrollmentGeneration(ctx, binding.EnrollmentID, binding.EnrollmentGeneration)
			if err != nil {
				return err
			}
			volume = generation.AuthStoreVolume
			return nil
		}
		identity, err := tx.GetAuthIdentity(ctx, id)
		if err != nil {
			return err
		}
		volume = identity.Interim.AuthStoreVolume
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("auth-store volume for identity %q: %w", id, err)
	}
	return volume, nil
}

func codexAuthReenrollmentItem(
	id domain.AuthIdentityID,
	occurrence int,
	projectID domain.ProjectID,
	version int,
	status domain.ItemStatus,
	binding *domain.CodexReenrollmentRecoveryBinding,
	names ...*domain.DisplayNames,
) (domain.AttentionItem, error) {
	return store.NewCodexReenrollmentMarker(
		id, occurrence, projectID, version, status, binding, names...,
	)
}

func codexAuthReenrollmentItemAt(
	id domain.AuthIdentityID,
	occurrence int,
	projectID domain.ProjectID,
	version int,
	status domain.ItemStatus,
	binding *domain.CodexReenrollmentRecoveryBinding,
	createdAt time.Time,
	names ...*domain.DisplayNames,
) (domain.AttentionItem, error) {
	item, err := codexAuthReenrollmentItem(
		id, occurrence, projectID, version, status, binding, names...,
	)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	createdAt = createdAt.UTC()
	item.CreatedAt = &createdAt
	if err := item.Validate(); err != nil {
		return domain.AttentionItem{}, err
	}
	return item, nil
}

func validateCodexAuthReenrollmentItem(
	item domain.AttentionItem, id domain.AuthIdentityID,
) (int, error) {
	return store.CodexReenrollmentMarkerOccurrence(item, id)
}

type codexAuthReenrollmentOccurrences struct {
	latest           domain.AttentionItem
	latestOccurrence int
	open             []domain.AttentionItem
}

func finishedInitialCodexEnrollment(
	journal store.CodexReenrollmentJournal, binding domain.CodexReenrollmentRecoveryBinding,
	occurrences codexAuthReenrollmentOccurrences,
) bool {
	item := occurrences.latest
	return journal.Initial && len(occurrences.open) == 0 && item.ID == journal.MarkerItemID &&
		item.Status == domain.StatusResolved && item.Conclusion != nil &&
		item.Conclusion.Cause == domain.ConcludedByDaemon &&
		item.CodexReenrollmentRecoveryBinding != nil && *item.CodexReenrollmentRecoveryBinding == binding &&
		item.Offers(domain.ActionResolveReenrollment)
}

func scanCodexAuthReenrollmentOccurrences(
	items []store.Snapshotted[domain.AttentionItem], id domain.AuthIdentityID,
) (codexAuthReenrollmentOccurrences, error) {
	var occurrences codexAuthReenrollmentOccurrences
	for _, snapshot := range items {
		item := snapshot.Value
		occurrence, err := validateCodexAuthReenrollmentItem(item, id)
		if err != nil {
			return codexAuthReenrollmentOccurrences{}, err
		}
		if occurrence == 0 {
			continue
		}
		if occurrence > occurrences.latestOccurrence {
			occurrences.latest = item
			occurrences.latestOccurrence = occurrence
		}
		if item.Status == domain.StatusOpen {
			occurrences.open = append(occurrences.open, item)
		}
	}
	return occurrences, nil
}

func (a *AuthState) NeedsCodexAuthReenrollment(
	ctx context.Context, id domain.AuthIdentityID,
) (bool, error) {
	var needs bool
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		occurrences, err := scanCodexAuthReenrollmentOccurrences(items, id)
		if err != nil {
			return err
		}
		if len(occurrences.open) > 1 {
			return errors.New("codex auth identity has multiple open re-enrollment items")
		}
		if occurrences.latestOccurrence == 0 {
			needs = false
			return nil
		}
		latestItem := occurrences.latest
		if len(occurrences.open) > 0 || latestItem.Status != domain.StatusResolved ||
			latestItem.CodexReenrollmentRecoveryBinding == nil {
			needs = true
			return nil
		}
		latestJournal, found, err := tx.LatestCodexReenrollmentJournal(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			needs = true
			return nil
		}
		binding, err := latestJournal.RecoveryBinding()
		if err != nil {
			if errors.Is(err, store.ErrCodexReenrollmentNotVerified) {
				needs = true
				return nil
			}
			return err
		}
		if latestJournal.MarkerItemID != latestItem.ID ||
			*latestItem.CodexReenrollmentRecoveryBinding != binding {
			needs = true
			return nil
		}
		if latestJournal.Initial && latestItem.Conclusion != nil &&
			latestItem.Conclusion.Cause == domain.ConcludedByDaemon {
			needs = false
			return nil
		}
		transition, found, err := tx.LatestCodexReenrollmentRecoveryTransition(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			needs = true
			return nil
		}
		carrier, err := tx.CodexReenrollmentRecoveryCarrier(ctx, transition)
		if err != nil {
			return err
		}
		needs = carrier != latestItem.ID || transition.Binding() != binding
		return nil
	})
	return needs, err
}

func (a *AuthState) MarkCodexAuthNeedsReenrollment(
	ctx context.Context, runID domain.RunID, id domain.AuthIdentityID,
) error {
	return a.store.Write(ctx, func(tx *store.WriteTx) error {
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		occurrences, err := scanCodexAuthReenrollmentOccurrences(items, id)
		if err != nil {
			return err
		}
		if len(occurrences.open) > 1 {
			return errors.New("codex auth identity has multiple open re-enrollment items")
		}
		var superseded *domain.AttentionItem
		if len(occurrences.open) == 1 {
			current := occurrences.open[0]
			if current.ID != occurrences.latest.ID {
				return errors.New("codex auth identity open re-enrollment item is not its latest occurrence")
			}
			supersede := current.CodexReenrollmentRecoveryBinding != nil
			if !supersede {
				latest, found, err := tx.LatestCodexReenrollmentJournal(ctx, id)
				if err != nil {
					return err
				}
				supersede = found && latest.MarkerItemID == current.ID && latest.Terminal != nil &&
					latest.Terminal.Outcome == store.CodexReenrollmentVerified
			}
			if !supersede {
				return nil
			}
			superseded = &current
		}
		nextOccurrence, err := store.NextCodexReenrollmentMarkerOccurrence(occurrences.latestOccurrence)
		if err != nil {
			return err
		}
		names, err := tx.DisplayNamesFor(ctx, run.ProjectID,
			domain.Subject{Type: domain.SubjectSystem, ID: "daemon"})
		if err != nil {
			return err
		}
		item, err := codexAuthReenrollmentItemAt(
			id, nextOccurrence, run.ProjectID, 1, domain.StatusOpen, nil, a.now(), names,
		)
		if err != nil {
			return err
		}
		if superseded != nil {
			closed, err := superseded.ConcludeByDaemon(domain.ConcludedBySupersession, a.now().UTC(),
				"Superseded by a new re-enrollment request after the credential failed again.", &item.ID)
			if err != nil {
				return err
			}
			closed.ItemVersion++
			if err := tx.PutAttentionItem(ctx, closed); err != nil {
				return err
			}
		}
		return tx.PutAttentionItem(ctx, item)
	})
}

func (a *AuthState) ProjectVerifiedCodexReenrollment(
	ctx context.Context, id domain.AuthIdentityID,
) (projected domain.AttentionItem, initial bool, err error) {
	err = a.store.Write(ctx, func(tx *store.WriteTx) error {
		latest, found, err := tx.LatestCodexReenrollmentJournal(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			return store.ErrNotFound
		}
		binding, err := latest.RecoveryBinding()
		if err != nil {
			return err
		}
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		occurrences, err := scanCodexAuthReenrollmentOccurrences(items, id)
		if err != nil {
			return err
		}
		if finishedInitialCodexEnrollment(latest, binding, occurrences) {
			projected, initial = occurrences.latest, true
			return nil
		}
		if len(occurrences.open) != 1 {
			return fmt.Errorf("project codex re-enrollment binding: found %d open markers", len(occurrences.open))
		}
		item := occurrences.open[0]
		if item.ID != occurrences.latest.ID {
			return domain.ErrCodexReenrollmentMarkerMismatch
		}
		if item.ID != latest.MarkerItemID {
			return domain.ErrCodexReenrollmentMarkerMismatch
		}
		if item.CodexReenrollmentRecoveryBinding != nil {
			if *item.CodexReenrollmentRecoveryBinding == binding && item.Offers(domain.ActionResolveReenrollment) {
				projected = item
				return nil
			}
			return domain.ErrCodexReenrollmentBindingMismatch
		}
		item.CodexReenrollmentRecoveryBinding = &binding
		item.RequestedDecision = append(item.RequestedDecision, domain.ActionResolveReenrollment)
		item.ItemVersion++
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		if latest.Initial {
			item, err = item.ConcludeByDaemon(domain.ConcludedByDaemon, a.now().UTC(),
				"The identity's first Codex enrollment verified, so it needs no re-enrollment.", nil)
			if err != nil {
				return err
			}
			item.ItemVersion++
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		projected, initial = item, latest.Initial
		return nil
	})
	return projected, initial, err
}

func (a *Enrollment) Begin(
	ctx context.Context,
	identity domain.AuthIdentity,
	projectID domain.ProjectID,
	holder domain.InvocationID,
	bootstrap *ward.EnrollmentBootstrap,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	var lease domain.AuthStoreMutationLease
	err := a.store.Write(ctx, func(tx *store.WriteTx) error {
		var binding *domain.LeaseGenerationBinding
		if bootstrap != nil {
			if err := credential.RecordEnrollingIdentity(ctx, tx, identity, bootstrap.EnableIdentity, now); err != nil {
				return err
			}
			if err := credential.RecordEnrollmentBootstrap(ctx, tx, *bootstrap, now); err != nil {
				return err
			}
			binding = &bootstrap.Binding
		}
		stored, err := tx.GetAuthIdentity(ctx, identity.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if err := tx.RecordAuthIdentity(ctx, identity, now); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if !stored.SameFixedBindings(identity) {
				return fmt.Errorf("existing Codex auth identity has incompatible fixed bindings: %w",
					domain.ErrImmutableTransition)
			}
		}

		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		occurrences, err := scanCodexAuthReenrollmentOccurrences(items, identity.ID)
		if err != nil {
			return err
		}
		if len(occurrences.open) > 1 {
			return errors.New("codex auth identity has multiple open re-enrollment items")
		}
		var marker domain.AttentionItem
		var replaced *domain.AttentionItem
		initial := false
		if len(occurrences.open) == 1 {
			marker = occurrences.open[0]
			if marker.ID != occurrences.latest.ID {
				return domain.ErrCodexReenrollmentMarkerMismatch
			}
			if marker.CodexReenrollmentRecoveryBinding != nil ||
				marker.Offers(domain.ActionResolveReenrollment) {
				stale := marker
				replaced = &stale
				marker = domain.AttentionItem{}
			} else {
				latest, found, err := tx.LatestCodexReenrollmentJournal(ctx, identity.ID)
				if err != nil {
					return err
				}
				initial = found && latest.Initial && latest.MarkerItemID == marker.ID
			}
		}
		if marker.ID == "" {
			initial = occurrences.latestOccurrence == 0
			next, err := store.NextCodexReenrollmentMarkerOccurrence(occurrences.latestOccurrence)
			if err != nil {
				return err
			}
			names, err := tx.DisplayNamesFor(ctx, projectID,
				domain.Subject{Type: domain.SubjectSystem, ID: "daemon"})
			if err != nil {
				return err
			}
			marker, err = codexAuthReenrollmentItemAt(
				identity.ID, next, projectID, 1, domain.StatusOpen, nil, now, names,
			)
			if err != nil {
				return err
			}
			if replaced != nil {
				closed, err := replaced.ConcludeByDaemon(domain.ConcludedBySupersession, now.UTC(),
					"Superseded by the marker for a replacement Codex enrollment.", &marker.ID)
				if err != nil {
					return err
				}
				closed.ItemVersion++
				if err := tx.PutAttentionItem(ctx, closed); err != nil {
					return err
				}
			}
			if err := tx.PutAttentionItem(ctx, marker); err != nil {
				return err
			}
		}
		_, lease, err = tx.BeginCodexReenrollmentJournalBound(
			ctx, identity.ID, marker.ID, holder, binding, initial, now, expiresAt,
		)
		return err
	})
	return lease, err
}

func (a *Enrollment) Fail(
	ctx context.Context,
	id domain.AuthIdentityID,
	holder domain.InvocationID,
	fence int64,
	class ward.CodexAuthEnrollmentFailure,
	at time.Time,
) error {
	failure, err := codexEnrollmentFailureClass(class)
	if err != nil {
		return err
	}
	record := func(value store.CodexReenrollmentFailureClass) error {
		return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.FailCodexReenrollment(ctx, id, holder, fence, value, at)
		})
	}
	err = record(failure)
	if !errors.Is(err, store.ErrCodexReenrollmentLeaseMismatch) {
		return err
	}
	return record(store.CodexReenrollmentLeaseLost)
}

func codexEnrollmentFailureClass(
	class ward.CodexAuthEnrollmentFailure,
) (store.CodexReenrollmentFailureClass, error) {
	registered := false
	for _, candidate := range ward.AllCodexAuthEnrollmentFailures {
		if class == candidate {
			registered = true
			break
		}
	}
	if !registered {
		return "", fmt.Errorf("unknown Codex auth enrollment failure class %q", class)
	}
	switch class {
	case ward.CodexAuthEnrollmentReplacementFailed:
		return store.CodexReenrollmentAuthStoreReplacementFailed, nil
	case ward.CodexAuthEnrollmentVerificationFailed:
		return store.CodexReenrollmentVerificationFailed, nil
	}
	return "", fmt.Errorf("unknown Codex auth enrollment failure class %q", class)
}

func (a *Enrollment) Verify(
	ctx context.Context,
	id domain.AuthIdentityID,
	holder domain.InvocationID,
	fence int64,
	digest domain.Digest,
	expiresAt, verifiedAt time.Time,
	generation *domain.EnrollmentGeneration,
) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.VerifyCodexReenrollment(
			ctx, id, holder, fence, digest, expiresAt, verifiedAt,
		); err != nil {
			return err
		}
		if generation == nil {
			return nil
		}
		_, err := tx.AppendEnrollmentGeneration(ctx, *generation, verifiedAt)
		return err
	})
}

func (a *Enrollment) RecoverableVerified(
	ctx context.Context,
	identity domain.AuthIdentity,
) (ward.CodexAuthRecovery, bool, error) {
	var recovery ward.CodexAuthRecovery
	var found bool
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetAuthIdentity(ctx, identity.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !stored.SameFixedBindings(identity) {
			return fmt.Errorf("existing Codex auth identity has incompatible fixed bindings: %w",
				domain.ErrImmutableTransition)
		}
		latest, exists, err := tx.LatestCodexReenrollmentJournal(ctx, identity.ID)
		if err != nil || !exists {
			return err
		}
		binding, err := latest.RecoveryBinding()
		if errors.Is(err, store.ErrCodexReenrollmentNotVerified) {
			return nil
		}
		if err != nil {
			return err
		}
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		occurrences, err := scanCodexAuthReenrollmentOccurrences(items, identity.ID)
		if err != nil {
			return err
		}
		pending := len(occurrences.open) == 1 && occurrences.open[0].ID == latest.MarkerItemID &&
			occurrences.open[0].ID == occurrences.latest.ID
		finished := finishedInitialCodexEnrollment(latest, binding, occurrences)
		if pending || finished {
			recovery, found = ward.CodexAuthRecovery{Binding: binding, Finished: finished}, true
		}
		return nil
	})
	return recovery, found, err
}

func (a *Enrollment) ProjectVerified(
	ctx context.Context, id domain.AuthIdentityID,
) (domain.AttentionItem, bool, error) {
	return a.authState.ProjectVerifiedCodexReenrollment(ctx, id)
}

func (a *Leaser) Acquire(
	ctx context.Context,
	id domain.AuthIdentityID,
	holder domain.InvocationID,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	var lease domain.AuthStoreMutationLease
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		lease, err = tx.AcquireAuthStoreMutationLease(ctx, id, holder, now, expiresAt)
		return err
	})
	if err != nil {
		return domain.AuthStoreMutationLease{}, err
	}
	return lease, nil
}

func (a *Leaser) Get(
	ctx context.Context, id domain.AuthIdentityID,
) (domain.AuthStoreMutationLease, error) {
	var lease domain.AuthStoreMutationLease
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		lease, err = tx.GetAuthStoreMutationLease(ctx, id)
		return err
	})
	if err != nil {
		return domain.AuthStoreMutationLease{}, err
	}
	return lease, nil
}

func (a *Leaser) Renew(
	ctx context.Context,
	id domain.AuthIdentityID,
	holder domain.InvocationID,
	fence int64,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	var lease domain.AuthStoreMutationLease
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		lease, err = tx.RenewAuthStoreMutationLease(ctx, id, holder, fence, now, expiresAt)
		return err
	})
	if err != nil {
		return domain.AuthStoreMutationLease{}, err
	}
	return lease, nil
}

func (a *Leaser) WithHeldLeaseMutation(
	ctx context.Context, expected domain.AuthStoreMutationLease,
	now func() time.Time, mutation func() error,
) error {
	if now == nil || mutation == nil {
		return errors.New("auth store lease mutation clock and callback are required")
	}
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		lease, err := tx.GetAuthStoreMutationLease(ctx, expected.AuthIdentityID)
		if err != nil {
			return err
		}
		checkedAt := now()
		if expected.Validate() != nil || !expected.HeldAt(checkedAt) ||
			lease.AuthIdentityID != expected.AuthIdentityID || lease.Holder != expected.Holder ||
			lease.Fence != expected.Fence || !lease.AcquiredAt.Equal(expected.AcquiredAt) ||
			!lease.ExpiresAt.Equal(expected.ExpiresAt) || !lease.HeldAt(checkedAt) {
			return fmt.Errorf("%w: auth store mutation lease changed", ward.ErrLeaseWindowEnded)
		}
		return mutation()
	})
}

func (a *Leaser) Release(
	ctx context.Context,
	id domain.AuthIdentityID,
	holder domain.InvocationID,
	fence int64,
	releasedAt time.Time,
) error {
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseAuthStoreMutationLease(ctx, id, holder, fence, releasedAt)
	})
	if errors.Is(err, store.ErrLeaseNotHeld) || errors.Is(err, store.ErrLeaseWindowRegresses) {
		return fmt.Errorf("%w: %w", ward.ErrLeaseWindowEnded, err)
	}
	return err
}

func (a *Leaser) AcquireRead(
	ctx context.Context,
	id domain.AuthIdentityID,
	holder domain.InvocationID,
	now, expiresAt time.Time,
) (domain.AuthStoreReadHold, error) {
	var hold domain.AuthStoreReadHold
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		hold, err = tx.AcquireAuthStoreReadHold(ctx, id, holder, now, expiresAt)
		return err
	})
	if err != nil {
		return domain.AuthStoreReadHold{}, err
	}
	return hold, nil
}

var _ ward.CLIHeldHomeGate = (*Leaser)(nil)

func (a *Leaser) AcquireCLIHeldHomeRead(
	ctx context.Context,
	home ward.ReviewHome,
	identity domain.AuthIdentityID,
	kind domain.AntigravityCallKind,
	holder domain.InvocationID,
	now, expiresAt time.Time,
) (domain.CLIHeldHomeHold, error) {
	var hold domain.CLIHeldHomeHold
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := checkCLIHeldHome(ctx, &tx.ReadTx, home, identity, kind); err != nil {
			return err
		}
		var err error
		hold, err = tx.AcquireCLIHeldHomeHold(
			ctx, home.EnrollmentID, antigravityHomeHost, home.Generation, holder, now, &expiresAt)
		var held *store.HomeLeaseHeldError
		if errors.As(err, &held) {
			return fmt.Errorf("%w: %w", ward.ErrCLIHeldHomeSigningIn, err)
		}
		return err
	})
	if err != nil {
		return domain.CLIHeldHomeHold{}, err
	}
	return hold, nil
}

func (a *Leaser) GetCLIHeldHomeRead(
	ctx context.Context,
	home ward.ReviewHome,
	identity domain.AuthIdentityID,
	kind domain.AntigravityCallKind,
	holder domain.InvocationID,
) (domain.CLIHeldHomeHold, error) {
	var hold domain.CLIHeldHomeHold
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		if err := checkCLIHeldHome(ctx, tx, home, identity, kind); err != nil {
			return err
		}
		var err error
		hold, err = tx.GetCLIHeldHomeHold(ctx, home.EnrollmentID, antigravityHomeHost, holder)
		return err
	})
	if err != nil {
		return domain.CLIHeldHomeHold{}, err
	}
	return hold, nil
}

func (a *Leaser) ReleaseCLIHeldHomeRead(
	ctx context.Context, hold domain.CLIHeldHomeHold, releasedAt time.Time,
) error {
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseCLIHeldHomeHold(
			ctx, hold.EnrollmentID, hold.ExecutionHostID, hold.Holder, hold.AcquiredAt, releasedAt)
	})
	if errors.Is(err, store.ErrReadHoldNotHeld) || errors.Is(err, store.ErrLeaseWindowRegresses) {
		return fmt.Errorf("%w: %w", ward.ErrLeaseWindowEnded, err)
	}
	return err
}

func (a *Leaser) RecordCLIHeldHomeLapse(ctx context.Context, home ward.ReviewHome, observedAt time.Time) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordSignInLapse(ctx, domain.SignInLapse{
			EnrollmentID: home.EnrollmentID, Generation: home.Generation, ObservedAt: observedAt.UTC(),
		})
	})
}

func checkCLIHeldHome(
	ctx context.Context, tx *store.ReadTx, home ward.ReviewHome, identity domain.AuthIdentityID,
	kind domain.AntigravityCallKind,
) error {
	current, err := tx.AntigravityCallApproved(ctx, home.EnrollmentID, antigravityHomeHost, kind)
	if err != nil {
		return err
	}
	if current.Ordinal != home.Generation || current.AuthStoreVolume != home.Volume {
		return fmt.Errorf("%w: enrollment %s is at generation %d on %q, admission recorded %d on %q",
			ward.ErrCLIHeldHomeMoved, home.EnrollmentID, current.Ordinal, current.AuthStoreVolume,
			home.Generation, home.Volume)
	}
	enrollment, err := tx.GetClientEnrollment(ctx, home.EnrollmentID)
	if err != nil {
		return err
	}
	if enrollment.AuthIdentityID != identity {
		return fmt.Errorf("enrollment %s belongs to identity %q, not %q: %w",
			home.EnrollmentID, enrollment.AuthIdentityID, identity, domain.ErrEnrollmentPairing)
	}
	return nil
}

func (a *Leaser) GetRead(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
) (domain.AuthStoreReadHold, error) {
	var hold domain.AuthStoreReadHold
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		hold, err = tx.GetAuthStoreReadHold(ctx, id, holder)
		return err
	})
	if err != nil {
		return domain.AuthStoreReadHold{}, err
	}
	return hold, nil
}

func (a *Leaser) ReleaseRead(
	ctx context.Context,
	id domain.AuthIdentityID,
	holder domain.InvocationID,
	acquiredAt, releasedAt time.Time,
) error {
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseAuthStoreReadHold(ctx, id, holder, acquiredAt, releasedAt)
	})
	if errors.Is(err, store.ErrReadHoldNotHeld) || errors.Is(err, store.ErrLeaseWindowRegresses) {
		return fmt.Errorf("%w: %w", ward.ErrLeaseWindowEnded, err)
	}
	return err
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

	_ ward.AntigravityReSignInStore   = (*AntigravityEnrollment)(nil)
	_ ward.AntigravityEnrollmentStore = (*AntigravityEnrollment)(nil)
	_ ward.AuthAdoptionStore          = (*Adoption)(nil)
)
