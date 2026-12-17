package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrLeaseHeld = errors.New("auth store mutation lease is held by another holder")

var ErrLeaseNotHeld = errors.New("caller does not hold the auth store mutation lease")

type authIdentityRecord struct {
	Identity   domain.AuthIdentity `json:"identity"`
	RecordedAt time.Time           `json:"recorded_at"`
}

func (r authIdentityRecord) Validate() error {
	if err := r.Identity.Validate(); err != nil {
		return err
	}
	if r.RecordedAt.IsZero() {
		return fmt.Errorf("auth identity %s recorded_at: %w", r.Identity.ID, domain.ErrMissingTimestamp)
	}
	if r.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("auth identity %s recorded_at: %w", r.Identity.ID, domain.ErrTimestampNotUTC)
	}
	return nil
}

var ErrLeaseWindowRegresses = errors.New("auth store mutation lease window would not extend into the future")

var ErrLeaseNotDeclared = errors.New("auth identity does not declare an auth store mutation lease")

type LeaseHeldError struct {
	AuthIdentityID domain.AuthIdentityID
	Holder         domain.InvocationID
	Fence          int64
	ExpiresAt      time.Time
}

func (e *LeaseHeldError) Error() string {
	return fmt.Sprintf("auth store mutation lease on %q held by %q (fence %d) until %s",
		e.AuthIdentityID, e.Holder, e.Fence, formatTime(e.ExpiresAt))
}

func (e *LeaseHeldError) Unwrap() error { return ErrLeaseHeld }

var ErrReadHoldNotHeld = errors.New("caller does not hold the auth store read hold")

type ReadHeldError struct {
	AuthIdentityID domain.AuthIdentityID
	Holder         domain.InvocationID
	ExpiresAt      time.Time
}

func (e *ReadHeldError) Error() string {
	return fmt.Sprintf("auth store of %q is under a read hold by %q until %s",
		e.AuthIdentityID, e.Holder, formatTime(e.ExpiresAt))
}

func (e *ReadHeldError) Unwrap() error { return ErrLeaseHeld }

const (
	recordAuthIdentitySQL = `
INSERT INTO auth_identities
    (id, provider, account_binding, usage_pool, budget, auth_store_mutation_lease,
     auth_store_volume, refresh_strategy,
     supports_read_only_auth_snapshot, enabled, cost_owner, recorded_at, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    provider                         = excluded.provider,
    account_binding                  = excluded.account_binding,
    usage_pool                       = excluded.usage_pool,
    budget                           = excluded.budget,
    auth_store_mutation_lease        = excluded.auth_store_mutation_lease,
    auth_store_volume                = excluded.auth_store_volume,
    refresh_strategy                 = excluded.refresh_strategy,
    supports_read_only_auth_snapshot = excluded.supports_read_only_auth_snapshot,
    enabled                          = excluded.enabled,
    cost_owner                       = excluded.cost_owner,
    recorded_at                      = excluded.recorded_at,
    body                             = excluded.body`
	getAuthIdentitySQL = `
SELECT provider, account_binding, usage_pool, budget, auth_store_mutation_lease,
       auth_store_volume, refresh_strategy,
       supports_read_only_auth_snapshot, enabled, cost_owner, recorded_at, body
FROM auth_identities WHERE id = ?`
	listAuthIdentityIDsSQL = `
SELECT id FROM auth_identities ORDER BY id`
	accountBindingHolderSQL = `
SELECT id FROM auth_identities WHERE account_binding = ? AND id <> ?`

	getLeaseSQL = `
SELECT holder, fence, acquired_at, expires_at, released_at, body
FROM auth_store_mutation_leases WHERE auth_identity_id = ?`
	insertLeaseSQL = `
INSERT INTO auth_store_mutation_leases
    (auth_identity_id, holder, fence, acquired_at, expires_at, expires_at_unix_nano, released_at, body)
VALUES (?, ?, ?, ?, ?, ?, NULL, ?)
ON CONFLICT (auth_identity_id) DO NOTHING`
	takeoverLeaseSQL = `
UPDATE auth_store_mutation_leases
SET holder = ?, fence = ?, acquired_at = ?, expires_at = ?, expires_at_unix_nano = ?,
    released_at = NULL, body = ?
WHERE auth_identity_id = ? AND fence = ?`
	renewLeaseSQL = `
UPDATE auth_store_mutation_leases
SET expires_at = ?, expires_at_unix_nano = ?, body = ?
WHERE auth_identity_id = ? AND holder = ? AND fence = ? AND released_at IS NULL`
	releaseLeaseSQL = `
UPDATE auth_store_mutation_leases
SET released_at = ?, body = ?
WHERE auth_identity_id = ? AND holder = ? AND fence = ? AND released_at IS NULL`

	getReadHoldSQL = `
SELECT acquired_at, expires_at, released_at, body
FROM auth_store_read_holds WHERE auth_identity_id = ? AND holder = ?`
	insertReadHoldSQL = `
INSERT INTO auth_store_read_holds
    (auth_identity_id, holder, acquired_at, expires_at, expires_at_unix_nano, released_at, body)
VALUES (?, ?, ?, ?, ?, NULL, ?)
ON CONFLICT (auth_identity_id, holder) DO NOTHING`
	replaceReadHoldSQL = `
UPDATE auth_store_read_holds
SET acquired_at = ?, expires_at = ?, expires_at_unix_nano = ?, released_at = NULL, body = ?
WHERE auth_identity_id = ? AND holder = ? AND acquired_at = ?`
	releaseReadHoldSQL = `
UPDATE auth_store_read_holds
SET released_at = ?, body = ?
WHERE auth_identity_id = ? AND holder = ? AND acquired_at = ? AND released_at IS NULL`
	unreleasedReadHoldersSQL = `
SELECT holder FROM auth_store_read_holds
WHERE auth_identity_id = ? AND released_at IS NULL AND expires_at_unix_nano > ?
ORDER BY holder`
)

