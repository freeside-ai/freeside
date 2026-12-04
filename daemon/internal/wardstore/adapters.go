// Package wardstore composes ward's persistence ports with the authoritative
// SQLite store. It is deliberately separate from both packages: ward owns the
// runner contract, store owns durable state, and this boundary owns only the
// transaction wrappers and vocabulary mapping between them.
package wardstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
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
		return errors.Join(ward.ErrConformance, err)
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

// Adapters groups the two production ports backed by one open Store. They are
// separate Go types because AuthStoreLeaser.Get and HandoffJournal.Get
// intentionally use the same verb for different records.
type Adapters struct {
	Journal    *Journal
	Leaser     *Leaser
	AuthState  *AuthState
	Enrollment *Enrollment
	Claude     *ClaudeEnrollment
	Adoption   *Adoption
}

// Journal backs ward's journal and atomic leased-open interfaces.
type Journal struct {
	store *store.Store
}

// Leaser backs ward's identity binding and mutation-lease interface.
type Leaser struct {
	store *store.Store
}

// AuthState backs ward's durable, identity-scoped Codex re-enrollment marker.
type AuthState struct {
	store *store.Store
	now   func() time.Time
}

// Enrollment backs ward's Codex enrollment journal and verified projection
// port. It owns the transaction that creates an initial identity and marker
// before acquiring the exact mutation lease.
type Enrollment struct {
	store     *store.Store
	authState *AuthState
}

// New constructs the production ward persistence adapters.
func New(st *store.Store) (*Adapters, error) {
	if st == nil {
		return nil, errors.New("ward store adapters: nil store")
	}
	authState := &AuthState{store: st, now: time.Now}
	claude := &ClaudeEnrollment{store: st}
	return &Adapters{
		Journal:    &Journal{store: st},
		Leaser:     &Leaser{store: st},
		AuthState:  authState,
		Enrollment: &Enrollment{store: st, authState: authState},
		Claude:     claude,
		Adoption:   &Adoption{ClaudeEnrollment: claude},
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
		return errors.Join(ward.ErrConformance, err)
	}
	prior, err := decodeCodexReview[ward.CodexReviewWorkspaceBinding](existing.Body)
	if err != nil {
		return errors.Join(ward.ErrConformance, err)
	}
	if prior == binding {
		return nil
	}
	if prior.SourceRunID != binding.SourceRunID || prior.Volume != binding.Volume ||
		prior.OwnershipToken != binding.OwnershipToken || prior.CreationFingerprint != "" ||
		binding.CreationFingerprint == "" {
		return errors.Join(ward.ErrConformance, store.ErrImmutableConflict)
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
		return exec.ReviewRequest{}, errors.Join(ward.ErrCodexReviewRequestRejected, err)
	}
	request, err := decodeCodexReview[exec.ReviewRequest](record.Body)
	if err != nil {
		return exec.ReviewRequest{}, errors.Join(ward.ErrCodexReviewRequestRejected, err)
	}
	if err := request.Validate(); err != nil {
		return exec.ReviewRequest{}, errors.Join(ward.ErrCodexReviewRequestRejected, err)
	}
	return request, nil
}

