package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const settingsTestContainer = "/usr/local/bin/container"

func runSettings(t *testing.T, ctx context.Context, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := runSettingsCommand(ctx, args, &stdout, &stderr)
	return stdout.String(), err
}

func settingsTestSetBy(t *testing.T) string {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return "cli:" + account.Username
}

func exerciseSettingsSetAndShow(t *testing.T, ctx context.Context, dbPath string) {
	t.Helper()
	setBy := settingsTestSetBy(t)
	out, err := runSettings(t, ctx, "set", "-db", dbPath, "-section", "host_tools",
		"-value", `{"container":"`+settingsTestContainer+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	var set struct {
		Revision    domain.InstanceSettingsRevision `json:"revision"`
		TakesEffect string                          `json:"takes_effect"`
	}
	if err := json.Unmarshal([]byte(out), &set); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if set.Revision.Revision != 1 || set.Revision.SetBy != setBy || set.TakesEffect != settingsTakeEffect {
		t.Fatalf("set result %+v", set)
	}
	out, err = runSettings(t, ctx, "set", "-db", dbPath, "-project", "project-widgets",
		"-section", "allowed_paths", "-value", `["src/**"]`)
	if err != nil {
		t.Fatal(err)
	}
	var pathsSet settingsSetResult
	if err := json.Unmarshal([]byte(out), &pathsSet); err != nil || pathsSet.TakesEffect != nextGateTakeEffect {
		t.Fatalf("allowed_paths set result %q (%v), want it to apply %s", out, err, nextGateTakeEffect)
	}

	out, err = runSettings(t, ctx, "show", "-db", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var instance domain.InstanceSettingsRecord
	if err := json.Unmarshal([]byte(out), &instance); err != nil {
		t.Fatal(err)
	}
	if instance.Revision != 1 || len(instance.Sections) != 1 || instance.Sections[0].SetBy != setBy {
		t.Fatalf("instance record %+v", instance)
	}
	var hostTools domain.HostToolsSettings
	if err := json.Unmarshal(instance.Sections[0].Value, &hostTools); err != nil || hostTools.Container != settingsTestContainer {
		t.Fatalf("host_tools value %s (%v)", instance.Sections[0].Value, err)
	}
	out, err = runSettings(t, ctx, "show", "-db", dbPath, "-project", "project-widgets")
	if err != nil {
		t.Fatal(err)
	}
	var project domain.ProjectSettingsRecord
	if err := json.Unmarshal([]byte(out), &project); err != nil {
		t.Fatal(err)
	}
	if project.ProjectID != "project-widgets" || project.Revision != 1 || project.Sections[0].SetBy != setBy {
		t.Fatalf("project record %+v", project)
	}

	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"relative container tool": {
			[]string{"-section", "host_tools", "-value", `{"container":"container"}`},
			"host_tools.container",
		},
		"match-everything allowlist": {[]string{
			"-project", "project-widgets", "-section", "allowed_paths",
			"-value", `["**"]`,
		}, "allowed_paths"},
		"required section cleared": {[]string{"-section", "host_tools", "-clear"}, "host_tools"},
		"unknown section":          {[]string{"-section", "listen", "-value", `"x"`}, "listen"},
		"execution pause set": {
			[]string{"-section", "execution_pause", "-value", `{"state":"requested"}`},
			"freesided execution pause",
		},
		"execution pause cleared": {[]string{"-section", "execution_pause", "-clear"}, "freesided execution resume"},
	} {
		if _, err := runSettings(t, ctx, append([]string{"set", "-db", dbPath}, tc.args...)...); err == nil ||
			!strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want it to name %q", name, err, tc.want)
		}
	}
	if _, err := runSettings(t, ctx, "set", "-db", dbPath, "-section", "manual_submission_config",
		"-value", `"/config/manual.json"`); err != nil {
		t.Fatal(err)
	}
	if _, err := runSettings(t, ctx, "set", "-db", dbPath, "-section", "manual_submission_config", "-clear"); err != nil {
		t.Fatalf("clearing an optional section: %v", err)
	}

	out, err = runSettings(t, ctx, "set", "-db", dbPath, "-section", "execution", "-value", `{"enabled":true}`)
	if err != nil {
		t.Fatal(err)
	}
	var switchSet settingsSetResult
	if err := json.Unmarshal([]byte(out), &switchSet); err != nil || switchSet.TakesEffect != settingsTakeEffect {
		t.Fatalf("execution set result %q (%v), want it to apply %s", out, err, settingsTakeEffect)
	}
	if _, err := runSettings(t, ctx, "set", "-db", dbPath, "-project", "project-widgets",
		"-section", "enabled", "-value", `{"enabled":true}`); err != nil {
		t.Fatal(err)
	}
	if out, err = runSettings(t, ctx, "show", "-db", dbPath); err != nil {
		t.Fatal(err)
	}
	instance = domain.InstanceSettingsRecord{}
	if err := json.Unmarshal([]byte(out), &instance); err != nil {
		t.Fatal(err)
	}
	if on, err := instance.ExecutionEnabled(); err != nil || !on {
		t.Fatalf("instance record %+v: execution on %t (%v), want on", instance, on, err)
	}
	if out, err = runSettings(t, ctx, "show", "-db", dbPath, "-project", "project-widgets"); err != nil {
		t.Fatal(err)
	}
	project = domain.ProjectSettingsRecord{}
	if err := json.Unmarshal([]byte(out), &project); err != nil {
		t.Fatal(err)
	}
	if on, err := project.Enabled(); err != nil || !on {
		t.Fatalf("project record %+v: enabled %t (%v), want enabled", project, on, err)
	}
}

