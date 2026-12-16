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
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
)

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

func TestDecideStoredExecutionStopsAtTheFirstThatApplies(t *testing.T) {
	t.Parallel()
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
		got, err := decideStoredExecution(t.Context(), on, tc.switches, StoredExecution{CompositionFailure: tc.failure})
		if err != nil || got.state != tc.want || got.detail != tc.detail || len(got.projects) != 0 {
			t.Errorf("%s: %+v, %v; want %q (%q)", tc.name, got, err, tc.want, tc.detail)
		}
	}
}

const storedTestDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func storedProject(repo string, id int64, baseRef string) map[domain.ProjectSettingsSection]string {
	return map[domain.ProjectSettingsSection]string{
		domain.ProjectSectionRepository:     fmt.Sprintf(`{"repo":%q,"repository_id":%d,"base_ref":%q}`, repo, id, baseRef),
		domain.ProjectSectionAllowedPaths:   `["src/**"]`,
		domain.ProjectSectionApprovedRecipe: `"` + storedTestDigest + `"`,
		domain.ProjectSectionAgentImage:     fmt.Sprintf(`"registry.local/agent-%d@%s"`, id, storedTestDigest),
	}
}

func storedInstance() map[domain.InstanceSettingsSection]string {
	return map[domain.InstanceSettingsSection]string{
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
}

func storedDecisionStore(
	t *testing.T, projects map[domain.ProjectID]map[domain.ProjectSettingsSection]string,
) *store.Store {
	t.Helper()
	ctx := t.Context()
	instance := storedInstance()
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

func TestStoredSwitchesApproveEachProjectsRetainedRecipes(t *testing.T) {
	t.Parallel()
	retained := domain.Digest("sha256:" + strings.Repeat("d", 64))
	got := storedSwitches{recipes: map[domain.Digest]bool{}}
	got.add(domain.ProjectSettingsRecord{ProjectID: "project-widgets", Sections: []domain.ProjectSettingsRevision{
		{ProjectID: "project-widgets", Section: domain.ProjectSectionApprovedRecipe, Value: json.RawMessage(`"` + storedTestDigest + `"`)},
		{ProjectID: "project-widgets", Section: domain.ProjectSectionRetainedRecipes, Value: json.RawMessage(`["` + string(retained) + `"]`)},
	}}, slog.New(slog.DiscardHandler))
	want := map[domain.Digest]bool{storedTestDigest: true, retained: true}
	if !maps.Equal(got.recipes, want) {
		t.Errorf("recipes %v, want the approved and the retained digest", got.recipes)
	}
}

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
	noImageSameRepo := storedNoImageProject("acme/gadgets", 41)
	for _, tc := range []struct {
		name    string
		second  map[domain.ProjectSettingsSection]string
		bind    bool
		refused bool
		want    []domain.ProjectID
		texts   []string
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
			name: "no agent image on another repository", second: noImage,
			want: []domain.ProjectID{first, second},
		},
		{
			name: "same repository with and without image", second: noImageSameRepo,
			want: []domain.ProjectID{first}, texts: []string{"both with and without an agent image", "project-widgets"},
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
			got, err := decideStoredExecution(t.Context(), st, switches, StoredExecution{})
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

func storedNoImageProject(repo string, id int64) map[domain.ProjectSettingsSection]string {
	sections := storedProject(repo, id, "main")
	delete(sections, domain.ProjectSectionAgentImage)
	sections[domain.ProjectSectionRecipeBinding] = fmt.Sprintf(
		`{"repository":%q,"repository_id":%d,"commit_sha":%q,"recipe_digest":%q}`,
		repo, id, strings.Repeat("c", 40), storedTestDigest)
	return sections
}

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
			}, StoredExecution{})
			if err != nil || got.state != "" || len(got.projects) != 1 || got.projects[0].ProjectID != "project-gadgets" ||
				got.projects[0].Project.RecipeBinding == nil || len(got.leftOut) != len(projects)-1 {
				t.Fatalf("decision = %+v, %v; want the no-image project served", got, err)
			}
		})
	}
}

