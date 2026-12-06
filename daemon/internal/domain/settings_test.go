package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

var settingsSetAt = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

func settingsImage(name string) domain.ImageRef {
	return domain.ImageRef("registry.local/" + name + "@sha256:" + strings.Repeat("a", 64))
}

// instanceSettingsFixture sets every instance section, the optional ones
// included, so it is the golden and a validation-positive case at once.
func instanceSettingsFixture() domain.InstanceSettings {
	return domain.InstanceSettings{
		HostTools: domain.HostToolsSettings{Container: "/usr/local/bin/container"},
		Images: domain.InstanceImageSettings{
			Exporter: settingsImage("exporter"), Review: settingsImage("review"), AgentBase: new(settingsImage("agent-claude")),
		},
		SeedRoot: "/rig/seed",
		Prompts: domain.PromptSettings{
			PromptPackage: "/prompts/impl.json", SpecificationPromptPackage: "/prompts/spec.json",
			RemediationPromptPackage: "/prompts/rem.json", VendorInstructions: "/prompts/CLAUDE.md",
		},
		AgentTree: domain.AgentTreeSettings{Checkout: "/src/freeside", Commit: strings.Repeat("d", 40)},
		Review: domain.InstanceReviewSettings{
			InputRoot: "/review", AuthMode: "subscription", AuthSnapshot: "/review/auth.json",
			Instructions: "/review/AGENTS.md",
		},
		Judgment: &domain.JudgmentSettings{
			ClaudeBin: "/opt/claude/bin/claude", ClaudeSHA256: strings.Repeat("e", 64),
			PublicationAuthorPrompt: "/prompts/author.md",
		},
		Timeouts:               domain.TimeoutSettings{WriterStop: "20m", WriterStall: "0s"},
		ManualSubmissionConfig: new("/rig/manual.json"),
		Build:                  domain.BuildSettings{Proxy: "", BaseBuildRef: "", DNS: []string{}},
		MacosVerification: &domain.MacosVerificationSettings{
			Root: "/opt/macverify", Slots: []string{"fvslot1", "fvslot2"}, XcodeBuild: "17A100", Swift: "swiftlang-6.2",
		},
		ExecutionPause:   &domain.ExecutionPauseSettings{State: domain.ExecutionPauseRequested},
		CordonedLaunches: &domain.CordonedLaunchSettings{MaxConcurrent: 2},
		ImageBuilds:      &domain.ImageBuildSettings{MaxConcurrent: 2},
		Execution:        &domain.EnabledSettings{Enabled: true},
		AgentBase:        &domain.AgentBaseSettings{RepositoryID: 42, Repository: "acme/freeside"},
		Cordon: &domain.CordonSettings{
			AgentCLI: "/opt/claude/bin/claude", AgentCLISHA256: strings.Repeat("f", 64), Projects: "/Users/run/projects",
			ProtectedRoots: []string{"/Users/owner/.freeside-deputy"},
		},
		ExecutionHostLauncher: &domain.ExecutionHostLauncherSettings{Socket: "/var/run/freeside/launcher.sock"},
	}
}

func projectSettingsFixture() domain.ProjectSettings {
	return domain.ProjectSettings{
		Repository:     domain.ProjectRepositorySettings{Repo: "acme/widgets", RepositoryID: 42, BaseRef: "main"},
		AllowedPaths:   []string{"src/**"},
		ApprovedRecipe: domain.Digest("sha256:" + strings.Repeat("b", 64)),
		AgentImage:     new(settingsImage("agent")),
		HandBackLabel:  new("needs-rework"),
		WriterClass:    new(domain.BackendFreshVMReadOnlyVolumeHandoff),
		Enabled:        &domain.EnabledSettings{Enabled: true},
	}
}

// recipeBindingFixture is a valid binding for projectSettingsFixture's
// repository and approved recipe.
func recipeBindingFixture() domain.RecipeBinding {
	return domain.RecipeBinding{
		Repository: "acme/widgets", RepositoryID: 42, CommitSHA: strings.Repeat("c", 40),
		RecipeDigest: domain.Digest("sha256:" + strings.Repeat("b", 64)),
	}
}

// noImageProjectSettingsFixture is a project with no project image: its
// recipe is bound by recipe_binding and its writers run cordoned.
func noImageProjectSettingsFixture() domain.ProjectSettings {
	project := projectSettingsFixture()
	project.AgentImage = nil
	project.RecipeBinding = new(recipeBindingFixture())
	project.WriterClass = new(domain.BackendCordonedHostProcess)
	return project
}

func instanceRevision(t *testing.T, revision int, section domain.InstanceSettingsSection, value json.RawMessage) domain.InstanceSettingsRevision {
	t.Helper()
	r, err := domain.NewInstanceSettingsRevision(domain.InstanceSettingsInput{
		Section: section, Value: value, SetBy: "cli:operator",
	}, revision, settingsSetAt)
	if err != nil {
		t.Fatalf("NewInstanceSettingsRevision: %v", err)
	}
	return r
}

func projectRevision(t *testing.T, revision int, section domain.ProjectSettingsSection, value json.RawMessage) domain.ProjectSettingsRevision {
	t.Helper()
	r, err := domain.NewProjectSettingsRevision(domain.ProjectSettingsInput{
		ProjectID: "project-widgets", Section: section, Value: value, SetBy: "cli:operator",
	}, revision, settingsSetAt)
	if err != nil {
		t.Fatalf("NewProjectSettingsRevision: %v", err)
	}
	return r
}

func assertSettingsGolden(t *testing.T, name string, value any) {
	t.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, name, append(body, '\n'))
}

