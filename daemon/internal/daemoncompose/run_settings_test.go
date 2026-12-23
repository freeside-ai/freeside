package daemoncompose_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const runSettingsProject domain.ProjectID = "project-widgets"

var runSettingsSetAt = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

func runSettingsImage(name string) string {
	return "registry.local/" + name + "@sha256:" + strings.Repeat("a", 64)
}

func storedInstanceSections() map[domain.InstanceSettingsSection]string {
	return map[domain.InstanceSettingsSection]string{
		domain.InstanceSectionHostTools: `{"container":"/usr/local/bin/container"}`,
		domain.InstanceSectionImages: `{"exporter":"` + runSettingsImage("exporter") + `","review":"` +
			runSettingsImage("review") + `"}`,
		domain.InstanceSectionSeedRoot: `"/rig/seed"`,
		domain.InstanceSectionPrompts: `{"prompt_package":"/prompts/impl.json","specification_prompt_package":"/prompts/spec.json",` +
			`"remediation_prompt_package":"/prompts/rem.json","vendor_instructions":"/prompts/CLAUDE.md"}`,
		domain.InstanceSectionAgentTree: `{"checkout":"/src/freeside","commit":"` + strings.Repeat("d", 40) + `"}`,
		domain.InstanceSectionReview: `{"input_root":"/review","auth_mode":"subscription",` +
			`"auth_snapshot":"/review/auth.json","instructions":"/review/AGENTS.md"}`,
		domain.InstanceSectionTimeouts: `{"writer_stop":"20m","writer_stall":"0s"}`,
		domain.InstanceSectionBuild:    `{"proxy":"","base_build_ref":"","dns":[]}`,
	}
}

func storedProjectSections() map[domain.ProjectSettingsSection]string {
	return map[domain.ProjectSettingsSection]string{
		domain.ProjectSectionRepository:     `{"repo":"acme/widgets","repository_id":42,"base_ref":"main"}`,
		domain.ProjectSectionAllowedPaths:   `["src/**"]`,
		domain.ProjectSectionApprovedRecipe: `"sha256:` + strings.Repeat("b", 64) + `"`,
		domain.ProjectSectionAgentImage:     `"` + runSettingsImage("agent") + `"`,
	}
}

func seedRunSettings(
	t *testing.T, instance map[domain.InstanceSettingsSection]string, project map[domain.ProjectSettingsSection]string,
) *store.Store {
	t.Helper()
	return seedRunSettingsAt(t, filepath.Join(t.TempDir(), "freeside.db"), instance, project)
}

func seedRunSettingsAt(
	t *testing.T, path string,
	instance map[domain.InstanceSettingsSection]string, project map[domain.ProjectSettingsSection]string,
) *store.Store {
	t.Helper()
	ctx := context.Background()
	st := storetest.Open(t, path, store.Options{})
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for _, section := range domain.AllInstanceSettingsSections {
			value, ok := instance[section]
			if !ok {
				continue
			}
			if _, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
				Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
			}, runSettingsSetAt); err != nil {
				return err
			}
		}
		for _, section := range domain.AllProjectSettingsSections {
			value, ok := project[section]
			if !ok {
				continue
			}
			if _, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
				ProjectID: runSettingsProject, Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
			}, runSettingsSetAt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestLoadRunSettingsReadsCompleteRecords(t *testing.T) {
	t.Parallel()
	st := seedRunSettings(t, storedInstanceSections(), storedProjectSections())
	settings, err := daemoncompose.LoadRunSettings(context.Background(), st, runSettingsProject)
	if err != nil {
		t.Fatal(err)
	}
	if settings.InstanceRevision != len(storedInstanceSections()) || settings.ProjectRevision != len(storedProjectSections()) {
		t.Fatalf("revisions %d and %d", settings.InstanceRevision, settings.ProjectRevision)
	}
	if settings.ProjectID != runSettingsProject || settings.Project.Repository.RepositoryID != 42 ||
		settings.Instance.HostTools.Container != "/usr/local/bin/container" || settings.WriterStopTimeout != 20*time.Minute {
		t.Fatalf("settings %+v", settings)
	}
}

