package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// wantSimulatorInUse fails t unless err is placement's refusal of a
// Simulator launch while other runs hold busy, outside the cordoned launch
// order. The launch was offered on no other host, so each one reads
// unreachable.
func wantSimulatorInUse(t *testing.T, st *Store, err error, when string, busy domain.ExecutionHostID) {
	t.Helper()
	if !errors.Is(err, ErrUncordonedUnplaced) {
		t.Fatalf("%s: admission = %v, want ErrUncordonedUnplaced", when, err)
	}
	var want domain.CordonedLaunchHold
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		hosts, err := tx.ListExecutionHosts(t.Context())
		for _, host := range hosts {
			entry := closedHost(host.ID, domain.ExecutionHostUnreachable)
			if host.ID == busy {
				entry = fullHost(host.ID, 1, 1)
			}
			want.Hosts = append(want.Hosts, entry)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantCordonedCapRefusal(t, err, when, want)
}

// TestOneSimulatorRunPerHost: while a Simulator run holds a host, each
// Simulator class is refused there, and nothing else is: a cordoned launch,
// a desktop-control launch on the same host, a Simulator launch on another
// host, and the run's own admission again. The run holds its host until its
// outcome is recorded, whatever its process did.
func TestOneSimulatorRunPerHost(t *testing.T) {
	t.Parallel()
	names := []string{"1-first", "2-second", "3-both", "4-cordoned", "5-desktop", "6-elsewhere"}
	st := cordonedCapStore(t, names...)
	addCapHost(t, st, "attic")
	addCapHost(t, st, "studio")
	simulator, both := domain.BackendUncordonedSimulatorHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess
	first := cordonedCapAdmission(t, "1-first", simulator, "studio")
	if err := admitCordonedCap(t, st, first); err != nil {
		t.Fatalf("first Simulator launch: %v", err)
	}
	second := cordonedCapAdmission(t, "2-second", simulator, "studio")
	wantSimulatorInUse(t, st, admitCordonedCap(t, st, second), "a second Simulator launch", "studio")
	wantSimulatorInUse(t, st, admitCordonedCap(t, st, cordonedCapAdmission(t, "3-both", both, "studio")),
		"a launch of both settings", "studio")

	for when, admission := range map[string]domain.ExecutionAdmission{
		"a cordoned launch":                  cordonedCapAdmission(t, "4-cordoned", domain.BackendCordonedHostProcess),
		"a desktop-control launch":           cordonedCapAdmission(t, "5-desktop", domain.BackendUncordonedDesktopHostProcess, "studio"),
		"a Simulator launch on another host": cordonedCapAdmission(t, "6-elsewhere", simulator, "attic"),
	} {
		if err := admitCordonedCap(t, st, admission); err != nil {
			t.Fatalf("%s beside the Simulator run: %v", when, err)
		}
	}
	// The write's own gate refuses a placement that let it through, and not
	// the run that holds the host.
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		run, err := tx.GetRun(context.Background(), second.RunID)
		if err != nil {
			return err
		}
		err = tx.requireNewAdmissionGates(context.Background(), run, cordonedPlacement{admission: second}, nil)
		if !errors.Is(err, ErrSimulatorInUse) || !errors.Is(err, ErrUncordonedUnplaced) {
			return fmt.Errorf("the write's gate = %w, want ErrSimulatorInUse outside the launch order", err)
		}
		return tx.RequireSimulatorFree(context.Background(), domain.RunnerBackendClass(first.Backend), first.Host(), first.InvocationID)
	}); err != nil {
		t.Fatal(err)
	}

	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: first.InvocationID, AdmissionID: first.ID,
		ObservedBaseSHA: first.Base.BaseSHA, HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", RecordedAt: cordonedCapAt.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *WriteTx) error { return tx.RecordExecutionExport(t.Context(), export) }); err != nil {
		t.Fatal(err)
	}
	if err := admitCordonedCap(t, st, second); err != nil {
		t.Fatalf("second Simulator launch once the first exported: %v", err)
	}
}

