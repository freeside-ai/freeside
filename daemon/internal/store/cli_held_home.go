package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type HomeLeaseHeldError struct {
	EnrollmentID    domain.ClientEnrollmentID
	ExecutionHostID domain.ExecutionHostID
	Holder          domain.InvocationID
	Fence           int64
	ExpiresAt       time.Time
}

func (e *HomeLeaseHeldError) Error() string {
	return fmt.Sprintf("a sign-in by %q (fence %d) holds %q's home on host %q until %s",
		e.Holder, e.Fence, e.EnrollmentID, e.ExecutionHostID, formatTime(e.ExpiresAt))
}

func (e *HomeLeaseHeldError) Unwrap() error { return ErrLeaseHeld }

type HomeReadHeldError struct {
	EnrollmentID    domain.ClientEnrollmentID
	ExecutionHostID domain.ExecutionHostID
	Holder          domain.InvocationID
	ExpiresAt       *time.Time
}

func (e *HomeReadHeldError) Error() string {
	until := "it is released"
	if e.ExpiresAt != nil {
		until = formatTime(*e.ExpiresAt)
	}
	return fmt.Sprintf("%q reads %q's home on host %q until %s", e.Holder, e.EnrollmentID, e.ExecutionHostID, until)
}

func (e *HomeReadHeldError) Unwrap() error { return ErrLeaseHeld }

const (
	getHomeLeaseSQL = `
SELECT holder, fence, generation_ordinal, auth_store_volume, acquired_at, expires_at, released_at
FROM cli_held_home_leases WHERE enrollment_id = ? AND execution_host_id = ?`
	putHomeLeaseSQL = `
INSERT INTO cli_held_home_leases
    (enrollment_id, execution_host_id, holder, fence, generation_ordinal, auth_store_volume, acquired_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (enrollment_id, execution_host_id) DO UPDATE SET
    holder = excluded.holder, fence = excluded.fence, generation_ordinal = excluded.generation_ordinal,
    auth_store_volume = excluded.auth_store_volume, acquired_at = excluded.acquired_at,
    expires_at = excluded.expires_at, released_at = NULL
WHERE cli_held_home_leases.fence < excluded.fence`
	releaseHomeLeaseSQL = `
UPDATE cli_held_home_leases SET released_at = ?
WHERE enrollment_id = ? AND execution_host_id = ? AND holder = ? AND fence = ? AND released_at IS NULL`
	listUnreleasedHomeLeaseKeysSQL = `
SELECT enrollment_id, execution_host_id FROM cli_held_home_leases
WHERE released_at IS NULL ORDER BY enrollment_id, execution_host_id`

	getHomeHoldSQL = `
SELECT generation_ordinal, acquired_at, expires_at, released_at
FROM cli_held_home_holds WHERE enrollment_id = ? AND execution_host_id = ? AND holder = ?`
	putHomeHoldSQL = `
INSERT INTO cli_held_home_holds
    (enrollment_id, execution_host_id, holder, generation_ordinal, acquired_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (enrollment_id, execution_host_id, holder) DO UPDATE SET
    generation_ordinal = excluded.generation_ordinal, acquired_at = excluded.acquired_at,
    expires_at = excluded.expires_at, released_at = NULL`
	releaseHomeHoldSQL = `
UPDATE cli_held_home_holds SET released_at = ?
WHERE enrollment_id = ? AND execution_host_id = ? AND holder = ? AND acquired_at = ? AND released_at IS NULL`
	unreleasedHomeHoldersSQL = `
SELECT holder FROM cli_held_home_holds
WHERE enrollment_id = ? AND execution_host_id = ? AND released_at IS NULL ORDER BY holder`

	endHostApprovalsSQL = `
UPDATE antigravity_call_approvals SET withdrawn_at = ?
WHERE withdrawn_at IS NULL AND EXISTS (
    SELECT 1 FROM client_enrollment_generations AS generation
    WHERE generation.enrollment_id = antigravity_call_approvals.enrollment_id
      AND generation.ordinal = antigravity_call_approvals.generation_ordinal
      AND generation.execution_host_id = ?)`
	heldHomeEnrollmentsSQL = `
SELECT DISTINCT enrollment_id FROM cli_held_home_holds
WHERE execution_host_id = ? AND released_at IS NULL ORDER BY enrollment_id`

	insertSignInLapseSQL = `
INSERT INTO cli_held_sign_in_lapses (enrollment_id, generation_ordinal, observed_at)
VALUES (?, ?, ?)
ON CONFLICT (enrollment_id, generation_ordinal) DO NOTHING`
	getSignInLapseSQL = `
SELECT observed_at FROM cli_held_sign_in_lapses WHERE enrollment_id = ? AND generation_ordinal = ?`
)

