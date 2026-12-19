package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func newExecutionModeFixture(t *testing.T) inputFilesFixture {
	t.Helper()
	f := newInputFilesFixture(t)
	f.composeCordon()
	f.bindConversation(t, 1, inputMessage(t, 1, domain.AuthorUser))
	return f
}

func (f inputFilesFixture) recordAdmitted(
	t *testing.T, role domain.RoleName, admission domain.ExecutionAdmission,
) inputFilesFixture {
	t.Helper()
	name := productionStageName
	if role == domain.RoleSpecifier {
		name = specificationStageName
	}
	run := f.binding.run
	run.Stages = append(slices.Clone(run.Stages), domain.Stage{
		ID: admission.StageID, RunID: run.ID, Name: name,
		Attempts: []domain.Attempt{{
			ID: admission.AttemptID, StageID: admission.StageID, Number: 1, InvocationID: admission.InvocationID,
		}},
	})
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.PutRun(t.Context(), run); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(t.Context(), admission)
	}); err != nil {
		t.Fatalf("record %s admission: %v", role, err)
	}
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		f.binding.run, err = tx.GetRun(t.Context(), run.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f inputFilesFixture) clearTaskWarded(t *testing.T) {
	t.Helper()
	if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.ClearTaskExecutionMode(t.Context(), f.taskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f inputFilesFixture) admitInMode(
	t *testing.T, role domain.RoleName, mode domain.ExecutionMode,
) domain.ExecutionAdmission {
	t.Helper()
	admission, admitted, err := f.admitAs(t, role)
	if err != nil || !admitted {
		t.Fatalf("admit the %s = %t, %v", role, admitted, err)
	}
	if admission.ExecutionMode != mode {
		t.Fatalf("the %s's admission records execution mode %q, want %q", role, admission.ExecutionMode, mode)
	}
	cordoned := domain.RunnerBackendClass(admission.Backend).RunsUnderCordon()
	if want := role != domain.RoleSpecifier && mode == domain.ExecutionModeCordoned; cordoned != want {
		t.Fatalf("the %s in %s mode is placed on %s", role, mode, admission.Backend)
	}
	return admission
}

func (f inputFilesFixture) simulatingWard(t *testing.T, admit func()) {
	t.Helper()
	f.engine.simulatesWard = true
	admit()
	f.engine.simulatesWard = false
}

func (f inputFilesFixture) wardedBeforeRetirement(
	t *testing.T, role domain.RoleName, mode domain.ExecutionMode,
) domain.ExecutionAdmission {
	t.Helper()
	var admission domain.ExecutionAdmission
	f.simulatingWard(t, func() { admission = f.admitInMode(t, role, mode) })
	if domain.RunnerBackendClass(admission.Backend).RunsUnderCordon() {
		t.Fatalf("the %s's earlier admission is placed on %s, want the ward", role, admission.Backend)
	}
	return admission
}

func (f inputFilesFixture) refuseRetiredWard(t *testing.T, role domain.RoleName) {
	t.Helper()
	binding, stage := f.bindingAs(t, role)
	offers, _, admitted, err := f.engine.admitAttemptOffers(t.Context(), binding, stage, binding.invocation.ID)
	if admitted || len(offers.Admissions) != 0 || !errors.Is(err, domain.ErrWardRetired) {
		t.Fatalf("admit the %s = %+v, %t, %v; want ErrWardRetired and nothing offered", role, offers, admitted, err)
	}
	if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldAdmissionPolicyRefused ||
		!invocationDispatchHold(err) || unattendedDispatchRefusal(err) {
		t.Fatalf("hold = %q, %t; want admission_policy_refused on this invocation alone", reason, ok)
	}
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionAdmissionRecord(t.Context(), binding.invocation.ID)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the refused %s left an admission: %v", role, err)
	}
}

func withoutRecordedMode(t *testing.T, admission domain.ExecutionAdmission) domain.ExecutionAdmission {
	t.Helper()
	admission.ExecutionMode = ""
	id, err := admission.ComputeID()
	if err != nil {
		t.Fatal(err)
	}
	admission.ID = id
	return admission
}

