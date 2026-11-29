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