func TestProjectSectionTakesEffect(t *testing.T) {
	t.Parallel()
	for section, want := range map[domain.ProjectSettingsSection]string{
		domain.ProjectSectionAllowedPaths:   nextGateTakeEffect,
		domain.ProjectSectionRepository:     repositoryTakeEffect,
		domain.ProjectSectionApprovedRecipe: recipeTakeEffect,
		domain.ProjectSectionExecutionMode:  nextAdmissionTakeEffect,
		domain.ProjectSectionSimulator:      nextAdmissionTakeEffect,
		domain.ProjectSectionAgentImage:     settingsTakeEffect,
		domain.ProjectSectionEnabled:        enabledTakeEffect,
	} {
		if got := settingsSetTakesEffect("project-widgets", string(section)); got != want {
			t.Errorf("%s takes effect %q, want %q", section, got, want)
		}
	}
}

func TestSettingsSetRefusesTheRetiredCordonedLaunches(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	if _, err := runSettings(t, t.Context(), "set", "-db", dbPath, "-section", "cordoned_launches",
		"-value", `{"max_concurrent":2}`); err == nil || !strings.Contains(err.Error(), "execution-host-count") {
		t.Fatalf("set of cordoned_launches: error %v, want a refusal naming execution-host-count", err)
	}
	st, err := store.Open(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		revisions, err := tx.InstanceSettingsRevisions(t.Context())
		for _, revision := range revisions {
			if revision.Section == domain.InstanceSectionCordonedLaunches {
				t.Errorf("a refused set recorded revision %d", revision.Revision)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := runSettings(t, t.Context(), "set", "-db", dbPath, "-section", "cordoned_launches", "-clear")
	if err != nil {
		t.Fatalf("clear of cordoned_launches: %v", err)
	}
	var cleared settingsSetResult
	if err := json.Unmarshal([]byte(out), &cleared); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if cleared.TakesEffect != retiredTakeEffect {
		t.Fatalf("clear takes effect %q, want %q", cleared.TakesEffect, retiredTakeEffect)
	}
}

func TestSettingsSetImagesAgentBaseRoundTrips(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	image := func(name string) string { return "registry.local/" + name + "@sha256:" + strings.Repeat("a", 64) }
	images := func(agentBase string) string {
		return `{"exporter":"` + image("exporter") + `","review":"` + image("review") + `","agent_base":` + agentBase + `}`
	}
	if _, err := runSettings(t, t.Context(), "set", "-db", dbPath, "-section", "images",
		"-value", images(`"`+image("agent-claude")+`"`)); err != nil {
		t.Fatal(err)
	}
	for _, agentBase := range []string{`"registry.local/agent-claude:latest"`, `""`} {
		if _, err := runSettings(t, t.Context(), "set", "-db", dbPath, "-section", "images",
			"-value", images(agentBase)); err == nil || !strings.Contains(err.Error(), "images.agent_base") {
			t.Errorf("agent_base %s: error %v, want it to name images.agent_base", agentBase, err)
		}
	}
	out, err := runSettings(t, t.Context(), "show", "-db", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var instance domain.InstanceSettingsRecord
	if err := json.Unmarshal([]byte(out), &instance); err != nil {
		t.Fatal(err)
	}
	if instance.Revision != 1 || len(instance.Sections) != 1 {
		t.Fatalf("instance record %+v, want only the one images revision", instance)
	}
	var shown domain.InstanceImageSettings
	if err := json.Unmarshal(instance.Sections[0].Value, &shown); err != nil ||
		shown.AgentBase == nil || string(*shown.AgentBase) != image("agent-claude") {
		t.Fatalf("images value %s (%v), want agent_base %s", instance.Sections[0].Value, err, image("agent-claude"))
	}
}

func TestSettingsSetUncordonedSectionsThroughTheGate(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	ctx := t.Context()
	for section, takesEffect := range map[string]string{
		"simulator": nextAdmissionTakeEffect, "desktop_control": nextAdmissionTakeEffect,
		"slot_verification": nextVerificationTakeEffect,
	} {
		out, err := runSettings(t, ctx, "set", "-db", dbPath, "-project", "project-widgets",
			"-section", section, "-value", `{"enabled":true}`)
		if err != nil {
			t.Fatal(err)
		}
		var set settingsSetResult
		if err := json.Unmarshal([]byte(out), &set); err != nil || set.TakesEffect != takesEffect {
			t.Fatalf("%s set result %q (%v), want it to apply %s", section, out, err, takesEffect)
		}
		if _, err := runSettings(t, ctx, "set", "-db", dbPath, "-project", "project-widgets",
			"-section", section, "-value", `{"enabled":"yes"}`); err == nil || !strings.Contains(err.Error(), section) {
			t.Fatalf("%s set to a string: error %v, want it to name the section", section, err)
		}
	}
	if _, err := runSettings(t, ctx, "set", "-db", dbPath, "-project", "project-widgets",
		"-section", "simulator", "-clear"); err != nil {
		t.Fatalf("clearing simulator: %v", err)
	}
	out, err := runSettings(t, ctx, "show", "-db", dbPath, "-project", "project-widgets")
	if err != nil {
		t.Fatal(err)
	}
	var project domain.ProjectSettingsRecord
	if err := json.Unmarshal([]byte(out), &project); err != nil {
		t.Fatal(err)
	}
	sections := map[domain.ProjectSettingsSection]domain.EnabledSettings{}
	for _, revision := range project.Sections {
		var value domain.EnabledSettings
		if json.Unmarshal(revision.Value, &value) == nil {
			sections[revision.Section] = value
		}
	}
	if _, set := sections[domain.ProjectSectionSimulator]; set || !sections[domain.ProjectSectionDesktopControl].Enabled {
		t.Fatalf("project sections %+v, want simulator cleared and desktop_control on", sections)
	}
}

func TestSettingsSetImageBuildsAppliesAtTheNextStart(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	out, err := runSettings(t, t.Context(), "set", "-db", dbPath, "-section", "image_builds",
		"-value", `{"max_concurrent":2}`)
	if err != nil {
		t.Fatal(err)
	}
	var set settingsSetResult
	if err := json.Unmarshal([]byte(out), &set); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if set.TakesEffect != retiredTakeEffect {
		t.Fatalf("takes effect %q, want %q", set.TakesEffect, retiredTakeEffect)
	}
}

func TestSettingsSetAndShowTheCordonSections(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	cordonValue := `{"agent_cli":"/opt/claude","agent_cli_sha256":"` + strings.Repeat("c", 64) +
		`","projects":"/Users/run/projects","protected_roots":["/Users/owner/.freeside-deputy"]}`
	for section, value := range map[string]string{
		"cordon": cordonValue, "execution_host_launcher": `{"socket":"/var/run/freeside/launcher.sock"}`,
	} {
		out, err := runSettings(t, t.Context(), "set", "-db", dbPath, "-section", section, "-value", value)
		if err != nil {
			t.Fatalf("set %s: %v", section, err)
		}
		var set settingsSetResult
		if err := json.Unmarshal([]byte(out), &set); err != nil || set.TakesEffect != settingsTakeEffect {
			t.Fatalf("%s set result %q (%v), want it to apply %s", section, out, err, settingsTakeEffect)
		}
	}
	out, err := runSettings(t, t.Context(), "show", "-db", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var instance domain.InstanceSettingsRecord
	if err := json.Unmarshal([]byte(out), &instance); err != nil {
		t.Fatal(err)
	}
	var settings domain.InstanceSettings
	for _, revision := range instance.Sections {
		decoded, _, err := domain.DecodeInstanceSection(revision.Section, revision.Value)
		if err != nil {
			t.Fatal(err)
		}
		switch revision.Section {
		case domain.InstanceSectionCordon:
			settings.Cordon = decoded.Cordon
		case domain.InstanceSectionExecutionHostLauncher:
			settings.ExecutionHostLauncher = decoded.ExecutionHostLauncher
		default:
			t.Fatalf("show listed section %s, which no set wrote", revision.Section)
		}
	}
	if settings.Cordon == nil || settings.Cordon.AgentCLI != "/opt/claude" ||
		!slices.Equal(settings.Cordon.ProtectedRoots, []string{"/Users/owner/.freeside-deputy"}) ||
		settings.ExecutionHostLauncher == nil || settings.ExecutionHostLauncher.Socket != "/var/run/freeside/launcher.sock" {
		t.Fatalf("shown cordon %+v and launcher %+v", settings.Cordon, settings.ExecutionHostLauncher)
	}
	if _, err := runSettings(t, t.Context(), "set", "-db", dbPath, "-section", "cordon",
		"-value", strings.Replace(cordonValue, `"/opt/claude"`, `"claude"`, 1)); err == nil ||
		!strings.Contains(err.Error(), "cordon.agent_cli must be an absolute path") {
		t.Fatalf("malformed cordon set: error %v, want a refusal naming cordon.agent_cli", err)
	}
}

func TestSettingsSetAndShowWithTheDaemonStopped(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	exerciseSettingsSetAndShow(t, t.Context(), dbPath)
}

func TestSettingsSetAndShowUseTheRunningDaemonStore(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral, DBPath: dbPath, ListenAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.WithValue(t.Context(), directStoreOpenerKey{}, directStoreOpener(
		func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
			return nil, errors.New("unexpected direct store open")
		}))
	exerciseSettingsSetAndShow(t, ctx, dbPath)
	if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		record, err := tx.InstanceSettingsRecord(t.Context())
		if err == nil && record.Revision != 4 {
			t.Errorf("running daemon store instance revision = %d, want 4", record.Revision)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func bindImportedRecipe(t *testing.T, dbPath string, recipe domain.Digest) *domain.RecipeBinding {
	t.Helper()
	binding := &domain.RecipeBinding{
		Repository: "acme/widgets", RepositoryID: 42, CommitSHA: strings.Repeat("c", 40), RecipeDigest: recipe,
	}
	value, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runSettings(t, t.Context(), "set", "-db", dbPath, "-project", "project-widgets",
		"-section", "recipe_binding", "-value", string(value)); err != nil {
		t.Fatal(err)
	}
	return binding
}

func importedProjectRecord(t *testing.T, dbPath string) domain.ProjectSettingsRecord {
	t.Helper()
	out, err := runSettings(t, t.Context(), "show", "-db", dbPath, "-project", "project-widgets")
	if err != nil {
		t.Fatal(err)
	}
	var record domain.ProjectSettingsRecord
	if err := json.Unmarshal([]byte(out), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestSettingsImportStoresNoAgentImage(t *testing.T) {
	t.Parallel()
	for name, agent := range map[string]any{
		"absent": nil,
		"pinned": "registry.local/agent@sha256:" + strings.Repeat("a", 64),
		"empty":  "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dbPath := filepath.Join(t.TempDir(), "freeside.db")
			seedTemplateStore(t, dbPath)
			file := deputySettingsFixture(t)
			if agent != nil {
				file["images"].(map[string]any)["agent"] = agent
			}
			settingsPath, _ := writeDeputySettings(t, file, 0o600)
			out, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", settingsPath,
				"-container-bin", settingsTestContainer)
			if err != nil {
				t.Fatal(err)
			}
			var result settingsImportResult
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatal(err)
			}
			if listed := slices.Contains(result.NotImported, "images.agent"); listed != (agent != nil) {
				t.Fatalf("not_imported = %v, with images.agent = %v in the file", result.NotImported, agent)
			}
			if image, stored, err := importedProjectRecord(t, dbPath).AgentImage(); err != nil || stored {
				t.Fatalf("stored agent_image = %q, %t, %v; want none", image, stored, err)
			}
		})
	}
}

func TestDaemonDoesNotLoadAnImportedProjectWithNoRecipeSource(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	settingsPath, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	if _, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", settingsPath,
		"-container-bin", settingsTestContainer); err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t, dbPath, store.Options{})
	if _, err := daemoncompose.LoadRunSettings(t.Context(), st, "project-widgets"); !errors.Is(err, domain.ErrSettingsSectionMissing) {
		t.Fatalf("load of a project with no recipe source: error %v, want %v", err, domain.ErrSettingsSectionMissing)
	}
}

func TestSettingsImportUpdateKeepsTheRecipeBindingOrWritesNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit func(map[string]any)
		want string
	}{
		"agreeing file": {func(s map[string]any) {
			s["repository"].(map[string]any)["hand_back_label"] = "needs-rework"
		}, ""},
		"file that still has an image": {func(s map[string]any) {
			s["repository"].(map[string]any)["hand_back_label"] = "needs-rework"
			s["images"].(map[string]any)["agent"] = "registry.local/agent@sha256:" + strings.Repeat("a", 64)
		}, ""},
		"different repository": {func(s map[string]any) {
			s["repository"].(map[string]any)["repo"] = "acme/gadgets"
		}, "recipe_binding names repository acme/widgets (42)"},
		"different recipe": {func(s map[string]any) {
			s["approved_recipe"] = "sha256:" + strings.Repeat("e", 64)
		}, "recipe_binding binds recipe"},
		"ward mode": {func(s map[string]any) {
			s["repository"].(map[string]any)["execution_mode"] = "ward"
		}, domain.ErrWardModeWithoutProjectImage.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dbPath := filepath.Join(t.TempDir(), "freeside.db")
			seedTemplateStore(t, dbPath)
			first := deputySettingsFixture(t)
			settingsPath, _ := writeDeputySettings(t, first, 0o600)
			if _, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", settingsPath,
				"-container-bin", settingsTestContainer); err != nil {
				t.Fatal(err)
			}
			binding := bindImportedRecipe(t, dbPath, domain.Digest(first["approved_recipe"].(string)))
			before := importedProjectRecord(t, dbPath)
			instanceBefore, err := runSettings(t, t.Context(), "show", "-db", dbPath)
			if err != nil {
				t.Fatal(err)
			}

			second := deputySettingsFixture(t)
			second["agent_tree"].(map[string]any)["commit"] = strings.Repeat("e", 40)
			tc.edit(second)
			updatePath, _ := writeDeputySettings(t, second, 0o600)
			_, err = runSettings(t, t.Context(), "import", "-update", "-db", dbPath, "-settings", updatePath,
				"-container-bin", settingsTestContainer)
			after := importedProjectRecord(t, dbPath)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("update error %v, want one containing %q", err, tc.want)
				}
				instanceAfter, showErr := runSettings(t, t.Context(), "show", "-db", dbPath)
				if showErr != nil {
					t.Fatal(showErr)
				}
				if !reflect.DeepEqual(after, before) || instanceAfter != instanceBefore {
					t.Fatalf("a refused update changed the store:\n%+v\n%+v", before, after)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			stored, err := after.RecipeBinding()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored, binding) || after.Revision != before.Revision+1 {
				t.Fatalf("after the update: binding %+v at revision %d, want %+v at %d",
					stored, after.Revision, binding, before.Revision+1)
			}
		})
	}
}