func (f inputFilesFixture) secondRunOfTheTask(t *testing.T) inputFilesFixture {
	t.Helper()
	run := seedRunPolicy(t, f.store, domain.Run{
		ID: "run-2", ProjectID: f.run.ProjectID, TaskID: f.taskID, SpecDigest: f.run.SpecDigest,
	}, nil)
	invocation, err := domain.NewAgentInvocation(productionInvocationID(run.ID), []domain.ArtifactID{agentTestInputArtifact}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	second := *f.agentAdmissionFixture
	second.run = run
	second.stage = domain.Stage{ID: productionStageID(run.ID), RunID: run.ID, Name: productionStageName}
	second.binding = invocationBinding{run: run, invocation: invocation}
	return inputFilesFixture{agentAdmissionFixture: &second, taskID: f.taskID}
}

func TestTheSimulatorAndDesktopSettingsNeverMoveAWardedWriter(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	warded := domain.BackendFreshVMReadOnlyVolumeHandoff
	class, err := f.engine.writerClass(t.Context(), f.binding.run,
		ProjectAuthority{Simulator: true, DesktopControl: true}, domain.ExecutionModeWard)
	if err != nil || class != warded {
		t.Fatalf("ward mode with both settings on gives %q, %v; want %q", class, err, warded)
	}
}

func TestATaskSetToWardModeIsRefusedUntilItsSettingIsCleared(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		tighten func(*testing.T, inputFilesFixture)
		loosen  func(*testing.T, inputFilesFixture)
	}{
		{
			name:    "the project's setting",
			tighten: func(_ *testing.T, f inputFilesFixture) { f.setProjectExecutionMode(new(domain.ExecutionModeWard)) },
			loosen:  func(_ *testing.T, f inputFilesFixture) { f.setProjectExecutionMode(nil) },
		},
		{
			name:    "the task's setting",
			tighten: func(t *testing.T, f inputFilesFixture) { f.requireTaskWarded(t) },
			loosen:  func(t *testing.T, f inputFilesFixture) { f.clearTaskWarded(t) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newExecutionModeFixture(t)
			f.setProjectExecutionMode(nil)
			first := f.admitInMode(t, domain.RoleImplementer, domain.ExecutionModeCordoned)
			f = f.recordAdmitted(t, domain.RoleImplementer, first)

			tc.tighten(t, f)
			f.refuseRetiredWard(t, domain.RoleRemediator)
			if _, found, err := readProductionQuarantineItem(t.Context(), f.store,
				productionQuarantineOccurrenceID(writerClassChangedPrefix, f.run.ID, 1)); err != nil || found {
				t.Fatalf("a refused move to ward mode raised a class-change notice: found %t, %v", found, err)
			}

			tc.loosen(t, f)
			f.admitInMode(t, domain.RoleRemediator, domain.ExecutionModeCordoned)
		})
	}
}

func TestATaskPinnedToWardByItsHistoryIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		ward     func(*testing.T, inputFilesFixture)
		recorded func(*testing.T, domain.ExecutionAdmission) domain.ExecutionAdmission
		loosen   func(*testing.T, inputFilesFixture)
	}{
		{
			name:   "its setting is cleared",
			ward:   func(t *testing.T, f inputFilesFixture) { f.setProjectExecutionMode(nil); f.requireTaskWarded(t) },
			loosen: func(t *testing.T, f inputFilesFixture) { f.clearTaskWarded(t) },
		},
		{
			name:   "its project moves to cordoned mode",
			ward:   func(_ *testing.T, f inputFilesFixture) { f.setProjectExecutionMode(new(domain.ExecutionModeWard)) },
			loosen: func(_ *testing.T, f inputFilesFixture) { f.setProjectExecutionMode(new(domain.ExecutionModeCordoned)) },
		},
		{
			name:     "its warded writer's admission records no mode",
			ward:     func(_ *testing.T, f inputFilesFixture) { f.setProjectExecutionMode(new(domain.ExecutionModeWard)) },
			recorded: withoutRecordedMode,
			loosen:   func(_ *testing.T, f inputFilesFixture) { f.setProjectExecutionMode(nil) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newExecutionModeFixture(t)
			tc.ward(t, f)
			first := f.wardedBeforeRetirement(t, domain.RoleImplementer, domain.ExecutionModeWard)
			if tc.recorded != nil {
				first = tc.recorded(t, first)
			}
			f = f.recordAdmitted(t, domain.RoleImplementer, first)

			tc.loosen(t, f)
			for _, role := range []domain.RoleName{domain.RoleRemediator, domain.RoleSpecifier} {
				f.refuseRetiredWard(t, role)
			}
			f.secondRunOfTheTask(t).refuseRetiredWard(t, domain.RoleImplementer)
		})
	}
}

func TestATaskNotYetAdmittedFollowsItsSettingBothWays(t *testing.T) {
	t.Parallel()
	f := newExecutionModeFixture(t)
	for _, mode := range []domain.ExecutionMode{
		domain.ExecutionModeWard, domain.ExecutionModeCordoned, domain.ExecutionModeWard,
	} {
		f.setProjectExecutionMode(new(mode))
		f.refuseRetiredWard(t, domain.RoleSpecifier)
		if mode == domain.ExecutionModeWard {
			f.refuseRetiredWard(t, domain.RoleImplementer)
			continue
		}
		f.admitInMode(t, domain.RoleImplementer, mode)
	}
}

func TestACordonedModeTaskWithAWardedSpecifierGetsACordonedWriter(t *testing.T) {
	t.Parallel()
	for name, recorded := range map[string]func(*testing.T, domain.ExecutionAdmission) domain.ExecutionAdmission{
		"the specifier's admission records cordoned mode": nil,
		"the specifier's admission records no mode":       withoutRecordedMode,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newExecutionModeFixture(t)
			f.setProjectExecutionMode(nil)
			specifier := f.wardedBeforeRetirement(t, domain.RoleSpecifier, domain.ExecutionModeCordoned)
			if recorded != nil {
				specifier = recorded(t, specifier)
			}
			f = f.recordAdmitted(t, domain.RoleSpecifier, specifier)
			f.admitInMode(t, domain.RoleImplementer, domain.ExecutionModeCordoned)
		})
	}
}

