package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func rewindCordonedChecks(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	execAll(t, ctx, db,
		`DROP TABLE verification_commands`,
		`DROP TABLE cordoned_check_admissions`,
		`DELETE FROM schema_migrations WHERE name = '0156_cordoned_checks.sql'`,
	)
}

func checkAdmission(name string, host domain.ExecutionHostID) domain.CordonedCheckAdmission {
	return domain.CordonedCheckAdmission{
		InvocationID: domain.InvocationID("verify-" + name), RunID: capacityRun(name),
		IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: host,
		BackendConfigurationDigest: domain.Digest("sha256:cd" + strings.Repeat("0", 62)),
		OperatingMode:              domain.ModeAttendedDev, Commands: 2, Places: 1, AdmittedAt: cordonedCapAt,
	}
}

func admitCheck(t *testing.T, st *Store, admission domain.CordonedCheckAdmission) (domain.CordonedCheckAdmission, error) {
	t.Helper()
	var got domain.CordonedCheckAdmission
	err := st.Write(t.Context(), func(tx *WriteTx) error {
		var err error
		got, err = tx.AdmitCordonedCheck(t.Context(), admission, domain.CordonedCapabilities())
		return err
	})
	return got, err
}

func endCheck(t *testing.T, st *Store, name string) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.EndCordonedCheck(t.Context(), domain.InvocationID("verify-"+name), cordonedCapAt.Add(time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCordonedCheckSharesTheHostsCount(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b", "3-c", "4-d", "5-e")
	setCapHostCount(t, st, domain.DaemonHostID, 2)

	if _, err := admitCheck(t, st, checkAdmission("1-a", domain.DaemonHostID)); err != nil {
		t.Fatalf("first check: %v", err)
	}
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "2-b", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatalf("writer beside one check: %v", err)
	}
	err := admitCordonedCap(t, st, cordonedCapAdmission(t, "3-c", domain.BackendCordonedHostProcess))
	wantCordonedCapRefusal(t, err, "writer counts the running check", fullDaemonHost(2, 2))
	_, err = admitCheck(t, st, checkAdmission("4-d", domain.DaemonHostID))
	wantCordonedCapRefusal(t, err, "check counts the running writer", fullDaemonHost(2, 2))

	again := checkAdmission("1-a", domain.DaemonHostID)
	again.AdmittedAt = cordonedCapAt.Add(time.Minute)
	got, err := admitCheck(t, st, again)
	if err != nil {
		t.Fatalf("restart's admission of the open check: %v", err)
	}
	if !reflect.DeepEqual(got, checkAdmission("1-a", domain.DaemonHostID)) {
		t.Fatalf("restart's admission = %+v, want the stored record", got)
	}

	endCheck(t, st, "1-a")
	recordCordonedWait(t, st, "3-c")
	_, err = admitCheck(t, st, checkAdmission("4-d", domain.DaemonHostID))
	wantCordonedCapRefusal(t, err, "check behind an older writer's wait", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{{HostID: domain.DaemonHostID, Conditions: []domain.ExecutionHostCondition{}}},
		Ahead: 1,
	})
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "3-c", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatalf("writer once the check ended: %v", err)
	}

	exportCordonedLaunch(t, st, "2-b")
	reopened := checkAdmission("1-a", domain.DaemonHostID)
	reopened.AdmittedAt = cordonedCapAt.Add(2 * time.Hour)
	if _, err := admitCheck(t, st, reopened); err != nil {
		t.Fatalf("reopen an ended check: %v", err)
	}
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		stored, found, err := tx.CordonedCheckAdmission(t.Context(), reopened.InvocationID)
		if err != nil || !found || !reflect.DeepEqual(stored, reopened) {
			t.Fatalf("reopened admission = %+v, %t, %v; want %+v", stored, found, err, reopened)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func admitCheckWithSecondPlace(
	t *testing.T, st *Store, admission domain.CordonedCheckAdmission,
) (domain.CordonedCheckAdmission, error) {
	t.Helper()
	var got domain.CordonedCheckAdmission
	err := st.Write(t.Context(), func(tx *WriteTx) error {
		var err error
		got, err = tx.AdmitCheckOffers(t.Context(), CordonedCheckOffers{
			Offers: []CordonedCheckOffer{{
				Admission: admission, Capabilities: domain.CordonedCapabilities(),
			}},
			SecondPlace: true,
		})
		return err
	})
	return got, err
}

func wantCheckPlaces(t *testing.T, st *Store, name, when string, want int) {
	t.Helper()
	got, err := admitCheckWithSecondPlace(t, st, checkAdmission(name, domain.DaemonHostID))
	if err != nil || got.Places != want {
		t.Fatalf("%s: admitted with %d places, %v; want %d", when, got.Places, err, want)
	}
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		stored, found, err := tx.CordonedCheckAdmission(t.Context(), got.InvocationID)
		if err != nil || !found || !reflect.DeepEqual(stored, got) {
			t.Fatalf("%s: stored %+v, %t, %v; want %+v", when, stored, found, err, got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestASecondCheckPlaceNeedsASparePlaceAndNoWaitingLaunch(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b", "3-c", "4-d")
	setCapHostCount(t, st, domain.DaemonHostID, 2)

	wantCheckPlaces(t, st, "2-b", "an empty host", 2)
	setCapHostCount(t, st, domain.DaemonHostID, 1)
	wantCheckPlaces(t, st, "2-b", "the held admission under a lowered count", 2)
	endCheck(t, st, "2-b")
	wantCheckPlaces(t, st, "2-b", "the ended admission counted afresh", 1)
	endCheck(t, st, "2-b")

	setCapHostCount(t, st, domain.DaemonHostID, 2)
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "1-a", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatal(err)
	}
	wantCheckPlaces(t, st, "2-b", "a host with one place left", 1)
	setCapHostCount(t, st, domain.DaemonHostID, 4)
	wantCheckPlaces(t, st, "2-b", "the held admission once a place freed", 1)
	endCheck(t, st, "2-b")

	recordCordonedWait(t, st, "3-c")
	wantCheckPlaces(t, st, "2-b", "a younger launch waiting", 1)
	endCheck(t, st, "2-b")
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "3-c", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatal(err)
	}
	wantCheckPlaces(t, st, "2-b", "no launch waiting any more", 2)

	if got, err := admitCheck(t, st, checkAdmission("2-b", domain.DaemonHostID)); err != nil || got.Places != 2 {
		t.Fatalf("a restart that asks for one place = %+v, %v; want the two it holds", got, err)
	}
}

func TestEveryCordonedLaunchCountsBothPlacesOfACheck(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b", "3-c")
	setCapHostCount(t, st, domain.DaemonHostID, 2)
	replayed := cordonedCapAdmission(t, "3-c", domain.BackendCordonedHostProcess)
	wantCheckPlaces(t, st, "1-a", "an empty host", 2)

	err := admitCordonedCap(t, st, replayed)
	wantCordonedCapRefusal(t, err, "a writer", fullDaemonHost(2, 2))
	_, err = admitCheck(t, st, checkAdmission("2-b", domain.DaemonHostID))
	wantCordonedCapRefusal(t, err, "another check", fullDaemonHost(2, 2))
	err = st.Write(t.Context(), func(tx *WriteTx) error { return tx.RequireReplayPlace(t.Context(), replayed) })
	wantCordonedCapRefusal(t, err, "a replayed writer", fullDaemonHost(2, 2))
	review := domain.ReviewAdmission{
		InvocationID: "review-3-c", RunID: capacityRun("3-c"), AdmittedAt: cordonedCapAt,
		RunnerClass: domain.BackendCordonedHostProcess, ExecutionHostID: domain.DaemonHostID,
	}
	unproved := CordonedReviewProof{OperatingMode: domain.ModeAttendedDev}
	err = st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RequireCordonedReviewPlace(t.Context(), review, unproved)
	})
	wantCordonedCapRefusal(t, err, "a review", fullDaemonHost(2, 2))

	endCheck(t, st, "1-a")
	wantCheckPlaces(t, st, "2-b", "both places freed by one end", 2)
}

