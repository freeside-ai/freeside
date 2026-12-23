package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestSlotVerificationSetting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newInputFilesFixture(t)
	f.composeCordon()
	f.setProjectExecutionMode(nil)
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
	selfCheck := func(step string) {
		t.Helper()
		set, err := rooms(productionBinding{})
		if err != nil {
			t.Fatalf("%s: verificationRooms = %v", step, err)
		}
		room, ok := set.rooms[verify.ClassMacOSHost].(verify.PlacedRoom)
		if !ok || room.Placement().IsolationClass != domain.BackendCordonedHostProcess || set.checks == nil || !placeHeld() {
			t.Fatalf("%s: room %T, checks %+v, place held %t; want a cordoned check",
				step, set.rooms[verify.ClassMacOSHost], set.checks, placeHeld())
		}
	}
	refused := func(step string) {
		t.Helper()
		set, err := rooms(productionBinding{})
		if !errors.Is(err, errSlotExecutorRetired) || productionPublicationRetryableFailure(err) ||
			len(set.rooms) != 0 || set.checks != nil || placeHeld() {
			t.Fatalf("%s: rooms %v, checks %+v, place held %t, %v; want a final refusal that opens no room",
				step, set.rooms, set.checks, placeHeld(), err)
		}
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
	refused("project setting")
	projects[f.run.ProjectID] = ProjectAuthority{ProjectID: f.run.ProjectID}
	selfCheck("project setting cleared")
	if err := setTask(); err != nil {
		t.Fatal(err)
	}
	refused("task setting")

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

func TestSlotRouteRefusesOnlyWhenAHostCommandRuns(t *testing.T) {
	t.Parallel()
	recipe := []byte(`{"commands":[["/usr/bin/true"],` +
		`{"argv":["/usr/bin/true"],"room":"macos_host","paths":["app/"]}],"capture":"none"}`)
	w := &productionPublicationWorkflow{store: watchTestStore(t)}
	task := verificationTask("run-paths", productionInvocationID("run-paths"))
	for name, tc := range map[string]struct {
		changes []importer.Change
		refused bool
	}{
		"daemon only":      {[]importer.Change{{Path: "daemon/main.go", Kind: importer.ChangeModified}}, false},
		"app change":       {[]importer.Change{{Path: "app/View.swift", Kind: importer.ChangeModified}}, true},
		"empty change set": {nil, true},
	} {
		_, err := w.verificationRooms(t.Context(), task, productionBinding{}, hostRoomForTest{}, recipe, tc.changes, "")
		if errors.Is(err, errSlotExecutorRetired) != tc.refused || (err != nil) != tc.refused {
			t.Errorf("%s: verificationRooms = %v, want refused %t", name, err, tc.refused)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := w.verificationRooms(canceled, task, productionBinding{}, hostRoomForTest{}, recipe, nil, "")
	if errors.Is(err, errSlotExecutorRetired) || !productionPublicationRetryableFailure(err) {
		t.Errorf("canceled pass = %v, want retryable and not a refusal", err)
	}
}