func (tx *InternalTx) AcquireCLIHeldHomeLease(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID,
	volume string, holder domain.InvocationID, now, expiresAt time.Time,
) (domain.CLIHeldHomeLease, error) {
	fail := func(err error) (domain.CLIHeldHomeLease, error) {
		return domain.CLIHeldHomeLease{}, fmt.Errorf("acquire home lease %q on host %q: %w", enrollmentID, host, err)
	}
	if err := tx.requireHomeOnHost(ctx, enrollmentID, host); err != nil {
		return fail(err)
	}
	if err := tx.refuseLiveHomeHold(ctx, enrollmentID, host, now); err != nil {
		return fail(err)
	}
	ordinal, err := tx.hostGenerationOrdinal(ctx, enrollmentID, host)
	if err != nil {
		return fail(err)
	}
	lease := domain.CLIHeldHomeLease{
		EnrollmentID: enrollmentID, ExecutionHostID: host, Holder: holder, Fence: 1, Generation: ordinal,
		AuthStoreVolume: volume, AcquiredAt: now.UTC(), ExpiresAt: expiresAt.UTC(),
	}
	current, err := tx.GetCLIHeldHomeLease(ctx, enrollmentID, host)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return fail(err)
	case current.HeldAt(now):
		return fail(&HomeLeaseHeldError{
			EnrollmentID: enrollmentID, ExecutionHostID: host, Holder: current.Holder,
			Fence: current.Fence, ExpiresAt: current.ExpiresAt,
		})
	default:
		if err := refuseInstantBefore(now, current.AcquiredAt, current.ReleasedAt); err != nil {
			return fail(err)
		}
		lease.Fence = current.Fence + 1
	}
	if err := lease.Validate(); err != nil {
		return fail(err)
	}
	result, err := tx.tx.ExecContext(ctx, putHomeLeaseSQL,
		enrollmentID, host, holder, lease.Fence, lease.Generation, volume,
		formatTime(lease.AcquiredAt), formatTime(lease.ExpiresAt))
	if err != nil {
		return fail(err)
	}
	if err := requireOneRow(result, ErrLeaseHeld); err != nil {
		return fail(err)
	}
	if _, err := tx.EndHostAntigravityCallApproval(ctx, enrollmentID, host, now); err != nil {
		return fail(err)
	}
	return lease, nil
}

func (tx *InternalTx) ReleaseCLIHeldHomeLease(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID,
	holder domain.InvocationID, fence int64, releasedAt time.Time,
) error {
	fail := func(err error) error {
		return fmt.Errorf("release home lease %q on host %q: %w", enrollmentID, host, err)
	}
	current, err := tx.GetCLIHeldHomeLease(ctx, enrollmentID, host)
	if err != nil {
		return fail(err)
	}
	if current.Holder != holder || current.Fence != fence {
		return fail(ErrLeaseNotHeld)
	}
	if current.ReleasedAt != nil {
		return nil
	}
	if !current.HeldAt(releasedAt) {
		return fail(fmt.Errorf("instant %s is outside the window %s..%s: %w", formatTime(releasedAt),
			formatTime(current.AcquiredAt), formatTime(current.ExpiresAt), ErrLeaseWindowRegresses))
	}
	result, err := tx.tx.ExecContext(ctx, releaseHomeLeaseSQL, formatTime(releasedAt), enrollmentID, host, holder, fence)
	if err != nil {
		return fail(err)
	}
	if err := requireOneRow(result, ErrLeaseNotHeld); err != nil {
		return fail(err)
	}
	return nil
}

