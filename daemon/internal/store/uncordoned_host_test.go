package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const uncordonedDigest domain.Digest = "sha256:3333333333333333333333333333333333333333333333333333333333333333"

// uncordonedAdmission rebuilds admission as a Simulator writer on host.
func uncordonedAdmission(t *testing.T, admission domain.ExecutionAdmission, host domain.ExecutionHostID) domain.ExecutionAdmission {
	t.Helper()
	admission.Backend = string(domain.BackendUncordonedSimulatorHostProcess)
	admission.EgressProfile = domain.EgressHostOpen
	admission.ExecutionHostID = host
	admission.Capabilities = domain.UncordonedCapabilities(domain.BackendUncordonedSimulatorHostProcess)
	if admission.OperatingMode == domain.ModeUnattended {
		admission.BackendConfigurationDigest = uncordonedDigest
	}
	id, err := admission.ComputeID()
	if err != nil {
		t.Fatal(err)
	}
	admission.ID = id
	if err := admission.Validate(); err != nil {
		t.Fatalf("uncordoned admission: %v", err)
	}
	return admission
}

func addHost(t *testing.T, s *store.Store, host domain.ExecutionHost) {
	t.Helper()
	if err := writeExecutionHosts(t, s, func(ctx context.Context, tx *store.WriteTx) error {
		return tx.AddExecutionHost(ctx, host)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestUncordonedAdmissionNeedsAHostWithAnotherRunAccount is the store's
// layer of keeping an uncordoned launch off the daemon owner's account: the
// write refuses an uncordoned admission on a host that has no record and on
// one whose run account is the daemon owner's, and the gate passes one on a
// host with another account. The start authority runs the same gate.
func TestUncordonedAdmissionNeedsAHostWithAnotherRunAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := storetest.Open(t, tempDBPath(t), store.Options{AdmissionFloors: attendedFloors()})
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, f.run); err != nil {
			return err
		}
		return tx.RecordAuthIdentity(ctx, f.identity, admissionEpoch)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	owned := extraExecutionHost("owned", "owned")
	owned.RunAccount.DaemonOwner = true
	addHost(t, s, owned)
	addHost(t, s, extraExecutionHost("studio", "studio"))

	for _, host := range []domain.ExecutionHostID{"missing", "owned"} {
		err := recordAdmission(t, s, uncordonedAdmission(t, f.admission, host))
		if !errors.Is(err, domain.ErrUncordonedOnDaemonOwnerHost) {
			t.Errorf("uncordoned admission on host %q = %v, want ErrUncordonedOnDaemonOwnerHost", host, err)
		}
	}
	studio := uncordonedAdmission(t, f.admission, "studio")
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireUncordonedHost(ctx, studio)
	}); err != nil {
		t.Errorf("uncordoned admission on a host with another account = %v, want accepted", err)
	}
}

// TestUnattendedUncordonedAdmissionNeedsItsHostsOwnProof: under unattended an
// uncordoned admission is judged by the proof of its own class on the host it
// names. A cordoned proof on that host, or a proof of its class on the
// daemon's host, doesn't count; a passed proof of its class and digest on its
// host does.
func TestUnattendedUncordonedAdmissionNeedsItsHostsOwnProof(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	addHost(t, s, extraExecutionHost("studio", "studio"))
	admission := uncordonedAdmission(t, f.admission, "studio")

	prove := func(host domain.ExecutionHostID, class domain.RunnerBackendClass) {
		t.Helper()
		ceiling, _ := domain.ProvableCapabilities(class)
		record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
			Backend: class, Outcome: domain.ConformancePassed, ConfigurationDigest: uncordonedDigest,
			Capabilities: ceiling, ProvedAt: admissionEpoch,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
			_, err := tx.RecordBackendConformance(context.Background(), host, record)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	prove("studio", domain.BackendCordonedHostProcess)
	prove(domain.DaemonHostID, domain.BackendUncordonedSimulatorHostProcess)
	if err := requireConformance(t, s, admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("with only a cordoned proof on its host = %v, want ErrBackendNotConformant", err)
	}
	prove("studio", domain.BackendUncordonedSimulatorHostProcess)
	if err := requireConformance(t, s, admission); err != nil {
		t.Fatalf("with its class's proof on its host = %v, want admitted", err)
	}
}