func (a *Journal) PutCodexReviewOutcome(
	ctx context.Context, id string, outcome ward.CodexReviewSourceOutcome,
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
) (ward.CodexReviewSourceOutcome, bool, error) {
	var record store.CodexReviewOpaqueRecord
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetCodexReviewOutcome(ctx, id)
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ward.CodexReviewSourceOutcome{}, false, ward.ErrCodexReviewOutcomeNotFound
		}
		return ward.CodexReviewSourceOutcome{}, false, err
	}
	if err := verifyCodexReviewStateBody(record); err != nil {
		return ward.CodexReviewSourceOutcome{}, false, errors.Join(
			ward.ErrCodexReviewOutcomeRejected, err)
	}
	outcome, err := decodeCodexReview[ward.CodexReviewSourceOutcome](record.Body)
	if err != nil {
		return ward.CodexReviewSourceOutcome{}, false,
			errors.Join(ward.ErrCodexReviewOutcomeRejected, err)
	}
	if err := outcome.Validate(); err != nil {
		return ward.CodexReviewSourceOutcome{}, false,
			errors.Join(ward.ErrCodexReviewOutcomeRejected, err)
	}
	if outcome.InvocationID != domain.InvocationID(id) {
		return ward.CodexReviewSourceOutcome{}, false,
			errors.Join(ward.ErrCodexReviewOutcomeRejected, domain.ErrParentKeyMismatch)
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
		return ward.CodexReviewWorkspaceBinding{}, errors.Join(ward.ErrConformance, err)
	}
	binding, err := decodeCodexReview[ward.CodexReviewWorkspaceBinding](record.Body)
	if err != nil {
		return ward.CodexReviewWorkspaceBinding{}, errors.Join(ward.ErrConformance, err)
	}
	if binding.SourceRunID != sourceRunID || binding.Volume != record.Key {
		return ward.CodexReviewWorkspaceBinding{},
			errors.Join(ward.ErrConformance, domain.ErrParentKeyMismatch)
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
		return ward.CodexReviewLaunchIntent{}, errors.Join(ward.ErrConformance, err)
	}
	intent, err := decodeCodexReview[ward.CodexReviewLaunchIntent](record.Body)
	if err != nil {
		return ward.CodexReviewLaunchIntent{}, errors.Join(ward.ErrConformance, err)
	}
	if string(intent.State) != record.State || intent.RunID != runID {
		return ward.CodexReviewLaunchIntent{}, errors.Join(ward.ErrConformance, domain.ErrParentKeyMismatch)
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
			return errors.Join(ward.ErrConformance, err)
		}
		intent, err := decodeCodexReview[ward.CodexReviewLaunchIntent](record.Body)
		if err != nil {
			return errors.Join(ward.ErrConformance, err)
		}
		if intent.RunID != runID || string(intent.State) != record.State {
			return errors.Join(ward.ErrConformance, domain.ErrParentKeyMismatch)
		}
		if requireOutcomeAbsent && intent.State == ward.CodexReviewIntentPreparing {
			if _, outcomeErr := tx.GetCodexReviewOutcome(ctx, runID); outcomeErr == nil {
				return errors.Join(ward.ErrConformance, store.ErrImmutableConflict)
			} else if !errors.Is(outcomeErr, store.ErrNotFound) {
				return outcomeErr
			}
		}
		before := append([]byte(nil), record.Body...)
		beforeState := intent.State
		if err := mutate(&intent); err != nil {
			if errors.Is(err, store.ErrImmutableConflict) ||
				errors.Is(err, domain.ErrParentKeyMismatch) {
				return errors.Join(ward.ErrConformance, err)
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
		return ward.CodexReviewJournalBinding{}, errors.Join(ward.ErrConformance, err)
	}
	binding, err := decodeCodexReview[ward.CodexReviewJournalBinding](record.Body)
	if err != nil {
		return ward.CodexReviewJournalBinding{}, errors.Join(ward.ErrConformance, err)
	}
	if binding.RunID != runID {
		return ward.CodexReviewJournalBinding{},
			errors.Join(ward.ErrConformance, domain.ErrParentKeyMismatch)
	}
	return binding, nil
}

// GetIdentity reconstructs the current trusted identity declaration.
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

// AuthStoreVolume returns the trusted volume binding for the store holder
// mounts under the identity. A holder whose admission carries an agent
// binding mounts the enrollment generation that admission recorded, read by
// its exact ordinal, so a later generation never retargets an admitted
// attempt. Every other holder reads the identity's interim binding: a legacy
// admission is never resolved against current configuration (§5.4), and a
// mutation outside any admission (enrollment, refresh, review) has none.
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

// finishedInitialCodexEnrollment reports whether the identity's latest marker
// is the one an initial journal's projection already resolved by the daemon,
// carrying that journal's binding, with no marker open since. A rerun of
// that enrollment then recovers the finished result instead of beginning a
// new operation, which would open a hold and spend the already spent login.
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

// NeedsCodexAuthReenrollment authenticates the newest occurrence for id. The
// item is advisory globally; this identity-specific predicate is the refusal.
// A resolved latest marker clears the identity only when it carries the
// latest verified journal's exact binding and either that journal is the
// identity's initial enrollment, which the daemon resolved at projection, or
// a command-backed recovery transition names the marker and binding. The
// journal's own validation confines an initial one to the first occurrence,
// so any revocation after it reopens the gate.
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

// MarkCodexAuthNeedsReenrollment converges on an unbound occurrence. A later
// revocation supersedes a marker that already carries, or has completed, a
// verified operation so the older authority cannot clear the new failure.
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
		// The superseded marker names the request that replaced it, so it is
		// built after the replacement and written before it.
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

// ProjectVerifiedCodexReenrollment attaches the latest verified operation to
// the exact open marker and exposes its resolving action. The synchronized
// item update and journal re-read share one SQLite transaction. For an
// initial enrollment the same transaction then resolves the marker by the
// daemon, because the identity had no hold before enrolling; initial reports
// which case ran. A revoked identity's marker stays open for the paired
// client's resolve_reenrollment.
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
		// The binding attaches only to an open marker, so a first enrollment
		// closes it in a second write of this transaction.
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