func (tx *ReadTx) GetCLIHeldHomeLease(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID,
) (domain.CLIHeldHomeLease, error) {
	fail := func(err error) (domain.CLIHeldHomeLease, error) {
		return domain.CLIHeldHomeLease{}, fmt.Errorf("get home lease %q on host %q: %w", enrollmentID, host, err)
	}
	lease := domain.CLIHeldHomeLease{EnrollmentID: enrollmentID, ExecutionHostID: host}
	var (
		acquiredAt, expiresAt string
		releasedAt            sql.NullString
	)
	if err := tx.tx.QueryRowContext(ctx, getHomeLeaseSQL, enrollmentID, host).Scan(
		&lease.Holder, &lease.Fence, &lease.Generation, &lease.AuthStoreVolume,
		&acquiredAt, &expiresAt, &releasedAt); err != nil {
		return fail(notFoundOr(err))
	}
	var err error
	if lease.AcquiredAt, err = parseTime(acquiredAt); err != nil {
		return fail(err)
	}
	if lease.ExpiresAt, err = parseTime(expiresAt); err != nil {
		return fail(err)
	}
	if lease.ReleasedAt, err = parseOptionalTime(releasedAt); err != nil {
		return fail(err)
	}
	if err := lease.Validate(); err != nil {
		return fail(err)
	}
	return lease, nil
}

func (tx *ReadTx) liveCLIHeldHomeLeases(ctx context.Context, now time.Time) ([]domain.CLIHeldHomeLease, error) {
	rows, err := tx.tx.QueryContext(ctx, listUnreleasedHomeLeaseKeysSQL)
	if err != nil {
		return nil, fmt.Errorf("list home leases: %w", err)
	}
	type key struct {
		enrollment domain.ClientEnrollmentID
		host       domain.ExecutionHostID
	}
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.enrollment, &k.host); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("list home leases: %w", err)
		}
		keys = append(keys, k)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list home leases: %w", err)
	}
	var live []domain.CLIHeldHomeLease
	for _, k := range keys {
		lease, err := tx.GetCLIHeldHomeLease(ctx, k.enrollment, k.host)
		if err != nil {
			return nil, err
		}
		if lease.HeldAt(now) {
			live = append(live, lease)
		}
	}
	return live, nil
}

func (tx *InternalTx) AcquireCLIHeldHomeHold(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID,
	generation int, holder domain.InvocationID, now time.Time, expiresAt *time.Time,
) (domain.CLIHeldHomeHold, error) {
	fail := func(err error) (domain.CLIHeldHomeHold, error) {
		return domain.CLIHeldHomeHold{}, fmt.Errorf("acquire home hold %q on host %q: %w", enrollmentID, host, err)
	}
	if err := tx.requireHomeOnHost(ctx, enrollmentID, host); err != nil {
		return fail(err)
	}
	hold := domain.CLIHeldHomeHold{
		EnrollmentID: enrollmentID, ExecutionHostID: host, Holder: holder, Generation: generation, AcquiredAt: now.UTC(),
	}
	if expiresAt != nil {
		end := expiresAt.UTC()
		hold.ExpiresAt = &end
	}
	if err := hold.Validate(); err != nil {
		return fail(err)
	}
	lease, err := tx.GetCLIHeldHomeLease(ctx, enrollmentID, host)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return fail(err)
	case lease.HeldAt(now):
		return fail(&HomeLeaseHeldError{
			EnrollmentID: enrollmentID, ExecutionHostID: host, Holder: lease.Holder,
			Fence: lease.Fence, ExpiresAt: lease.ExpiresAt,
		})
	default:
		if err := refuseInstantBefore(now, lease.AcquiredAt, lease.ReleasedAt); err != nil {
			return fail(err)
		}
	}
	current, err := tx.hostGenerationOrdinal(ctx, enrollmentID, host)
	if err != nil {
		return fail(err)
	}
	if current != generation {
		return fail(fmt.Errorf("the host's sign-in is generation %d, not %d: %w", current, generation, ErrStaleWrite))
	}
	held, err := tx.GetCLIHeldHomeHold(ctx, enrollmentID, host, holder)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return fail(err)
	case held.HeldAt(now):
		return fail(fmt.Errorf("holder %q already holds a live window: %w", holder, ErrLeaseHeld))
	default:
		if err := refuseInstantBefore(now, held.AcquiredAt, held.ReleasedAt); err != nil {
			return fail(err)
		}
	}
	if _, err := tx.tx.ExecContext(ctx, putHomeHoldSQL,
		enrollmentID, host, holder, generation, formatTime(hold.AcquiredAt), formatTimePtr(hold.ExpiresAt)); err != nil {
		return fail(err)
	}
	return hold, nil
}