func TestSettingsImportYieldsTheFileSettings(t *testing.T) {
	t.Parallel()
	for name, fixture := range map[string]func(*testing.T) map[string]any{
		"fixture":      deputySettingsFixture,
		"every option": deputySettingsFixtureWithEveryOption,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dbPath := filepath.Join(t.TempDir(), "freeside.db")
			seedTemplateStore(t, dbPath)
			settingsPath, _ := writeDeputySettings(t, fixture(t), 0o600)
			out, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", settingsPath,
				"-container-bin", settingsTestContainer)
			if err != nil {
				t.Fatal(err)
			}
			var result settingsImportResult
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatal(err)
			}
			if result.Project != "project-widgets" || result.InstanceRevision == 0 || result.ProjectRevision == 0 ||
				!slices.Contains(result.NotImported, "listen") || !slices.Contains(result.NotImported, "writers") {
				t.Fatalf("import result %+v", result)
			}
			if result.TakesEffect.Instance != settingsTakeEffect || !slices.Contains(result.TakesEffect.Project,
				settingsSectionEffect{Section: domain.ProjectSectionAllowedPaths, TakesEffect: nextGateTakeEffect}) {
				t.Fatalf("import takes effect %+v", result.TakesEffect)
			}

			loaded, err := loadDeputySettings(settingsPath)
			if err != nil {
				t.Fatal(err)
			}
			want := loaded.runSettings(settingsTestContainer)
			want.Project.RecipeBinding = bindImportedRecipe(t, dbPath, loaded.ApprovedRecipe)
			st := storetest.Open(t, dbPath, store.Options{})
			got, err := daemoncompose.LoadRunSettings(t.Context(), st, "project-widgets")
			if err != nil {
				t.Fatal(err)
			}
			if got.InstanceRevision != result.InstanceRevision || got.ProjectRevision != result.ProjectRevision+1 {
				t.Fatalf("loaded revisions %d and %d, import wrote %d and %d before the binding",
					got.InstanceRevision, got.ProjectRevision, result.InstanceRevision, result.ProjectRevision)
			}
			if got.Instance.Execution != nil || got.Project.Enabled != nil ||
				got.Project.Simulator != nil || got.Project.DesktopControl != nil {
				t.Fatalf("import set a switch: execution %+v, enabled %+v, simulator %+v, desktop_control %+v",
					got.Instance.Execution, got.Project.Enabled, got.Project.Simulator, got.Project.DesktopControl)
			}
			fileBase := fixture(t)["images"].(map[string]any)["agent_base"]
			var gotBase any
			if agentBase := got.Instance.Images.AgentBase; agentBase != nil {
				gotBase = string(*agentBase)
			}
			if gotBase != fileBase {
				t.Fatalf("images.agent_base = %v, want %v (nil is unset)", gotBase, fileBase)
			}
			got.InstanceRevision, got.ProjectRevision = 0, 0
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("loaded settings\n%+v\nfile settings\n%+v", got, want)
			}
			launch := daemoncompose.RunLaunch{StateDir: "/rig/daemon"}
			if !reflect.DeepEqual(daemoncompose.NewClaudeDriverConfig(got, launch),
				daemoncompose.NewClaudeDriverConfig(want, launch)) {
				t.Fatal("the loaded and file settings compose different driver configurations")
			}

			if _, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", settingsPath,
				"-container-bin", settingsTestContainer); err == nil || !strings.Contains(err.Error(), "already have revision") {
				t.Fatalf("second import error %v", err)
			}
		})
	}
}

