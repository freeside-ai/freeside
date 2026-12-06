package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// TestStoredStoreOptionsCarryTheUnattendedPolicy pins the policy the
// installed daemon opens its store under, whatever the settings decide: the
// unattended floor, the contained credential mode, and the settings'
// recipes beside the caller's, without changing the caller's map.
func TestStoredStoreOptionsCarryTheUnattendedPolicy(t *testing.T) {
	t.Parallel()
	flagged := domain.Digest("sha256:" + strings.Repeat("a", 64))
	stored := domain.Digest("sha256:" + strings.Repeat("b", 64))
	caller := store.Options{ApprovedRecipes: map[domain.Digest]bool{flagged: true}, ExclusiveLocking: true}
	opts := storedStoreOptions(caller, map[domain.Digest]bool{stored: true})
	if floor, ok := opts.AdmissionFloors[domain.ModeUnattended]; !ok || len(opts.AdmissionFloors) != 1 ||
		!reflect.DeepEqual(floor, AdmissionCapabilitySnapshot(domain.ModeUnattended)) {
		t.Fatalf("admission floors %+v, want the unattended floor alone", opts.AdmissionFloors)
	}
	if !slices.Equal(opts.ApprovedCredentialModes, []domain.CredentialMode{domain.CredentialSubscriptionContained}) {
		t.Fatalf("credential modes %v", opts.ApprovedCredentialModes)
	}
	if !opts.ApprovedRecipes[flagged] || !opts.ApprovedRecipes[stored] || len(opts.ApprovedRecipes) != 2 ||
		!opts.ExclusiveLocking {
		t.Fatalf("options %+v", opts)
	}
	if caller.ApprovedRecipes[stored] {
		t.Fatal("the caller's recipe map gained the stored recipe")
	}
}

// TestDecideStoredExecutionStopsAtTheFirstThatApplies pins the order of the
// stored half of the start: a carried composition failure, named when a
// start check or the agent selection caused it, then an unreadable
// execution switch, then execution off, which wins over every project-level
// problem, then an unreadable project switch. The cases after it run
// through the start in cmd/freesided's stored-execution tests.
func TestDecideStoredExecutionStopsAtTheFirstThatApplies(t *testing.T) {
	t.Parallel()
	// The instance settings are complete for every case but the last, which
	// runs on an empty store.
	st := storedDecisionStore(t, nil)
	empty := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	refused := errors.New("refused")
	unreadable := []LeftOutProject{leftOutForSettings("a", refused)}
	_, _, emptyErr := loadEnabledProjects(t.Context(), empty, []domain.ProjectID{"a"})
	if emptyErr == nil || !strings.HasPrefix(emptyErr.Error(), "load run settings: ") {
		t.Fatalf("loading without instance settings = %v, want a refusal", emptyErr)
	}
	bare := emptyErr.Error()
	for _, tc := range []struct {
		name     string
		switches storedSwitches
		failure  error
		want     ExecutionState
		detail   string
	}{
		{
			"carried failure",
			storedSwitches{executionRefused: refused},
			errors.New("compose"),
			ExecutionCompositionFailed, "compose",
		},
		{
			"failed start check",
			storedSwitches{},
			fmt.Errorf("run macOS verification executor conformance: %w", &HostCheckError{
				Check: "host_verification_conformance", Evidence: "slot reached the network", Fix: "repair it",
			}),
			ExecutionHostCheckFailed,
			"host_verification_conformance: slot reached the network; repair it",
		},
		{
			"unresolved agent line",
			storedSwitches{},
			fmt.Errorf("compose: %w", &RoleAdmissionError{Role: domain.RoleReviewer, Err: refused}),
			ExecutionHostCheckFailed,
			"agent_selection: role reviewer has no lineup line that resolves against the store; " +
				"adopt the agent tree at the commit the agent_tree section names with freesided auth adopt, " +
				"or set another commit with freesided settings set -section agent_tree",
		},
		{
			"unreadable execution",
			storedSwitches{executionRefused: refused, refused: unreadable},
			nil,
			ExecutionSettingsRefused,
			"refused",
		},
		{
			"execution off",
			storedSwitches{refused: unreadable, enabled: []domain.ProjectID{"a", "b"}},
			nil,
			ExecutionNotConfigured,
			"",
		},
		{
			"unreadable project",
			storedSwitches{executionOn: true, refused: unreadable},
			nil,
			ExecutionSettingsRefused,
			"refused",
		},
		{
			"no enabled project",
			storedSwitches{executionOn: true},
			nil,
			ExecutionNoEnabledProject,
			"",
		},
		{
			"instance settings refused",
			storedSwitches{executionOn: true, enabled: []domain.ProjectID{"a"}},
			nil,
			ExecutionSettingsRefused,
			bare,
		},
	} {
		on := st
		if tc.detail == bare {
			on = empty
		}
		got, err := decideStoredExecution(t.Context(), on, tc.switches, tc.failure)
		if err != nil || got.state != tc.want || got.detail != tc.detail || len(got.projects) != 0 {
			t.Errorf("%s: %+v, %v; want %q (%q)", tc.name, got, err, tc.want, tc.detail)
		}
	}
}

const storedTestDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// storedProject is a complete project record on repository id, named and
// checked out as given.
func storedProject(repo string, id int64, baseRef string) map[domain.ProjectSettingsSection]string {
	return map[domain.ProjectSettingsSection]string{
		domain.ProjectSectionRepository:     fmt.Sprintf(`{"repo":%q,"repository_id":%d,"base_ref":%q}`, repo, id, baseRef),
		domain.ProjectSectionAllowedPaths:   `["src/**"]`,
		domain.ProjectSectionApprovedRecipe: `"` + storedTestDigest + `"`,
		domain.ProjectSectionAgentImage:     fmt.Sprintf(`"registry.local/agent-%d@%s"`, id, storedTestDigest),
	}
}

// storedDecisionStore is a store with complete instance settings and the
// projects' records.
func storedDecisionStore(
	t *testing.T, projects map[domain.ProjectID]map[domain.ProjectSettingsSection]string,
) *store.Store {
	t.Helper()
	ctx := t.Context()
	instance := map[domain.InstanceSettingsSection]string{
		domain.InstanceSectionHostTools: `{"container":"/usr/local/bin/container"}`,
		domain.InstanceSectionImages: `{"exporter":"registry.local/exporter@` + storedTestDigest +
			`","review":"registry.local/review@` + storedTestDigest + `"}`,
		domain.InstanceSectionSeedRoot: `"/rig/seed"`,
		domain.InstanceSectionPrompts: `{"prompt_package":"/p/impl.json","specification_prompt_package":"/p/spec.json",` +
			`"remediation_prompt_package":"/p/rem.json","vendor_instructions":"/p/CLAUDE.md"}`,
		domain.InstanceSectionAgentTree: `{"checkout":"/src/freeside","commit":"` + strings.Repeat("d", 40) + `"}`,
		domain.InstanceSectionReview: `{"input_root":"/review","auth_mode":"subscription",` +
			`"auth_snapshot":"/review/auth.json","instructions":"/review/AGENTS.md"}`,
		domain.InstanceSectionTimeouts: `{"writer_stop":"20m","writer_stall":"0s"}`,
		domain.InstanceSectionBuild:    `{"proxy":"","base_build_ref":"","dns":[]}`,
	}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for section, value := range instance {
			if _, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
				Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
			}, servedNow); err != nil {
				return err
			}
		}
		for project, sections := range projects {
			// In registration order: a recipe binding names the recipe and
			// repository before it.
			for _, section := range domain.AllProjectSettingsSections {
				value, ok := sections[section]
				if !ok {
					continue
				}
				if _, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
					ProjectID: project, Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
				}, servedNow); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestStoredSwitchesKeepReadingPastAnUnreadableProject pins that one
// project's enabled section that does not read leaves the other enabled
// projects read, and is carried as that project's refusal.
func TestStoredSwitchesKeepReadingPastAnUnreadableProject(t *testing.T) {
	t.Parallel()
	got := storedSwitches{recipes: map[domain.Digest]bool{}}
	for project, value := range map[domain.ProjectID]string{"project-gadgets": `"yes"`, "project-widgets": `{"enabled":true}`} {
		got.add(domain.ProjectSettingsRecord{ProjectID: project, Sections: []domain.ProjectSettingsRevision{{
			ProjectID: project, Section: domain.ProjectSectionEnabled, Value: json.RawMessage(value),
		}}}, slog.New(slog.DiscardHandler))
	}
	if !slices.Equal(got.enabled, []domain.ProjectID{"project-widgets"}) {
		t.Errorf("enabled %v, want the readable project alone", got.enabled)
	}
	if len(got.refused) != 1 || got.refused[0].ProjectID != "project-gadgets" ||
		!strings.Contains(got.refused[0].Cause, "enabled") ||
		!strings.Contains(got.refused[0].Fix, "-project project-gadgets") {
		t.Errorf("refused %+v, want the unreadable project with its cause and fix", got.refused)
	}
}