func TestDecideStoredExecutionServesMultipleNoImageAndImageProjects(t *testing.T) {
	t.Parallel()
	projects := map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-gadgets": storedNoImageProject("acme/gadgets", 41),
		"project-tools":   storedNoImageProject("acme/tools", 43),
		"project-widgets": storedProject("acme/widgets", 42, "main"),
	}
	got, err := decideStoredExecution(t.Context(), storedDecisionStore(t, projects), storedSwitches{
		executionOn: true, enabled: slices.Sorted(maps.Keys(projects)),
	}, StoredExecution{})
	if err != nil || got.state != "" || len(got.leftOut) != 0 || len(got.projects) != 3 {
		t.Fatalf("decision = %+v, %v; want all three projects served", got, err)
	}
	var ids []domain.ProjectID
	for _, p := range got.projects {
		ids = append(ids, p.ProjectID)
	}
	want := []domain.ProjectID{"project-gadgets", "project-tools", "project-widgets"}
	if !slices.Equal(ids, want) {
		t.Fatalf("served %v, want %v", ids, want)
	}
}

func TestDecideStoredExecutionStopsWhenNoProjectCanRun(t *testing.T) {
	t.Parallel()
	refusedA := storedProject("acme/tools", 43, "main")
	delete(refusedA, domain.ProjectSectionAllowedPaths)
	refusedB := storedNoImageProject("acme/gadgets", 41)
	delete(refusedB, domain.ProjectSectionAllowedPaths)
	got, err := decideStoredExecution(t.Context(), storedDecisionStore(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-gadgets": refusedB,
		"project-tools":   refusedA,
	}), storedSwitches{
		executionOn: true, enabled: []domain.ProjectID{"project-gadgets", "project-tools"},
	}, StoredExecution{})
	if err != nil || got.state != ExecutionSettingsRefused || len(got.projects) != 0 || len(got.leftOut) != 2 {
		t.Fatalf("decision = %+v, %v; want ExecutionSettingsRefused with every project left out", got, err)
	}
	for _, text := range []string{"project-gadgets", "project-tools", "allowed_paths"} {
		if !strings.Contains(got.detail, text) {
			t.Errorf("card detail %q lacks %q", got.detail, text)
		}
	}
}