// TestSimulatorLaunchIsPlacedOffAHeldHost: placement passes over the host
// whose Simulator another run holds, even while it runs fewer launches, and
// holds the launch once each is held. A running launch placed again keeps
// its host.
func TestSimulatorLaunchIsPlacedOffAHeldHost(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-first", "2-cordoned", "3-cordoned", "4-second", "5-third")
	addCapHost(t, st, "attic")
	addCapHost(t, st, "studio")
	class := domain.BackendUncordonedSimulatorHostProcess
	offers := func(name string) AdmissionOffers {
		return AdmissionOffers{
			Admissions: []domain.ExecutionAdmission{
				cordonedCapAdmission(t, name, class, "attic"), cordonedCapAdmission(t, name, class, "studio"),
			},
			Closed: map[domain.ExecutionHostID][]domain.ExecutionHostCondition{
				domain.DaemonHostID: {domain.ExecutionHostNoSimulator},
			},
		}
	}
	wantPlaced(t, st, offers("1-first"), "attic")
	for _, name := range []string{"2-cordoned", "3-cordoned"} {
		if err := admitCordonedCap(t, st, cordonedCapAdmission(t, name, domain.BackendCordonedHostProcess, "studio")); err != nil {
			t.Fatal(err)
		}
	}
	wantPlaced(t, st, offers("4-second"), "studio")

	_, err := placeCordoned(t, st, offers("5-third"))
	wantCordonedCapRefusal(t, err, "both Simulators held", domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
		fullHost("attic", 1, 1), closedHost(domain.DaemonHostID, domain.ExecutionHostNoSimulator), fullHost("studio", 1, 1),
	}})
	placeAgain := func() (placement cordonedPlacement) {
		t.Helper()
		if err := st.Write(t.Context(), func(tx *WriteTx) (err error) {
			placement, err = tx.placeAdmission(t.Context(), offers("1-first"))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return placement
	}
	if got := placeAgain(); got.refusal != nil || got.admission.Host() != "attic" {
		t.Fatalf("a running launch placed again on %q, %v; want its own attic", got.admission.Host(), got.refusal)
	}
}

// TestTwoSimulatorAdmissionsHaveOneWinner: of two Simulator launches
// admitted on one host at once, the write admits exactly one.
func TestTwoSimulatorAdmissionsHaveOneWinner(t *testing.T) {
	t.Parallel()
	names := []string{"1-a", "2-b"}
	st := cordonedCapStore(t, names...)
	addCapHost(t, st, "studio")
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		admission := cordonedCapAdmission(t, name, domain.BackendUncordonedSimulatorHostProcess, "studio")
		wg.Go(func() { errs[i] = admitCordonedCap(t, st, admission) })
	}
	wg.Wait()
	loser := errs[0]
	if loser == nil {
		loser = errs[1]
	} else if errs[1] != nil {
		t.Fatalf("both refused: %v; %v", errs[0], errs[1])
	}
	wantSimulatorInUse(t, st, loser, "the later of two at once", "studio")
}

// TestUnstartedSimulatorLaunchKeepsItsHost: a launch whose refused start
// released its dispatch reservation starts later under the admission it has,
// with no second admitting write, so it holds its host until it ends.
func TestUnstartedSimulatorLaunchKeepsItsHost(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-first", "2-second")
	addCapHost(t, st, "studio")
	first := cordonedCapAdmission(t, "1-first", domain.BackendUncordonedSimulatorHostProcess, "studio")
	if err := admitCordonedCap(t, st, first); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *InternalTx) error {
		return tx.ReleaseOutboxDispatch(context.Background(), string(first.InvocationID))
	}); err != nil {
		t.Fatal(err)
	}
	second := cordonedCapAdmission(t, "2-second", domain.BackendUncordonedSimulatorHostProcess, "studio")
	wantSimulatorInUse(t, st, admitCordonedCap(t, st, second), "beside a released launch", "studio")
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordExecutionOutcome(context.Background(), domain.ExecutionOutcome{
			InvocationID: first.InvocationID, AdmissionID: first.ID,
			Status: domain.ExecutionOutcomeCanceled, RecordedAt: cordonedCapAt.Add(time.Minute),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := admitCordonedCap(t, st, second); err != nil {
		t.Fatalf("once the released launch ended: %v", err)
	}
}