// Begin creates an initial identity and marker when needed, or authenticates
// the current unbound marker for an existing identity, then opens the #684
// journal under the exact lease in the same synchronized transaction. A
// non-nil bootstrap also binds the identity's account, records the client
// enrollment, and takes the lease bound to the enrollment's first generation,
// all in that same transaction; nil keeps the unbound interim lease.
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
			if err := recordEnrollingIdentity(ctx, tx, identity, bootstrap.EnableIdentity, now); err != nil {
				return err
			}
			if err := recordEnrollmentBootstrap(ctx, tx, *bootstrap, now); err != nil {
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
			// The fixed-bindings predicate, not whole-record equality: the
			// operator fields (enabled, cost owner, budget) and the set-once
			// account binding may lawfully differ from what enrollment
			// constructs, and comparing them here would refuse re-enrollment
			// of an identity the operator has since characterized.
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
		// initial holds only for the identity's first marker opened by an
		// enrollment: one this Begin creates when no occurrence exists, or
		// that same marker reused by a retry after the first enrollment
		// failed. A marker a revocation opened is never initial.
		initial := false
		if len(occurrences.open) == 1 {
			marker = occurrences.open[0]
			if marker.ID != occurrences.latest.ID {
				return domain.ErrCodexReenrollmentMarkerMismatch
			}
			// A valid, explicit replacement enrollment has already authenticated
			// fresh operator input before reaching this port. It supersedes a
			// projected marker whose bound store no longer serves that authority,
			// rather than letting stale verified evidence block repair forever.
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
			// The replaced marker names the one that took its place, so it is
			// built after the replacement and written before it.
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

// Fail records one credential-free terminal class. If an ordinary terminal
// proves impossible because the lease ended, retry with #684's constrained
// lease_lost outcome; the store accepts it only for this original holder and
// exact expired, released, or superseded fence.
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

// Verify records the exact digest and access-token expiry while this holder's
// lease is still live. A non-nil generation is appended in the same
// transaction, so an enrollment's store history and the verified journal
// entry never disagree about whether the mutation happened.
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

// RecoverableVerified returns the latest verified coordinates only while
// their exact marker is still the sole open occurrence for this identity
// (pending), or is the latest occurrence a finished first enrollment resolved
// (finished). The caller must independently re-verify the live auth-store
// bytes before projecting the resolving action.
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

// ProjectVerified exposes resolve_reenrollment only after the journal's
// verified terminal has committed, and resolves an initial enrollment's
// marker in the same write.
func (a *Enrollment) ProjectVerified(
	ctx context.Context, id domain.AuthIdentityID,
) (domain.AttentionItem, bool, error) {
	return a.authState.ProjectVerifiedCodexReenrollment(ctx, id)
}

// Acquire opens or converges on one mutation window.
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

// Get reconstructs the identity's current mutation-window row.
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

// Renew extends the exact live mutation window.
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

// WithHeldLeaseMutation authenticates the exact live lease and keeps the
// store's immediate write transaction open through one short host-filesystem
// mutation. A successor therefore cannot acquire the expired generation in
// the interval between authentication and the syscall it authorizes.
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

// Release ends the exact held window. Store refusals that mean the recorded
// window already ended map to ward's convergence sentinel.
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

// AcquireRead opens holder's shared read window on the identity's store.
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
) (domain.AuthStoreReadHold, error) {
	var hold domain.AuthStoreReadHold
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := checkCLIHeldHome(ctx, &tx.ReadTx, home, identity, kind); err != nil {
			return err
		}
		var err error
		hold, err = tx.AcquireAuthStoreReadHold(ctx, identity, holder, now, expiresAt)
		var held *store.LeaseHeldError
		if errors.As(err, &held) {
			return fmt.Errorf("%w: %w", ward.ErrCLIHeldHomeSigningIn, err)
		}
		return err
	})
	if err != nil {
		return domain.AuthStoreReadHold{}, err
	}
	return hold, nil
}

func (a *Leaser) GetCLIHeldHomeRead(
	ctx context.Context,
	home ward.ReviewHome,
	identity domain.AuthIdentityID,
	kind domain.AntigravityCallKind,
	holder domain.InvocationID,
) (domain.AuthStoreReadHold, error) {
	var hold domain.AuthStoreReadHold
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		if err := checkCLIHeldHome(ctx, tx, home, identity, kind); err != nil {
			return err
		}
		var err error
		hold, err = tx.GetAuthStoreReadHold(ctx, identity, holder)
		return err
	})
	if err != nil {
		return domain.AuthStoreReadHold{}, err
	}
	return hold, nil
}