func TestDecideStoredExecutionReturnsAContextError(t *testing.T) {
	t.Parallel()
	st := storedDecisionStore(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-gadgets": storedProject("acme/gadgets", 41, "main"),
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := decideStoredExecution(ctx, st, storedSwitches{
		executionOn: true, enabled: []domain.ProjectID{"project-gadgets"},
	}, StoredExecution{})
	if !errors.Is(err, context.Canceled) || got.state != "" || len(got.leftOut) != 0 {
		t.Fatalf("decision = %+v, %v; want the context's error", got, err)
	}
}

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

type noopControlSocket struct{}

func (noopControlSocket) Serve() error { return nil }
func (noopControlSocket) Close() error { return nil }
func (noopControlSocket) Configure(string, func(context.Context, domain.DeviceScope) (string, domain.PairingCode, error)) {
}
func (noopControlSocket) RegisterStartRoutes(StartRouteInputs) {}
func (noopControlSocket) RegisterRoutes(ControlRouteInputs)    {}
func (noopControlSocket) Publish() error                       { return nil }

func openStoredStartDB(t *testing.T, instance map[domain.InstanceSettingsSection]string, projects map[domain.ProjectID]map[domain.ProjectSettingsSection]string) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st, _, err := topicstore.Open(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		for _, section := range domain.AllInstanceSettingsSections {
			raw, ok := instance[section]
			if !ok {
				continue
			}
			if _, err := tx.AppendInstanceSettingsRevision(t.Context(), domain.InstanceSettingsInput{
				Section: section, Value: json.RawMessage(raw), SetBy: "cli:test",
			}, now); err != nil {
				return err
			}
		}
		for _, id := range slices.Sorted(maps.Keys(projects)) {
			for _, section := range domain.AllProjectSettingsSections {
				raw, ok := projects[id][section]
				if !ok {
					continue
				}
				if _, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
					ProjectID: id, Section: section, Value: json.RawMessage(raw), SetBy: "cli:test",
				}, now); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return dbPath
}

func TestStartStoredExecutionUnderHeldAuthorityLock(t *testing.T) {
	t.Parallel()
	openControl := func(string, string) (ControlSocket, error) { return noopControlSocket{}, nil }
	baseOptions := func(t *testing.T, dbPath string, auth AppAuthority) StartOptions {
		t.Helper()
		return StartOptions{
			DBPath: dbPath, StateDir: filepath.Dir(dbPath), ListenAddr: "127.0.0.1:0",
			DoctorInterval: time.Second, ReconcileInterval: time.Second, ReconcileIdleInterval: time.Second,
			AppAuthority:    auth,
			StoredExecution: &StoredExecution{Launch: RunLaunch{StateDir: filepath.Dir(dbPath)}},
			OpenControl:     openControl,
			StartSeams:      StartSeams{Now: time.Now, Build: domain.Digest("sha256:" + strings.Repeat("b", 64))},
		}
	}

	t.Run("refuses both lock and prod gate", func(t *testing.T) {
		t.Parallel()
		stateDir, leaseRoot := gateDirs(t)
		lock, err := publish.AcquireAuthorityWriterLock(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Close() }()
		dbPath := openStoredStartDB(t, nil, nil)
		_, err = Start(t.Context(), nil, baseOptions(t, dbPath, AppAuthority{
			Lock: lock, Prod: &ProdAuthorityGate{LeaseRoot: leaseRoot},
		}))
		if err == nil || !strings.Contains(err.Error(), "exclusive") {
			t.Fatalf("both lock and prod: err = %v, want exclusive refusal", err)
		}
	})

	t.Run("refuses neither lock nor prod gate", func(t *testing.T) {
		t.Parallel()
		dbPath := openStoredStartDB(t, nil, nil)
		_, err := Start(t.Context(), nil, baseOptions(t, dbPath, AppAuthority{}))
		if err == nil || !strings.Contains(err.Error(), "App authority") {
			t.Fatalf("neither lock nor prod: err = %v, want App authority refusal", err)
		}
	})

	for _, tc := range []struct {
		name     string
		instance map[domain.InstanceSettingsSection]string
		wantCode string
	}{
		{name: "execution switch off", instance: map[domain.InstanceSettingsSection]string{
			domain.InstanceSectionExecution: `{"enabled":false}`,
		}, wantCode: ExecutionNotConfiguredCode},
		{name: "refused settings", instance: map[domain.InstanceSettingsSection]string{
			domain.InstanceSectionExecution: `{"enabled":true}`,
		}, wantCode: string(ExecutionSettingsRefused)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateDir, _ := gateDirs(t)
			lock, err := publish.AcquireAuthorityWriterLock(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			dbPath := openStoredStartDB(t, tc.instance, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
				"project-widgets": {domain.ProjectSectionEnabled: `{"enabled":true}`},
			})
			d, err := Start(t.Context(), nil, baseOptions(t, dbPath, AppAuthority{Lock: lock}))
			if err != nil {
				_ = lock.Close()
				t.Fatalf("Start: %v", err)
			}
			if d.Workflow != nil {
				_ = d.Close()
				t.Fatal("composed a driver when settings should serve driverless")
			}
			if _, err := publish.AcquireAuthorityWriterLock(stateDir); !errors.Is(err, publish.ErrAuthorityWriterLockHeld) {
				_ = d.Close()
				t.Fatalf("held lock was released while daemon still serves: %v", err)
			}
			var codes []string
			if err := d.Store.Read(t.Context(), func(tx *store.ReadTx) error {
				items, err := tx.ListOpenAttentionItems(t.Context(), domain.AttentionSystemHealth)
				if err != nil {
					return err
				}
				for _, item := range items {
					if item.HealthDiagnostic != nil {
						codes = append(codes, item.HealthDiagnostic.Code)
					}
				}
				return nil
			}); err != nil {
				_ = d.Close()
				t.Fatal(err)
			}
			if !slices.Contains(codes, tc.wantCode) {
				_ = d.Close()
				t.Fatalf("open cards %v lack %s", codes, tc.wantCode)
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			requireLockFree(t, stateDir)
		})
	}

	t.Run("composes from stored settings and leaves caller lock held on composition failure", func(t *testing.T) {
		t.Parallel()
		stateDir, _ := gateDirs(t)
		lock, err := publish.AcquireAuthorityWriterLock(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Close() }()
		instance := storedInstance()
		instance[domain.InstanceSectionExecution] = `{"enabled":true}`
		instance[domain.InstanceSectionHostTools] = `{"container":"/nonexistent/freeside-test/container"}`
		project := storedProject("acme/widgets", 42, "main")
		project[domain.ProjectSectionEnabled] = `{"enabled":true}`
		dbPath := openStoredStartDB(t, instance, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
			"project-widgets": project,
		})
		_, err = Start(t.Context(), nil, baseOptions(t, dbPath, AppAuthority{Lock: lock}))
		var comp *StoredCompositionError
		if !errors.As(err, &comp) || !strings.Contains(err.Error(), "host_tools.container") {
			t.Fatalf("Start with held lock and valid settings: err = %v, want StoredCompositionError for host_tools.container", err)
		}
		if _, err := publish.AcquireAuthorityWriterLock(stateDir); !errors.Is(err, publish.ErrAuthorityWriterLockHeld) {
			t.Fatalf("caller lock was released on composition failure: %v", err)
		}
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}
		requireLockFree(t, stateDir)
	})
}