func TestTheModeAnswerCarriesWhetherTheProjectMoved(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	for _, moved := range []bool{false, true} {
		answer, err := f.engine.taskMode(t.Context(), f.binding.run, ProjectAuthority{MovedToCordoned: moved})
		if err != nil || answer.mode != domain.ExecutionModeCordoned || answer.movedToCordoned != moved {
			t.Fatalf("answer for a project moved %t = %+v, %v; want cordoned mode and the same moved", moved, answer, err)
		}
	}
	warded := f.admitInMode(t, domain.RoleImplementer, domain.ExecutionModeWard)
	f = f.recordAdmitted(t, domain.RoleImplementer, warded)
	taskless := f.binding.run
	taskless.TaskID = ""
	answer, err := f.engine.taskMode(t.Context(), taskless, ProjectAuthority{})
	if err != nil || answer.mode != domain.ExecutionModeWard {
		t.Fatalf("a run with no task and a ward admission of its own = %+v, %v; want ward mode", answer, err)
	}
}

func TestATaskAdmittedBeforeTheMoveKeepsTheMix(t *testing.T) {
	t.Parallel()
	moved := func(t *testing.T, f inputFilesFixture, at time.Time) bool {
		t.Helper()
		answer, err := f.engine.taskMode(t.Context(), f.binding.run, ProjectAuthority{MovedToCordoned: true, MovedAt: at})
		if err != nil || answer.mode != domain.ExecutionModeCordoned {
			t.Fatalf("answer = %+v, %v; want cordoned mode", answer, err)
		}
		return answer.movedToCordoned
	}

	f := newExecutionModeFixture(t)
	f.setProjectExecutionMode(nil)
	if !moved(t, f, time.Time{}) {
		t.Fatal("a task with no admission doesn't follow its moved project")
	}
	specifier := f.wardedBeforeRetirement(t, domain.RoleSpecifier, domain.ExecutionModeCordoned)
	f = f.recordAdmitted(t, domain.RoleSpecifier, specifier)
	for name, at := range map[string]time.Time{
		"moved after the warded specifier's admission":  specifier.AdmittedAt.Add(time.Second),
		"moved before the warded specifier's admission": specifier.AdmittedAt.Add(-time.Second),
	} {
		if moved(t, f, at) {
			t.Errorf("%s: the task left the mix", name)
		}
	}

	f = newExecutionModeFixture(t)
	f.setProjectExecutionMode(nil)
	writer := f.admitInMode(t, domain.RoleImplementer, domain.ExecutionModeCordoned)
	f = f.recordAdmitted(t, domain.RoleImplementer, writer)
	if moved(t, f, writer.AdmittedAt.Add(time.Second)) {
		t.Error("a task whose writer was admitted before the move left the mix")
	}
	if !moved(t, f, writer.AdmittedAt) {
		t.Error("a task first admitted at the move doesn't follow the moved project")
	}
}

func TestWardModeWithoutAProjectImageHoldsOnlyItsInvocation(t *testing.T) {
	t.Parallel()
	binding := domain.RecipeBinding{
		Repository: "owner/repo", RepositoryID: 1, CommitSHA: strings.Repeat("c", 40),
		RecipeDigest: domain.Digest("sha256:" + strings.Repeat("e", 64)),
	}
	loseTheImage := func(f inputFilesFixture) {
		base := f.engine.admission.environment.Base
		f.engine.projectAuthoritySource = FixedProjectAuthority(ProjectAuthority{
			Repo: base.Repo, RepositoryID: base.RepositoryID, BaseRef: base.BaseRef, RecipeBinding: &binding,
		})
	}
	for name, ward := range map[string]func(*testing.T, inputFilesFixture) inputFilesFixture{
		"the task's setting": func(t *testing.T, f inputFilesFixture) inputFilesFixture {
			f.requireTaskWarded(t)
			return f
		},
		"an earlier ward admission": func(t *testing.T, f inputFilesFixture) inputFilesFixture {
			return f.recordAdmitted(t, domain.RoleImplementer,
				f.wardedBeforeRetirement(t, domain.RoleImplementer, domain.ExecutionModeWard))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newExecutionModeFixture(t)
			f = ward(t, f)
			loseTheImage(f)
			for _, role := range []domain.RoleName{domain.RoleSpecifier, domain.RoleRemediator} {
				_, admitted, err := f.admitAs(t, role)
				if admitted || !errors.Is(err, domain.ErrWardModeWithoutProjectImage) || !errors.Is(err, domain.ErrWardRetired) {
					t.Fatalf("admit the %s = %t, %v; want ErrWardRetired over ErrWardModeWithoutProjectImage",
						role, admitted, err)
				}
				if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldAdmissionPolicyRefused ||
					!invocationDispatchHold(err) || unattendedDispatchRefusal(err) {
					t.Fatalf("hold = %q, %t; want admission_policy_refused on this invocation alone", reason, ok)
				}
			}
		})
	}
}