func (tx *WriteTx) RecordAuthIdentity(ctx context.Context, identity domain.AuthIdentity, recordedAt time.Time) error {
	if recordedAt.IsZero() {
		return fmt.Errorf("record auth identity %q: zero recorded_at", identity.ID)
	}
	body, err := encode(authIdentityRecord{Identity: identity, RecordedAt: recordedAt.UTC()})
	if err != nil {
		return fmt.Errorf("record auth identity %q: %w", identity.ID, err)
	}
	var previous *domain.AuthIdentity
	stored, err := tx.GetAuthIdentity(ctx, identity.ID)
	switch {
	case err == nil:
		if err := domain.ValidateAuthIdentityTransition(stored, identity); err != nil {
			return fmt.Errorf("record auth identity %q: %w", identity.ID, mapTransition(err))
		}
		if err := tx.requireForwardRevision(ctx, identity.ID, recordedAt, stored, identity); err != nil {
			return fmt.Errorf("record auth identity %q: %w", identity.ID, err)
		}
		previous = &stored
	case !errors.Is(err, ErrNotFound):
		return fmt.Errorf("record auth identity %q: %w", identity.ID, err)
	}
	if err := tx.requireAccountBindingFree(ctx, identity); err != nil {
		return fmt.Errorf("record auth identity %q: %w", identity.ID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordAuthIdentitySQL,
		identity.ID, string(identity.Provider), identity.AccountBinding, identity.UsagePool,
		identity.Budget, identity.AuthStoreMutationLease,
		identity.Interim.AuthStoreVolume,
		interimRefreshColumn(identity), identity.Interim.SupportsReadOnlyAuthSnapshot,
		identity.Enabled, identity.CostOwner, formatTime(recordedAt), body); err != nil {
		return fmt.Errorf("record auth identity %q: %w", identity.ID, err)
	}
	if err := tx.settleIdentityUsagePool(ctx, previous, identity, recordedAt); err != nil {
		return fmt.Errorf("record auth identity %q: %w", identity.ID, err)
	}
	return nil
}

func interimRefreshColumn(identity domain.AuthIdentity) string {
	if identity.Interim.Present() {
		return string(identity.Interim.RefreshStrategy)
	}
	return "none"
}

func (tx *InternalTx) requireAccountBindingFree(ctx context.Context, identity domain.AuthIdentity) error {
	if identity.AccountBinding == "" {
		return nil
	}
	var holder domain.AuthIdentityID
	err := tx.tx.QueryRowContext(ctx, accountBindingHolderSQL, identity.AccountBinding, identity.ID).Scan(&holder)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("account binding %q is held by identity %q: %w",
		identity.AccountBinding, holder, domain.ErrAccountBindingTaken)
}

func (tx *InternalTx) requireForwardRevision(
	ctx context.Context, id domain.AuthIdentityID, recordedAt time.Time,
	stored, proposed domain.AuthIdentity,
) error {
	storedAt, err := tx.authIdentityRecordedAt(ctx, id)
	if err != nil {
		return err
	}
	column := formatTime(storedAt)
	if recordedAt.Before(storedAt) {
		return fmt.Errorf("revision stamped %s, stored revision is %s: %w",
			formatTime(recordedAt), column, ErrStaleWrite)
	}
	if recordedAt.Equal(storedAt) && stored != proposed {
		return fmt.Errorf("divergent revision shares the stored instant %s: %w", column, ErrStaleWrite)
	}
	return nil
}

func (tx *ReadTx) authIdentityRecordedAt(ctx context.Context, id domain.AuthIdentityID) (time.Time, error) {
	_, recordedAt, err := tx.getAuthIdentityRecord(ctx, id)
	return recordedAt, err
}

func (tx *ReadTx) ListAuthIdentities(ctx context.Context) ([]domain.AuthIdentity, error) {
	ids, err := queryIDs[domain.AuthIdentityID](ctx, tx, listAuthIdentityIDsSQL)
	if err != nil {
		return nil, fmt.Errorf("list auth identities: %w", err)
	}
	identities := make([]domain.AuthIdentity, 0, len(ids))
	for _, id := range ids {
		identity, err := tx.GetAuthIdentity(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("list auth identities: %w", err)
		}
		identities = append(identities, identity)
	}
	return identities, nil
}

func queryIDs[T ~string](ctx context.Context, tx *ReadTx, query string, args ...any) ([]T, error) {
	rows, err := tx.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []T
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, T(id))
	}
	return ids, rows.Err()
}