// TestSettingsGolden pins each settings shape; each fixture is also a
// validation-positive case.
func TestSettingsGolden(t *testing.T) {
	instance := instanceSettingsFixture()
	if err := instance.Validate(); err != nil {
		t.Fatalf("instance Validate: %v", err)
	}
	assertSettingsGolden(t, "instance_settings", instance)
	project := projectSettingsFixture()
	if err := project.Validate(); err != nil {
		t.Fatalf("project Validate: %v", err)
	}
	assertSettingsGolden(t, "project_settings", project)
	noImage := noImageProjectSettingsFixture()
	if err := noImage.Validate(); err != nil {
		t.Fatalf("no-image project Validate: %v", err)
	}
	assertSettingsGolden(t, "project_settings_recipe_binding", noImage)
	// The uncordoned settings (#3629): each alone, the other unset or off,
	// and both. The project_settings fixture above holds neither.
	on, off := &domain.EnabledSettings{Enabled: true}, &domain.EnabledSettings{Enabled: false}
	for name, uncordoned := range map[string][2]*domain.EnabledSettings{
		"project_settings_simulator":                 {on, nil},
		"project_settings_desktop_control":           {off, on},
		"project_settings_simulator_desktop_control": {on, on},
	} {
		settings := projectSettingsFixture()
		settings.Simulator, settings.DesktopControl = uncordoned[0], uncordoned[1]
		if err := settings.Validate(); err != nil {
			t.Fatalf("%s Validate: %v", name, err)
		}
		assertSettingsGolden(t, name, settings)
	}
	slots := projectSettingsFixture()
	slots.SlotVerification = on
	if err := slots.Validate(); err != nil {
		t.Fatalf("project_settings_slot_verification Validate: %v", err)
	}
	assertSettingsGolden(t, "project_settings_slot_verification", slots)
	binding := recipeBindingFixture()
	if err := binding.Validate(); err != nil {
		t.Fatalf("recipe binding Validate: %v", err)
	}
	assertSettingsGolden(t, "recipe_binding", binding)

	set := instanceRevision(t, 1, domain.InstanceSectionHostTools, json.RawMessage(`{ "container": "/usr/local/bin/container" }`))
	clear := instanceRevision(t, 2, domain.InstanceSectionJudgment, nil)
	projectSet := projectRevision(t, 1, domain.ProjectSectionAllowedPaths, json.RawMessage(`["src/**", "docs/**"]`))
	projectClear := projectRevision(t, 2, domain.ProjectSectionHandBackLabel, json.RawMessage(`null`))
	for _, tc := range []struct {
		name  string
		value interface{ Validate() error }
	}{
		{"instance_settings_revision_set", set},
		{"instance_settings_revision_clear", clear},
		{"project_settings_revision_set", projectSet},
		{"project_settings_revision_clear", projectClear},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.value.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			assertSettingsGolden(t, tc.name, tc.value)
		})
	}
}

// TestSettingsRevisionRoundTrip decodes each stored body back to an equal
// revision, so the canonical value a revision stores survives the store.
func TestSettingsRevisionRoundTrip(t *testing.T) {
	set := instanceRevision(t, 1, domain.InstanceSectionHostTools, json.RawMessage(`{ "container": "/usr/local/bin/container" }`))
	if string(set.Value) != `{"container":"/usr/local/bin/container"}` {
		t.Fatalf("value %s, want the canonical encoding", set.Value)
	}
	for _, r := range []domain.InstanceSettingsRevision{set, instanceRevision(t, 2, domain.InstanceSectionJudgment, nil)} {
		body, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var back domain.InstanceSettingsRevision
		if err := json.Unmarshal(body, &back); err != nil {
			t.Fatal(err)
		}
		if err := back.Validate(); err != nil {
			t.Fatalf("decoded Validate: %v", err)
		}
		if back.Cleared() != r.Cleared() || !back.SetAt.Equal(r.SetAt) {
			t.Fatalf("decoded %+v, want %+v", back, r)
		}
	}
}

// TestSettingsSectionValuesRoundTrip encodes every section of the fixtures
// and folds them back to equal settings.
func TestSettingsSectionValuesRoundTrip(t *testing.T) {
	instance := instanceSettingsFixture()
	var instanceRevisions []domain.InstanceSettingsRevision
	for _, section := range domain.AllInstanceSettingsSections {
		value, err := instance.SectionValue(section)
		if err != nil {
			t.Fatal(err)
		}
		instanceRevisions = append(instanceRevisions, instanceRevision(t, len(instanceRevisions)+1, section, value))
	}
	record, err := domain.NewInstanceSettingsRecord(instanceRevisions)
	if err != nil {
		t.Fatal(err)
	}
	gotInstance, err := record.Settings()
	if err != nil {
		t.Fatal(err)
	}
	assertSameJSON(t, gotInstance, instance)

	project := projectSettingsFixture()
	var projectRevisions []domain.ProjectSettingsRevision
	for _, section := range domain.AllProjectSettingsSections {
		value, err := project.SectionValue(section)
		if err != nil {
			t.Fatal(err)
		}
		projectRevisions = append(projectRevisions, projectRevision(t, len(projectRevisions)+1, section, value))
	}
	projectRecord, err := domain.NewProjectSettingsRecord("project-widgets", projectRevisions)
	if err != nil {
		t.Fatal(err)
	}
	gotProject, err := projectRecord.Settings()
	if err != nil {
		t.Fatal(err)
	}
	assertSameJSON(t, gotProject, project)

	noImage := noImageProjectSettingsFixture()
	var noImageRevisions []domain.ProjectSettingsRevision
	for _, section := range domain.AllProjectSettingsSections {
		value, err := noImage.SectionValue(section)
		if err != nil {
			t.Fatal(err)
		}
		noImageRevisions = append(noImageRevisions, projectRevision(t, len(noImageRevisions)+1, section, value))
	}
	noImageRecord, err := domain.NewProjectSettingsRecord("project-widgets", noImageRevisions)
	if err != nil {
		t.Fatal(err)
	}
	gotNoImage, err := noImageRecord.Settings()
	if err != nil {
		t.Fatal(err)
	}
	assertSameJSON(t, gotNoImage, noImage)
	gotBinding, err := noImageRecord.RecipeBinding()
	if err != nil || gotBinding == nil || *gotBinding != recipeBindingFixture() {
		t.Fatalf("record RecipeBinding = %+v, %v; want the fixture", gotBinding, err)
	}
}