func TestSettingsImportRefusesAProjectAlreadySet(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	if _, err := runSettings(t, t.Context(), "set", "-db", dbPath, "-project", "project-widgets",
		"-section", "allowed_paths", "-value", `["src/**"]`); err != nil {
		t.Fatal(err)
	}
	settingsPath, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	if _, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", settingsPath,
		"-container-bin", settingsTestContainer); err == nil || !strings.Contains(err.Error(), `project "project-widgets"`) {
		t.Fatalf("import error %v", err)
	}
	out, err := runSettings(t, t.Context(), "show", "-db", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var instance domain.InstanceSettingsRecord
	if err := json.Unmarshal([]byte(out), &instance); err != nil {
		t.Fatal(err)
	}
	if instance.Revision != 0 {
		t.Fatalf("refused import wrote instance revision %d", instance.Revision)
	}
}

func TestSettingsImportAcceptsAStoreOnlyEverPausedCappedOrSwitched(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	st, err := store.Open(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		for _, input := range []domain.InstanceSettingsInput{
			{Section: domain.InstanceSectionExecutionPause, Value: json.RawMessage(`{"state":"requested"}`)},
			{Section: domain.InstanceSectionExecutionPause},
			{Section: domain.InstanceSectionCordonedLaunches, Value: json.RawMessage(`{"max_concurrent":2}`)},
			{Section: domain.InstanceSectionExecution, Value: json.RawMessage(`{"enabled":false}`)},
			{Section: domain.InstanceSectionImageBuilds, Value: json.RawMessage(`{"max_concurrent":2}`)},
		} {
			input.SetBy = "cli:operator"
			if _, err := tx.AppendInstanceSettingsRevision(t.Context(), input, time.Now().UTC()); err != nil {
				return err
			}
		}
		_, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
			ProjectID: "project-widgets", Section: domain.ProjectSectionEnabled,
			Value: json.RawMessage(`{"enabled":true}`), SetBy: "cli:operator",
		}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	settingsPath, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	out, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", settingsPath,
		"-container-bin", settingsTestContainer)
	if err != nil {
		t.Fatalf("import into a store only ever paused, capped, or switched: %v", err)
	}
	var result settingsImportResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.InstanceRevision <= 5 || result.ProjectRevision <= 1 {
		t.Fatalf("import result %+v, want revisions after the five instance and one project revision", result)
	}
	bindImportedRecipe(t, dbPath, domain.Digest("sha256:"+strings.Repeat("b", 64)))
	st = storetest.Open(t, dbPath, store.Options{})
	loaded, err := daemoncompose.LoadRunSettings(t.Context(), st, "project-widgets")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Instance.Execution == nil || loaded.Instance.Execution.Enabled ||
		loaded.Project.Enabled == nil || !loaded.Project.Enabled.Enabled {
		t.Fatalf("switches after import: execution %+v, enabled %+v; want them as set before it",
			loaded.Instance.Execution, loaded.Project.Enabled)
	}
	if limit := loaded.Instance.ImageBuildLimit(); limit != 2 {
		t.Fatalf("image build limit after import = %d, want 2 as set before it", limit)
	}
}

