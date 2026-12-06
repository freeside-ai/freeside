package store

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	insertGenerationIntegrityMarkSQL = `
INSERT INTO generation_integrity_marks
    (enrollment_id, ordinal, finding, observed_at, body)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (enrollment_id, ordinal, finding) DO NOTHING`
	listGenerationIntegrityMarksSQL = `
SELECT enrollment_id, ordinal, finding, observed_at, body
FROM generation_integrity_marks
WHERE enrollment_id = ? AND ordinal = ? ORDER BY finding`
)

func (tx *InternalTx) RecordGenerationIntegrityMark(
	ctx context.Context, mark domain.GenerationIntegrityMark,
) (domain.GenerationIntegrityMark, error) {
	fail := func(err error) (domain.GenerationIntegrityMark, error) {
		return domain.GenerationIntegrityMark{}, fmt.Errorf(
			"record generation integrity mark %q/%d: %w", mark.EnrollmentID, mark.Ordinal, err)
	}
	body, err := encode(mark)
	if err != nil {
		return fail(err)
	}
	if _, err := tx.GetEnrollmentGeneration(ctx, mark.EnrollmentID, mark.Ordinal); err != nil {
		return fail(err)
	}
	if _, err := tx.tx.ExecContext(ctx, insertGenerationIntegrityMarkSQL,
		mark.EnrollmentID, mark.Ordinal, mark.Finding, formatTime(mark.ObservedAt), body); err != nil {
		return fail(err)
	}
	marks, err := tx.GenerationIntegrityMarks(ctx, mark.EnrollmentID, mark.Ordinal)
	if err != nil {
		return fail(err)
	}
	for _, stored := range marks {
		if stored.Finding == mark.Finding {
			return stored, nil
		}
	}
	return fail(errRowInconsistent)
}

func (tx *ReadTx) GenerationIntegrityMarks(
	ctx context.Context, id domain.ClientEnrollmentID, ordinal int,
) ([]domain.GenerationIntegrityMark, error) {
	fail := func(err error) ([]domain.GenerationIntegrityMark, error) {
		return nil, fmt.Errorf("generation integrity marks %q/%d: %w", id, ordinal, err)
	}
	generation, err := tx.GetEnrollmentGeneration(ctx, id, ordinal)
	if err != nil {
		return fail(err)
	}
	rows, err := tx.tx.QueryContext(ctx, listGenerationIntegrityMarksSQL, id, ordinal)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = rows.Close() }()
	var marks []domain.GenerationIntegrityMark
	for rows.Next() {
		mark, err := scanGenerationIntegrityMark(rows, generation)
		if err != nil {
			return fail(err)
		}
		marks = append(marks, mark)
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return marks, nil
}

func (tx *ReadTx) RequireGenerationUnmarked(
	ctx context.Context, id domain.ClientEnrollmentID, ordinal int,
) error {
	marks, err := tx.GenerationIntegrityMarks(ctx, id, ordinal)
	if err != nil {
		return err
	}
	if len(marks) > 0 {
		return &domain.GenerationIntegrityMarkedError{Mark: marks[0]}
	}
	return nil
}

func scanGenerationIntegrityMark(
	row scanner, generation domain.EnrollmentGeneration,
) (domain.GenerationIntegrityMark, error) {
	var (
		enrollmentID string
		ordinal      int
		finding      string
		observedAt   string
		body         []byte
	)
	if err := row.Scan(&enrollmentID, &ordinal, &finding, &observedAt, &body); err != nil {
		return domain.GenerationIntegrityMark{}, err
	}
	mark, err := decode[domain.GenerationIntegrityMark](body)
	if err != nil {
		return domain.GenerationIntegrityMark{}, err
	}
	if string(mark.EnrollmentID) != enrollmentID ||
		mark.Ordinal != ordinal ||
		string(mark.Finding) != finding ||
		!timeColumnEqual(observedAt, mark.ObservedAt) ||
		mark.EnrollmentID != generation.EnrollmentID ||
		mark.Ordinal != generation.Ordinal {
		return domain.GenerationIntegrityMark{}, errRowInconsistent
	}
	return mark, nil
}
