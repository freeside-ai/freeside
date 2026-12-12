package engine

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type checkCandidate struct {
	inputFilesFixture
	w    *productionPublicationWorkflow
	task productionPublicationTask
}

func newCheckCandidate(f inputFilesFixture, writer domain.ExecutionAdmission, ports CordonedCheckPorts) checkCandidate {
	c := checkCandidate{inputFilesFixture: f, task: verificationTask(f.run.ID, writer.InvocationID)}
	c.task.ProjectID = f.run.ProjectID
	f.engine.cordonedChecks = ports
	c.w = &productionPublicationWorkflow{
		store: f.store, attention: f.engine.signet, now: func() time.Time { return agentTestAt }, cordonedChecks: ports,
		admitCordonedCheck: f.engine.admitCordonedCheck, admitUncordonedCheck: f.engine.admitUncordonedCheck,
	}
	return c
}

func exitedPort() *fakeCheckPort {
	return &fakeCheckPort{end: CordonedCheckEnd{EndedBy: stage.CordonEndedByExited}}
}

type uncordonedCandidate struct {
	checkCandidate
	daemon, attic, studio *fakeCheckPort
}

func newUncordonedCandidate(t *testing.T) uncordonedCandidate {
	t.Helper()
	f := newInputFilesFixture(t)
	f.composeCordon()
	addRunnerHost(t, f.store, "attic")
	addRunnerHost(t, f.store, "studio")
	setUncordoned(f.engine, true, false)
	writer, _, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || writer.ExecutionHostID != "attic" {
		t.Fatalf("writer admitted on %q, %v; want attic", writer.ExecutionHostID, err)
	}
	f = f.recordFirstWriter(t, writer)
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.SetExecutionHostCondition(t.Context(), "attic", domain.ExecutionHostUnreachable, agentTestAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := uncordonedCandidate{daemon: exitedPort(), attic: exitedPort(), studio: exitedPort()}
	c.checkCandidate = newCheckCandidate(f, writer,
		CordonedCheckPorts{domain.DaemonHostID: c.daemon, "attic": c.attic, "studio": c.studio})
	return c
}

func (c checkCandidate) rooms(t *testing.T) (verificationRoomSet, error) {
	t.Helper()
	return c.w.verificationRooms(t.Context(), c.task, productionBinding{}, hostRoomForTest{}, selfCheckRecipe, nil, "candidate-sha")
}

func (c checkCandidate) held(t *testing.T) *domain.CordonedCheckAdmission {
	t.Helper()
	var (
		admission domain.CordonedCheckAdmission
		found     bool
	)
	if err := c.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		admission, found, err = tx.CordonedCheckAdmission(t.Context(), c.task.verificationInvocationID())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !found || admission.EndedAt != nil {
		return nil
	}
	return &admission
}

func (c checkCandidate) requireHold(t *testing.T, err error, reason domain.RunHoldReason) domain.RunHoldObservation {
	t.Helper()
	if !productionPublicationRetryableFailure(err) {
		t.Fatalf("verificationRooms = %v, want a retryable refusal", err)
	}
	if err := c.w.recordRetryableHold(t.Context(), c.task, err); err != nil {
		t.Fatal(err)
	}
	hold := storedRunHold(t, c.store, c.run.ID)
	if hold == nil || hold.Reason != reason || hold.InvocationID == nil ||
		*hold.InvocationID != c.task.verificationInvocationID() {
		t.Fatalf("hold = %+v, want %s under the verification", hold, reason)
	}
	return *hold
}

func TestUncordonedCandidateIsCheckedOnAnotherHost(t *testing.T) {
	t.Parallel()
	c := newUncordonedCandidate(t)
	set, err := c.rooms(t)
	if err != nil {
		t.Fatal(err)
	}
	want := verify.Placement{
		IsolationClass: domain.BackendUncordonedSimulatorHostProcess, ExecutionHostID: "studio",
	}
	room, ok := set.rooms[verify.ClassMacOSHost].(*cordonedCheckRoom)
	if !ok || room.Placement() != want {
		t.Fatalf("macos_host room = %+v, want a check room at %+v", set.rooms[verify.ClassMacOSHost], want)
	}
	if placed, ok := set.rooms[verify.ClassProjectImage].(verify.PlacedRoom); !ok || placed.Placement() != wardPlacement {
		t.Fatalf("project_image room = %T, want the ward's", set.rooms[verify.ClassProjectImage])
	}
	if err := room.Settle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := room.RunCommand(t.Context(), 1, "/work/step", []string{"/usr/bin/make", "test"}); err != nil {
		t.Fatal(err)
	}
	checks, _, _ := c.studio.snapshot()
	if len(checks) != 1 || checks[0].Class != want.IsolationClass {
		t.Fatalf("studio ran %+v, want one check of %s", checks, want.IsolationClass)
	}
	if len(c.daemon.events) != 0 || len(c.attic.events) != 0 {
		t.Fatalf("other hosts were asked: daemon %v, attic %v", c.daemon.events, c.attic.events)
	}
	if err := c.w.releaseRoomChecks(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	if held := c.held(t); held != nil {
		t.Fatalf("admission after the release = %+v", held)
	}
}

func TestUncordonedCheckWaitsForTheSetting(t *testing.T) {
	t.Parallel()
	c := newUncordonedCandidate(t)
	notice := func() domain.AttentionItem {
		t.Helper()
		item, found, err := readProductionQuarantineItem(t.Context(), c.store,
			productionQuarantineOccurrenceID(uncordonedCheckRefusedPrefix, c.run.ID, 1))
		if err != nil || !found {
			t.Fatalf("notice found %t, %v", found, err)
		}
		return item
	}
	setUncordoned(c.engine, false, true)
	_, err := c.rooms(t)
	c.requireHold(t, err, domain.HoldBackendNotConformant)
	if held := c.held(t); held != nil {
		t.Fatalf("the refused verification holds %+v", held)
	}
	if item := notice(); item.Status != domain.StatusOpen || !strings.Contains(item.Reason, "simulator setting") ||
		strings.Contains(item.Reason, "desktop_control") {
		t.Fatalf("notice = %s %q, want an open one naming the simulator setting alone", item.Status, item.Reason)
	}

	setUncordoned(c.engine, true, false)
	if _, err := c.rooms(t); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, c.store, c.run.ID); hold != nil {
		t.Fatalf("hold after the grant = %+v", hold)
	}
	if item := notice(); item.Status == domain.StatusOpen {
		t.Fatal("the notice outlived its refusal")
	}
}

func TestARefusedCheckGivesItsPlaceBack(t *testing.T) {
	t.Parallel()
	c := newUncordonedCandidate(t)
	if _, err := c.rooms(t); err != nil {
		t.Fatal(err)
	}
	setUncordoned(c.engine, false, false)
	c.studio.unproven = map[string]bool{cordonedCheckRunID(c.task.verificationInvocationID(), 0): true}
	_, err := c.rooms(t)
	c.requireHold(t, err, domain.HoldBackendNotConformant)
	if held := c.held(t); held == nil || held.ExecutionHostID != "studio" {
		t.Fatalf("held = %+v, want the unproven place kept", held)
	}
	c.studio.unproven = nil
	_, err = c.rooms(t)
	c.requireHold(t, err, domain.HoldBackendNotConformant)
	if held := c.held(t); held != nil {
		t.Fatalf("held = %+v, want the place given back", held)
	}
}

func TestUncordonedCheckWaitsForAHost(t *testing.T) {
	t.Parallel()
	c := newUncordonedCandidate(t)
	delete(c.engine.cordonedChecks, "studio")
	_, err := c.rooms(t)
	hold := c.requireHold(t, err, domain.HoldCordonedLaunchCap)
	want := &domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
		closedHost("attic", domain.ExecutionHostUnreachable),
		closedHost(domain.DaemonHostID, domain.ExecutionHostNoSimulator),
		closedHost("studio", domain.ExecutionHostUnreachable),
	}}
	if !reflect.DeepEqual(hold.CordonedLaunch, want) {
		t.Fatalf("hold fact = %+v, want %+v", hold.CordonedLaunch, want)
	}
	if launchWaiting(t, c.store, c.task.verificationInvocationID()) {
		t.Fatal("a check no host can take joined the cordoned launch order")
	}
	if held := c.held(t); held != nil {
		t.Fatalf("the refused verification holds %+v", held)
	}
}