func checkCLIHeldHome(
	ctx context.Context, tx *store.ReadTx, home ward.ReviewHome, identity domain.AuthIdentityID,
	kind domain.AntigravityCallKind,
) error {
	current, err := tx.AntigravityCallApproved(ctx, home.EnrollmentID, kind)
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

// GetRead reconstructs holder's current read hold row.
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

// ReleaseRead ends the exact read window holder opened at acquiredAt. Store
// refusals that mean the window already ended map to ward's convergence
// sentinel, as Release does.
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

// Begin opens an unleased journal record.
func (a *Journal) Begin(ctx context.Context, rec ward.HandoffJournalRecord) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.BeginHandoffJournal(ctx, toStoreRecord(rec))
	})
}

// BeginLeased atomically acquires the mutation window and opens the journal
// record carrying its exact reference.
func (a *Journal) BeginLeased(
	ctx context.Context,
	rec ward.HandoffJournalRecord,
	claim ward.AuthStoreLeaseClaim,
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

// BeginReadHeld atomically takes a shared read hold and opens the journal
// record carrying its exact reference.
func (a *Journal) BeginReadHeld(
	ctx context.Context,
	rec ward.HandoffJournalRecord,
	claim ward.AuthStoreLeaseClaim,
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

// Get reconstructs one journal record and re-runs both store and ward gates.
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
				"%w: %w", ward.ErrJournalRecordNotFound, err)
		}
		return ward.HandoffJournalRecord{}, err
	}
	converted := fromStoreRecord(rec)
	if err := converted.Validate(); err != nil {
		return ward.HandoffJournalRecord{}, err
	}
	return converted, nil
}

// MarkSeedObserved commits the pre-writer base proof.
func (a *Journal) MarkSeedObserved(ctx context.Context, runID, observedBaseSHA string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffSeedObserved(ctx, runID, observedBaseSHA)
	})
}

// MarkCredentialObserved commits the pre-writer credential digest.
func (a *Journal) MarkCredentialObserved(ctx context.Context, runID, preDigest string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffCredentialObserved(ctx, runID, preDigest)
	})
}

// MarkStatePrepared commits the lifecycle-scoped state-volume binding.
func (a *Journal) MarkStatePrepared(
	ctx context.Context,
	runID string,
	state ward.HandoffJournalState,
) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffStatePrepared(ctx, runID, toStoreJournalState(state))
	})
}

// MarkInstructionsPrepared commits the explicit instruction-bundle binding.
func (a *Journal) MarkInstructionsPrepared(
	ctx context.Context,
	runID string,
	instructions ward.HandoffJournalInstructions,
) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffInstructionsPrepared(ctx, runID, toStoreJournalInstructions(instructions))
	})
}

// MarkWriterComplete commits the writer-complete proof.
func (a *Journal) MarkWriterComplete(ctx context.Context, runID string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffWriterComplete(ctx, runID)
	})
}

// MarkCancellationRequested commits daemon cancellation intent.
func (a *Journal) MarkCancellationRequested(ctx context.Context, runID string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffCancellationRequested(ctx, runID)
	})
}

// MarkWriterMemoryLimitKill commits the stopped writer's memory-limit kill.
func (a *Journal) MarkWriterMemoryLimitKill(ctx context.Context, runID string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffWriterMemoryLimitKill(ctx, runID)
	})
}

// MarkWriterFailed commits the authenticated nonzero launcher status.
func (a *Journal) MarkWriterFailed(ctx context.Context, runID string, status int) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffWriterFailed(ctx, runID, status)
	})
}

// MarkFailureEvidence records the immutable diagnostic disposition.
func (a *Journal) MarkFailureEvidence(ctx context.Context, runID, digest string, unavailable bool) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffFailureEvidence(ctx, runID, digest, unavailable)
	})
}

// MarkExportMaterialized commits the verified export's host location.
func (a *Journal) MarkExportMaterialized(ctx context.Context, runID, exportDir string) error {
	return a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkHandoffExportMaterialized(ctx, runID, exportDir)
	})
}

// Close commits the terminal journal outcome.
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

func toStoreJournalInstructions(instructions ward.HandoffJournalInstructions) store.HandoffJournalInstructions {
	return store.HandoffJournalInstructions{
		CompositionVersion:       instructions.CompositionVersion,
		HostDigest:               instructions.HostDigest,
		RepositoryManifestDigest: instructions.RepositoryManifestDigest,
		BundleDigest:             instructions.BundleDigest,
	}
}

func fromStoreJournalInstructions(instructions store.HandoffJournalInstructions) ward.HandoffJournalInstructions {
	return ward.HandoffJournalInstructions{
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

	_ ward.ClaudeAuthEnrollmentStore  = (*ClaudeEnrollment)(nil)
	_ ward.AntigravityReSignInStore   = (*ClaudeEnrollment)(nil)
	_ ward.AntigravityEnrollmentStore = (*ClaudeEnrollment)(nil)
)