func (tx *ReadTx) GetAuthIdentity(ctx context.Context, id domain.AuthIdentityID) (domain.AuthIdentity, error) {
	identity, _, err := tx.getAuthIdentityRecord(ctx, id)
	return identity, err
}

func (tx *ReadTx) getAuthIdentityRecord(
	ctx context.Context, id domain.AuthIdentityID,
) (domain.AuthIdentity, time.Time, error) {
	var (
		provider       string
		accountBinding string
		usagePool      string
		budget         int64
		lease          bool
		volume         sql.NullString
		refresh        string
		snapshots      bool
		enabled        bool
		costOwner      string
		recordedAt     string
		body           []byte
	)
	err := tx.tx.QueryRowContext(ctx, getAuthIdentitySQL, id).
		Scan(&provider, &accountBinding, &usagePool, &budget, &lease, &volume,
			&refresh, &snapshots, &enabled, &costOwner, &recordedAt, &body)
	if err != nil {
		return domain.AuthIdentity{}, time.Time{}, fmt.Errorf("get auth identity %q: %w", id, notFoundOr(err))
	}
	record, err := decode[authIdentityRecord](body)
	if err != nil {
		return domain.AuthIdentity{}, time.Time{}, fmt.Errorf("get auth identity %q: %w", id, err)
	}
	identity := record.Identity
	if identity.ID != id || string(identity.Provider) != provider ||
		identity.AccountBinding != accountBinding ||
		identity.UsagePool != usagePool ||
		identity.Budget != budget ||
		identity.AuthStoreMutationLease != lease ||
		identity.Interim.AuthStoreVolume != volume.String ||
		interimRefreshColumn(identity) != refresh ||
		identity.Interim.SupportsReadOnlyAuthSnapshot != snapshots ||
		identity.Enabled != enabled ||
		identity.CostOwner != costOwner ||
		!timeColumnEqual(recordedAt, record.RecordedAt) {
		return domain.AuthIdentity{}, time.Time{}, fmt.Errorf("get auth identity %q: %w", id, errRowInconsistent)
	}
	return identity, record.RecordedAt, nil
}