func TestNewClaudeDriverConfigCarriesTheSettingsRevisions(t *testing.T) {
	t.Parallel()
	st := seedRunSettings(t, storedInstanceSections(), storedProjectSections())
	settings, err := daemoncompose.LoadRunSettings(context.Background(), st, runSettingsProject)
	if err != nil {
		t.Fatal(err)
	}
	cfg := daemoncompose.NewClaudeDriverConfig(settings, daemoncompose.RunLaunch{})
	want := domain.SettingsRevisions{Instance: settings.InstanceRevision, Project: settings.ProjectRevision}
	if cfg.SettingsRevisions == nil || *cfg.SettingsRevisions != want {
		t.Fatalf("composed revisions = %v, want %+v", cfg.SettingsRevisions, want)
	}
	settings.InstanceRevision, settings.ProjectRevision = 0, 0
	if file := daemoncompose.NewClaudeDriverConfig(settings, daemoncompose.RunLaunch{}); file.SettingsRevisions != nil {
		t.Fatalf("file settings composed revisions %+v", *file.SettingsRevisions)
	}
}

func TestNewClaudeDriverConfigComposesTheCordonFromSettings(t *testing.T) {
	t.Parallel()
	var settings daemoncompose.RunSettings
	launch := daemoncompose.RunLaunch{Build: "build-1", LauncherBuild: "launcher-1"}
	cfg := daemoncompose.NewClaudeDriverConfig(settings, launch)
	if !reflect.DeepEqual(cfg.Cordon, cordon.BackendConfig{}) ||
		cfg.ExecutionHosts != (daemoncompose.ExecutionHostsConfig{}) {
		t.Fatalf("unset sections composed cordon %+v and hosts %+v, want neither", cfg.Cordon, cfg.ExecutionHosts)
	}
	roots := []string{"/Users/owner/.freeside-deputy"}
	settings.Instance.Cordon = &domain.CordonSettings{
		AgentCLI: "/opt/claude", AgentCLISHA256: strings.Repeat("f", 64), Projects: "/projects", ProtectedRoots: roots,
	}
	settings.Instance.ExecutionHostLauncher = &domain.ExecutionHostLauncherSettings{Socket: "/run/launcher.sock"}
	cfg = daemoncompose.NewClaudeDriverConfig(settings, launch)
	want := cordon.BackendConfig{
		AgentCLI: "/opt/claude", AgentCLISHA256: strings.Repeat("f", 64), Projects: "/projects",
		ProtectedRoots: []string{"/Users/owner/.freeside-deputy"},
		StallLimit:     cordon.DefaultStallLimit, EndGrace: cordon.DefaultEndGrace,
		EndProofTimeout: cordon.DefaultEndProofTimeout,
	}
	if !reflect.DeepEqual(cfg.Cordon, want) {
		t.Fatalf("cordon %+v, want %+v", cfg.Cordon, want)
	}
	if want := (daemoncompose.ExecutionHostsConfig{LauncherSocket: "/run/launcher.sock", LauncherBuild: "launcher-1"}); cfg.ExecutionHosts != want {
		t.Fatalf("execution hosts %+v, want %+v", cfg.ExecutionHosts, want)
	}
	roots[0] = "/elsewhere"
	if cfg.Cordon.ProtectedRoots[0] != "/Users/owner/.freeside-deputy" {
		t.Fatal("the composed cordon shares the settings' protected roots")
	}
}