func (tx *InternalTx) ReleaseCLIHeldHomeHold(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID,
	holder domain.InvocationID, acquiredAt, releasedAt time.Time,
) error {
	fail := func(err error) error {
		return fmt.Errorf("release home hold %q on host %q: %w", enrollmentID, host, err)
	}
	current, err := tx.GetCLIHeldHomeHold(ctx, enrollmentID, host, holder)
	if errors.Is(err, ErrNotFound) {
		return fail(ErrReadHoldNotHeld)
	}
	if err != nil {
		return fail(err)
	}
	if !current.AcquiredAt.Equal(acquiredAt) {
		return fail(ErrReadHoldNotHeld)
	}
	if current.ReleasedAt != nil {
		return nil
	}
	if !current.HeldAt(releasedAt) {
		return fail(fmt.Errorf("instant %s is outside the hold's window: %w", formatTime(releasedAt), ErrLeaseWindowRegresses))
	}
	result, err := tx.tx.ExecContext(ctx, releaseHomeHoldSQL,
		formatTime(releasedAt), enrollmentID, host, holder, formatTime(current.AcquiredAt))
	if err != nil {
		return fail(err)
	}
	if err := requireOneRow(result, ErrReadHoldNotHeld); err != nil {
		return fail(err)
	}
	return nil
}

func (tx *ReadTx) GetCLIHeldHomeHold(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID, holder domain.InvocationID,
) (domain.CLIHeldHomeHold, error) {
	fail := func(err error) (domain.CLIHeldHomeHold, error) {
		return domain.CLIHeldHomeHold{}, fmt.Errorf("get home hold %q on host %q: %w", enrollmentID, host, err)
	}
	hold := domain.CLIHeldHomeHold{EnrollmentID: enrollmentID, ExecutionHostID: host, Holder: holder}
	var (
		acquiredAt            string
		expiresAt, releasedAt sql.NullString
	)
	if err := tx.tx.QueryRowContext(ctx, getHomeHoldSQL, enrollmentID, host, holder).Scan(
		&hold.Generation, &acquiredAt, &expiresAt, &releasedAt); err != nil {
		return fail(notFoundOr(err))
	}
	var err error
	if hold.AcquiredAt, err = parseTime(acquiredAt); err != nil {
		return fail(err)
	}
	if hold.ExpiresAt, err = parseOptionalTime(expiresAt); err != nil {
		return fail(err)
	}
	if hold.ReleasedAt, err = parseOptionalTime(releasedAt); err != nil {
		return fail(err)
	}
	if err := hold.Validate(); err != nil {
		return fail(err)
	}
	return hold, nil
}

func (tx *ReadTx) refuseLiveHomeHold(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID, now time.Time,
) error {
	holds, err := tx.unreleasedHomeHolds(ctx, enrollmentID, host)
	if err != nil {
		return err
	}
	for _, hold := range holds {
		if err := refuseInstantBefore(now, hold.AcquiredAt, nil); err != nil {
			return err
		}
		if hold.HeldAt(now) {
			return &HomeReadHeldError{
				EnrollmentID: enrollmentID, ExecutionHostID: host, Holder: hold.Holder, ExpiresAt: hold.ExpiresAt,
			}
		}
	}
	return nil
}

func (tx *ReadTx) unreleasedHomeHolds(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID,
) ([]domain.CLIHeldHomeHold, error) {
	holders, err := queryIDs[domain.InvocationID](ctx, tx, unreleasedHomeHoldersSQL, enrollmentID, host)
	if err != nil {
		return nil, err
	}
	holds := make([]domain.CLIHeldHomeHold, 0, len(holders))
	for _, holder := range holders {
		hold, err := tx.GetCLIHeldHomeHold(ctx, enrollmentID, host, holder)
		if err != nil {
			return nil, err
		}
		holds = append(holds, hold)
	}
	return holds, nil
}

