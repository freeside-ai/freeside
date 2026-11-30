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

// rewindCordonedChecks returns a migrated store to the schema 0155 leaves:
// it drops the two tables 0156 adds and forgets 0156.
func rewindCordonedChecks(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	execAll(t, ctx, db,
		`DROP TABLE verification_commands`,
		`DROP TABLE cordoned_check_admissions`,
		`DELETE FROM schema_migrations WHERE name = '0156_cordoned_checks.sql'`,
	)
}

// checkAdmission is name's verification's check admission on host, admitted
// attended at cordonedCapAt.
func checkAdmission(name string, host domain.ExecutionHostID) domain.CordonedCheckAdmission {
	return domain.CordonedCheckAdmission{
		InvocationID: domain.InvocationID("verify-" + name), RunID: capacityRun(name),
		IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: host,
		BackendConfigurationDigest: domain.Digest("sha256:cd" + strings.Repeat("0", 62)),
		OperatingMode:              domain.ModeAttendedDev, Commands: 2, AdmittedAt: cordonedCapAt,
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

// TestCordonedCheckSharesTheHostsCount is acceptance 9: a verification's
// checks hold one place in its host's cordoned count, so a writer's
// admission counts a running check, a check's admission counts running
// writers, an open admission keeps its place across a restart, and an ended
// one frees it.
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
	// The host is full with one check and one writer.
	err := admitCordonedCap(t, st, cordonedCapAdmission(t, "3-c", domain.BackendCordonedHostProcess))
	wantCordonedCapRefusal(t, err, "writer counts the running check", fullDaemonHost(2, 2))
	_, err = admitCheck(t, st, checkAdmission("4-d", domain.DaemonHostID))
	wantCordonedCapRefusal(t, err, "check counts the running writer", fullDaemonHost(2, 2))

	// A restart's admission of the open check keeps its place and its record,
	// though the count is full, and a later admission time changes nothing.
	again := checkAdmission("1-a", domain.DaemonHostID)
	again.AdmittedAt = cordonedCapAt.Add(time.Minute)
	got, err := admitCheck(t, st, again)
	if err != nil {
		t.Fatalf("restart's admission of the open check: %v", err)
	}
	if !reflect.DeepEqual(got, checkAdmission("1-a", domain.DaemonHostID)) {
		t.Fatalf("restart's admission = %+v, want the stored record", got)
	}

	// Ending the check frees its place for the older waiting writer, and a
	// newer check then waits behind it.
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

	// An ended admission reopens when its verification asks again.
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

// TestCordonedCheckAdmissionGates refuses a check on a host that has no
// record or a condition that closes every launch, an admission another run
// already holds, and, under unattended operation, a host with no proof of
// the cordoned class.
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

// recordCheckProof records outcome as the newest proof of the cordoned class
// on host under digest. A pass declares the class's whole set.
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

// TestAHeldPlaceWhoseConfigurationLostItsProof: an unattended place whose own
// configuration fails its newest proof is refused as one that lost it, though
// the configuration its host is offered on has a passed one, and the place
// stays open and unchanged. A host that isn't offered, and a new admission
// refused on its proof, are refused without it.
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

// TestPlaceHeldSinceAttendedNeedsTheProofUnattended: a place admitted under
// attended_dev is returned to an unattended caller only once the
// configuration that caller offers has a passed proof on the place's host. A
// refusal leaves the place open, isn't the one that says the place's own
// configuration lost its proof, and neither answer changes its row.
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

// TestMemoryPressureWithholdsNewChecks: a pressured host takes no new check,
// an open one keeps its place and its record there, and clearing the pressure
// is enough to admit the refused one.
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

// uncordonedCheck is name's verification's check admission as class on host.
func uncordonedCheck(
	name string, class domain.RunnerBackendClass, host domain.ExecutionHostID,
) domain.CordonedCheckAdmission {
	admission := checkAdmission(name, host)
	admission.IsolationClass = class
	return admission
}

// offerChecks admits name's verification as class on one of hosts, with
// closed closed.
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

// TestUncordonedCheckIsPlacedByTheWritersRule: a verification's uncordoned
// checks go to the host of the task's latest launch, else to the host running
// fewest. A place held already keeps its host and class, whatever the count
// is, waits when its host isn't offered, and is never moved to another class.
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

	// No host open: the hold names each with why it is closed, and the check
	// takes no place in the cordoned launch order.
	setCapHostCount(t, st, "attic", 1)
	_, err = offerChecks(t, st, "3-c", simulator, nil, "attic", "studio")
	if !errors.Is(err, ErrUncordonedUnplaced) {
		t.Fatalf("a check with no open host = %v, want ErrUncordonedUnplaced", err)
	}
	// studio's Simulator is held, so its count shows; attic's is full.
	wantCordonedCapRefusal(t, err, "a check with no open host", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{
			fullHost("attic", 1, 1), closedHost(domain.DaemonHostID, domain.ExecutionHostUnreachable), fullHost("studio", 2, 1),
		},
	})
}

// TestUncordonedCheckNeedsAHostWithAnotherRunAccount: an uncordoned check is
// refused on the daemon's host, on a host whose record names the daemon
// owner's account, and, under unattended operation, on one with no proof of
// its own class.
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
	// The record changes under the open admission, which is refused then too.
	if _, err := st.db.ExecContext(t.Context(),
		`UPDATE execution_hosts SET run_account_daemon_owner = 1 WHERE id = 'attic'`); err != nil {
		t.Fatal(err)
	}
	if _, err := offerChecks(t, st, "1-a", simulator, nil, "attic"); !errors.Is(err, domain.ErrUncordonedOnDaemonOwnerHost) {
		t.Fatalf("held check on a host that turned the owner's = %v, want ErrUncordonedOnDaemonOwnerHost", err)
	}
}

// TestCheckAndWriterNeverShareASimulatorOrDesktop: a check and a writer that
// need the same resource never hold one host at once, in either order, while
// ones that need different resources do. A host with an open check can't be
// removed.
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
			// The write's own gate refuses it too, whatever chose the host,
			// and not the check that holds it.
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
				return tx.RemoveExecutionHost(context.Background(), "attic")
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

// TestVerificationCommandsRoundTrip records a verification's commands once:
// a replay writes nothing new, and a run's commands list in recorded order.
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
