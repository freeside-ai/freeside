package credential

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type StoreLeaser struct {
	store *store.Store
}

func NewStoreLeaser(st *store.Store) *StoreLeaser { return &StoreLeaser{store: st} }

type CodexAuthStore struct {
	store *store.Store
	now   func() time.Time
}

func NewCodexAuthStore(st *store.Store, now func() time.Time) *CodexAuthStore {
	return &CodexAuthStore{store: st, now: now}
}

type CodexEnrollmentJournal struct {
	store     *store.Store
	authState *CodexAuthStore
}

func NewCodexEnrollmentJournal(st *store.Store, authState *CodexAuthStore) *CodexEnrollmentJournal {
	return &CodexEnrollmentJournal{store: st, authState: authState}
}

func (a *StoreLeaser) GetIdentity(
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

func (a *StoreLeaser) AuthStoreVolume(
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

func (a *CodexAuthStore) NeedsCodexAuthReenrollment(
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

func (a *CodexAuthStore) MarkCodexAuthNeedsReenrollment(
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

func (a *CodexAuthStore) ProjectVerifiedCodexReenrollment(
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

func (a *CodexEnrollmentJournal) Begin(
	ctx context.Context,
	identity domain.AuthIdentity,
	projectID domain.ProjectID,
	holder domain.InvocationID,
	bootstrap *runnerio.EnrollmentBootstrap,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	var lease domain.AuthStoreMutationLease
	err := a.store.Write(ctx, func(tx *store.WriteTx) error {
		var binding *domain.LeaseGenerationBinding
		if bootstrap != nil {
			if err := RecordEnrollingIdentity(ctx, tx, identity, bootstrap.EnableIdentity, now); err != nil {
				return err
			}
			if err := RecordEnrollmentBootstrap(ctx, tx, *bootstrap, now); err != nil {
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

func (a *CodexEnrollmentJournal) Fail(
	ctx context.Context,
	id domain.AuthIdentityID,
	holder domain.InvocationID,
	fence int64,
	class CodexAuthEnrollmentFailure,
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
	class CodexAuthEnrollmentFailure,
) (store.CodexReenrollmentFailureClass, error) {
	registered := false
	for _, candidate := range AllCodexAuthEnrollmentFailures {
		if class == candidate {
			registered = true
			break
		}
	}
	if !registered {
		return "", fmt.Errorf("unknown Codex auth enrollment failure class %q", class)
	}
	switch class {
	case CodexAuthEnrollmentReplacementFailed:
		return store.CodexReenrollmentAuthStoreReplacementFailed, nil
	case CodexAuthEnrollmentVerificationFailed:
		return store.CodexReenrollmentVerificationFailed, nil
	}
	return "", fmt.Errorf("unknown Codex auth enrollment failure class %q", class)
}

func (a *CodexEnrollmentJournal) Verify(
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

func (a *CodexEnrollmentJournal) RecoverableVerified(
	ctx context.Context,
	identity domain.AuthIdentity,
) (CodexAuthRecovery, bool, error) {
	var recovery CodexAuthRecovery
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
			recovery, found = CodexAuthRecovery{Binding: binding, Finished: finished}, true
		}
		return nil
	})
	return recovery, found, err
}

func (a *CodexEnrollmentJournal) ProjectVerified(
	ctx context.Context, id domain.AuthIdentityID,
) (domain.AttentionItem, bool, error) {
	return a.authState.ProjectVerifiedCodexReenrollment(ctx, id)
}

func (a *StoreLeaser) Acquire(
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

func (a *StoreLeaser) Get(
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

func (a *StoreLeaser) Renew(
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

func (a *StoreLeaser) WithHeldLeaseMutation(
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
			return fmt.Errorf("%w: auth store mutation lease changed", runnerio.ErrLeaseWindowEnded)
		}
		return mutation()
	})
}

func (a *StoreLeaser) Release(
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
		return fmt.Errorf("%w: %w", runnerio.ErrLeaseWindowEnded, err)
	}
	return err
}

func (a *StoreLeaser) AcquireRead(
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

func (a *StoreLeaser) GetRead(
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

func (a *StoreLeaser) ReleaseRead(
	ctx context.Context,
	id domain.AuthIdentityID,
	holder domain.InvocationID,
	acquiredAt, releasedAt time.Time,
) error {
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseAuthStoreReadHold(ctx, id, holder, acquiredAt, releasedAt)
	})
	if errors.Is(err, store.ErrReadHoldNotHeld) || errors.Is(err, store.ErrLeaseWindowRegresses) {
		return fmt.Errorf("%w: %w", runnerio.ErrLeaseWindowEnded, err)
	}
	return err
}