func TestNewClaudeDriverConfigCarriesTheAgentBaseImage(t *testing.T) {
	t.Parallel()
	withBase := storedInstanceSections()
	withBase[domain.InstanceSectionImages] = `{"exporter":"` + runSettingsImage("exporter") + `","review":"` +
		runSettingsImage("review") + `","agent_base":"` + runSettingsImage("agent-claude") + `"}`
	for name, tc := range map[string]struct {
		instance map[domain.InstanceSettingsSection]string
		want     domain.ImageRef
	}{
		"set":   {withBase, domain.ImageRef(runSettingsImage("agent-claude"))},
		"unset": {storedInstanceSections(), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := seedRunSettings(t, tc.instance, storedProjectSections())
			settings, err := daemoncompose.LoadRunSettings(context.Background(), st, runSettingsProject)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && settings.Instance.Images.AgentBase != nil {
				t.Fatalf("images.agent_base = %q, want unset", *settings.Instance.Images.AgentBase)
			}
			if got := daemoncompose.NewClaudeDriverConfig(settings, daemoncompose.RunLaunch{}).AgentBaseImage; got != tc.want {
				t.Fatalf("AgentBaseImage = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoadRunSettingsRefusesWhatCurrentPolicyRefuses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		instance map[domain.InstanceSettingsSection]string
		project  map[domain.ProjectSettingsSection]string
		want     string
	}{
		"match-everything allowlist": {project: map[domain.ProjectSettingsSection]string{
			domain.ProjectSectionAllowedPaths: `["**"]`,
		}, want: "allowed_paths must name explicit declared paths"},
		"refs base ref": {project: map[domain.ProjectSettingsSection]string{
			domain.ProjectSectionRepository: `{"repo":"acme/widgets","repository_id":42,"base_ref":"refs/heads/main"}`,
		}, want: "repository.base_ref is not a branch name"},
		"padded label": {project: map[domain.ProjectSettingsSection]string{
			domain.ProjectSectionHandBackLabel: `" needs-rework"`,
		}, want: "hand_back_label is not a label name"},
		"unknown review auth mode": {instance: map[domain.InstanceSettingsSection]string{
			domain.InstanceSectionReview: `{"input_root":"/review","auth_mode":"password",` +
				`"auth_snapshot":"/review/auth.json","instructions":"/review/AGENTS.md"}`,
		}, want: "review.auth_mode"},
		"bad rebuild ref": {instance: map[domain.InstanceSettingsSection]string{
			domain.InstanceSectionBuild: `{"proxy":"","base_build_ref":"not a ref","dns":[]}`,
		}, want: "build.base_build_ref"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			instance, project := storedInstanceSections(), storedProjectSections()
			for section, value := range tc.instance {
				instance[section] = value
			}
			for section, value := range tc.project {
				project[section] = value
			}
			st := seedRunSettings(t, instance, project)
			settings, err := daemoncompose.LoadRunSettings(context.Background(), st, runSettingsProject)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want it to contain %q", err, tc.want)
			}
			if settings.ProjectID != "" {
				t.Fatalf("loader returned settings %+v with its refusal", settings)
			}
		})
	}
}

func TestLoadRunSettingsRefusesAStoredExecutionModeThatIsNotOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	project := storedProjectSections()
	project[domain.ProjectSectionExecutionMode] = `"ward"`
	st := seedRunSettingsAt(t, path, storedInstanceSections(), project)
	settings, err := daemoncompose.LoadRunSettings(ctx, st, runSettingsProject)
	if err != nil {
		t.Fatal(err)
	}
	if got := settings.Project.ExecutionMode; got == nil || *got != domain.ExecutionModeWard {
		t.Fatalf("loaded execution_mode %v, want ward", got)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.ExecContext(ctx, `UPDATE project_settings_revisions
		SET body = json_set(body, '$.value', 'fresh_vm_read_only_volume_handoff')
		WHERE project_id = ? AND section = 'execution_mode'`, runSettingsProject); err != nil {
		t.Fatal(err)
	}
	if _, err := daemoncompose.LoadRunSettings(ctx, st, runSettingsProject); err == nil ||
		!strings.Contains(err.Error(), "execution_mode") {
		t.Fatalf("error %v, want the stored execution_mode refused", err)
	}
}

func TestLoadRunSettingsRefusesAStoredCordonCurrentRulesRefuse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	instance := storedInstanceSections()
	instance[domain.InstanceSectionCordon] = `{"agent_cli":"/opt/claude","agent_cli_sha256":"` + strings.Repeat("f", 64) +
		`","projects":"/projects"}`
	st := seedRunSettingsAt(t, path, instance, storedProjectSections())
	if settings, err := daemoncompose.LoadRunSettings(ctx, st, runSettingsProject); err != nil || settings.Instance.Cordon == nil {
		t.Fatalf("LoadRunSettings: %v, cordon %v; want the stored cordon", err, settings.Instance.Cordon)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.ExecContext(ctx, `UPDATE instance_settings_revisions
		SET body = json_set(body, '$.value.agent_cli_sha256', ?)
		WHERE section = 'cordon'`, strings.Repeat("F", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := daemoncompose.LoadRunSettings(ctx, st, runSettingsProject); err == nil ||
		!strings.Contains(err.Error(), "cordon.agent_cli_sha256") {
		t.Fatalf("error %v, want the stored cordon refused", err)
	}
}

func TestLoadRunSettingsRefusesARepositoryTheProjectIsNotBoundTo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := seedRunSettings(t, storedInstanceSections(), storedProjectSections())
	bound, err := domain.NewProject(runSettingsProject, "acme/gadgets", 43)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error { return tx.RegisterProject(ctx, bound) }); err != nil {
		t.Fatal(err)
	}
	if _, err := daemoncompose.LoadRunSettings(ctx, st, runSettingsProject); !errors.Is(err, store.ErrProjectRepositoryMismatch) {
		t.Fatalf("error %v, want ErrProjectRepositoryMismatch", err)
	}
}

func TestLoadRunSettingsNamesAMissingSection(t *testing.T) {
	t.Parallel()
	instance := storedInstanceSections()
	delete(instance, domain.InstanceSectionPrompts)
	st := seedRunSettings(t, instance, storedProjectSections())
	_, err := daemoncompose.LoadRunSettings(context.Background(), st, runSettingsProject)
	if !errors.Is(err, domain.ErrSettingsSectionMissing) || !strings.Contains(err.Error(), "prompts") {
		t.Fatalf("error %v, want prompts named as missing", err)
	}
	project := storedProjectSections()
	delete(project, domain.ProjectSectionApprovedRecipe)
	st = seedRunSettings(t, storedInstanceSections(), project)
	_, err = daemoncompose.LoadRunSettings(context.Background(), st, runSettingsProject)
	if !errors.Is(err, domain.ErrSettingsSectionMissing) || !strings.Contains(err.Error(), "approved_recipe") {
		t.Fatalf("error %v, want approved_recipe named as missing", err)
	}
}

func TestSettingsGateChecksOneSection(t *testing.T) {
	t.Parallel()
	settings, _, err := domain.DecodeProjectSection(domain.ProjectSectionAllowedPaths, json.RawMessage(`["**"]`))
	if err != nil {
		t.Fatal(err)
	}
	if err := daemoncompose.CheckProjectSettingsSection(settings, domain.ProjectSectionAllowedPaths); err == nil {
		t.Fatal("match-everything allowlist passed the gate")
	}
	instance, _, err := domain.DecodeInstanceSection(domain.InstanceSectionHostTools,
		json.RawMessage(`{"container":"/usr/local/bin/container"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := daemoncompose.CheckInstanceSettingsSection(instance, domain.InstanceSectionHostTools); err != nil {
		t.Fatal(err)
	}
}

func noImageProjectSections() map[domain.ProjectSettingsSection]string {
	project := storedProjectSections()
	delete(project, domain.ProjectSectionAgentImage)
	project[domain.ProjectSectionRecipeBinding] = `{"repository":"acme/widgets","repository_id":42,` +
		`"commit_sha":"` + strings.Repeat("c", 40) + `","recipe_digest":"sha256:` + strings.Repeat("b", 64) + `"}`
	return project
}

func TestLoadRunSettingsReadsANoImageProject(t *testing.T) {
	t.Parallel()
	st := seedRunSettings(t, storedInstanceSections(), noImageProjectSections())
	settings, err := daemoncompose.LoadRunSettings(context.Background(), st, runSettingsProject)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Project.AgentImage != nil || settings.Project.RecipeBinding == nil ||
		settings.Project.RecipeBinding.RecipeDigest != settings.Project.ApprovedRecipe {
		t.Fatalf("loaded image %v and binding %+v, want the binding alone", settings.Project.AgentImage, settings.Project.RecipeBinding)
	}
	if cfg := daemoncompose.NewClaudeDriverConfig(settings, daemoncompose.RunLaunch{}); cfg.RecipeBinding == nil ||
		*cfg.RecipeBinding != *settings.Project.RecipeBinding || cfg.AgentImage != "" {
		t.Fatalf("composed image %q and binding %+v, want the loaded binding alone", cfg.AgentImage, cfg.RecipeBinding)
	}
	for name, tc := range map[string]struct {
		binding string
		want    string
	}{
		"another repository": {
			`{"repository":"acme/gadgets","repository_id":43,"commit_sha":"` + strings.Repeat("c", 40) +
				`","recipe_digest":"sha256:` + strings.Repeat("b", 64) + `"}`,
			"not the project's acme/widgets (42)",
		},
		"an unapproved recipe": {
			`{"repository":"acme/widgets","repository_id":42,"commit_sha":"` + strings.Repeat("c", 40) +
				`","recipe_digest":"sha256:` + strings.Repeat("e", 64) + `"}`,
			"not the approved_recipe",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			project := noImageProjectSections()
			project[domain.ProjectSectionRecipeBinding] = tc.binding
			st := seedRunSettings(t, storedInstanceSections(), project)
			settings, err := daemoncompose.LoadRunSettings(context.Background(), st, runSettingsProject)
			if err == nil || !strings.Contains(err.Error(), tc.want) || settings.ProjectID != "" {
				t.Fatalf("LoadRunSettings = %+v, %v; want a refusal containing %q", settings.ProjectID, err, tc.want)
			}
		})
	}
}

func TestSettingsGateRefusesAnAmbiguousOrWardedNoImageProject(t *testing.T) {
	t.Parallel()
	st := seedRunSettings(t, storedInstanceSections(), noImageProjectSections())
	loaded, err := daemoncompose.LoadRunSettings(context.Background(), st, runSettingsProject)
	if err != nil {
		t.Fatal(err)
	}
	warded := loaded.Project
	warded.ExecutionMode = new(domain.ExecutionModeWard)
	slots := loaded.Project
	slots.SlotVerification = &domain.EnabledSettings{Enabled: true}
	both := loaded.Project
	both.AgentImage = new(domain.ImageRef(runSettingsImage("agent")))
	neither := loaded.Project
	neither.RecipeBinding = nil
	for name, tc := range map[string]struct {
		settings domain.ProjectSettings
		want     error
	}{
		"warded with no image":   {warded, domain.ErrWardModeWithoutProjectImage},
		"slots with no image":    {slots, domain.ErrSlotVerificationWithoutProjectImage},
		"an image and a binding": {both, domain.ErrProjectRecipeSourceAmbiguous},
		"neither":                {neither, domain.ErrSettingsSectionMissing},
	} {
		if err := daemoncompose.CheckProjectSettings(tc.settings); !errors.Is(err, tc.want) {
			t.Errorf("%s: CheckProjectSettings = %v, want %v", name, err, tc.want)
		}
	}
}

func TestSettingsGateChecksTheRetiredBuildSection(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value string
		want  string
	}{
		"empty":                {`{"proxy":"","base_build_ref":"","dns":[]}`, ""},
		"proxy alone":          {`{"proxy":"http://192.168.64.1:3128","base_build_ref":"","dns":[]}`, ""},
		"every value":          {`{"proxy":"http://192.168.64.1:3128/","base_build_ref":"local/agent:test","dns":["192.168.64.1"]}`, ""},
		"digest-pinned ref":    {`{"proxy":"","base_build_ref":"agent@sha256:aa","dns":[]}`, "build.base_build_ref"},
		"flag as DNS server":   {`{"proxy":"","base_build_ref":"local/agent:test","dns":["--flag"]}`, "build.dns"},
		"https proxy":          {`{"proxy":"https://proxy.example.test","base_build_ref":"","dns":[]}`, "build.proxy"},
		"proxy with a query":   {`{"proxy":"http://proxy.example.test?a=b","base_build_ref":"","dns":[]}`, "build.proxy"},
		"proxy with a login":   {`{"proxy":"http://operator:do-not-print@proxy.example.test","base_build_ref":"","dns":[]}`, "build.proxy"},
		"login beside the ref": {`{"proxy":"http://operator:do-not-print@proxy.example.test","base_build_ref":"local/agent:test","dns":[]}`, "build.proxy"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings, _, err := domain.DecodeInstanceSection(domain.InstanceSectionBuild, json.RawMessage(tc.value))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			err = daemoncompose.CheckInstanceSettingsSection(settings, domain.InstanceSectionBuild)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("gate refused %s: %v", tc.value, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "do-not-print") {
				t.Fatalf("gate = %v, want a refusal naming %s without its value", err, tc.want)
			}
		})
	}
}
