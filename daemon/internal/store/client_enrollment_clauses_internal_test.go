package store

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestEnrollmentGenerationReadCrossChecksEachColumnAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct{ name, tamper string }{
		{"auth_store_volume", `UPDATE client_enrollment_generations SET auth_store_volume = 'other-store'
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"store_manifest_digest", `UPDATE client_enrollment_generations SET store_manifest_digest =
			'sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"account_binding", `UPDATE client_enrollment_generations SET account_binding = 'acct-2'
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"token_expiry", `UPDATE client_enrollment_generations SET token_expiry = '2026-01-09T00:00:00Z'
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"absent token_expiry", `UPDATE client_enrollment_generations SET token_expiry = NULL
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"recorded_at", `UPDATE client_enrollment_generations SET recorded_at = '2026-01-09T00:00:00Z'
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
		{"body ordinal", `UPDATE client_enrollment_generations SET body = json_set(body, '$.ordinal', 2)
WHERE enrollment_id = 'enroll-1' AND ordinal = 1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openEnrollmentStore(t)
			recordEnrollmentFixtures(t, s)
			appendBootstrapGeneration(t, s)
			result, err := s.db.ExecContext(ctx, tc.tamper)
			if err != nil {
				t.Fatalf("tamper: %v", err)
			}
			if changed, err := result.RowsAffected(); err != nil || changed != 1 {
				t.Fatalf("tamper changed %d rows, %v", changed, err)
			}
			err = s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.CurrentEnrollmentGeneration(ctx, "enroll-1")
				return err
			})
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("%s off its body = %v, want %v", tc.name, err, errRowInconsistent)
			}
		})
	}
}

func TestGetClientEnrollmentRefusesARecordedInstantOutsideUTC(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		tamper string
		want   error
	}{
		{
			"the same instant at another offset",
			`UPDATE client_enrollments SET body = json_set(body, '$.recorded_at', '2026-01-02T04:01:00+01:00')
WHERE id = 'enroll-1'`,
			domain.ErrTimestampNotUTC,
		},
		{
			"a zero instant in column and body",
			`UPDATE client_enrollments SET recorded_at = '0001-01-01T00:00:00Z',
body = json_set(body, '$.recorded_at', '0001-01-01T00:00:00Z') WHERE id = 'enroll-1'`,
			domain.ErrMissingTimestamp,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openEnrollmentStore(t)
			recordEnrollmentFixtures(t, s)
			result, err := s.db.ExecContext(ctx, tc.tamper)
			if err != nil {
				t.Fatalf("tamper: %v", err)
			}
			if changed, err := result.RowsAffected(); err != nil || changed != 1 {
				t.Fatalf("tamper changed %d rows, %v", changed, err)
			}
			err = s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetClientEnrollment(ctx, "enroll-1")
				return err
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("enrollment with %s = %v, want %v", tc.name, err, tc.want)
			}
		})
	}
}