// TestProjectSettingsNeedExactlyOneRecipeSource refuses settings with
// neither an image nor a recipe binding, naming both sections, and settings
// with both, and refuses the warded class for a project with no image.
func TestProjectSettingsNeedExactlyOneRecipeSource(t *testing.T) {
	neither := projectSettingsFixture()
	neither.AgentImage = nil
	err := neither.Validate()
	if !errors.Is(err, domain.ErrSettingsSectionMissing) ||
		!strings.Contains(err.Error(), "agent_image") || !strings.Contains(err.Error(), "recipe_binding") {
		t.Errorf("neither: Validate = %v, want ErrSettingsSectionMissing naming agent_image and recipe_binding", err)
	}
	both := projectSettingsFixture()
	both.RecipeBinding = new(recipeBindingFixture())
	if err := both.Validate(); !errors.Is(err, domain.ErrProjectRecipeSourceAmbiguous) {
		t.Errorf("both: Validate = %v, want ErrProjectRecipeSourceAmbiguous", err)
	}
	warded := noImageProjectSettingsFixture()
	warded.WriterClass = new(domain.BackendFreshVMReadOnlyVolumeHandoff)
	if err := warded.Validate(); !errors.Is(err, domain.ErrWardedWithoutProjectImage) ||
		!strings.Contains(err.Error(), "project image") {
		t.Errorf("warded with no image: Validate = %v, want ErrWardedWithoutProjectImage naming the image", err)
	}
	unsetClass := noImageProjectSettingsFixture()
	unsetClass.WriterClass = nil
	if err := unsetClass.Validate(); err != nil {
		t.Errorf("no image, writer_class unset: Validate = %v, want nil", err)
	}

	slots := noImageProjectSettingsFixture()
	slots.SlotVerification = &domain.EnabledSettings{Enabled: true}
	if err := slots.Validate(); !errors.Is(err, domain.ErrSlotVerificationWithoutProjectImage) ||
		!strings.Contains(err.Error(), "no project image") {
		t.Errorf("slots with no image: Validate = %v, want ErrSlotVerificationWithoutProjectImage saying why", err)
	}
	slots.SlotVerification.Enabled = false
	if err := slots.Validate(); err != nil || slots.VerifiesInSlots() {
		t.Errorf("slots off with no image: Validate = %v, on %t; want accepted and off", err, slots.VerifiesInSlots())
	}

	// The record check reads only the four sections, so it refuses each
	// pair before the record is complete, in either order of writing.
	image, err := json.Marshal(settingsImage("agent"))
	if err != nil {
		t.Fatal(err)
	}
	binding, err := json.Marshal(recipeBindingFixture())
	if err != nil {
		t.Fatal(err)
	}
	wardedValue := json.RawMessage(`"fresh_vm_read_only_volume_handoff"`)
	slotsOn := json.RawMessage(`{"enabled":true}`)
	for name, tc := range map[string]struct {
		sections []domain.ProjectSettingsSection
		values   []json.RawMessage
		want     error
	}{
		"image then binding": {
			[]domain.ProjectSettingsSection{domain.ProjectSectionAgentImage, domain.ProjectSectionRecipeBinding},
			[]json.RawMessage{image, binding},
			domain.ErrProjectRecipeSourceAmbiguous,
		},
		"binding then warded": {
			[]domain.ProjectSettingsSection{domain.ProjectSectionRecipeBinding, domain.ProjectSectionWriterClass},
			[]json.RawMessage{binding, wardedValue},
			domain.ErrWardedWithoutProjectImage,
		},
		"warded then binding": {
			[]domain.ProjectSettingsSection{domain.ProjectSectionWriterClass, domain.ProjectSectionRecipeBinding},
			[]json.RawMessage{wardedValue, binding},
			domain.ErrWardedWithoutProjectImage,
		},
		"binding then slots": {
			[]domain.ProjectSettingsSection{domain.ProjectSectionRecipeBinding, domain.ProjectSectionSlotVerification},
			[]json.RawMessage{binding, slotsOn},
			domain.ErrSlotVerificationWithoutProjectImage,
		},
		"slots then binding": {
			[]domain.ProjectSettingsSection{domain.ProjectSectionSlotVerification, domain.ProjectSectionRecipeBinding},
			[]json.RawMessage{slotsOn, binding},
			domain.ErrSlotVerificationWithoutProjectImage,
		},
		"slots off then binding": {
			[]domain.ProjectSettingsSection{domain.ProjectSectionSlotVerification, domain.ProjectSectionRecipeBinding},
			[]json.RawMessage{json.RawMessage(`{"enabled":false}`), binding},
			nil,
		},
		"image cleared then binding": {
			[]domain.ProjectSettingsSection{
				domain.ProjectSectionAgentImage, domain.ProjectSectionAgentImage, domain.ProjectSectionRecipeBinding,
			},
			[]json.RawMessage{image, nil, binding},
			nil,
		},
	} {
		var revisions []domain.ProjectSettingsRevision
		for i, section := range tc.sections {
			revisions = append(revisions, projectRevision(t, i+1, section, tc.values[i]))
		}
		record, err := domain.NewProjectSettingsRecord("project-widgets", revisions)
		if err != nil {
			t.Fatal(err)
		}
		if err := record.CheckRecipeSource(); !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
			t.Errorf("%s: CheckRecipeSource = %v, want %v", name, err, tc.want)
		}
	}
}

func assertSameJSON(t *testing.T, got, want any) {
	t.Helper()
	gotBody, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantBody, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBody) != string(wantBody) {
		t.Fatalf("got %s\nwant %s", gotBody, wantBody)
	}
}

// TestSettingsSectionRefusalsNameTheField sets a section to a value that
// breaks one of its rules; the refusal names the field.
// settingsHex is a valid agent_cli_sha256 value, quoted.
var settingsHex = `"` + strings.Repeat("f", 64) + `"`

// settingsCordonValue is a cordon value with its three required keys given
// and extra appended inside the object.
func settingsCordonValue(agentCLI, sha256, projects, extra string) string {
	return `{"agent_cli":` + agentCLI + `,"agent_cli_sha256":` + sha256 + `,"projects":` + projects + extra + `}`
}