func (tx *InternalTx) AcquireAuthStoreMutationLease(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	return tx.AcquireAuthStoreMutationLeaseBound(ctx, id, holder, nil, now, expiresAt)
}

func (tx *InternalTx) AcquireAuthStoreMutationLeaseBound(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	binding *domain.LeaseGenerationBinding, now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	if err := tx.requireIdentityWideLease(ctx, id); err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, err)
	}
	if binding != nil {
		detached := *binding
		binding = &detached
	}
	if !expiresAt.After(now) {
		return domain.AuthStoreMutationLease{}, fmt.Errorf(
			"acquire auth store mutation lease %q: window ends at %s, now is %s: %w",
			id, formatTime(expiresAt), formatTime(now), ErrLeaseWindowRegresses)
	}
	if err := tx.refuseLiveReadHold(ctx, id, now); err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, err)
	}
	current, err := tx.GetAuthStoreMutationLease(ctx, id)
	switch {
	case errors.Is(err, ErrNotFound):
		return tx.insertLease(ctx, id, holder, binding, now, expiresAt)
	case err != nil:
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, err)
	}
	if now.Before(current.AcquiredAt) || (current.ReleasedAt != nil && now.Before(*current.ReleasedAt)) {
		return domain.AuthStoreMutationLease{}, fmt.Errorf(
			"acquire auth store mutation lease %q: instant %s predates the current generation: %w",
			id, formatTime(now), ErrLeaseWindowRegresses)
	}
	if current.HeldAt(now) {
		if current.Holder == holder {
			return current, nil
		}
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id,
			&LeaseHeldError{
				AuthIdentityID: id, Holder: current.Holder,
				Fence: current.Fence, ExpiresAt: current.ExpiresAt,
			})
	}
	return tx.takeoverLease(ctx, current, holder, binding, now, expiresAt)
}

func (tx *InternalTx) insertLease(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	binding *domain.LeaseGenerationBinding, now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	lease := domain.AuthStoreMutationLease{
		AuthIdentityID: id, Holder: holder, Fence: 1,
		AcquiredAt: now.UTC(), ExpiresAt: expiresAt.UTC(),
		GenerationBinding: binding,
	}
	body, err := encode(lease)
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, err)
	}
	res, err := tx.tx.ExecContext(ctx, insertLeaseSQL,
		id, holder, lease.Fence, formatTime(lease.AcquiredAt),
		formatTime(lease.ExpiresAt), lease.ExpiresAt.UnixNano(), body)
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, err)
	}
	if inserted != 1 {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, ErrLeaseHeld)
	}
	return lease, nil
}

func (tx *InternalTx) takeoverLease(
	ctx context.Context, current domain.AuthStoreMutationLease,
	holder domain.InvocationID, binding *domain.LeaseGenerationBinding,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	id := current.AuthIdentityID
	lease := domain.AuthStoreMutationLease{
		AuthIdentityID: id, Holder: holder, Fence: current.Fence + 1,
		AcquiredAt: now.UTC(), ExpiresAt: expiresAt.UTC(),
		GenerationBinding: binding,
	}
	body, err := encode(lease)
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, err)
	}
	res, err := tx.tx.ExecContext(ctx, takeoverLeaseSQL,
		holder, lease.Fence, formatTime(lease.AcquiredAt), formatTime(lease.ExpiresAt),
		lease.ExpiresAt.UnixNano(), body, id, current.Fence)
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, err)
	}
	if affected != 1 {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("acquire auth store mutation lease %q: %w", id, ErrLeaseHeld)
	}
	return lease, nil
}

