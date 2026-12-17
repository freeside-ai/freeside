package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	getAntigravityCallApprovalSQL = `
SELECT approved_at, withdrawn_at FROM antigravity_call_approvals
WHERE enrollment_id = ? AND generation_ordinal = ?`
	listAntigravityCallApprovalKindsSQL = `
SELECT kind FROM antigravity_call_approval_kinds
WHERE enrollment_id = ? AND generation_ordinal = ? ORDER BY kind`
	insertAntigravityCallApprovalSQL = `
INSERT INTO antigravity_call_approvals (enrollment_id, generation_ordinal, approved_at)
VALUES (?, ?, ?)`
	insertAntigravityCallApprovalKindSQL = `
INSERT INTO antigravity_call_approval_kinds (enrollment_id, generation_ordinal, kind)
VALUES (?, ?, ?)`
	endAntigravityCallApprovalsSQL = `
UPDATE antigravity_call_approvals SET withdrawn_at = ?
WHERE enrollment_id = ? AND withdrawn_at IS NULL`
	endHostAntigravityCallApprovalsSQL = `
UPDATE antigravity_call_approvals SET withdrawn_at = ?
WHERE enrollment_id = ? AND withdrawn_at IS NULL AND generation_ordinal IN (
    SELECT ordinal FROM client_enrollment_generations
    WHERE enrollment_id = antigravity_call_approvals.enrollment_id AND execution_host_id = ?)`
)

func (tx *InternalTx) RecordAntigravityCallApproval(
	ctx context.Context, approval domain.AntigravityCallApproval,
) error {
	fail := func(err error) error {
		return fmt.Errorf("record Antigravity call approval %q/%d: %w",
			approval.EnrollmentID, approval.Generation, err)
	}
	if err := approval.Validate(); err != nil {
		return fail(err)
	}
	if approval.WithdrawnAt != nil {
		return fail(fmt.Errorf("an approval is recorded live: %w", domain.ErrAntigravityCallApprovalInvalid))
	}
	if _, err := tx.antigravityEnrollment(ctx, approval.EnrollmentID); err != nil {
		return fail(err)
	}
	generation, err := tx.GetEnrollmentGeneration(ctx, approval.EnrollmentID, approval.Generation)
	if err != nil {
		return fail(err)
	}
	if generation.ExecutionHostID == "" {
		return fail(fmt.Errorf("the sign-in names no host: %w", domain.ErrAntigravityCallApprovalInvalid))
	}
	current, err := tx.hostGenerationOrdinal(ctx, approval.EnrollmentID, generation.ExecutionHostID)
	if err != nil {
		return fail(err)
	}
	if current != approval.Generation {
		return fail(fmt.Errorf("host %q's current sign-in is %d: %w",
			generation.ExecutionHostID, current, domain.ErrAntigravityCallApprovalInvalid))
	}
	if _, err := tx.tx.ExecContext(ctx, insertAntigravityCallApprovalSQL,
		approval.EnrollmentID, approval.Generation, formatTime(approval.ApprovedAt)); err != nil {
		return fail(err)
	}
	for _, kind := range approval.Kinds {
		if _, err := tx.tx.ExecContext(ctx, insertAntigravityCallApprovalKindSQL,
			approval.EnrollmentID, approval.Generation, kind); err != nil {
			return fail(err)
		}
	}
	return nil
}

func (tx *InternalTx) EndAntigravityCallApprovals(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, now time.Time,
) (bool, error) {
	return tx.endAntigravityCallApprovals(ctx, enrollmentID, now, endAntigravityCallApprovalsSQL)
}

func (tx *InternalTx) EndHostAntigravityCallApproval(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID, now time.Time,
) (bool, error) {
	return tx.endAntigravityCallApprovals(ctx, enrollmentID, now, endHostAntigravityCallApprovalsSQL, host)
}

func (tx *InternalTx) endAntigravityCallApprovals(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, now time.Time, statement string, host ...any,
) (bool, error) {
	fail := func(err error) (bool, error) {
		return false, fmt.Errorf("end Antigravity call approval %q: %w", enrollmentID, err)
	}
	if now.IsZero() || now.Location() != time.UTC {
		return fail(errors.New("withdrawal time must be a nonzero UTC instant"))
	}
	if _, err := tx.antigravityEnrollment(ctx, enrollmentID); err != nil {
		return fail(err)
	}
	result, err := tx.tx.ExecContext(ctx, statement, append([]any{formatTime(now), enrollmentID}, host...)...)
	if err != nil {
		return fail(err)
	}
	ended, err := result.RowsAffected()
	if err != nil {
		return fail(err)
	}
	return ended > 0, nil
}