func TestCordonedCheckAdmissionGates(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b")
	if _, err := admitCheck(t, st, checkAdmission("1-a", "elsewhere")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("check on an unrecorded host = %v, want ErrNotFound", err)
	}
	addCapHost(t, st, "mini")
	setCapHostCondition(t, st, "mini", domain.ExecutionHostUnreachable)
	_, err := admitCheck(t, st, checkAdmission("1-a", "mini"))
	wantCordonedCapRefusal(t, err, "check on an unreachable host", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{
			closedHost(domain.DaemonHostID, domain.ExecutionHostUnreachable),
			closedHost("mini", domain.ExecutionHostUnreachable),
		},
	})

	if _, err := admitCheck(t, st, checkAdmission("1-a", domain.DaemonHostID)); err != nil {
		t.Fatal(err)
	}
	other := checkAdmission("1-a", domain.DaemonHostID)
	other.RunID = capacityRun("2-b")
	if _, err := admitCheck(t, st, other); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("another run's admission of the check = %v, want ErrParentKeyMismatch", err)
	}

	unattended := checkAdmission("2-b", domain.DaemonHostID)
	unattended.OperatingMode = domain.ModeUnattended
	if _, err := admitCheck(t, st, unattended); !errors.Is(err, ErrBackendNotConformant) {
		t.Fatalf("unattended check with no proof = %v, want ErrBackendNotConformant", err)
	}
}