func (tx *InternalTx) RenewAuthStoreMutationLease(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	fence int64, now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	current, err := tx.GetAuthStoreMutationLease(ctx, id)
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("renew auth store mutation lease %q: %w", id, err)
	}
	if current.Holder != holder || current.Fence != fence || !current.HeldAt(now) {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("renew auth store mutation lease %q: %w", id, ErrLeaseNotHeld)
	}
	if err := tx.refuseLiveReadHold(ctx, id, now); err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("renew auth store mutation lease %q: %w", id, err)
	}
	if !expiresAt.After(now) || expiresAt.Before(current.ExpiresAt) {
		return domain.AuthStoreMutationLease{}, fmt.Errorf(
			"renew auth store mutation lease %q: window ends at %s, now is %s, current expiry is %s: %w",
			id, formatTime(expiresAt), formatTime(now),
			formatTime(current.ExpiresAt), ErrLeaseWindowRegresses)
	}
	renewed := current
	renewed.ExpiresAt = expiresAt.UTC()
	body, err := encode(renewed)
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("renew auth store mutation lease %q: %w", id, err)
	}
	res, err := tx.tx.ExecContext(ctx, renewLeaseSQL,
		formatTime(renewed.ExpiresAt), renewed.ExpiresAt.UnixNano(), body, id, holder, fence)
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("renew auth store mutation lease %q: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("renew auth store mutation lease %q: %w", id, err)
	}
	if affected != 1 {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("renew auth store mutation lease %q: %w", id, ErrLeaseNotHeld)
	}
	return renewed, nil
}

