package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

// TestSlotVerificationSetting: the operator's setting on the project or the
// task sends the next verification of a cordoned candidate to the host
// executor, once the checks an earlier pass started are proven ended, and
// clearing it returns the candidate to its own checks. It moves no candidate
// of a project that has no image, and refused settings admit nothing.
func TestSlotVerificationSetting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newInputFilesFixture(t)
	f.composeCordon()
	f.setProjectWriterClass(nil)
	writer, _, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || writer.Backend != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("writer admitted on %q, %v; want the cordon", writer.Backend, err)
	}
	f = f.recordFirstWriter(t, writer)
	port := &fakeCheckPort{end: CordonedCheckEnd{EndedBy: stage.CordonEndedByExited}}
	ports := CordonedCheckPorts{domain.DaemonHostID: port}
	f.engine.cordonedChecks = ports
	projects := map[domain.ProjectID]ProjectAuthority{f.run.ProjectID: {ProjectID: f.run.ProjectID}}
	source := projectsByID(projects)
	w := &productionPublicationWorkflow{
		store: f.store, attention: f.engine.signet, now: func() time.Time { return agentTestAt }, cordonedChecks: ports,
		admitCordonedCheck: f.engine.admitCordonedCheck, admitUncordonedCheck: f.engine.admitUncordonedCheck,
		projectAuthority: source,
		hostVerificationRoom: func(context.Context, productionPublicationTask) (verify.Room, HostVerificationAdmission, error) {
			return hostRoomForTest{}, HostVerificationAdmission{}, nil
		},
	}
	task := verificationTask(f.run.ID, writer.InvocationID)
	task.ProjectID = f.run.ProjectID
	invocation := task.verificationInvocationID()
	rooms := func(binding productionBinding) (verificationRoomSet, error) {
		return w.verificationRooms(ctx, task, binding, hostRoomForTest{}, selfCheckRecipe, nil, "candidate-sha")
	}
	placeHeld := func() bool {
		t.Helper()
		var held bool
		if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			admission, found, err := tx.CordonedCheckAdmission(ctx, invocation)
			held = found && admission.EndedAt == nil
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	require := func(step string, want verificationRoute, class domain.RunnerBackendClass) {
		t.Helper()
		set, err := rooms(productionBinding{})
		if err != nil {
			t.Fatalf("%s: verificationRooms = %v", step, err)
		}
		room, ok := set.rooms[verify.ClassMacOSHost].(verify.PlacedRoom)
		slots := want == routeSlotExecutor
		if _, isSlots := set.rooms[verify.ClassMacOSHost].(*hostSlotsRoom); !ok || isSlots != slots ||
			room.Placement().IsolationClass != class || (set.checks == nil) != slots || placeHeld() == slots {
			t.Fatalf("%s: room %T, checks %+v, place held %t; want %s as %s",
				step, set.rooms[verify.ClassMacOSHost], set.checks, placeHeld(), want, class)
		}
	}
	selfCheck := func(step string) {
		t.Helper()
		require(step, routeSelfCheck, domain.BackendCordonedHostProcess)
	}
	slots := func(step string) {
		t.Helper()
		require(step, routeSlotExecutor, domain.BackendCredentialFreeHostVerification)
	}
	setTask := func() error {
		return f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.SetTaskSlotVerification(ctx, domain.TaskSlotVerification{
				TaskID: f.taskID, SetBy: "cli:operator", SetAt: agentTestAt,
			})
		})
	}

	selfCheck("no setting")
	projects[f.run.ProjectID] = ProjectAuthority{ProjectID: f.run.ProjectID, SlotVerification: true}
	port.unproven = map[string]bool{cordonedCheckRunID(invocation, 1): true}
	if set, err := rooms(productionBinding{}); !errors.Is(err, errCordonedCheckUnavailable) ||
		!productionPublicationRetryableFailure(err) || len(set.rooms) != 0 {
		t.Fatalf("set with a check not proven ended: rooms %v, %v; want a retryable refusal", set.rooms, err)
	}
	if !placeHeld() {
		t.Fatal("the unproven check's place was given back")
	}
	port.unproven = nil
	slots("project setting")
	projects[f.run.ProjectID] = ProjectAuthority{ProjectID: f.run.ProjectID}
	selfCheck("project setting cleared")
	if err := setTask(); err != nil {
		t.Fatal(err)
	}
	slots("task setting")

	// The project lost its image after the task's setting was stored.
	projects[f.run.ProjectID] = ProjectAuthority{
		ProjectID: f.run.ProjectID, RecipeBinding: &domain.RecipeBinding{}, SlotVerification: true,
	}
	selfCheck("image lost since the run was admitted")
	projects[f.run.ProjectID] = ProjectAuthority{ProjectID: f.run.ProjectID, SlotVerification: true}
	set, err := rooms(productionBinding{recipeBinding: &domain.RecipeBinding{}})
	if err != nil || set.checks == nil {
		t.Fatalf("no-image run: checks %+v, %v; want the self-check", set.checks, err)
	}

	delete(projects, f.run.ProjectID)
	if set, err := rooms(productionBinding{}); !errors.Is(err, ErrProjectSettingsRefused) ||
		!productionPublicationRetryableFailure(err) || len(set.rooms) != 0 {
		t.Fatalf("refused settings: rooms %v, %v; want a retryable refusal", set.rooms, err)
	}
}

// TestSlotVerificationMovesNoUncordonedCandidate: with both settings on, an
// uncordoned candidate's commands still run only as its class, on the named
// host.
func TestSlotVerificationMovesNoUncordonedCandidate(t *testing.T) {
	t.Parallel()
	c := newUncordonedCandidate(t)
	authority, err := c.engine.projectAuthority(t.Context(), c.run.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	authority.SlotVerification = true
	c.engine.projectAuthoritySource = FixedProjectAuthority(authority)
	c.w.projectAuthority = c.engine.projectAuthoritySource
	c.w.hostVerificationRoom = func(
		context.Context, productionPublicationTask,
	) (verify.Room, HostVerificationAdmission, error) {
		t.Error("an uncordoned candidate reached the slot executor")
		return hostRoomForTest{}, HostVerificationAdmission{}, nil
	}
	if err := c.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.SetTaskSlotVerification(t.Context(), domain.TaskSlotVerification{
			TaskID: c.taskID, SetBy: "cli:operator", SetAt: agentTestAt,
		})
	}); err != nil {
		t.Fatal(err)
	}
	set, err := c.rooms(t)
	if err != nil {
		t.Fatal(err)
	}
	if set.checks == nil || set.checks.ExecutionHostID != "studio" ||
		set.checks.IsolationClass != domain.BackendUncordonedSimulatorHostProcess {
		t.Fatalf("checks = %+v, want the uncordoned class on studio", set.checks)
	}
}
