package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const conformanceRulesDigest = domain.Digest("sha256:1111111111111111111111111111111111111111111111111111111111111111")

func conformanceRulesRecord(
	t *testing.T, s *Store, outcome domain.ConformanceOutcome, caps domain.CapabilitySnapshot, at time.Time,
) {
	t.Helper()
	record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: outcome,
		ConfigurationDigest: conformanceRulesDigest, Capabilities: caps, ProvedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteInternal(context.Background(), func(tx *InternalTx) error {
		_, err := tx.RecordBackendConformance(context.Background(), domain.DaemonHostID, record)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLatestConformanceIsTheNewestAppendEvenWhenProvedAtSortsItFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := seedAdmission(t, nil)
	whole := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	conformanceRulesRecord(t, s, domain.ConformancePassed, domain.NewCapabilitySnapshot(domain.CapPostExitExport), whole)
	conformanceRulesRecord(t, s, domain.ConformanceFailed, nil, whole.Add(100*time.Millisecond))
	if err := s.Read(ctx, func(tx *ReadTx) error {
		byBackend, _, err := tx.LatestBackendConformance(ctx, domain.DaemonHostID, domain.BackendFreshVMReadOnlyVolumeHandoff)
		if err != nil {
			return err
		}
		byConfiguration, _, err := tx.LatestConfigurationConformance(
			ctx, domain.DaemonHostID, domain.BackendFreshVMReadOnlyVolumeHandoff, conformanceRulesDigest)
		if err != nil {
			return err
		}
		if byBackend.Outcome != domain.ConformanceFailed || byConfiguration.Outcome != domain.ConformanceFailed {
			t.Errorf("latest by backend %q, by configuration %q, want the later failure for both",
				byBackend.Outcome, byConfiguration.Outcome)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRequireCollectingConfigurationConformantPassesAnAttendedAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission := seedAdmission(t, nil)
	admission.OperatingMode, admission.BackendConfigurationDigest = domain.ModeAttendedDev, ""
	if err := s.Read(ctx, func(tx *ReadTx) error {
		if err := tx.RequireCollectingConfigurationConformant(ctx, admission, ""); err != nil {
			t.Errorf("collect = %v, want an attended admission passed", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBackendConformanceGatesRefuseAnUnattendedAdmissionNamingNoConfiguration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission := seedAdmission(t, nil)
	conformanceRulesRecord(t, s, domain.ConformancePassed, nil, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	admission.OperatingMode, admission.BackendConfigurationDigest = domain.ModeUnattended, ""
	if err := s.Read(ctx, func(tx *ReadTx) error {
		for name, gate := range map[string]func(context.Context, domain.ExecutionAdmission) error{
			"mint": tx.RequireBackendConformant, "authenticate": tx.AuthenticateBackendConformant,
		} {
			if err := gate(ctx, admission); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
				t.Errorf("%s = %v, want ErrAdmissionConfigurationMismatch", name, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRequireCordonedCheckConformantReadsTheProofOfTheAdmissionsHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := seedAdmission(t, nil)
	conformanceRulesRecord(t, s, domain.ConformancePassed, nil, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	check := domain.CordonedCheckAdmission{
		InvocationID: "verify-1", IsolationClass: domain.BackendFreshVMReadOnlyVolumeHandoff,
		BackendConfigurationDigest: conformanceRulesDigest, OperatingMode: domain.ModeUnattended,
	}
	if err := s.Read(ctx, func(tx *ReadTx) error {
		check.ExecutionHostID = domain.DaemonHostID
		if err := tx.requireCordonedCheckConformant(ctx, check, nil); err != nil {
			t.Errorf("a check on the proven host = %v, want admitted", err)
		}
		check.ExecutionHostID = "mini"
		if err := tx.requireCordonedCheckConformant(ctx, check, nil); !errors.Is(err, ErrBackendNotConformant) {
			t.Errorf("a check on a host with no proof = %v, want ErrBackendNotConformant", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