func TestSettingsSectionRefusalsNameTheField(t *testing.T) {
	for _, tc := range []struct {
		section domain.InstanceSettingsSection
		value   string
		want    string
	}{
		{domain.InstanceSectionHostTools, `{"container":"container"}`, "host_tools.container must be an absolute path"},
		{domain.InstanceSectionHostTools, `{"container":"/usr/local/../bin/container"}`, "host_tools.container must be a clean path"},
		{domain.InstanceSectionHostTools, `{}`, "host_tools: container: required settings key is absent"},
		{domain.InstanceSectionBuild, `{"base_build_ref":"base:local","dns":[]}`, "build: proxy: required settings key is absent"},
		{
			domain.InstanceSectionImages, `{"exporter":"registry.local/exporter:latest","review":"` + string(settingsImage("review")) + `"}`,
			"images.exporter is not a digest-pinned image reference",
		},
		{
			domain.InstanceSectionImages, settingsImagesValue(`"registry.local/agent-claude:latest"`),
			"images.agent_base is not a digest-pinned image reference",
		},
		{domain.InstanceSectionImages, settingsImagesValue(`""`), "images.agent_base is not a digest-pinned image reference"},
		{domain.InstanceSectionSeedRoot, `"seed"`, "seed_root must be an absolute path"},
		{
			domain.InstanceSectionPrompts, `{"prompt_package":"/p","specification_prompt_package":"/p","remediation_prompt_package":"/p","vendor_instructions":"/"}`,
			"prompts.vendor_instructions must not be the root directory",
		},
		{domain.InstanceSectionAgentTree, `{"checkout":"/src/freeside","commit":""}`, "agent_tree.commit is required"},
		{domain.InstanceSectionReview, `{"input_root":"/r","auth_mode":"","auth_snapshot":"/r/a","instructions":"/r/i"}`, "review.auth_mode is required"},
		{domain.InstanceSectionJudgment, `{"claude_bin":"/c","claude_sha256":"","publication_author_prompt":"/p"}`, "judgment.claude_sha256 is required"},
		{domain.InstanceSectionTimeouts, `{"writer_stop":"-1s","writer_stall":"0s"}`, "timeouts.writer_stop: must not be negative"},
		{domain.InstanceSectionTimeouts, `{"writer_stop":"20m","writer_stall":"soon"}`, "timeouts.writer_stall: not a duration"},
		{domain.InstanceSectionManualSubmissionConfig, `"manual.json"`, "manual_submission_config must be an absolute path"},
		{domain.InstanceSectionBuild, `{"proxy":"","base_build_ref":"","dns":["1.1.1.1"]}`, "build.dns requires build.base_build_ref"},
		{domain.InstanceSectionMacosVerification, `{"root":"/m","slots":[],"xcode_build":"1","swift":"s"}`, "macos_verification.slots is empty"},
		{domain.InstanceSectionExecutionPause, `{"state":"paused"}`, `execution_pause.state "paused" is not requested or released`},
		{domain.InstanceSectionExecutionPause, `{}`, "execution_pause: state: required settings key is absent"},
		{domain.InstanceSectionCordonedLaunches, `{"max_concurrent":0}`, "cordoned_launches.max_concurrent 0 must be at least 1"},
		{domain.InstanceSectionCordonedLaunches, `{"max_concurrent":-1}`, "cordoned_launches.max_concurrent -1 must be at least 1"},
		{domain.InstanceSectionCordonedLaunches, `{}`, "cordoned_launches: max_concurrent: required settings key is absent"},
		{domain.InstanceSectionImageBuilds, `{"max_concurrent":0}`, "image_builds.max_concurrent 0 must be at least 1"},
		{domain.InstanceSectionImageBuilds, `{}`, "image_builds: max_concurrent: required settings key is absent"},
		{domain.InstanceSectionExecution, `{}`, "execution: enabled: required settings key is absent"},
		{domain.InstanceSectionAgentBase, `{"repository_id":0,"repository":"acme/freeside"}`, "source repository_id 0"},
		{domain.InstanceSectionAgentBase, `{"repository_id":42,"repository":"freeside"}`, `source repository "freeside"`},
		{domain.InstanceSectionAgentBase, `{"repository_id":42}`, "agent_base: repository: required settings key is absent"},
		{domain.InstanceSectionCordon, settingsCordonValue(`"claude"`, settingsHex, `"/p"`, ``), "cordon.agent_cli must be an absolute path"},
		{domain.InstanceSectionCordon, settingsCordonValue(`"/c"`, settingsHex, `"/p/../q"`, ``), "cordon.projects must be a clean path"},
		{
			domain.InstanceSectionCordon, settingsCordonValue(`"/c"`, `"`+strings.Repeat("a", 63)+`"`, `"/p"`, ``),
			"cordon.agent_cli_sha256 must be 64 lowercase hex digits",
		},
		{
			domain.InstanceSectionCordon, settingsCordonValue(`"/c"`, `"`+strings.Repeat("A", 64)+`"`, `"/p"`, ``),
			"cordon.agent_cli_sha256 must be 64 lowercase hex digits",
		},
		{
			domain.InstanceSectionCordon, settingsCordonValue(`"/c"`, settingsHex, `"/p"`, `,"protected_roots":["/r","/r"]`),
			`cordon.protected_roots names "/r" twice`,
		},
		{
			domain.InstanceSectionCordon, settingsCordonValue(`"/c"`, settingsHex, `"/p"`, `,"protected_roots":["r"]`),
			"cordon.protected_roots must be an absolute path",
		},
		{domain.InstanceSectionCordon, settingsCordonValue(`"/c"`, settingsHex, `"/p"`, `,"extra":1`), "unknown"},
		{domain.InstanceSectionCordon, `{"agent_cli":"/c","agent_cli_sha256":` + settingsHex + `}`, "cordon: projects: required settings key is absent"},
		{domain.InstanceSectionExecutionHostLauncher, `{"socket":"launcher.sock"}`, "execution_host_launcher.socket must be an absolute path"},
		{domain.InstanceSectionExecutionHostLauncher, `{}`, "execution_host_launcher: socket: required settings key is absent"},
		{domain.InstanceSectionExecution, `true`, "execution: "},
		{domain.InstanceSectionHostTools, `{"container":"/c","extra":1}`, "unknown"},
		{domain.InstanceSectionHostTools, `{"container":"/c","container":"/d"}`, "duplicate"},
	} {
		_, err := domain.NewInstanceSettingsRevision(domain.InstanceSettingsInput{
			Section: tc.section, Value: json.RawMessage(tc.value), SetBy: "cli:operator",
		}, 1, settingsSetAt)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %s: error %v, want it to contain %q", tc.section, tc.value, err, tc.want)
		}
	}
	for _, tc := range []struct {
		section domain.ProjectSettingsSection
		value   string
		want    string
	}{
		{domain.ProjectSectionRepository, `{"repo":"widgets","repository_id":42,"base_ref":"main"}`, "repository.repo is not owner/name"},
		{domain.ProjectSectionRepository, `{"repo":"acme/widgets","repository_id":0,"base_ref":"main"}`, "repository.repository_id must be positive"},
		{domain.ProjectSectionRepository, `{"repo":"acme/widgets","repository_id":42,"base_ref":""}`, "repository.base_ref is required"},
		{domain.ProjectSectionRepository, `{"repo":"acme/widgets","repository_id":42}`, "repository: base_ref: required settings key is absent"},
		{domain.ProjectSectionAllowedPaths, `[]`, "allowed_paths is empty"},
		{domain.ProjectSectionAllowedPaths, `["src/**,docs/**"]`, "allowed_paths holds an empty entry or a comma"},
		{domain.ProjectSectionApprovedRecipe, `"sha256:abc"`, "approved_recipe is not a sha256 digest"},
		{domain.ProjectSectionAgentImage, `"registry.local/agent:latest"`, "agent_image is not a digest-pinned image reference"},
		{
			domain.ProjectSectionRecipeBinding,
			`{"repository":"acme/widgets","repository_id":42,"commit_sha":"abc","recipe_digest":"sha256:` + strings.Repeat("b", 64) + `"}`,
			"recipe_binding: recipe binding commit_sha",
		},
		{
			domain.ProjectSectionRecipeBinding,
			`{"repository":"acme/widgets","repository_id":42,"commit_sha":"` + strings.Repeat("c", 40) + `"}`,
			"recipe_binding: recipe_digest: required settings key is absent",
		},
		{domain.ProjectSectionHandBackLabel, `""`, "hand_back_label is required"},
		{domain.ProjectSectionWriterClass, `"credential_free_host_verification"`, `writer_class "credential_free_host_verification" is not`},
		{domain.ProjectSectionWriterClass, `"warded"`, `writer_class "warded" is not`},
		{domain.ProjectSectionWriterClass, `""`, `writer_class "" is not`},
		{domain.ProjectSectionEnabled, `{}`, "enabled: enabled: required settings key is absent"},
		{domain.ProjectSectionEnabled, `{"enabled":"yes"}`, "enabled: "},
	} {
		_, err := domain.NewProjectSettingsRevision(domain.ProjectSettingsInput{
			ProjectID: "project-widgets", Section: tc.section, Value: json.RawMessage(tc.value), SetBy: "cli:operator",
		}, 1, settingsSetAt)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %s: error %v, want it to contain %q", tc.section, tc.value, err, tc.want)
		}
	}
}