// TestDecideStoredExecutionServesEveryUsableProject pins which enabled
// projects a start serves, in ProjectID order whatever order the switches
// name them in, and that a project that can't run leaves only itself out,
// naming the cause and the fix its card carries.
func TestDecideStoredExecutionServesEveryUsableProject(t *testing.T) {
	t.Parallel()
	first, second := domain.ProjectID("project-gadgets"), domain.ProjectID("project-widgets")
	usable := func() map[domain.ProjectSettingsSection]string { return storedProject("acme/gadgets", 41, "main") }
	without := func(section domain.ProjectSettingsSection) map[domain.ProjectSettingsSection]string {
		sections := storedProject("acme/widgets", 42, "main")
		delete(sections, section)
		return sections
	}
	noImage := without(domain.ProjectSectionAgentImage)
	noImage[domain.ProjectSectionRecipeBinding] = `{"repository":"acme/widgets","repository_id":42,"commit_sha":"` +
		strings.Repeat("c", 40) + `","recipe_digest":"` + storedTestDigest + `"}`
	for _, tc := range []struct {
		name    string
		second  map[domain.ProjectSettingsSection]string
		bind    bool // the projects row binds the second to repository 77
		refused bool // the second's enabled section does not read
		want    []domain.ProjectID
		texts   []string // of the second's left-out cause and fix
	}{
		{name: "two repositories", second: storedProject("acme/widgets", 42, "main"), want: []domain.ProjectID{first, second}},
		{name: "one repository", second: storedProject("acme/gadgets", 41, "main"), want: []domain.ProjectID{first, second}},
		{
			name: "one repository on two branches", second: storedProject("acme/gadgets", 41, "next"),
			want: []domain.ProjectID{first}, texts: []string{"project-gadgets already serves", "main", "next", "-section repository"},
		},
		{
			name: "one repository under two names", second: storedProject("acme/renamed", 41, "main"),
			want: []domain.ProjectID{first}, texts: []string{"acme/renamed", "-section repository"},
		},
		{
			name: "refused settings", second: without(domain.ProjectSectionAllowedPaths),
			want: []domain.ProjectID{first}, texts: []string{"allowed_paths", "settings set -project project-widgets"},
		},
		{
			name: "no agent image", second: noImage,
			want: []domain.ProjectID{first}, texts: []string{"no agent_image", "served only alone", "-section agent_image"},
		},
		{
			name: "another repository than its binding", second: storedProject("acme/widgets", 42, "main"), bind: true,
			want: []domain.ProjectID{first}, texts: []string{"77", "-section repository"},
		},
		{
			name: "unreadable enabled", second: storedProject("acme/widgets", 42, "main"), refused: true,
			want: []domain.ProjectID{first}, texts: []string{"enabled does not read", "settings set -project project-widgets"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storedDecisionStore(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
				first: usable(), second: tc.second,
			})
			if tc.bind {
				bound, err := domain.NewProject(second, "acme/other", 77)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
					return tx.RegisterProject(t.Context(), bound)
				}); err != nil {
					t.Fatal(err)
				}
			}
			switches := storedSwitches{executionOn: true, enabled: []domain.ProjectID{second, first}}
			if tc.refused {
				switches.enabled = switches.enabled[1:]
				switches.refused = []LeftOutProject{leftOutForSettings(second, errors.New("enabled does not read"))}
			}
			got, err := decideStoredExecution(t.Context(), st, switches, nil)
			if err != nil || got.state != "" || got.detail != "" {
				t.Fatalf("decision = %q (%q), %v; want to serve", got.state, got.detail, err)
			}
			var served []domain.ProjectID
			for _, settings := range got.projects {
				served = append(served, settings.ProjectID)
			}
			if !slices.Equal(served, tc.want) {
				t.Fatalf("serves %v, want %v", served, tc.want)
			}
			if len(tc.texts) == 0 {
				if len(got.leftOut) != 0 {
					t.Fatalf("left out %+v, want none", got.leftOut)
				}
				return
			}
			if len(got.leftOut) != 1 || got.leftOut[0].ProjectID != second || got.leftOut[0].Err == nil {
				t.Fatalf("left out %+v, want the second project alone", got.leftOut)
			}
			for _, text := range tc.texts {
				if said := got.leftOut[0].Cause + " / " + got.leftOut[0].Fix; !strings.Contains(said, text) {
					t.Errorf("left out %q, lacks %q", said, text)
				}
			}
		})
	}
}

