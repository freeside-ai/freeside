package daemoncompose

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// TestExecutionConfigurationNoticeConverges pins that the card follows the
// state across restarts: one open card naming the current reason, a changed
// reason or a changed detail under one reason replacing it, and a running
// driver concluding it.
func TestExecutionConfigurationNoticeConverges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	type step struct {
		state  ExecutionState
		detail string
	}
	for _, step := range []step{
		{state: ExecutionNotConfigured},
		{state: ExecutionNotConfigured},
		{state: ExecutionAuthorityInUse},
		{state: ExecutionAuthorityInUse},
		{state: ExecutionRigLeasePresent},
		{state: ExecutionConfigured},
		{state: ExecutionConfigured},
		{state: ExecutionRigLeasePresent},
		{ExecutionSettingsRefused, "the agent image is unset"},
		{ExecutionSettingsRefused, "the agent image is unset"},
		{ExecutionSettingsRefused, "the seed root is unset"},
	} {
		state := step.state
		if err := convergeExecutionConfiguration(ctx, st, state, step.detail, nil); err != nil {
			t.Fatal(err)
		}
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
			if err != nil {
				return err
			}
			code, reason := executionStateDiagnostic(state, step.detail)
			if state.Runs() {
				if len(items) != 0 {
					t.Errorf("%s: %d open notices, want none", state, len(items))
				}
				return nil
			}
			if len(items) != 1 {
				t.Fatalf("%s: %d open notices, want 1", state, len(items))
			}
			item := items[0]
			if item.HealthDiagnostic == nil || item.HealthDiagnostic.Code != code || item.Reason != reason {
				t.Errorf("%s: open notice %+v, want code %s", state, item.HealthDiagnostic, code)
			}
			if item.Posture == nil || *item.Posture != domain.HealthPostureBlocking ||
				item.HealthDiagnostic.Impairs != domain.ImpairedCapabilityUnattendedAdmission {
				t.Errorf("%s: notice does not close unattended admission", state)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := convergeExecutionConfiguration(ctx, st, "", "", nil); err == nil {
		t.Fatal("zero execution state accepted")
	}
}

func TestExecutionStateReasonsNameTheirRemedy(t *testing.T) {
	t.Parallel()
	for state, wants := range map[ExecutionState][]string{
		ExecutionNotConfigured: {"README's real-run setup", "closes on the next deputy start whose start-up checks pass"},
		ExecutionAuthorityInUse: {
			"restarts with execution on its own", "rig lease", "freesided rig recover", "freesided execution resume",
		},
		ExecutionRigLeasePresent:   {"freesided execution resume", "freesided rig recover"},
		ExecutionSettingsRefused:   {"DETAIL", "freesided settings set", "freesided execution resume"},
		ExecutionNoEnabledProject:  {"-section enabled", "freesided execution resume"},
		ExecutionCompositionFailed: {"DETAIL", "freesided execution resume"},
	} {
		_, reason := executionStateDiagnostic(state, "DETAIL")
		for _, want := range wants {
			if !strings.Contains(reason, want) {
				t.Errorf("%s reason %q lacks %q", state, reason, want)
			}
		}
	}
}

// TestLeftOutProjectCardsConverge pins a left-out project's card across
// starts: an advisory card under its own project that names the cause, the
// fix, and the pause and resume that restart the daemon; kept while the
// reason holds, replaced when it changes, kept by a start that is driverless
// for another reason, and concluded by one that serves the project or runs
// no project.
func TestLeftOutProjectCardsConverge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	gadgets := LeftOutProject{ProjectID: "project-gadgets", Cause: "its image is missing", Fix: "build it"}
	changed := LeftOutProject{ProjectID: "project-gadgets", Cause: "its base is unreadable", Fix: "repair it"}
	widgets := LeftOutProject{ProjectID: "project-widgets", Cause: "its repository is taken", Fix: "rename it"}
	var lastGadgets domain.ItemID
	for i, step := range []struct {
		state ExecutionState
		out   []LeftOutProject
		want  []LeftOutProject
		kept  bool // the gadgets card is the last step's
	}{
		{state: ExecutionConfigured, out: []LeftOutProject{widgets, gadgets}, want: []LeftOutProject{gadgets, widgets}},
		{state: ExecutionConfigured, out: []LeftOutProject{gadgets, widgets}, want: []LeftOutProject{gadgets, widgets}, kept: true},
		{state: ExecutionPaused, want: []LeftOutProject{gadgets, widgets}, kept: true},
		{state: ExecutionSettingsRefused, out: []LeftOutProject{changed}, want: []LeftOutProject{gadgets, widgets}, kept: true},
		{state: ExecutionConfigured, out: []LeftOutProject{changed}, want: []LeftOutProject{changed}},
		{state: ExecutionConfigured},
		{state: ExecutionConfigured, out: []LeftOutProject{gadgets}, want: []LeftOutProject{gadgets}},
		{state: ExecutionNoEnabledProject, out: []LeftOutProject{gadgets}},
	} {
		if err := convergeLeftOutProjects(ctx, st, step.state, step.out, nil); err != nil {
			t.Fatal(err)
		}
		var open []domain.AttentionItem
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			open, err = tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(open, func(a, b domain.AttentionItem) int {
			return strings.Compare(string(a.ProjectID), string(b.ProjectID))
		})
		if len(open) != len(step.want) {
			t.Fatalf("step %d: %d open cards, want %d", i, len(open), len(step.want))
		}
		for j, item := range open {
			want := step.want[j]
			if item.ProjectID != want.ProjectID || item.HealthDiagnostic == nil ||
				item.HealthDiagnostic.Code != "project_left_out" || item.Posture == nil ||
				*item.Posture != domain.HealthPostureAdvisory {
				t.Errorf("step %d: card %+v, want an advisory project_left_out under %s", i, item, want.ProjectID)
			}
			for _, text := range []string{
				string(want.ProjectID), want.Cause, want.Fix, "freesided execution pause", "freesided execution resume",
			} {
				if !strings.Contains(item.Reason, text) {
					t.Errorf("step %d: card %q lacks %q", i, item.Reason, text)
				}
			}
			if item.ProjectID == gadgets.ProjectID {
				if step.kept && item.ID != lastGadgets {
					t.Errorf("step %d: card %s replaced %s under an unchanged reason", i, item.ID, lastGadgets)
				}
				lastGadgets = item.ID
			}
		}
	}
}
