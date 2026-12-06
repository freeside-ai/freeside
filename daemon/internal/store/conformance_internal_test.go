package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestTamperedConformanceRowFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name         string
		capabilities string
		outcome      string
	}{
		{
			name:         "claim beyond the class ceiling",
			capabilities: `["supports_credential_volume_detach","supports_post_exit_export"]`,
			outcome:      "passed",
		},
		{
			name:         "unregistered capability name",
			capabilities: `["supports_time_travel"]`,
			outcome:      "passed",
		},
		{
			name:         "non-canonical duplicate claim",
			capabilities: `["supports_post_exit_export","supports_post_exit_export"]`,
			outcome:      "passed",
		},
		{
			name:         "unsorted claim",
			capabilities: `["supports_post_exit_export","supports_detachable_workspace"]`,
			outcome:      "passed",
		},
		{
			name:         "unknown outcome",
			capabilities: `null`,
			outcome:      "pending",
		},
		{
			name:         "failure retroactively granted capabilities",
			capabilities: `["supports_post_exit_export"]`,
			outcome:      "failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := seedAdmission(t, nil)
			record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
				Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
				Outcome:             domain.ConformancePassed,
				ConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
				Capabilities:        domain.NewCapabilitySnapshot(domain.CapPostExitExport),
				ProvedAt:            time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			})
			if err != nil {
				t.Fatalf("NewBackendConformance: %v", err)
			}
			if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
				_, err := tx.RecordBackendConformance(ctx, domain.DaemonHostID, record)
				return err
			}); err != nil {
				t.Fatalf("record: %v", err)
			}
			if _, err := s.db.ExecContext(ctx,
				`UPDATE backend_conformance_records SET capabilities = ?, outcome = ?`,
				tc.capabilities, tc.outcome); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			err = s.Read(ctx, func(tx *ReadTx) error {
				_, _, err := tx.LatestBackendConformance(ctx, domain.DaemonHostID, domain.BackendFreshVMReadOnlyVolumeHandoff)
				return err
			})
			if err == nil {
				t.Fatal("tampered conformance row reconstructed as valid")
			}
			if errors.Is(err, ErrNotFound) {
				t.Fatalf("tampered row read as absence, want a loud refusal: %v", err)
			}
		})
	}
}

func TestRequireHostVerificationConformantRefusesMigratedUnboundPass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := seedAdmission(t, nil)
	const boundDigest = domain.Digest("sha256:1111111111111111111111111111111111111111111111111111111111111111")
	caps := domain.NewCapabilitySnapshot(domain.CapCredentialFreeHostVerification)
	record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend:             domain.BackendCredentialFreeHostVerification,
		Outcome:             domain.ConformancePassed,
		ConfigurationDigest: boundDigest,
		Capabilities:        caps,
		ProvedAt:            time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	var generation uint64
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		var err error
		generation, err = tx.RecordBackendConformance(ctx, domain.DaemonHostID, record)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE backend_conformance_records SET configuration_digest = ? WHERE id = ?`,
		string(domain.UnboundBackendConfigurationDigest), generation)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("updated %d rows, want 1", rows)
	}
	cases := []struct {
		name   string
		digest domain.Digest
	}{
		{name: "bound caller digest", digest: boundDigest},
		{name: "unbound caller digest", digest: domain.UnboundBackendConfigurationDigest},
	}
	if err := s.Read(ctx, func(tx *ReadTx) error {
		for _, tc := range cases {
			err := tx.RequireHostVerificationConformant(ctx, tc.digest, caps)
			if !errors.Is(err, domain.ErrConformanceConfigurationUnbound) {
				t.Errorf("%s = %v, want ErrConformanceConfigurationUnbound", tc.name, err)
			}
			if !ConformanceRefusal(err) {
				t.Errorf("%s: ConformanceRefusal(%v) = false, want true", tc.name, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