// storedNoImageProject is a project with a recipe binding and no image.
func storedNoImageProject(repo string, id int64) map[domain.ProjectSettingsSection]string {
	sections := storedProject(repo, id, "main")
	delete(sections, domain.ProjectSectionAgentImage)
	sections[domain.ProjectSectionRecipeBinding] = fmt.Sprintf(
		`{"repository":%q,"repository_id":%d,"commit_sha":%q,"recipe_digest":%q}`,
		repo, id, strings.Repeat("c", 40), storedTestDigest)
	return sections
}

// TestDecideStoredExecutionServesANoImageProjectAlone: a project with no
// image is served when it is the only project a start can serve, whatever
// else is enabled and left out for its own cause.
func TestDecideStoredExecutionServesANoImageProjectAlone(t *testing.T) {
	t.Parallel()
	refused := storedProject("acme/widgets", 42, "main")
	delete(refused, domain.ProjectSectionAllowedPaths)
	for name, projects := range map[string]map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"alone":              {"project-gadgets": storedNoImageProject("acme/gadgets", 41)},
		"beside one refused": {"project-gadgets": storedNoImageProject("acme/gadgets", 41), "project-widgets": refused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := decideStoredExecution(t.Context(), storedDecisionStore(t, projects), storedSwitches{
				executionOn: true, enabled: slices.Sorted(maps.Keys(projects)),
			}, nil)
			if err != nil || got.state != "" || len(got.projects) != 1 || got.projects[0].ProjectID != "project-gadgets" ||
				got.projects[0].Project.RecipeBinding == nil || len(got.leftOut) != len(projects)-1 {
				t.Fatalf("decision = %+v, %v; want the no-image project served", got, err)
			}
		})
	}
}

// TestDecideStoredExecutionStopsWhenNoProjectCanRun: with no usable project
// the start is driverless, under host_check_failed when every project only
// lacks an image and settings_refused otherwise, and the card names each.
func TestDecideStoredExecutionStopsWhenNoProjectCanRun(t *testing.T) {
	t.Parallel()
	refused := storedProject("acme/tools", 43, "main")
	delete(refused, domain.ProjectSectionAllowedPaths)
	for _, tc := range []struct {
		name     string
		projects map[domain.ProjectID]map[domain.ProjectSettingsSection]string
		want     ExecutionState
		texts    []string
	}{
		{
			name: "two without an image", want: ExecutionHostCheckFailed,
			projects: map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
				"project-gadgets": storedNoImageProject("acme/gadgets", 41),
				"project-widgets": storedNoImageProject("acme/widgets", 42),
			},
			texts: []string{"project-gadgets", "project-widgets", "served only alone"},
		},
		{
			name: "two without an image and one refused", want: ExecutionSettingsRefused,
			projects: map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
				"project-gadgets": storedNoImageProject("acme/gadgets", 41),
				"project-widgets": storedNoImageProject("acme/widgets", 42),
				"project-tools":   refused,
			},
			texts: []string{"project-gadgets", "served only alone", "allowed_paths"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decideStoredExecution(t.Context(), storedDecisionStore(t, tc.projects), storedSwitches{
				executionOn: true, enabled: slices.Sorted(maps.Keys(tc.projects)),
			}, nil)
			if err != nil || got.state != tc.want || len(got.projects) != 0 || len(got.leftOut) != len(tc.projects) {
				t.Fatalf("decision = %+v, %v; want %s with every project left out", got, err, tc.want)
			}
			for _, text := range tc.texts {
				if !strings.Contains(got.detail, text) {
					t.Errorf("card detail %q lacks %q", got.detail, text)
				}
			}
		})
	}
}