func (tx *InternalTx) endHostSignIns(ctx context.Context, host domain.ExecutionHostID, now time.Time) error {
	now = now.UTC()
	leases, err := tx.liveCLIHeldHomeLeases(ctx, now)
	if err != nil {
		return err
	}
	for _, lease := range leases {
		if lease.ExecutionHostID == host {
			return fmt.Errorf("a sign-in is running there: %w", &HomeLeaseHeldError{
				EnrollmentID: lease.EnrollmentID, ExecutionHostID: host, Holder: lease.Holder,
				Fence: lease.Fence, ExpiresAt: lease.ExpiresAt,
			})
		}
	}
	if _, err := tx.tx.ExecContext(ctx, endHostApprovalsSQL, formatTime(now), host); err != nil {
		return fmt.Errorf("end the host's approvals: %w", err)
	}
	enrollments, err := queryIDs[domain.ClientEnrollmentID](ctx, &tx.ReadTx, heldHomeEnrollmentsSQL, host)
	if err != nil {
		return fmt.Errorf("list the host's home holds: %w", err)
	}
	for _, enrollment := range enrollments {
		holds, err := tx.unreleasedHomeHolds(ctx, enrollment, host)
		if err != nil {
			return fmt.Errorf("list the host's home holds: %w", err)
		}
		for _, hold := range holds {
			if !hold.HeldAt(now) {
				continue
			}
			if err := tx.ReleaseCLIHeldHomeHold(ctx, enrollment, host, hold.Holder, hold.AcquiredAt, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func (tx *InternalTx) RecordSignInLapse(ctx context.Context, lapse domain.SignInLapse) error {
	fail := func(err error) error {
		return fmt.Errorf("record sign-in lapse %q/%d: %w", lapse.EnrollmentID, lapse.Generation, err)
	}
	if err := lapse.Validate(); err != nil {
		return fail(err)
	}
	generation, err := tx.GetEnrollmentGeneration(ctx, lapse.EnrollmentID, lapse.Generation)
	if err != nil {
		return fail(err)
	}
	if generation.ExecutionHostID == "" {
		return fail(fmt.Errorf("the generation names no host: %w", domain.ErrGenerationHostInconsistent))
	}
	if _, err := tx.tx.ExecContext(ctx, insertSignInLapseSQL,
		lapse.EnrollmentID, lapse.Generation, formatTime(lapse.ObservedAt)); err != nil {
		return fail(err)
	}
	return nil
}

func (tx *ReadTx) GetSignInLapse(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, generation int,
) (domain.SignInLapse, error) {
	fail := func(err error) (domain.SignInLapse, error) {
		return domain.SignInLapse{}, fmt.Errorf("get sign-in lapse %q/%d: %w", enrollmentID, generation, err)
	}
	var observedAt string
	if err := tx.tx.QueryRowContext(ctx, getSignInLapseSQL, enrollmentID, generation).Scan(&observedAt); err != nil {
		return fail(notFoundOr(err))
	}
	at, err := parseTime(observedAt)
	if err != nil {
		return fail(err)
	}
	lapse := domain.SignInLapse{EnrollmentID: enrollmentID, Generation: generation, ObservedAt: at}
	if err := lapse.Validate(); err != nil {
		return fail(err)
	}
	return lapse, nil
}

func (tx *ReadTx) requireHomeOnHost(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID,
) error {
	enrollment, err := tx.GetClientEnrollment(ctx, enrollmentID)
	if err != nil {
		return err
	}
	if !enrollment.AuthMethod.SignsInPerHost() {
		return fmt.Errorf("auth method %q has no home per host: %w", enrollment.AuthMethod, domain.ErrEnrollmentPairing)
	}
	_, err = tx.ExecutionHost(ctx, host)
	return err
}

func refuseInstantBefore(now, acquiredAt time.Time, releasedAt *time.Time) error {
	if now.Before(acquiredAt) || (releasedAt != nil && now.Before(*releasedAt)) {
		return fmt.Errorf("instant %s predates the recorded window: %w", formatTime(now), ErrLeaseWindowRegresses)
	}
	return nil
}

func requireOneRow(result sql.Result, missed error) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return missed
	}
	return nil
}

func parseOptionalTime(column sql.NullString) (*time.Time, error) {
	if !column.Valid {
		return nil, nil
	}
	at, err := parseTime(column.String)
	if err != nil {
		return nil, err
	}
	return &at, nil
}