func TestSettingsImportRefusesARelativeContainerTool(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	settingsPath, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	if _, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", settingsPath,
		"-container-bin", "bin/container"); err == nil || !strings.Contains(err.Error(), "-container-bin") {
		t.Fatalf("import error %v", err)
	}
}

func TestSettingsImportNeedsTheContainerToolOnPath(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	settingsPath, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	t.Setenv("PATH", "")
	if _, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", settingsPath); err == nil ||
		!strings.Contains(err.Error(), "not on PATH") {
		t.Fatalf("import error %v", err)
	}
}

func TestSettingsImportThroughTheRunningDaemon(t *testing.T) {
	toolDir := t.TempDir()
	container := filepath.Join(toolDir, deputyContainerBin)
	execfixture.Write(t, container, []byte("#!/bin/sh\n"), 0o700)
	t.Setenv("PATH", toolDir)
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral, DBPath: dbPath, ListenAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.WithValue(t.Context(), directStoreOpenerKey{}, directStoreOpener(
		func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
			return nil, errors.New("unexpected direct store open")
		}))
	settingsPath, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	if _, err := runSettings(t, ctx, "import", "-db", dbPath, "-settings", settingsPath); err != nil {
		t.Fatal(err)
	}
	bindImportedRecipe(t, dbPath, domain.Digest("sha256:"+strings.Repeat("b", 64)))
	settings, err := daemoncompose.LoadRunSettings(t.Context(), h.Store, "project-widgets")
	if err != nil {
		t.Fatal(err)
	}
	if settings.Instance.HostTools.Container != container {
		t.Fatalf("stored container tool %q, want %q", settings.Instance.HostTools.Container, container)
	}
}

func TestSettingsSetAndImportAdvanceServerRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)

	readRevision := func(path string) int64 {
		t.Helper()
		st, err := store.OpenExisting(ctx, path, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		state, err := st.ServerState(ctx)
		if closeErr := st.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil {
			t.Fatal(err)
		}
		return state.Revision
	}

	before := readRevision(dbPath)
	if _, err := runSettings(t, ctx, "set", "-db", dbPath, "-section", "host_tools",
		"-value", `{"container":"`+settingsTestContainer+`"}`); err != nil {
		t.Fatal(err)
	}
	afterInstance := readRevision(dbPath)
	if afterInstance != before+1 {
		t.Fatalf("revision after instance settings set = %d, want %d", afterInstance, before+1)
	}

	if _, err := runSettings(t, ctx, "set", "-db", dbPath, "-project", "project-widgets",
		"-section", "allowed_paths", "-value", `["src/**"]`); err != nil {
		t.Fatal(err)
	}
	afterProject := readRevision(dbPath)
	if afterProject != afterInstance+1 {
		t.Fatalf("revision after project settings set = %d, want %d", afterProject, afterInstance+1)
	}

	importDB := filepath.Join(t.TempDir(), "import.db")
	seedTemplateStore(t, importDB)
	beforeImport := readRevision(importDB)
	settingsPath, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	if _, err := runSettings(t, ctx, "import", "-db", importDB, "-settings", settingsPath,
		"-container-bin", settingsTestContainer); err != nil {
		t.Fatal(err)
	}
	afterImport := readRevision(importDB)
	if afterImport != beforeImport+1 {
		t.Fatalf("revision after settings import = %d, want %d", afterImport, beforeImport+1)
	}
}

func TestSettingsSetSaysAProjectImageSectionTakesNoEffect(t *testing.T) {
	t.Parallel()
	for _, section := range []domain.InstanceSettingsSection{
		domain.InstanceSectionBuild, domain.InstanceSectionImageBuilds, domain.InstanceSectionAgentBase,
	} {
		if got := settingsSetTakesEffect("", string(section)); got != retiredTakeEffect {
			t.Errorf("%s takes effect %q, want %q", section, got, retiredTakeEffect)
		}
	}
}

