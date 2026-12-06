package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
	current, err := tx.CurrentEnrollmentGeneration(ctx, approval.EnrollmentID)
	if err != nil {
		return fail(err)
	}
	if current.Ordinal != approval.Generation {
		return fail(fmt.Errorf("current generation is %d: %w",
			current.Ordinal, domain.ErrAntigravityCallApprovalInvalid))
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

func (tx *InternalTx) EndAntigravityCallApproval(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, now time.Time,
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
	result, err := tx.tx.ExecContext(ctx, endAntigravityCallApprovalsSQL, formatTime(now), enrollmentID)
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
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, kind domain.AntigravityCallKind,
) (domain.EnrollmentGeneration, error) {
	fail := func(err error) (domain.EnrollmentGeneration, error) {
		return domain.EnrollmentGeneration{}, fmt.Errorf(
			"antigravity %s call on enrollment %q: %w", kind, enrollmentID, err)
	}
	if _, err := domain.ParseAntigravityCallKind(string(kind)); err != nil {
		return fail(err)
	}
	if _, err := tx.antigravityEnrollment(ctx, enrollmentID); err != nil {
		return fail(err)
	}
	current, err := tx.CurrentEnrollmentGeneration(ctx, enrollmentID)
	if errors.Is(err, ErrNotFound) {
		return fail(fmt.Errorf("%w: the enrollment has no sign-in", domain.ErrAntigravityCallNotApproved))
	}
	if err != nil {
		return fail(err)
	}
	approval, err := tx.GetAntigravityCallApproval(ctx, enrollmentID, current.Ordinal)
	if errors.Is(err, ErrNotFound) {
		return fail(fmt.Errorf("%w: sign-in %d has no approval", domain.ErrAntigravityCallNotApproved, current.Ordinal))
	}
	if err != nil {
		return fail(err)
	}
	if !approval.Covers(kind) {
		return fail(fmt.Errorf("%w: sign-in %d's approval is withdrawn or does not name it",
			domain.ErrAntigravityCallNotApproved, current.Ordinal))
	}
	return current, nil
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