func (tx *InternalTx) ReleaseAuthStoreMutationLease(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	fence int64, releasedAt time.Time,
) error {
	current, err := tx.GetAuthStoreMutationLease(ctx, id)
	if err != nil {
		return fmt.Errorf("release auth store mutation lease %q: %w", id, err)
	}
	if current.Holder != holder || current.Fence != fence {
		return fmt.Errorf("release auth store mutation lease %q: %w", id, ErrLeaseNotHeld)
	}
	if current.ReleasedAt != nil {
		return nil
	}
	if !current.HeldAt(releasedAt) {
		return fmt.Errorf(
			"release auth store mutation lease %q: instant %s is outside the window %s..%s: %w",
			id, formatTime(releasedAt),
			formatTime(current.AcquiredAt),
			formatTime(current.ExpiresAt), ErrLeaseWindowRegresses)
	}
	released := current
	at := releasedAt.UTC()
	released.ReleasedAt = &at
	body, err := encode(released)
	if err != nil {
		return fmt.Errorf("release auth store mutation lease %q: %w", id, err)
	}
	res, err := tx.tx.ExecContext(ctx, releaseLeaseSQL, formatTime(at), body, id, holder, fence)
	if err != nil {
		return fmt.Errorf("release auth store mutation lease %q: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("release auth store mutation lease %q: %w", id, err)
	}
	if affected != 1 {
		return fmt.Errorf("release auth store mutation lease %q: %w", id, ErrLeaseNotHeld)
	}
	return nil
}

func (tx *InternalTx) AcquireAuthStoreReadHold(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	now, expiresAt time.Time,
) (domain.AuthStoreReadHold, error) {
	if err := tx.requireIdentityWideLease(ctx, id); err != nil {
		return domain.AuthStoreReadHold{}, fmt.Errorf("acquire auth store read hold %q: %w", id, err)
	}
	if !expiresAt.After(now) {
		return domain.AuthStoreReadHold{}, fmt.Errorf(
			"acquire auth store read hold %q: window ends at %s, now is %s: %w",
			id, formatTime(expiresAt), formatTime(now), ErrLeaseWindowRegresses)
	}
	lease, err := tx.GetAuthStoreMutationLease(ctx, id)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return domain.AuthStoreReadHold{}, fmt.Errorf("acquire auth store read hold %q: %w", id, err)
	default:
		if now.Before(lease.AcquiredAt) || (lease.ReleasedAt != nil && now.Before(*lease.ReleasedAt)) {
			return domain.AuthStoreReadHold{}, fmt.Errorf(
				"acquire auth store read hold %q: instant %s predates the current lease generation: %w",
				id, formatTime(now), ErrLeaseWindowRegresses)
		}
		if lease.HeldAt(now) {
			return domain.AuthStoreReadHold{}, fmt.Errorf("acquire auth store read hold %q: %w", id,
				&LeaseHeldError{
					AuthIdentityID: id, Holder: lease.Holder,
					Fence: lease.Fence, ExpiresAt: lease.ExpiresAt,
				})
		}
	}
	hold := domain.AuthStoreReadHold{
		AuthIdentityID: id, Holder: holder,
		AcquiredAt: now.UTC(), ExpiresAt: expiresAt.UTC(),
	}
	body, err := encode(hold)
	if err != nil {
		return domain.AuthStoreReadHold{}, fmt.Errorf("acquire auth store read hold %q: %w", id, err)
	}
	current, err := tx.GetAuthStoreReadHold(ctx, id, holder)
	var res sql.Result
	switch {
	case errors.Is(err, ErrNotFound):
		res, err = tx.tx.ExecContext(ctx, insertReadHoldSQL,
			id, holder, formatTime(hold.AcquiredAt), formatTime(hold.ExpiresAt),
			hold.ExpiresAt.UnixNano(), body)
	case err != nil:
		return domain.AuthStoreReadHold{}, fmt.Errorf("acquire auth store read hold %q: %w", id, err)
	default:
		if now.Before(current.AcquiredAt) || (current.ReleasedAt != nil && now.Before(*current.ReleasedAt)) {
			return domain.AuthStoreReadHold{}, fmt.Errorf(
				"acquire auth store read hold %q: instant %s predates the holder's current window: %w",
				id, formatTime(now), ErrLeaseWindowRegresses)
		}
		if current.HeldAt(now) {
			return domain.AuthStoreReadHold{}, fmt.Errorf(
				"acquire auth store read hold %q: holder %q already holds a live window: %w",
				id, holder, ErrLeaseHeld)
		}
		res, err = tx.tx.ExecContext(ctx, replaceReadHoldSQL,
			formatTime(hold.AcquiredAt), formatTime(hold.ExpiresAt),
			hold.ExpiresAt.UnixNano(), body, id, holder, formatTime(current.AcquiredAt))
	}
	if err != nil {
		return domain.AuthStoreReadHold{}, fmt.Errorf("acquire auth store read hold %q: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return domain.AuthStoreReadHold{}, fmt.Errorf("acquire auth store read hold %q: %w", id, err)
	}
	if affected != 1 {
		return domain.AuthStoreReadHold{}, fmt.Errorf("acquire auth store read hold %q: %w", id, ErrLeaseHeld)
	}
	return hold, nil
}

func (tx *InternalTx) ReleaseAuthStoreReadHold(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
	acquiredAt, releasedAt time.Time,
) error {
	current, err := tx.GetAuthStoreReadHold(ctx, id, holder)
	switch {
	case errors.Is(err, ErrNotFound):
		return fmt.Errorf("release auth store read hold %q: %w", id, ErrReadHoldNotHeld)
	case err != nil:
		return fmt.Errorf("release auth store read hold %q: %w", id, err)
	}
	if !current.AcquiredAt.Equal(acquiredAt) {
		return fmt.Errorf("release auth store read hold %q: %w", id, ErrReadHoldNotHeld)
	}
	if current.ReleasedAt != nil {
		return nil
	}
	if !current.HeldAt(releasedAt) {
		return fmt.Errorf(
			"release auth store read hold %q: instant %s is outside the window %s..%s: %w",
			id, formatTime(releasedAt), formatTime(current.AcquiredAt),
			formatTime(current.ExpiresAt), ErrLeaseWindowRegresses)
	}
	released := current
	at := releasedAt.UTC()
	released.ReleasedAt = &at
	body, err := encode(released)
	if err != nil {
		return fmt.Errorf("release auth store read hold %q: %w", id, err)
	}
	res, err := tx.tx.ExecContext(ctx, releaseReadHoldSQL,
		formatTime(at), body, id, holder, formatTime(current.AcquiredAt))
	if err != nil {
		return fmt.Errorf("release auth store read hold %q: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("release auth store read hold %q: %w", id, err)
	}
	if affected != 1 {
		return fmt.Errorf("release auth store read hold %q: %w", id, ErrReadHoldNotHeld)
	}
	return nil
}

func (tx *ReadTx) GetAuthStoreReadHold(
	ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
) (domain.AuthStoreReadHold, error) {
	if err := tx.requireLeaseDeclared(ctx, id); err != nil {
		return domain.AuthStoreReadHold{}, fmt.Errorf("get auth store read hold %q: %w", id, err)
	}
	var (
		acquiredAt string
		expiresAt  string
		releasedAt sql.NullString
		body       []byte
	)
	err := tx.tx.QueryRowContext(ctx, getReadHoldSQL, id, holder).
		Scan(&acquiredAt, &expiresAt, &releasedAt, &body)
	if err != nil {
		return domain.AuthStoreReadHold{}, fmt.Errorf("get auth store read hold %q: %w", id, notFoundOr(err))
	}
	hold, err := decode[domain.AuthStoreReadHold](body)
	if err != nil {
		return domain.AuthStoreReadHold{}, fmt.Errorf("get auth store read hold %q: %w", id, err)
	}
	if hold.AuthIdentityID != id || hold.Holder != holder ||
		!timeColumnEqual(acquiredAt, hold.AcquiredAt) ||
		!timeColumnEqual(expiresAt, hold.ExpiresAt) ||
		!optionalTimeColumnEqual(releasedAt, hold.ReleasedAt) {
		return domain.AuthStoreReadHold{}, fmt.Errorf("get auth store read hold %q: %w", id, errRowInconsistent)
	}
	return hold, nil
}

func (tx *ReadTx) refuseLiveReadHold(ctx context.Context, id domain.AuthIdentityID, now time.Time) error {
	rows, err := tx.tx.QueryContext(ctx, unreleasedReadHoldersSQL, id, now.UnixNano())
	if err != nil {
		return err
	}
	var holders []domain.InvocationID
	for rows.Next() {
		var holder string
		if err := rows.Scan(&holder); err != nil {
			_ = rows.Close()
			return err
		}
		holders = append(holders, domain.InvocationID(holder))
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, holder := range holders {
		hold, err := tx.GetAuthStoreReadHold(ctx, id, holder)
		if err != nil {
			return err
		}
		if now.Before(hold.AcquiredAt) {
			return fmt.Errorf("instant %s predates read hold %q: %w",
				formatTime(now), hold.Holder, ErrLeaseWindowRegresses)
		}
		if hold.HeldAt(now) {
			return &ReadHeldError{AuthIdentityID: id, Holder: hold.Holder, ExpiresAt: hold.ExpiresAt}
		}
	}
	return nil
}

func (tx *ReadTx) GetAuthStoreMutationLease(ctx context.Context, id domain.AuthIdentityID) (domain.AuthStoreMutationLease, error) {
	if err := tx.requireLeaseDeclared(ctx, id); err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("get auth store mutation lease %q: %w", id, err)
	}
	var (
		holder     string
		fence      int64
		acquiredAt string
		expiresAt  string
		releasedAt sql.NullString
		body       []byte
	)
	err := tx.tx.QueryRowContext(ctx, getLeaseSQL, id).
		Scan(&holder, &fence, &acquiredAt, &expiresAt, &releasedAt, &body)
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("get auth store mutation lease %q: %w", id, notFoundOr(err))
	}
	lease, err := decode[domain.AuthStoreMutationLease](body)
	if err != nil {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("get auth store mutation lease %q: %w", id, err)
	}
	if lease.AuthIdentityID != id || string(lease.Holder) != holder || lease.Fence != fence ||
		!timeColumnEqual(acquiredAt, lease.AcquiredAt) ||
		!timeColumnEqual(expiresAt, lease.ExpiresAt) ||
		!optionalTimeColumnEqual(releasedAt, lease.ReleasedAt) {
		return domain.AuthStoreMutationLease{}, fmt.Errorf("get auth store mutation lease %q: %w", id, errRowInconsistent)
	}
	return lease, nil
}

func (tx *ReadTx) requireIdentityWideLease(ctx context.Context, id domain.AuthIdentityID) error {
	if err := tx.requireLeaseDeclared(ctx, id); err != nil {
		return err
	}
	identity, err := tx.GetAuthIdentity(ctx, id)
	if err != nil {
		return err
	}
	if identity.Provider == domain.AuthProviderGoogle {
		return ErrHomeLeasePerHost
	}
	return nil
}

func (tx *ReadTx) requireLeaseDeclared(ctx context.Context, id domain.AuthIdentityID) error {
	identity, err := tx.GetAuthIdentity(ctx, id)
	if err != nil {
		return err
	}
	if !identity.AuthStoreMutationLease {
		return ErrLeaseNotDeclared
	}
	return nil
}