func TestSettingsSetHandBackLabelAppliesAtTheNextGate(t *testing.T) {
	t.Parallel()
	if got := settingsSetTakesEffect("project-widgets", string(domain.ProjectSectionHandBackLabel)); got != nextGateTakeEffect {
		t.Fatalf("hand_back_label takes effect %q, want %q", got, nextGateTakeEffect)
	}
}

func TestSettingsSetRefusesAnUnknownProjectSectionBeforeWriting(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	if _, err := runSettings(t, t.Context(), "set", "-db", dbPath, "-project", "project-widgets",
		"-section", "listen", "-clear"); err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("clear of an unknown project section: error %v, want a refusal naming it", err)
	}
	out, err := runSettings(t, t.Context(), "show", "-db", dbPath, "-project", "project-widgets")
	if err != nil {
		t.Fatal(err)
	}
	var project domain.ProjectSettingsRecord
	if err := json.Unmarshal([]byte(out), &project); err != nil {
		t.Fatal(err)
	}
	if project.Revision != 0 {
		t.Fatalf("refused set wrote project revision %d", project.Revision)
	}
}

func TestImportEffectsListProjectSectionsInSectionOrder(t *testing.T) {
	t.Parallel()
	label := "needs-rework"
	effects, err := importEffects(domain.ProjectSettings{
		AllowedPaths: []string{"src/**"}, HandBackLabel: &label,
		Simulator: &domain.EnabledSettings{Enabled: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	var sections []domain.ProjectSettingsSection
	for _, effect := range effects.Project {
		sections = append(sections, effect.Section)
	}
	position := func(section domain.ProjectSettingsSection) int {
		return slices.Index(domain.AllProjectSettingsSections, section)
	}
	if !slices.IsSortedFunc(sections, func(a, b domain.ProjectSettingsSection) int { return position(a) - position(b) }) ||
		!slices.Contains(sections, domain.ProjectSectionHandBackLabel) || !slices.Contains(sections, domain.ProjectSectionSimulator) {
		t.Fatalf("import effects list %v, want the set sections in section order", sections)
	}
}

func TestSettingsImportRefusesARelativeSettingsPath(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	if _, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", "settings.json",
		"-container-bin", settingsTestContainer); err == nil || !strings.Contains(err.Error(), "-settings must be an absolute path") {
		t.Fatalf("import of a relative settings path: error %v", err)
	}
}

func TestSettingsImportWritesOneRevisionPerSetSection(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	settingsPath, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	if _, err := runSettings(t, t.Context(), "import", "-db", dbPath, "-settings", settingsPath,
		"-container-bin", settingsTestContainer); err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t, dbPath, store.Options{})
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		instance, err := tx.InstanceSettingsRevisions(t.Context())
		if err != nil {
			return err
		}
		project, err := tx.ProjectSettingsRevisions(t.Context(), "project-widgets")
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, revision := range instance {
			if seen["instance/"+string(revision.Section)] {
				t.Errorf("instance section %s has more than one revision", revision.Section)
			}
			seen["instance/"+string(revision.Section)] = true
		}
		for _, revision := range project {
			if seen["project/"+string(revision.Section)] {
				t.Errorf("project section %s has more than one revision", revision.Section)
			}
			seen["project/"+string(revision.Section)] = true
		}
		if len(instance) == 0 || len(project) == 0 {
			t.Errorf("import wrote %d instance and %d project revisions, want both scopes", len(instance), len(project))
		}
		loaded, err := loadDeputySettings(settingsPath)
		if err != nil {
			return err
		}
		run := loaded.runSettings(settingsTestContainer)
		want := map[string]bool{}
		for _, section := range domain.AllInstanceSettingsSections {
			if value, err := run.Instance.SectionValue(section); err != nil || value != nil {
				want["instance/"+string(section)] = true
			}
		}
		for _, section := range domain.AllProjectSettingsSections {
			if value, err := run.Project.SectionValue(section); err != nil || value != nil {
				want["project/"+string(section)] = true
			}
		}
		if !maps.Equal(seen, want) {
			t.Errorf("import wrote sections %v, want the file's set sections %v", seen, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsImportUpdateAppendsOnlyChangedSectionsAndPreservesSwitches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)

	base := deputySettingsFixture(t)
	base["repository"].(map[string]any)["hand_back_label"] = "needs-rework"
	firstPath, _ := writeDeputySettings(t, base, 0o600)
	firstOut, err := runSettings(t, ctx, "import", "-db", dbPath, "-settings", firstPath,
		"-container-bin", settingsTestContainer)
	if err != nil {
		t.Fatal(err)
	}
	var first settingsImportResult
	if err := json.Unmarshal([]byte(firstOut), &first); err != nil {
		t.Fatal(err)
	}
	if len(first.Changed.Instance) == 0 || len(first.Changed.Project) == 0 {
		t.Fatalf("first import changed %+v, want both scopes populated", first.Changed)
	}

	if _, err := runSettings(t, ctx, "set", "-db", dbPath, "-section", "execution", "-value", `{"enabled":true}`); err != nil {
		t.Fatal(err)
	}
	if _, err := runSettings(t, ctx, "set", "-db", dbPath, "-section", "image_builds", "-value", `{"max_concurrent":2}`); err != nil {
		t.Fatal(err)
	}
	if _, err := runSettings(t, ctx, "set", "-db", dbPath, "-project", "project-widgets", "-section", "enabled", "-value", `{"enabled":true}`); err != nil {
		t.Fatal(err)
	}

	if _, err := runSettings(t, ctx, "import", "-db", dbPath, "-settings", firstPath,
		"-container-bin", settingsTestContainer); err == nil || !strings.Contains(err.Error(), "already have revision") {
		t.Fatalf("import without -update = %v, want refusal", err)
	}

	noopOut, err := runSettings(t, ctx, "import", "-update", "-db", dbPath, "-settings", firstPath,
		"-container-bin", settingsTestContainer)
	if err != nil {
		t.Fatalf("no-op update import: %v", err)
	}
	var noop settingsImportResult
	if err := json.Unmarshal([]byte(noopOut), &noop); err != nil {
		t.Fatal(err)
	}
	if len(noop.Changed.Instance) != 0 || len(noop.Changed.Project) != 0 {
		t.Fatalf("unchanged update reported changes %+v", noop.Changed)
	}

	updated := deputySettingsFixture(t)
	delete(updated["repository"].(map[string]any), "hand_back_label")
	updated["agent_tree"].(map[string]any)["commit"] = strings.Repeat("e", 40)
	updated["approved_recipe"] = "sha256:" + strings.Repeat("c", 64)
	secondPath, _ := writeDeputySettings(t, updated, 0o600)

	secondOut, err := runSettings(t, ctx, "import", "-update", "-db", dbPath, "-settings", secondPath,
		"-container-bin", settingsTestContainer)
	if err != nil {
		t.Fatalf("changed update import: %v", err)
	}
	var second settingsImportResult
	if err := json.Unmarshal([]byte(secondOut), &second); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(second.Changed.Instance, []domain.InstanceSettingsSection{domain.InstanceSectionAgentTree}) {
		t.Fatalf("changed instance sections = %v, want [agent_tree]", second.Changed.Instance)
	}
	if !slices.Equal(second.Changed.Project, []domain.ProjectSettingsSection{domain.ProjectSectionApprovedRecipe}) {
		t.Fatalf("changed project sections = %v, want [approved_recipe]", second.Changed.Project)
	}
	if second.InstanceRevision != noop.InstanceRevision+1 || second.ProjectRevision != noop.ProjectRevision+1 {
		t.Fatalf("revisions = (%d, %d), want (%d, %d)",
			second.InstanceRevision, second.ProjectRevision, noop.InstanceRevision+1, noop.ProjectRevision+1)
	}

	bindImportedRecipe(t, dbPath, domain.Digest("sha256:"+strings.Repeat("c", 64)))
	st := storetest.Open(t, dbPath, store.Options{})
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		inst, err := tx.InstanceSettingsRecord(ctx)
		if err != nil {
			return err
		}
		if on, err := inst.ExecutionEnabled(); err != nil || !on {
			t.Errorf("execution switch = %t, %v; want preserved true", on, err)
		}
		settings, err := inst.Settings()
		if err != nil {
			return err
		}
		if settings.ImageBuildLimit() != 2 || settings.AgentTree.Commit != strings.Repeat("e", 40) {
			t.Errorf("instance settings = %+v, want preserved image_builds=2 and updated commit", settings)
		}
		proj, err := tx.ProjectSettingsRecord(ctx, "project-widgets")
		if err != nil {
			return err
		}
		if on, err := proj.Enabled(); err != nil || !on {
			t.Errorf("project enabled = %t, %v; want preserved true", on, err)
		}
		projSettings, err := proj.Settings()
		if err != nil {
			return err
		}
		if projSettings.HandBackLabel == nil || *projSettings.HandBackLabel != "needs-rework" {
			t.Errorf("optional hand_back_label = %v, want preserved needs-rework (never cleared)", projSettings.HandBackLabel)
		}
		if projSettings.ApprovedRecipe != domain.Digest("sha256:"+strings.Repeat("c", 64)) {
			t.Errorf("approved_recipe = %s, want updated digest", projSettings.ApprovedRecipe)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	emptyDB := filepath.Join(t.TempDir(), "empty.db")
	seedTemplateStore(t, emptyDB)
	emptyOut, err := runSettings(t, ctx, "import", "-update", "-db", emptyDB, "-settings", firstPath,
		"-container-bin", settingsTestContainer)
	if err != nil {
		t.Fatalf("update import on empty store: %v", err)
	}
	var emptyResult settingsImportResult
	if err := json.Unmarshal([]byte(emptyOut), &emptyResult); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(emptyResult.Changed.Instance, first.Changed.Instance) ||
		!slices.Equal(emptyResult.Changed.Project, first.Changed.Project) ||
		emptyResult.InstanceRevision != first.InstanceRevision ||
		emptyResult.ProjectRevision != first.ProjectRevision {
		t.Fatalf("update import on empty store = %+v, want same sections and revisions as fresh import %+v",
			emptyResult, first)
	}
}