// TestDecideStoredExecutionReturnsAContextError: a shutdown mid-read is the
// start's error, not a project left out or a refused instance.
func TestDecideStoredExecutionReturnsAContextError(t *testing.T) {
	t.Parallel()
	st := storedDecisionStore(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-gadgets": storedProject("acme/gadgets", 41, "main"),
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := decideStoredExecution(ctx, st, storedSwitches{
		executionOn: true, enabled: []domain.ProjectID{"project-gadgets"},
	}, nil)
	if !errors.Is(err, context.Canceled) || got.state != "" || len(got.leftOut) != 0 {
		t.Fatalf("decision = %+v, %v; want the context's error", got, err)
	}
}

// TestStoredDriverConfigServesTheDecisionsProjects: the configuration serves
// every project the decision lists, in its order, each with its own
// settings' values.
func TestStoredDriverConfigServesTheDecisionsProjects(t *testing.T) {
	t.Parallel()
	st := storedDecisionStore(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-gadgets": storedProject("acme/gadgets", 41, "main"),
		"project-widgets": storedProject("acme/widgets", 42, "trunk"),
	})
	projects, leftOut, err := loadEnabledProjects(t.Context(), st, []domain.ProjectID{"project-gadgets", "project-widgets"})
	if err != nil || len(leftOut) != 0 || len(projects) != 2 {
		t.Fatalf("loaded %+v, left out %+v, %v", projects, leftOut, err)
	}
	cfg, err := storedDriverConfig(projects, RunLaunch{})
	if err != nil {
		t.Fatal(err)
	}
	want := []ServedProject{
		{
			ProjectID: "project-gadgets", Repo: "acme/gadgets", RepositoryID: 41, BaseRef: "main",
			AgentImage:        domain.ImageRef("registry.local/agent-41@" + storedTestDigest),
			SettingsRevisions: &domain.SettingsRevisions{Instance: 8, Project: 4},
		},
		{
			ProjectID: "project-widgets", Repo: "acme/widgets", RepositoryID: 42, BaseRef: "trunk",
			AgentImage:        domain.ImageRef("registry.local/agent-42@" + storedTestDigest),
			SettingsRevisions: &domain.SettingsRevisions{Instance: 8, Project: 4},
		},
	}
	if got := cfg.served(); !reflect.DeepEqual(got, want) {
		t.Fatalf("serves %+v, want %+v", got, want)
	}
	if err := cfg.validateServed(); err != nil {
		t.Fatalf("the decision's projects do not validate: %v", err)
	}
}

func TestStoredDriverConfigBindsTheJudgmentDigestAndNamesABadPin(t *testing.T) {
	t.Parallel()
	pinned, _ := judgmentFixture(t)
	judgment := domain.JudgmentSettings{
		ClaudeBin: pinned.CLI.Binary, ClaudeSHA256: pinned.CLI.SHA256,
		PublicationAuthorPrompt: pinned.PublicationAuthorPrompt,
	}
	_, want, err := ComposeJudgments(JudgmentConfig{CLI: pinned.CLI, PublicationAuthorPrompt: pinned.PublicationAuthorPrompt})
	if err != nil || want == "" {
		t.Fatalf("fixture judgment configuration: digest %q, err %v", want, err)
	}
	cfg, err := storedDriverConfig([]RunSettings{{Instance: domain.InstanceSettings{Judgment: &judgment}}}, RunLaunch{})
	if err != nil || cfg.Judgments.ExpectedDigest != want {
		t.Errorf("stored judgment section: digest %q, err %v; want the composed digest %q", cfg.Judgments.ExpectedDigest, err, want)
	}
	unpinned := judgment
	unpinned.ClaudeSHA256 = ""
	var named *HostCheckError
	if _, err := storedDriverConfig([]RunSettings{{Instance: domain.InstanceSettings{Judgment: &unpinned}}}, RunLaunch{}); !errors.As(err, &named) || named.Check != "judgment_configuration" {
		t.Errorf("unpinned judgment section: err %v, want the judgment_configuration check", err)
	}
}

func TestManualInitiatorLookupHandsEachCallerItsOwnPolicyKeys(t *testing.T) {
	t.Parallel()
	lookup := ManualInitiatorLookup(map[domain.ProjectID]engine.ManualInitiator{
		"project-a": {PolicyKeys: []domain.PolicyKey{{Key: "paths", Value: "daemon/**"}}},
	})
	first, _ := lookup("project-a")
	first.PolicyKeys[0].Value = "**"
	if again, ok := lookup("project-a"); !ok || again.PolicyKeys[0].Value != "daemon/**" {
		t.Fatalf("after a caller edited its keys: %+v, want the configured value", again.PolicyKeys)
	}
}