func TestChecksOfAnotherClassEndFirst(t *testing.T) {
	t.Parallel()
	c := newUncordonedCandidate(t)
	invocation := c.task.verificationInvocationID()
	if err := c.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AdmitCordonedCheck(t.Context(), domain.CordonedCheckAdmission{
			InvocationID: invocation, RunID: c.run.ID, IsolationClass: domain.BackendCordonedHostProcess,
			ExecutionHostID: domain.DaemonHostID, BackendConfigurationDigest: agentTestDigest("c"),
			OperatingMode: domain.ModeAttendedDev, Commands: 2, Places: 1, AdmittedAt: agentTestAt,
		}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.daemon.unproven = map[string]bool{cordonedCheckRunID(invocation, 1): true}
	_, err := c.rooms(t)
	c.requireHold(t, err, domain.HoldBackendNotConformant)
	if held := c.held(t); held == nil || held.IsolationClass != domain.BackendCordonedHostProcess {
		t.Fatalf("held = %+v, want the unproven cordoned place kept", held)
	}

	c.daemon.unproven = nil
	set, err := c.rooms(t)
	if err != nil {
		t.Fatal(err)
	}
	if set.checks == nil || set.checks.ExecutionHostID != "studio" ||
		set.checks.IsolationClass != domain.BackendUncordonedSimulatorHostProcess {
		t.Fatalf("checks = %+v, want the uncordoned class on studio", set.checks)
	}
	if slices.ContainsFunc(c.daemon.events, func(event string) bool { return strings.HasPrefix(event, "check ") }) {
		t.Fatalf("the daemon's host ran a check: %v", c.daemon.events)
	}
}

func TestUncordonedCheckGateRefusesTheJob(t *testing.T) {
	t.Parallel()
	c := newUncordonedCandidate(t)
	class := domain.BackendUncordonedSimulatorHostProcess
	if _, err := c.engine.admitUncordonedCheck(t.Context(), c.task, domain.BackendCordonedHostProcess, 1); !errors.Is(err, domain.ErrInvalidCordonedCheck) {
		t.Fatalf("a cordoned class = %v, want ErrInvalidCordonedCheck", err)
	}
	other := c.task
	other.VerificationID = "verify-other"
	if _, err := c.engine.admitUncordonedCheck(t.Context(), other, class, 1); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("another run's verification = %v, want ErrParentKeyMismatch", err)
	}
	writer := c.task
	writer.VerificationID = c.task.ProducingInvocationID
	if _, err := c.engine.admitUncordonedCheck(t.Context(), writer, class, 1); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("the writer's own invocation = %v, want ErrParentKeyMismatch", err)
	}
}