func (tx *ReadTx) AntigravityCallApproved(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID, kind domain.AntigravityCallKind,
) (domain.EnrollmentGeneration, error) {
	fail := func(err error) (domain.EnrollmentGeneration, error) {
		return domain.EnrollmentGeneration{}, fmt.Errorf(
			"antigravity %s call on enrollment %q: %w", kind, enrollmentID, err)
	}
	if _, err := domain.ParseAntigravityCallKind(string(kind)); err != nil {
		return fail(err)
	}
	current, approval, err := tx.liveAntigravitySignIn(ctx, enrollmentID, host)
	if err != nil {
		return fail(err)
	}
	if !approval.Covers(kind) {
		return fail(fmt.Errorf("%w: the approval on sign-in %d does not name it",
			domain.ErrAntigravityCallNotApproved, current.Ordinal))
	}
	return current, nil
}

func (tx *ReadTx) RequireAntigravityCallApproved(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID, generation int,
	kind domain.AntigravityCallKind,
) error {
	current, err := tx.AntigravityCallApproved(ctx, enrollmentID, host, kind)
	if err != nil {
		return err
	}
	return requireSameSignIn(current, generation)
}

func (tx *ReadTx) AntigravitySignInOn(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID,
) (domain.EnrollmentGeneration, error) {
	current, _, err := tx.liveAntigravitySignIn(ctx, enrollmentID, host)
	if err != nil {
		return domain.EnrollmentGeneration{}, fmt.Errorf("antigravity sign-in of enrollment %q: %w", enrollmentID, err)
	}
	return current, nil
}

func (tx *ReadTx) RequireAntigravitySignIn(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID, generation int,
) error {
	current, err := tx.AntigravitySignInOn(ctx, enrollmentID, host)
	if err != nil {
		return err
	}
	return requireSameSignIn(current, generation)
}

func requireSameSignIn(current domain.EnrollmentGeneration, generation int) error {
	if current.Ordinal != generation {
		return fmt.Errorf("%w: enrollment %q on host %q is at sign-in %d, not %d", domain.ErrNoAntigravitySignIn,
			current.EnrollmentID, current.ExecutionHostID, current.Ordinal, generation)
	}
	return nil
}

func (tx *ReadTx) liveAntigravitySignIn(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, host domain.ExecutionHostID,
) (domain.EnrollmentGeneration, domain.AntigravityCallApproval, error) {
	fail := func(err error) (domain.EnrollmentGeneration, domain.AntigravityCallApproval, error) {
		return domain.EnrollmentGeneration{}, domain.AntigravityCallApproval{}, err
	}
	closed := func(err error) (domain.EnrollmentGeneration, domain.AntigravityCallApproval, error) {
		return fail(fmt.Errorf("host %q: %w: %w", host, domain.ErrNoAntigravitySignIn, err))
	}
	if _, err := tx.antigravityEnrollment(ctx, enrollmentID); err != nil {
		return fail(err)
	}
	current, err := tx.CurrentEnrollmentGenerationOn(ctx, enrollmentID, host)
	if errors.Is(err, ErrNotFound) {
		return closed(fmt.Errorf("%w: it has no sign-in", domain.ErrAntigravityCallNotApproved))
	}
	if err != nil {
		return fail(err)
	}
	err = tx.RequireGenerationUnmarked(ctx, enrollmentID, current.Ordinal)
	if errors.Is(err, domain.ErrGenerationIntegrityMarked) {
		return closed(err)
	}
	if err != nil {
		return fail(err)
	}
	lapse, err := tx.GetSignInLapse(ctx, enrollmentID, current.Ordinal)
	switch {
	case err == nil:
		return closed(fmt.Errorf("sign-in %d was found signed out at %s",
			current.Ordinal, formatTime(lapse.ObservedAt)))
	case !errors.Is(err, ErrNotFound):
		return fail(err)
	}
	approval, err := tx.GetAntigravityCallApproval(ctx, enrollmentID, current.Ordinal)
	if errors.Is(err, ErrNotFound) {
		return closed(fmt.Errorf("%w: sign-in %d has no approval", domain.ErrAntigravityCallNotApproved, current.Ordinal))
	}
	if err != nil {
		return fail(err)
	}
	if approval.WithdrawnAt != nil {
		return closed(fmt.Errorf("%w: the approval on sign-in %d is withdrawn",
			domain.ErrAntigravityCallNotApproved, current.Ordinal))
	}
	return current, approval, nil
}