// settingsImagesValue is an images value with valid exporter and review
// images and the JSON agentBase as its agent_base.
func settingsImagesValue(agentBase string) string {
	return `{"exporter":"` + string(settingsImage("exporter")) + `","review":"` + string(settingsImage("review")) +
		`","agent_base":` + agentBase + `}`
}

// TestSettingsImagesAgentBaseIsOptional reads an images value with no
// agent_base, as one stored before the key existed: it decodes as unset and
// encodes to its own bytes. An explicit null reads the same way.
func TestSettingsImagesAgentBaseIsOptional(t *testing.T) {
	stored := `{"exporter":"` + string(settingsImage("exporter")) + `","review":"` + string(settingsImage("review")) + `"}`
	for _, value := range []string{stored, settingsImagesValue("null")} {
		settings, canonical, err := domain.DecodeInstanceSection(domain.InstanceSectionImages, json.RawMessage(value))
		if err != nil {
			t.Fatalf("DecodeInstanceSection(%s): %v", value, err)
		}
		if settings.Images.AgentBase != nil {
			t.Errorf("%s: agent_base = %q, want unset", value, *settings.Images.AgentBase)
		}
		if string(canonical) != stored {
			t.Errorf("%s: canonical value %s, want %s", value, canonical, stored)
		}
	}
}

// TestSettingsClearOnlyOptionalSections clears each section: an optional
// one clears, a required one is refused.
func TestSettingsClearOnlyOptionalSections(t *testing.T) {
	for _, section := range domain.AllInstanceSettingsSections {
		_, err := domain.NewInstanceSettingsRevision(domain.InstanceSettingsInput{Section: section, SetBy: "cli:operator"}, 1, settingsSetAt)
		if section.Optional() != (err == nil) {
			t.Errorf("clear instance %s: error %v, optional %t", section, err, section.Optional())
		}
		if err != nil && !errors.Is(err, domain.ErrRequiredSettingsSectionCleared) {
			t.Errorf("clear instance %s: error %v, want ErrRequiredSettingsSectionCleared", section, err)
		}
	}
	for _, section := range domain.AllProjectSettingsSections {
		_, err := domain.NewProjectSettingsRevision(domain.ProjectSettingsInput{
			ProjectID: "project-widgets", Section: section, SetBy: "cli:operator",
		}, 1, settingsSetAt)
		if section.Optional() != (err == nil) {
			t.Errorf("clear project %s: error %v, optional %t", section, err, section.Optional())
		}
	}
}

