package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestOneDesktopControlRunPerHost: while a desktop-control run holds a host,
// each desktop-control class is refused there, and nothing else is: a
// cordoned launch, a Simulator launch on the same host, a desktop-control
// launch on another host, and the run's own admission again. A run of both
// settings also holds its host's Simulator. The run holds its host until its
// export is recorded.
func TestOneDesktopControlRunPerHost(t *testing.T) {
	t.Parallel()
	for name, class := range map[string]domain.RunnerBackendClass{
		"desktop control": domain.BackendUncordonedDesktopHostProcess,
		"both settings":   domain.BackendUncordonedSimulatorDesktopHostProcess,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := cordonedCapStore(t, "1-first", "2-second", "3-both", "4-cordoned", "5-simulator", "6-elsewhere")
			addCapHost(t, st, "attic")
			addCapHost(t, st, "studio")
			desktop, both := domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess
			first := cordonedCapAdmission(t, "1-first", class, "studio")
			if err := admitCordonedCap(t, st, first); err != nil {
				t.Fatalf("first desktop-control launch: %v", err)
			}
			second := cordonedCapAdmission(t, "2-second", desktop, "studio")
			wantSimulatorInUse(t, st, admitCordonedCap(t, st, second), "a second desktop-control launch", "studio")
			wantSimulatorInUse(t, st, admitCordonedCap(t, st, cordonedCapAdmission(t, "3-both", both, "studio")),
				"a launch of both settings", "studio")

			if err := admitCordonedCap(t, st,
				cordonedCapAdmission(t, "4-cordoned", domain.BackendCordonedHostProcess, "studio")); err != nil {
				t.Fatalf("a cordoned launch beside the desktop-control run: %v", err)
			}
			if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "6-elsewhere", desktop, "attic")); err != nil {
				t.Fatalf("a desktop-control launch on another host: %v", err)
			}
			simulator := admitCordonedCap(t, st,
				cordonedCapAdmission(t, "5-simulator", domain.BackendUncordonedSimulatorHostProcess, "studio"))
			if class.NeedsSimulator() {
				wantSimulatorInUse(t, st, simulator, "a Simulator launch beside a run of both settings", "studio")
			} else if simulator != nil {
				t.Fatalf("a Simulator launch beside the desktop-control run: %v", simulator)
			}

			// The write's own gate refuses a placement that let it through,
			// and not the run that holds the host.
			if err := st.Write(t.Context(), func(tx *WriteTx) error {
				run, err := tx.GetRun(context.Background(), second.RunID)
				if err != nil {
					return err
				}
				err = tx.requireNewAdmissionGates(context.Background(), run, cordonedPlacement{admission: second}, nil)
				var refusal *domain.CordonedLaunchCapError
				if !errors.Is(err, ErrDesktopControlInUse) || !errors.Is(err, ErrUncordonedUnplaced) || !errors.As(err, &refusal) {
					return fmt.Errorf("the write's gate = %w, want ErrDesktopControlInUse outside the launch order", err)
				}
				return tx.RequireDesktopControlFree(context.Background(), domain.RunnerBackendClass(first.Backend), first.Host(), first.InvocationID)
			}); err != nil {
				t.Fatal(err)
			}

			exportCordonedLaunch(t, st, "1-first")
			if err := admitCordonedCap(t, st, second); err != nil {
				t.Fatalf("second desktop-control launch once the first exported: %v", err)
			}
		})
	}
}

