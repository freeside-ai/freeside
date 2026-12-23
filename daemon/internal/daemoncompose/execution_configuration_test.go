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
		{state: ExecutionPaused},
		{state: ExecutionConfigured},
		{state: ExecutionConfigured},
		{state: ExecutionPaused},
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

func TestAnOlderBuildsRigLeaseCardClosesAtTheNextStart(t *testing.T) {
	t.Parallel()
	for _, state := range []ExecutionState{ExecutionConfigured, ExecutionAuthorityInUse} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				return putPauseCard(ctx, tx, ExecutionConfigurationItemPrefix, "rig_lease_present",
					"Agent execution is off: a production rig lease existed.", pauseEpoch)
			}); err != nil {
				t.Fatal(err)
			}
			if err := convergeExecutionConfiguration(ctx, st, state, "", nil); err != nil {
				t.Fatal(err)
			}
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				open, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
				for _, item := range open {
					if item.HealthDiagnostic != nil && item.HealthDiagnostic.Code == "rig_lease_present" {
						t.Errorf("card %s is still open", item.ID)
					}
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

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
		kept  bool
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