func (tx *ReadTx) GetAntigravityCallApproval(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, generation int,
) (domain.AntigravityCallApproval, error) {
	fail := func(err error) (domain.AntigravityCallApproval, error) {
		return domain.AntigravityCallApproval{}, fmt.Errorf(
			"get Antigravity call approval %q/%d: %w", enrollmentID, generation, err)
	}
	var (
		approvedAt  string
		withdrawnAt sql.NullString
	)
	if err := tx.tx.QueryRowContext(ctx, getAntigravityCallApprovalSQL, enrollmentID, generation).
		Scan(&approvedAt, &withdrawnAt); err != nil {
		return fail(notFoundOr(err))
	}
	approval := domain.AntigravityCallApproval{EnrollmentID: enrollmentID, Generation: generation}
	var err error
	if approval.ApprovedAt, err = parseTime(approvedAt); err != nil {
		return fail(fmt.Errorf("approved_at: %w", err))
	}
	if withdrawnAt.Valid {
		at, err := parseTime(withdrawnAt.String)
		if err != nil {
			return fail(fmt.Errorf("withdrawn_at: %w", err))
		}
		approval.WithdrawnAt = &at
	}
	if approval.Kinds, err = tx.antigravityCallApprovalKinds(ctx, enrollmentID, generation); err != nil {
		return fail(err)
	}
	if err := approval.Validate(); err != nil {
		return fail(err)
	}
	return approval, nil
}

func (tx *ReadTx) antigravityCallApprovalKinds(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, generation int,
) ([]domain.AntigravityCallKind, error) {
	rows, err := tx.tx.QueryContext(ctx, listAntigravityCallApprovalKindsSQL, enrollmentID, generation)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var kinds []domain.AntigravityCallKind
	for rows.Next() {
		var stored string
		if err := rows.Scan(&stored); err != nil {
			return nil, err
		}
		kind, err := domain.ParseAntigravityCallKind(stored)
		if err != nil {
			return nil, err
		}
		kinds = append(kinds, kind)
	}
	return kinds, rows.Err()
}

func (tx *ReadTx) antigravityEnrollment(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID,
) (domain.ClientEnrollment, error) {
	enrollment, err := tx.GetClientEnrollment(ctx, enrollmentID)
	if err != nil {
		return domain.ClientEnrollment{}, err
	}
	if enrollment.HarnessClient != domain.HarnessClientAntigravityCLI {
		return domain.ClientEnrollment{}, fmt.Errorf("client enrollment %s is a %s enrollment, not antigravity_cli: %w",
			enrollment.ID, enrollment.HarnessClient, domain.ErrEnrollmentPairing)
	}
	return enrollment, nil
}

func (tx *ReadTx) AntigravityCallSignIn(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, kind domain.AntigravityCallKind,
) (domain.EnrollmentGeneration, error) {
	hosts, err := tx.ListExecutionHosts(ctx)
	if err != nil {
		return domain.EnrollmentGeneration{}, err
	}
	slices.SortFunc(hosts, daemonHostFirst)
	for _, host := range hosts {
		if slices.ContainsFunc(host.Conditions, func(observed domain.HostObservedCondition) bool {
			return observed.Condition.ClosesEveryLaunch()
		}) {
			continue
		}
		generation, err := tx.AntigravityCallApproved(ctx, enrollmentID, host.ID, kind)
		if errors.Is(err, domain.ErrNoAntigravitySignIn) || errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			continue
		}
		return generation, err
	}
	return domain.EnrollmentGeneration{}, fmt.Errorf("no open host has a sign-in approved for a %s call: %w: %w",
		kind, domain.ErrAntigravityCallNotApproved, ErrNotFound)
}

func daemonHostFirst(a, b domain.ExecutionHost) int {
	if a.ID == b.ID {
		return 0
	}
	if a.ID == domain.DaemonHostID {
		return -1
	}
	if b.ID == domain.DaemonHostID {
		return 1
	}
	return cmp.Compare(a.ID, b.ID)
}