func recordCheckProof(
	t *testing.T, st *Store, host domain.ExecutionHostID, digest domain.Digest, outcome domain.ConformanceOutcome,
) {
	t.Helper()
	input := domain.BackendConformanceInput{
		Backend: domain.BackendCordonedHostProcess, Outcome: outcome,
		ConfigurationDigest: digest, ProvedAt: cordonedCapAt,
	}
	if outcome == domain.ConformancePassed {
		input.Capabilities = domain.CordonedCapabilities()
	}
	proof, err := domain.NewBackendConformance(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *InternalTx) error {
		_, err := tx.RecordBackendConformance(t.Context(), host, proof)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAHeldPlaceWhoseConfigurationLostItsProof(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b")
	addCapHost(t, st, "mini")
	place := checkAdmission("1-a", "mini")
	place.OperatingMode = domain.ModeUnattended
	recordCheckProof(t, st, "mini", place.BackendConfigurationDigest, domain.ConformancePassed)
	if _, err := admitCheck(t, st, place); err != nil {
		t.Fatal(err)
	}
	recordCheckProof(t, st, "mini", place.BackendConfigurationDigest, domain.ConformanceFailed)
	current := place
	current.BackendConfigurationDigest = domain.Digest("sha256:ce" + strings.Repeat("0", 62))
	recordCheckProof(t, st, "mini", current.BackendConfigurationDigest, domain.ConformancePassed)

	if _, err := admitCheck(t, st, current); !errors.Is(err, ErrCordonedCheckProofLost) || !ConformanceRefusal(err) {
		t.Fatalf("the held place = %v, want ErrCordonedCheckProofLost and the proof's refusal", err)
	}
	elsewhere := current
	elsewhere.ExecutionHostID = domain.DaemonHostID
	if _, err := admitCheck(t, st, elsewhere); !errors.Is(err, domain.ErrCordonedLaunchCap) ||
		errors.Is(err, ErrCordonedCheckProofLost) {
		t.Fatalf("a host that isn't offered = %v, want the cap refusal alone", err)
	}
	another := checkAdmission("2-b", "mini")
	another.OperatingMode = domain.ModeUnattended
	if _, err := admitCheck(t, st, another); !ConformanceRefusal(err) || errors.Is(err, ErrCordonedCheckProofLost) {
		t.Fatalf("a new admission on the failed configuration = %v, want the proof's refusal alone", err)
	}
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		stored, found, err := tx.CordonedCheckAdmission(t.Context(), place.InvocationID)
		if err != nil || !found || !reflect.DeepEqual(stored, place) {
			t.Fatalf("stored %+v, %t, %v; want the open row unchanged", stored, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPlaceHeldSinceAttendedNeedsTheProofUnattended(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a")
	addCapHost(t, st, "mini")
	attended := checkAdmission("1-a", "mini")
	attended.BackendConfigurationDigest = domain.UnboundBackendConfigurationDigest
	if _, err := admitCheck(t, st, attended); err != nil {
		t.Fatal(err)
	}
	requireHeld := func(when string) {
		t.Helper()
		if err := st.Read(t.Context(), func(tx *ReadTx) error {
			stored, found, err := tx.CordonedCheckAdmission(t.Context(), attended.InvocationID)
			if err != nil || !found || !reflect.DeepEqual(stored, attended) {
				t.Fatalf("%s: stored %+v, %t, %v; want the open row unchanged", when, stored, found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	unattended := checkAdmission("1-a", "mini")
	unattended.OperatingMode = domain.ModeUnattended
	prove := func(host domain.ExecutionHostID, digest domain.Digest, outcome domain.ConformanceOutcome) {
		t.Helper()
		recordCheckProof(t, st, host, digest, outcome)
	}
	refused := func(when string) {
		t.Helper()
		if _, err := admitCheck(t, st, unattended); !ConformanceRefusal(err) || errors.Is(err, ErrCordonedCheckProofLost) {
			t.Fatalf("%s: %v, want a conformance refusal that isn't the place's own", when, err)
		}
		requireHeld(when)
	}
	refused("no proof")
	prove(domain.DaemonHostID, unattended.BackendConfigurationDigest, domain.ConformancePassed)
	refused("another host's proof")
	prove("mini", domain.Digest("sha256:ce"+strings.Repeat("0", 62)), domain.ConformancePassed)
	refused("another configuration's proof")
	prove("mini", unattended.BackendConfigurationDigest, domain.ConformancePassed)
	got, err := admitCheck(t, st, unattended)
	if err != nil || !reflect.DeepEqual(got, attended) {
		t.Fatalf("a passed proof of the offered configuration = %+v, %v; want the stored row", got, err)
	}
	requireHeld("a passed proof")
	prove("mini", unattended.BackendConfigurationDigest, domain.ConformanceFailed)
	refused("a later failed proof")
}

func TestMemoryPressureWithholdsNewChecks(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b")
	if _, err := admitCheck(t, st, checkAdmission("1-a", domain.DaemonHostID)); err != nil {
		t.Fatal(err)
	}
	setCapHostCondition(t, st, domain.DaemonHostID, domain.ExecutionHostMemoryPressure)
	_, err := admitCheck(t, st, checkAdmission("2-b", domain.DaemonHostID))
	wantCordonedCapRefusal(t, err, "a new check on a pressured host", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{closedHost(domain.DaemonHostID, domain.ExecutionHostMemoryPressure)},
	})
	again := checkAdmission("1-a", domain.DaemonHostID)
	again.AdmittedAt = cordonedCapAt.Add(time.Minute)
	if got, err := admitCheck(t, st, again); err != nil || !reflect.DeepEqual(got, checkAdmission("1-a", domain.DaemonHostID)) {
		t.Fatalf("the open check on a pressured host = %+v, %v; want its stored record", got, err)
	}
	clearCapHostPressure(t, st, domain.DaemonHostID)
	if _, err := admitCheck(t, st, checkAdmission("2-b", domain.DaemonHostID)); err != nil {
		t.Fatalf("the refused check once the pressure cleared: %v", err)
	}
}

func uncordonedCheck(
	name string, class domain.RunnerBackendClass, host domain.ExecutionHostID,
) domain.CordonedCheckAdmission {
	admission := checkAdmission(name, host)
	admission.IsolationClass = class
	return admission
}

func offerChecks(
	t *testing.T, st *Store, name string, class domain.RunnerBackendClass,
	closed map[domain.ExecutionHostID][]domain.ExecutionHostCondition, hosts ...domain.ExecutionHostID,
) (domain.CordonedCheckAdmission, error) {
	t.Helper()
	offers := CordonedCheckOffers{Closed: closed}
	for _, host := range hosts {
		offers.Offers = append(offers.Offers, CordonedCheckOffer{
			Admission: uncordonedCheck(name, class, host), Capabilities: domain.UncordonedCapabilities(class),
		})
	}
	var got domain.CordonedCheckAdmission
	err := st.Write(t.Context(), func(tx *WriteTx) error {
		var err error
		got, err = tx.AdmitCheckOffers(t.Context(), offers)
		return err
	})
	return got, err
}

func TestUncordonedCheckIsPlacedByTheWritersRule(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b", "3-c")
	addCapHost(t, st, "attic")
	addCapHost(t, st, "studio")
	simulator, desktop := domain.BackendUncordonedSimulatorHostProcess, domain.BackendUncordonedDesktopHostProcess
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "1-a", desktop, "studio")); err != nil {
		t.Fatal(err)
	}
	got, err := offerChecks(t, st, "1-a", simulator, nil, "attic", "studio")
	if err != nil || got.ExecutionHostID != "studio" {
		t.Fatalf("check of a task whose worktree is on studio = %+v, %v", got, err)
	}
	if got, err = offerChecks(t, st, "2-b", desktop, nil, "attic", "studio"); err != nil || got.ExecutionHostID != "attic" {
		t.Fatalf("check of a task with no worktree = %+v, %v; want the host running fewest", got, err)
	}

	setCapHostCount(t, st, "studio", 1)
	held, err := offerChecks(t, st, "1-a", simulator, nil, "attic", "studio")
	if err != nil || held.ExecutionHostID != "studio" {
		t.Fatalf("the open check under a lowered count = %+v, %v; want its place", held, err)
	}
	_, err = offerChecks(t, st, "1-a", simulator,
		map[domain.ExecutionHostID][]domain.ExecutionHostCondition{"studio": {domain.ExecutionHostProofNotCurrent}}, "attic")
	wantCordonedCapRefusal(t, err, "the open check on a closed host", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{closedHost("studio", domain.ExecutionHostProofNotCurrent)},
	})
	if _, err = offerChecks(t, st, "1-a", desktop, nil, "attic", "studio"); !errors.Is(err, ErrCordonedCheckClassChanged) {
		t.Fatalf("the open check asked as another class = %v, want ErrCordonedCheckClassChanged", err)
	}

	setCapHostCount(t, st, "attic", 1)
	_, err = offerChecks(t, st, "3-c", simulator, nil, "attic", "studio")
	if !errors.Is(err, ErrUncordonedUnplaced) {
		t.Fatalf("a check with no open host = %v, want ErrUncordonedUnplaced", err)
	}
	wantCordonedCapRefusal(t, err, "a check with no open host", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{
			fullHost("attic", 1, 1), closedHost(domain.DaemonHostID, domain.ExecutionHostUnreachable), fullHost("studio", 2, 1),
		},
	})
}

func TestUncordonedCheckNeedsAHostWithAnotherRunAccount(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a")
	addCapHost(t, st, "attic")
	simulator := domain.BackendUncordonedSimulatorHostProcess
	for _, host := range []domain.ExecutionHostID{domain.DaemonHostID, "elsewhere"} {
		if _, err := offerChecks(t, st, "1-a", simulator, nil, host); !errors.Is(err, domain.ErrUncordonedOnDaemonOwnerHost) {
			t.Fatalf("uncordoned check on %q = %v, want ErrUncordonedOnDaemonOwnerHost", host, err)
		}
	}
	unattended := uncordonedCheck("1-a", simulator, "attic")
	unattended.OperatingMode = domain.ModeUnattended
	if _, err := admitCheck(t, st, unattended); !errors.Is(err, ErrBackendNotConformant) {
		t.Fatalf("unattended uncordoned check with no proof = %v, want ErrBackendNotConformant", err)
	}
	if _, err := offerChecks(t, st, "1-a", simulator, nil, "attic"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(t.Context(),
		`UPDATE execution_hosts SET run_account_daemon_owner = 1 WHERE id = 'attic'`); err != nil {
		t.Fatal(err)
	}
	if _, err := offerChecks(t, st, "1-a", simulator, nil, "attic"); !errors.Is(err, domain.ErrUncordonedOnDaemonOwnerHost) {
		t.Fatalf("held check on a host that turned the owner's = %v, want ErrUncordonedOnDaemonOwnerHost", err)
	}
}

func TestCheckAndWriterNeverShareASimulatorOrDesktop(t *testing.T) {
	t.Parallel()
	simulator, desktop := domain.BackendUncordonedSimulatorHostProcess, domain.BackendUncordonedDesktopHostProcess
	for name, tc := range map[string]struct {
		class, other domain.RunnerBackendClass
		inUse        error
	}{
		"simulator": {simulator, desktop, ErrSimulatorInUse},
		"desktop":   {desktop, simulator, ErrDesktopControlInUse},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := cordonedCapStore(t, "1-a", "2-b", "3-c")
			addCapHost(t, st, "attic")
			if _, err := offerChecks(t, st, "1-a", tc.class, nil, "attic"); err != nil {
				t.Fatal(err)
			}
			writer := cordonedCapAdmission(t, "2-b", tc.class, "attic")
			wantSimulatorInUse(t, st, admitCordonedCap(t, st, writer), "a writer beside a check", "attic")
			if err := st.Write(t.Context(), func(tx *WriteTx) error {
				gate := func(invocation domain.InvocationID) error {
					return errors.Join(tx.RequireSimulatorFree(context.Background(), tc.class, "attic", invocation),
						tx.RequireDesktopControlFree(context.Background(), tc.class, "attic", invocation))
				}
				if err := gate(writer.InvocationID); !errors.Is(err, tc.inUse) {
					t.Errorf("the write's gate = %v, want %v", err, tc.inUse)
				}
				return gate("verify-1-a")
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.Write(t.Context(), func(tx *WriteTx) error {
				return tx.RemoveExecutionHost(context.Background(), "attic", time.Now())
			}); !errors.Is(err, ErrExecutionHostHoldsLaunch) {
				t.Fatalf("remove a host with an open check = %v, want ErrExecutionHostHoldsLaunch", err)
			}
			if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "3-c", tc.other, "attic")); err != nil {
				t.Fatalf("a writer that needs the other resource: %v", err)
			}

			endCheck(t, st, "1-a")
			if err := admitCordonedCap(t, st, writer); err != nil {
				t.Fatalf("the writer once the check ended: %v", err)
			}
			_, err := offerChecks(t, st, "1-a", tc.class, nil, "attic")
			wantSimulatorInUse(t, st, err, "a check beside a writer", "attic")
		})
	}
}

func TestVerificationCommandsRoundTrip(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a")
	class, host := domain.BackendCordonedHostProcess, domain.DaemonHostID
	commands := []domain.VerificationCommand{
		{
			InvocationID: "verify-1-a", RunID: capacityRun("1-a"), Ordinal: 0, Room: "project_image",
			IsolationClass: &class, ExecutionHostID: &host,
		},
		{InvocationID: "verify-1-a", RunID: capacityRun("1-a"), Ordinal: 1, Room: "macos_host"},
	}
	for range 2 {
		if err := st.Write(t.Context(), func(tx *WriteTx) error {
			return tx.RecordVerificationCommands(t.Context(), commands)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		got, err := tx.ListRunVerificationCommands(t.Context(), capacityRun("1-a"))
		if err != nil || !reflect.DeepEqual(got, commands) {
			t.Fatalf("commands = %+v, %v; want %+v", got, err, commands)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	half := commands[1]
	half.IsolationClass = &class
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordVerificationCommands(t.Context(), []domain.VerificationCommand{half})
	}); !errors.Is(err, domain.ErrInvalidCordonedCheck) {
		t.Fatalf("half a placement = %v, want ErrInvalidCordonedCheck", err)
	}
}