// TestDesktopControlLaunchIsPlacedOffAHeldHost: placement passes over the
// host whose desktop another run holds, and holds the launch once each is
// held. A running launch placed again keeps its host.
func TestDesktopControlLaunchIsPlacedOffAHeldHost(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-first", "2-cordoned", "3-second", "4-third")
	addCapHost(t, st, "attic")
	addCapHost(t, st, "studio")
	offers := func(name string) AdmissionOffers {
		class := domain.BackendUncordonedDesktopHostProcess
		return AdmissionOffers{
			Admissions: []domain.ExecutionAdmission{
				cordonedCapAdmission(t, name, class, "attic"), cordonedCapAdmission(t, name, class, "studio"),
			},
			Closed: map[domain.ExecutionHostID][]domain.ExecutionHostCondition{
				domain.DaemonHostID: {domain.ExecutionHostNoDesktopControl},
			},
		}
	}
	wantPlaced(t, st, offers("1-first"), "attic")
	// studio then runs as many launches as attic, so only the hold decides.
	wantPlaced(t, st, cordonedOffers(t, "2-cordoned", []domain.ExecutionHostID{"studio"}), "studio")
	wantPlaced(t, st, offers("3-second"), "studio")

	_, err := placeCordoned(t, st, offers("4-third"))
	wantCordonedCapRefusal(t, err, "both desktops held", domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
		fullHost("attic", 1, 1), closedHost(domain.DaemonHostID, domain.ExecutionHostNoDesktopControl), fullHost("studio", 1, 1),
	}})
	var again cordonedPlacement
	if err := st.Write(t.Context(), func(tx *WriteTx) (err error) {
		again, err = tx.placeAdmission(t.Context(), offers("1-first"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if again.refusal != nil || again.admission.Host() != "attic" {
		t.Fatalf("a running launch placed again on %q, %v; want its own attic", again.admission.Host(), again.refusal)
	}
}

// TestTwoDesktopControlAdmissionsHaveOneWinner: of a desktop-control launch
// and one of both settings admitted on one host at once, the write admits
// exactly one.
func TestTwoDesktopControlAdmissionsHaveOneWinner(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b")
	addCapHost(t, st, "studio")
	admissions := []domain.ExecutionAdmission{
		cordonedCapAdmission(t, "1-a", domain.BackendUncordonedDesktopHostProcess, "studio"),
		cordonedCapAdmission(t, "2-b", domain.BackendUncordonedSimulatorDesktopHostProcess, "studio"),
	}
	errs := make([]error, len(admissions))
	var wg sync.WaitGroup
	for i, admission := range admissions {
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

// TestUncordonedPlacementReadsItsOwnProof: placement under unattended ignores
// a host's recorded proof_not_current for an uncordoned launch, whose offer
// its own class's proof decides, and keeps reading it for a cordoned one.
func TestUncordonedPlacementReadsItsOwnProof(t *testing.T) {
	t.Parallel()
	const digest domain.Digest = "sha256:4444444444444444444444444444444444444444444444444444444444444444"
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorHostProcess,
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			st := cordonedCapStore(t, "1-launch")
			addCapHost(t, st, "studio")
			setCapHostCondition(t, st, "studio", domain.ExecutionHostProofNotCurrent)
			place := func(class domain.RunnerBackendClass) (placement cordonedPlacement) {
				t.Helper()
				admission := cordonedCapAdmission(t, "1-launch", class, "studio")
				admission.OperatingMode, admission.BackendConfigurationDigest = domain.ModeUnattended, digest
				if err := st.Write(t.Context(), func(tx *WriteTx) (err error) {
					placement, err = tx.placeAdmission(t.Context(), OfferAdmission(admission))
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return placement
			}
			prove := func(class domain.RunnerBackendClass) {
				t.Helper()
				capabilities, _ := domain.ProvableCapabilities(class)
				proof, err := domain.NewBackendConformance(domain.BackendConformanceInput{
					Backend: class, Outcome: domain.ConformancePassed, ConfigurationDigest: digest,
					Capabilities: capabilities, ProvedAt: cordonedCapAt,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := st.WriteInternal(t.Context(), func(tx *InternalTx) error {
					_, err := tx.RecordBackendConformance(context.Background(), "studio", proof)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			// The cordoned proof is there, and the recorded condition still
			// closes the host to a cordoned launch.
			prove(domain.BackendCordonedHostProcess)
			wantCordonedCapRefusal(t, place(domain.BackendCordonedHostProcess).refusal, "a cordoned launch",
				domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
					closedHost(domain.DaemonHostID, domain.ExecutionHostUnreachable),
					closedHost("studio", domain.ExecutionHostProofNotCurrent),
				}})
			// No offer is proven, so the conformance gate refuses the launch.
			if got := place(class); got.capped {
				t.Fatalf("an uncordoned launch with only a cordoned proof was placed: %+v", got)
			}
			prove(class)
			if got := place(class); !got.capped || got.refusal != nil || got.admission.Host() != "studio" {
				t.Fatalf("an uncordoned launch with its own proof: placed on %q, %v", got.admission.Host(), got.refusal)
			}
		})
	}
}