// TestSettingsRecordFoldsAndNamesAMissingSection folds a later value over an
// earlier one and a clear over a value, and refuses settings that lack a
// required section, naming it.
func TestSettingsRecordFoldsAndNamesAMissingSection(t *testing.T) {
	revisions := []domain.InstanceSettingsRevision{
		instanceRevision(t, 1, domain.InstanceSectionSeedRoot, json.RawMessage(`"/rig/seed"`)),
		instanceRevision(t, 2, domain.InstanceSectionManualSubmissionConfig, json.RawMessage(`"/rig/manual.json"`)),
		instanceRevision(t, 3, domain.InstanceSectionSeedRoot, json.RawMessage(`"/rig/seed-2"`)),
		instanceRevision(t, 4, domain.InstanceSectionManualSubmissionConfig, nil),
	}
	record, err := domain.NewInstanceSettingsRecord(revisions)
	if err != nil {
		t.Fatal(err)
	}
	if record.Revision != 4 || len(record.Sections) != 1 || record.Sections[0].Revision != 3 {
		t.Fatalf("record %+v, want head 4 holding seed_root at revision 3", record)
	}
	_, err = record.Settings()
	if !errors.Is(err, domain.ErrSettingsSectionMissing) || !strings.Contains(err.Error(), "host_tools") {
		t.Fatalf("Settings error %v, want host_tools named as missing", err)
	}

	if _, err := domain.NewInstanceSettingsRecord(revisions[1:]); !errors.Is(err, domain.ErrSettingsRevisionOrder) {
		t.Fatalf("fold from revision 2: error %v, want ErrSettingsRevisionOrder", err)
	}

	projectRecord, err := domain.NewProjectSettingsRecord("project-widgets", []domain.ProjectSettingsRevision{
		projectRevision(t, 1, domain.ProjectSectionAllowedPaths, json.RawMessage(`["src/**"]`)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectRecord.Settings(); !errors.Is(err, domain.ErrSettingsSectionMissing) ||
		!strings.Contains(err.Error(), "repository") {
		t.Fatalf("project Settings error %v, want repository named as missing", err)
	}
	if _, err := domain.NewProjectSettingsRecord("project-other", projectRecord.Sections); err == nil {
		t.Fatal("folding another project's revisions succeeded")
	}
}

func TestSettingsRevisionRefusesAMalformedSetter(t *testing.T) {
	for name, edit := range map[string]func(*domain.InstanceSettingsRevision){
		"no set_by":       func(r *domain.InstanceSettingsRevision) { r.SetBy = "" },
		"no set_at":       func(r *domain.InstanceSettingsRevision) { r.SetAt = time.Time{} },
		"set_at not UTC":  func(r *domain.InstanceSettingsRevision) { r.SetAt = r.SetAt.In(time.FixedZone("X", 3600)) },
		"zero revision":   func(r *domain.InstanceSettingsRevision) { r.Revision = 0 },
		"unknown section": func(r *domain.InstanceSettingsRevision) { r.Section = "listen" },
	} {
		r := instanceRevision(t, 1, domain.InstanceSectionSeedRoot, json.RawMessage(`"/rig/seed"`))
		edit(&r)
		if err := r.Validate(); err == nil {
			t.Errorf("%s: Validate passed", name)
		}
	}
	if _, err := domain.ParseInstanceSettingsSection("listen"); !errors.Is(err, domain.ErrUnknownSettingsSection) {
		t.Errorf("ParseInstanceSettingsSection(listen): %v", err)
	}
	if _, err := domain.ParseProjectSettingsSection("checkout"); !errors.Is(err, domain.ErrUnknownSettingsSection) {
		t.Errorf("ParseProjectSettingsSection(checkout): %v", err)
	}
}

// TestExecutionPauseReadsAloneAndFollowsTheFold pins the pause read prod's
// start makes: it answers from a record that holds no run section, follows a
// later state, and reads none after a clear.
func TestExecutionPauseReadsAloneAndFollowsTheFold(t *testing.T) {
	var revisions []domain.InstanceSettingsRevision
	for i, value := range []string{`{"state":"requested"}`, `{"state":"released"}`, ``} {
		revisions = append(revisions, instanceRevision(t, i+1, domain.InstanceSectionExecutionPause, json.RawMessage(value)))
		record, err := domain.NewInstanceSettingsRecord(revisions)
		if err != nil {
			t.Fatal(err)
		}
		pause, err := record.ExecutionPause()
		if err != nil {
			t.Fatal(err)
		}
		want := map[int]domain.ExecutionPauseState{0: domain.ExecutionPauseRequested, 1: domain.ExecutionPauseReleased}[i]
		if want == "" {
			if pause != nil {
				t.Fatalf("after the clear, pause = %+v, want none", pause)
			}
			continue
		}
		if pause == nil || pause.State != want {
			t.Fatalf("revision %d: pause = %+v, want %s", i+1, pause, want)
		}
	}
}

// TestExecutionSwitchesReadAloneAndDefaultOff pins the start's reads of the
// two switches: each answers from a record that holds no run section, an
// unset section and an explicit false read as off, and a clear turns a set
// switch back off.
func TestExecutionSwitchesReadAloneAndDefaultOff(t *testing.T) {
	values := []string{`{"enabled":true}`, `{"enabled":false}`, `{"enabled":true}`, ``}
	want := []bool{true, false, true, false}
	var instanceRevisions []domain.InstanceSettingsRevision
	var projectRevisions []domain.ProjectSettingsRevision
	for _, check := range []func() (bool, error){
		func() (bool, error) {
			record, err := domain.NewInstanceSettingsRecord(nil)
			if err != nil {
				return false, err
			}
			return record.ExecutionEnabled()
		},
		func() (bool, error) {
			record, err := domain.NewProjectSettingsRecord("project-widgets", nil)
			if err != nil {
				return false, err
			}
			return record.Enabled()
		},
	} {
		if on, err := check(); err != nil || on {
			t.Fatalf("unset switch: on %t, error %v; want off", on, err)
		}
	}
	for i, value := range values {
		instanceRevisions = append(instanceRevisions,
			instanceRevision(t, i+1, domain.InstanceSectionExecution, json.RawMessage(value)))
		instanceRecord, err := domain.NewInstanceSettingsRecord(instanceRevisions)
		if err != nil {
			t.Fatal(err)
		}
		if on, err := instanceRecord.ExecutionEnabled(); err != nil || on != want[i] {
			t.Fatalf("execution after revision %d: on %t, error %v; want %t", i+1, on, err, want[i])
		}
		projectRevisions = append(projectRevisions,
			projectRevision(t, i+1, domain.ProjectSectionEnabled, json.RawMessage(value)))
		projectRecord, err := domain.NewProjectSettingsRecord("project-widgets", projectRevisions)
		if err != nil {
			t.Fatal(err)
		}
		if on, err := projectRecord.Enabled(); err != nil || on != want[i] {
			t.Fatalf("enabled after revision %d: on %t, error %v; want %t", i+1, on, err, want[i])
		}
	}
}

// TestApprovedRecipeReadsAlone pins the read the store's open-time policy
// takes: the recipe answers from a record that holds no other section, and
// an unset section answers not set rather than an error.
func TestApprovedRecipeReadsAlone(t *testing.T) {
	record, err := domain.NewProjectSettingsRecord("project-widgets", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := record.ApprovedRecipe(); ok || err != nil {
		t.Fatalf("unset recipe: ok %t, error %v; want not set", ok, err)
	}
	recipe := domain.Digest("sha256:" + strings.Repeat("a", 64))
	record, err = domain.NewProjectSettingsRecord("project-widgets", []domain.ProjectSettingsRevision{
		projectRevision(t, 1, domain.ProjectSectionApprovedRecipe, json.RawMessage(`"`+string(recipe)+`"`)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := record.ApprovedRecipe(); !ok || err != nil || got != recipe {
		t.Fatalf("recipe: %q, ok %t, error %v; want %q", got, ok, err, recipe)
	}
}

// TestImagesAndAgentImageReadAlone pins the single-section reads registry
// retirement uses: each answers on a record lacking the other required
// sections and reports ok=false when unset.
func TestImagesAndAgentImageReadAlone(t *testing.T) {
	emptyInstance, err := domain.NewInstanceSettingsRecord(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := emptyInstance.Images(); ok || err != nil {
		t.Fatalf("unset images: ok %t, error %v; want not set", ok, err)
	}
	wantImages := domain.InstanceImageSettings{
		Exporter:  settingsImage("exporter"),
		Review:    settingsImage("review"),
		AgentBase: new(settingsImage("agent-claude")),
	}
	imagesRaw, err := json.Marshal(wantImages)
	if err != nil {
		t.Fatal(err)
	}
	instanceRecord, err := domain.NewInstanceSettingsRecord([]domain.InstanceSettingsRevision{
		instanceRevision(t, 1, domain.InstanceSectionImages, imagesRaw),
	})
	if err != nil {
		t.Fatal(err)
	}
	gotImages, ok, err := instanceRecord.Images()
	if !ok || err != nil || gotImages.Exporter != wantImages.Exporter ||
		gotImages.Review != wantImages.Review ||
		gotImages.AgentBase == nil || *gotImages.AgentBase != *wantImages.AgentBase {
		t.Fatalf("images = %+v, ok %t, err %v; want %+v", gotImages, ok, err, wantImages)
	}

	emptyProject, err := domain.NewProjectSettingsRecord("project-widgets", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := emptyProject.AgentImage(); ok || err != nil {
		t.Fatalf("unset agent_image: ok %t, error %v; want not set", ok, err)
	}
	wantAgent := settingsImage("agent")
	agentRaw, err := json.Marshal(wantAgent)
	if err != nil {
		t.Fatal(err)
	}
	projectRecord, err := domain.NewProjectSettingsRecord("project-widgets", []domain.ProjectSettingsRevision{
		projectRevision(t, 1, domain.ProjectSectionAgentImage, agentRaw),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := projectRecord.AgentImage(); !ok || err != nil || got != wantAgent {
		t.Fatalf("agent_image = %q, ok %t, err %v; want %q", got, ok, err, wantAgent)
	}
}

// TestImageBuildLimitReadsOneWhenUnset pins the limit the daemon reads at
// start: one when the section is unset, the section's value when set.
func TestImageBuildLimitReadsOneWhenUnset(t *testing.T) {
	if limit := (domain.InstanceSettings{}).ImageBuildLimit(); limit != 1 {
		t.Fatalf("unset limit = %d, want 1", limit)
	}
	if limit := instanceSettingsFixture().ImageBuildLimit(); limit != 2 {
		t.Fatalf("set limit = %d, want 2", limit)
	}
}

// TestUncordonedSettingsReadOffUnlessSetOn pins the fold of the Simulator
// and desktop-control sections: each reads off when unset and when set to
// {"enabled": false}, reads on only when set on, and follows a later
// revision, including a clear.
func TestUncordonedSettingsReadOffUnlessSetOn(t *testing.T) {
	steps := []struct {
		section            domain.ProjectSettingsSection
		value              string
		simulator, desktop bool
	}{
		{domain.ProjectSectionSimulator, `{"enabled":false}`, false, false},
		{domain.ProjectSectionSimulator, `{"enabled":true}`, true, false},
		{domain.ProjectSectionDesktopControl, `{"enabled":true}`, true, true},
		{domain.ProjectSectionSimulator, ``, false, true},
	}
	if simulator, desktop := projectSettingsFixture().Uncordoned(); simulator || desktop {
		t.Fatalf("unset settings read simulator %t, desktop %t; want both off", simulator, desktop)
	}
	revisions := []domain.ProjectSettingsRevision{}
	for _, section := range domain.AllProjectSettingsSections {
		value, err := projectSettingsFixture().SectionValue(section)
		if err != nil {
			t.Fatal(err)
		}
		if value != nil {
			revisions = append(revisions, projectRevision(t, len(revisions)+1, section, value))
		}
	}
	for _, step := range steps {
		revisions = append(revisions, projectRevision(t, len(revisions)+1, step.section, json.RawMessage(step.value)))
		record, err := domain.NewProjectSettingsRecord("project-widgets", revisions)
		if err != nil {
			t.Fatal(err)
		}
		settings, err := record.Settings()
		if err != nil {
			t.Fatal(err)
		}
		if simulator, desktop := settings.Uncordoned(); simulator != step.simulator || desktop != step.desktop {
			t.Fatalf("after %s = %q: simulator %t, desktop %t; want %t, %t",
				step.section, step.value, simulator, desktop, step.simulator, step.desktop)
		}
	}
}

func TestSettingsKeysTaggedOmitemptyMayBeLeftOut(t *testing.T) {
	for _, tc := range []struct {
		section domain.InstanceSettingsSection
		value   string
	}{
		{domain.InstanceSectionMacosVerification, `{"root":"/m","slots":["fvslot1"],"xcode_build":"17A100","swift":"swiftlang-6.2"}`},
		{domain.InstanceSectionCordon, settingsCordonValue(`"/c"`, settingsHex, `"/p"`, ``)},
	} {
		if _, _, err := domain.DecodeInstanceSection(tc.section, json.RawMessage(tc.value)); err != nil {
			t.Errorf("%s without its optional key: %v", tc.section, err)
		}
	}
	_, _, err := domain.DecodeInstanceSection(domain.InstanceSectionMacosVerification,
		json.RawMessage(`{"root":"/m","slots":["fvslot1"],"swift":"swiftlang-6.2"}`))
	if !errors.Is(err, domain.ErrSettingsKeyMissing) || !strings.Contains(err.Error(), "xcode_build") {
		t.Errorf("macos_verification without xcode_build: error %v, want ErrSettingsKeyMissing naming it", err)
	}
}

func TestSettingsValueRefusesInvalidUTF8AndAnOversizedValue(t *testing.T) {
	if _, _, err := domain.DecodeInstanceSection(domain.InstanceSectionSeedRoot,
		json.RawMessage("\"/rig/seed\xff\"")); err == nil {
		t.Error("a seed_root holding invalid UTF-8 decoded")
	}
	if _, _, err := domain.DecodeProjectSection(domain.ProjectSectionAllowedPaths,
		json.RawMessage(`["`+strings.Repeat("a", 64<<10)+`"]`)); err == nil {
		t.Error("an allowed_paths value over 64 KiB decoded")
	}
}

func TestSettingsRevisionStoresItsTimeInUTC(t *testing.T) {
	setAt := settingsSetAt.In(time.FixedZone("X", 3600))
	instance, err := domain.NewInstanceSettingsRevision(domain.InstanceSettingsInput{
		Section: domain.InstanceSectionSeedRoot, Value: json.RawMessage(`"/rig/seed"`), SetBy: "cli:operator",
	}, 1, setAt)
	if err != nil || instance.SetAt.Location() != time.UTC || !instance.SetAt.Equal(settingsSetAt) {
		t.Errorf("instance revision set_at %v, error %v; want %v in UTC", instance.SetAt, err, settingsSetAt)
	}
	project, err := domain.NewProjectSettingsRevision(domain.ProjectSettingsInput{
		ProjectID: "project-widgets", Section: domain.ProjectSectionAllowedPaths,
		Value: json.RawMessage(`["src/**"]`), SetBy: "cli:operator",
	}, 1, setAt)
	if err != nil || project.SetAt.Location() != time.UTC || !project.SetAt.Equal(settingsSetAt) {
		t.Errorf("project revision set_at %v, error %v; want %v in UTC", project.SetAt, err, settingsSetAt)
	}
}

func TestSettingsSectionValueIsNilForAnUnsetSection(t *testing.T) {
	if value, err := (domain.InstanceSettings{}).SectionValue(domain.InstanceSectionJudgment); value != nil || err != nil {
		t.Errorf("unset judgment = %s, %v; want nil", value, err)
	}
	if value, err := (domain.ProjectSettings{}).SectionValue(domain.ProjectSectionHandBackLabel); value != nil || err != nil {
		t.Errorf("unset hand_back_label = %s, %v; want nil", value, err)
	}
}

func TestAgentBaseReadsAlone(t *testing.T) {
	empty, err := domain.NewInstanceSettingsRecord(nil)
	if err != nil {
		t.Fatal(err)
	}
	if base, err := empty.AgentBase(); base != nil || err != nil {
		t.Fatalf("unset agent_base = %+v, %v; want nil", base, err)
	}
	record, err := domain.NewInstanceSettingsRecord([]domain.InstanceSettingsRevision{
		instanceRevision(t, 1, domain.InstanceSectionAgentBase, json.RawMessage(`{"repository_id":42,"repository":"acme/freeside"}`)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if base, err := record.AgentBase(); err != nil || base == nil || *base != (domain.AgentBaseSettings{RepositoryID: 42, Repository: "acme/freeside"}) {
		t.Fatalf("agent_base = %+v, %v; want acme/freeside at 42", base, err)
	}
}

func TestSettingsRecordListsSectionsInRegistrationOrder(t *testing.T) {
	instance, err := domain.NewInstanceSettingsRecord([]domain.InstanceSettingsRevision{
		instanceRevision(t, 1, domain.InstanceSectionSeedRoot, json.RawMessage(`"/rig/seed"`)),
		instanceRevision(t, 2, domain.InstanceSectionHostTools, json.RawMessage(`{"container":"/usr/local/bin/container"}`)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(instance.Sections) != 2 || instance.Sections[0].Section != domain.InstanceSectionHostTools {
		t.Errorf("instance record sections %+v, want host_tools first", instance.Sections)
	}
	project, err := domain.NewProjectSettingsRecord("project-widgets", []domain.ProjectSettingsRevision{
		projectRevision(t, 1, domain.ProjectSectionAllowedPaths, json.RawMessage(`["src/**"]`)),
		projectRevision(t, 2, domain.ProjectSectionRepository, json.RawMessage(`{"repo":"acme/widgets","repository_id":42,"base_ref":"main"}`)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(project.Sections) != 2 || project.Sections[0].Section != domain.ProjectSectionRepository {
		t.Errorf("project record sections %+v, want repository first", project.Sections)
	}
}

func TestProjectSettingsRecordRefusesAGapInItsRevisions(t *testing.T) {
	_, err := domain.NewProjectSettingsRecord("project-widgets", []domain.ProjectSettingsRevision{
		projectRevision(t, 2, domain.ProjectSectionAllowedPaths, json.RawMessage(`["src/**"]`)),
	})
	if !errors.Is(err, domain.ErrSettingsRevisionOrder) {
		t.Errorf("fold from revision 2: error %v, want ErrSettingsRevisionOrder", err)
	}
}

func TestInstanceSettingsValidateSkipsUnsetOptionalSectionsAndRefusesAnEmptyRequiredOne(t *testing.T) {
	t.Parallel()
	settings := instanceSettingsFixture()
	settings.Judgment, settings.ManualSubmissionConfig, settings.MacosVerification = nil, nil, nil
	settings.ExecutionPause, settings.CordonedLaunches, settings.Execution = nil, nil, nil
	settings.ImageBuilds, settings.AgentBase, settings.Cordon, settings.ExecutionHostLauncher = nil, nil, nil, nil
	if err := settings.Validate(); err != nil {
		t.Fatalf("Validate with every optional section unset = %v, want nil", err)
	}
	settings.SeedRoot = ""
	if err := settings.Validate(); err == nil {
		t.Fatal("Validate accepted an empty seed_root")
	}
}
