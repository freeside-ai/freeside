package agentbaseline_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func claudeRecords() (domain.ClientEnrollment, domain.AuthIdentity) {
	return domain.ClientEnrollment{
		ID: "claude-a/claude_code", AuthIdentityID: "claude-a",
		HarnessClient: domain.HarnessClientClaudeCode, Route: agentbaseline.DefaultClaudeRoute,
		AuthMethod: domain.AuthMethodSetupToken, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: "operator@example.com",
	}, domain.AuthIdentity{
		ID: "claude-a", Provider: "claude", AuthStoreMutationLease: true,
		Enabled: true, AccountBinding: "operator@example.com", CostOwner: "operator",
		Interim: domain.InterimClientFacts{AuthStoreVolume: "claude-cred", RefreshStrategy: domain.RefreshOnDemand},
	}
}

func codexRecords() (domain.ClientEnrollment, domain.AuthIdentity) {
	return domain.ClientEnrollment{
		ID: "codex-a/codex_cli", AuthIdentityID: "codex-a",
		HarnessClient: domain.HarnessClientCodexCLI, Route: agentbaseline.DefaultCodexRoute,
		AuthMethod: domain.AuthMethodOAuth, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: "acct-1",
	}, domain.AuthIdentity{
		ID: "codex-a", Provider: "openai", AuthStoreMutationLease: true,
		Enabled: true, AccountBinding: "acct-1", CostOwner: "operator",
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: "/private/auth.json", RefreshStrategy: domain.RefreshOnDemand,
			SupportsReadOnlyAuthSnapshot: true,
		},
	}
}

func prompt(name string) agentbaseline.Prompt {
	return agentbaseline.Prompt{Name: name, Digest: domain.Digest(contentaddr.Sum([]byte(name)))}
}

const (
	judgmentModel     = "claude-judgment-test"
	shadowReviewModel = "claude-shadow-review-test"
	specifierModel    = "claude-specifier-test"
	implementerModel  = "claude-implementer-test"
)

func names(enrollment domain.ClientEnrollment, model, effort string) domain.AgentSelectionNames {
	return domain.AgentSelectionNames{Enrollment: string(enrollment.ID), Model: model, Effort: effort}
}

func assertLines(t *testing.T, tree agenttree.Tree, want map[domain.RoleName]domain.AgentSelectionNames) {
	t.Helper()
	lineup := must(tree.ResolveLineup())
	for role, names := range want {
		if line, ok := lineup.Line(role); !ok || line.Names != names {
			t.Fatalf("lineup line for %s = %+v, %v; want %+v", role, line, ok, names)
		}
	}
}

func resolveLine(
	t *testing.T, tree agenttree.Tree, names domain.AgentSelectionNames, launch domain.LaunchSpec,
	enrollment domain.ClientEnrollment, identity domain.AuthIdentity,
) domain.AgentSelection {
	t.Helper()
	adapter, err := tree.AdapterForLaunch(enrollment.HarnessClient, launch, names.Effort)
	if err != nil {
		t.Fatalf("adapter for %+v: %v", names, err)
	}
	selection, err := domain.ResolveAgentSelection(domain.AgentSelectionInput{
		Names: names, Identity: identity, Enrollment: enrollment, Adapter: adapter,
		Models: tree.RouteModels(enrollment.Route),
	})
	if err != nil {
		t.Fatalf("resolve %+v: %v", names, err)
	}
	return selection
}

func writers() map[domain.RoleName]agentbaseline.Selection {
	return map[domain.RoleName]agentbaseline.Selection{
		domain.RoleSpecifier:   {Model: specifierModel, Effort: domain.EffortHigh},
		domain.RoleImplementer: {Model: implementerModel, Effort: domain.EffortHigh},
		domain.RoleRemediator:  {Model: implementerModel, Effort: domain.EffortHigh},
	}
}

func input(shadow bool) agentbaseline.TreeInput {
	claude, _ := claudeRecords()
	codex, _ := codexRecords()
	in := agentbaseline.TreeInput{
		ClaudeEnrollment: claude, CodexEnrollment: &codex, Writers: writers(),
		ReviewModel: "gpt-5.6-sol", ReviewEffort: domain.EffortMax, JudgmentEffort: domain.EffortMedium,
		TermsBasisDate: "2026-10-01",
		Prompts: map[domain.RoleName]agentbaseline.Prompt{
			domain.RoleSpecifier: prompt("specifier"), domain.RoleImplementer: prompt("implementer"),
			domain.RoleRemediator: prompt("remediator"), domain.RoleReviewer: prompt("review"),
		},
	}
	if shadow {
		in.Prompts[domain.RoleShadowReviewer] = prompt("shadow-review")
		in.ShadowReviewModel, in.ShadowReviewEffort = shadowReviewModel, domain.EffortHigh
	}
	return in
}

func TestBaselineTreeRoundTripsAndResolves(t *testing.T) {
	tree := must(agentbaseline.Tree(input(true)))
	files := must(agenttree.Render(tree))
	for path := range files {
		if strings.HasSuffix(path, ".attended") {
			t.Fatalf("baseline tree renders %s", path)
		}
	}
	parsed := must(agenttree.Parse(files))
	if !reflect.DeepEqual(parsed, tree) {
		t.Fatalf("baseline tree changed across its round trip:\n%+v\n%+v", parsed, tree)
	}
	claude, claudeIdentity := claudeRecords()
	codex, codexIdentity := codexRecords()
	assertLines(t, parsed, map[domain.RoleName]domain.AgentSelectionNames{
		domain.RoleSpecifier:      names(claude, specifierModel, "high"),
		domain.RoleImplementer:    names(claude, implementerModel, "high"),
		domain.RoleRemediator:     names(claude, implementerModel, "high"),
		domain.RoleReviewer:       names(codex, "gpt-5.6-sol", "xhigh"),
		domain.RoleShadowReviewer: names(claude, shadowReviewModel, "high"),
	})
	lineup := must(parsed.ResolveLineup())
	implementation := must(agentbaseline.Launch(domain.StageNameImplementation))
	for _, role := range []domain.RoleName{domain.RoleSpecifier, domain.RoleImplementer, domain.RoleShadowReviewer} {
		line, _ := lineup.Line(role)
		selection := resolveLine(t, parsed, line.Names, implementation, claude, claudeIdentity)
		if selection.AdapterDigest != must(agentbaseline.ClaudeWardAdapter()).Digest {
			t.Fatalf("%s line resolves on adapter %s", role, selection.AdapterDigest)
		}
	}
	review, _ := lineup.Line(domain.RoleReviewer)
	adapter := must(parsed.AdapterForLaunch(domain.HarnessClientCodexCLI,
		must(agentbaseline.Launch(domain.StageNameReview)), review.Names.Effort,
		domain.LaunchCapAuxiliaryInferenceControl))
	if adapter.AdapterBuild != "codex_review_v2" {
		t.Fatalf("review line runs on %s", adapter.AdapterBuild)
	}
	must(domain.ResolveAgentSelection(domain.AgentSelectionInput{
		Names: review.Names, Identity: codexIdentity, Enrollment: codex, Adapter: adapter,
	}))
}

func renderedTree(t *testing.T, in agentbaseline.TreeInput) []byte {
	t.Helper()
	files := must(agenttree.Render(must(agentbaseline.Tree(in))))
	var out strings.Builder
	for _, path := range slices.Sorted(maps.Keys(files)) {
		out.WriteString("=== " + path + "\n")
		out.Write(files[path])
	}
	return []byte(out.String())
}

func TestBaselineTreeRendersTheRecordedFiles(t *testing.T) {
	golden.Assert(t, "baseline_tree", renderedTree(t, input(true)))
}

const escalatedSpecifierModel = "claude-specifier-escalated-test"

func TestBaselineTreeEmitsTheEscalatedSpecifier(t *testing.T) {
	in := input(true)
	in.SpecifierEscalated = &agentbaseline.Selection{Model: escalatedSpecifierModel, Effort: domain.EffortMax}
	golden.Assert(t, "baseline_tree_escalated", renderedTree(t, in))

	tree := must(agenttree.Parse(must(agenttree.Render(must(agentbaseline.Tree(in))))))
	claudeEnrollment, claudeIdentity := claudeRecords()
	lineup := must(tree.ResolveLineup())
	line, _ := lineup.Line(domain.RoleSpecifier)
	counterpart, ok := lineup.EscalatedCounterpart(domain.RoleSpecifier, string(claudeEnrollment.ID))
	if !ok || counterpart.Names != names(claudeEnrollment, escalatedSpecifierModel, "max") ||
		counterpart.PromptDigest != line.PromptDigest ||
		line.Names != names(claudeEnrollment, specifierModel, "high") {
		t.Fatalf("escalated line = %+v, %t beside the specifier line %+v", counterpart, ok, line)
	}
	resolveLine(t, tree, counterpart.Names, must(agentbaseline.Launch(domain.StageNameSpecification)),
		claudeEnrollment, claudeIdentity)
}

func TestBaselineTreeNamesTheJudgmentSelectionForJudgmentRoles(t *testing.T) {
	in := input(false)
	in.JudgmentModel = judgmentModel
	roles := agentbaseline.JudgmentRoles()
	want := []domain.RoleName{
		domain.RoleDiagnostic, domain.RoleTaskNamer, domain.RolePublicationAuthor,
		domain.RoleFindingClassifier, domain.RoleFindingAdjudicator, domain.RoleDriftAuditor,
		domain.RoleAttentionDiscussion, domain.RoleTriager,
	}
	if !slices.Equal(roles, want) {
		t.Fatalf("judgment roles = %v, want %v", roles, want)
	}
	for _, role := range roles {
		if role != domain.RolePublicationAuthor {
			in.Prompts[role] = prompt(string(role))
		}
	}
	tree := must(agenttree.Parse(must(agenttree.Render(must(agentbaseline.Tree(in))))))
	enrollment, _ := claudeRecords()
	adapter := must(agentbaseline.ClaudeCallAdapter())
	var carried bool
	for _, a := range tree.Adapters {
		carried = carried || (a.Name == agentbaseline.ClaudeCallAdapterName && a.Fragment.Digest == adapter.Digest)
	}
	if !carried || adapter.HarnessBuild != agentbaseline.ClaudeCallHarnessBuild {
		t.Fatalf("call adapter %+v carried %t", adapter, carried)
	}
	for _, capability := range []domain.LaunchCapability{
		domain.LaunchCapReadTools, domain.LaunchCapMutationTools, domain.LaunchCapRouteStoreContract,
	} {
		if adapter.LaunchCapabilities.Has(capability) {
			t.Fatalf("call adapter declares %s", capability)
		}
	}

	lineup := must(tree.ResolveLineup())
	for _, role := range roles {
		line, ok := lineup.Line(role)
		if role == domain.RolePublicationAuthor {
			if ok {
				t.Fatalf("publication author line without a prompt: %+v", line)
			}
			continue
		}
		if !ok || line.Names != names(enrollment, judgmentModel, "medium") || line.PromptName != string(role) {
			t.Fatalf("lineup line for %s = %+v, %v", role, line, ok)
		}
	}
	assertLines(t, tree, map[domain.RoleName]domain.AgentSelectionNames{
		domain.RoleSpecifier: names(enrollment, specifierModel, "high"),
	})
	for _, proved := range must(agentbaseline.Adapters()) {
		if proved.Digest == adapter.Digest {
			t.Fatal("the call adapter is in the conformance set")
		}
	}
}

var rolesOff = map[domain.RoleName]string{
	domain.RoleBriefer: "no judgment site is built, so nothing asks for its work",
}

func TestBaselineLineupCoversEveryRole(t *testing.T) {
	in := input(true)
	in.JudgmentModel = judgmentModel
	for _, role := range agentbaseline.JudgmentRoles() {
		in.Prompts[role] = prompt(string(role))
	}
	tree := must(agenttree.Parse(must(agenttree.Render(must(agentbaseline.Tree(in))))))

	keys := map[string]bool{}
	for _, line := range tree.Lineup {
		if !slices.Contains(domain.AllRoleNames, domain.RoleName(line.Key)) {
			t.Errorf("lineup key %q is not a role name", line.Key)
		}
		if keys[line.Key] {
			t.Errorf("lineup key %q appears twice", line.Key)
		}
		keys[line.Key] = true
	}
	for _, role := range domain.AllRoleNames {
		reason, off := rolesOff[role]
		switch {
		case keys[string(role)] && off:
			t.Errorf("role %s has a lineup line and is listed as off (%s)", role, reason)
		case !keys[string(role)] && !off:
			t.Errorf("role %s has no baseline lineup line and no reason in rolesOff", role)
		case off && reason == "":
			t.Errorf("role %s is listed as off with no reason", role)
		}
	}
	for role := range rolesOff {
		if !slices.Contains(domain.AllRoleNames, role) {
			t.Errorf("rolesOff names %q, which is not a role", role)
		}
	}
}

func TestDeclaredCapabilitiesCoverTheWriterLaunchesOnly(t *testing.T) {
	provedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	claude := must(agentbaseline.ClaudeWardAdapter())
	codex := must(agentbaseline.CodexReviewAdapter())
	codexV1 := must(agentbaseline.CodexReviewAdapterV1())
	codexWriter := must(agentbaseline.CodexImplementationAdapter())
	byDigest := map[domain.Digest]domain.AdapterConformance{}
	for _, adapter := range []domain.AdapterFragment{claude, codex, codexV1, codexWriter} {
		byDigest[adapter.Digest] = must(domain.NewAdapterConformance(domain.AdapterConformanceInput{
			AdapterDigest: adapter.Digest, RunnerClass: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: domain.ConformancePassed,
			ProvedCapabilities: adapter.LaunchCapabilities, ProvedAt: provedAt,
		}))
	}
	for _, stage := range []domain.StageName{domain.StageNameSpecification, domain.StageNameImplementation} {
		launch := must(agentbaseline.Launch(stage))
		for _, adapter := range []domain.AdapterFragment{claude, codexWriter} {
			if err := domain.ValidateAdapterLaunchCoverage(byDigest[adapter.Digest], adapter.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, launch); err != nil {
				t.Fatalf("%s launch on %s: %v", stage, adapter.AdapterBuild, err)
			}
		}
		for _, adapter := range []domain.AdapterFragment{codex, codexV1} {
			err := domain.ValidateAdapterLaunchCoverage(byDigest[adapter.Digest], adapter.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, launch)
			if !errors.Is(err, domain.ErrLaunchCapabilityUnproved) {
				t.Fatalf("%s launch on %s = %v", stage, adapter.AdapterBuild, err)
			}
		}
	}
	review := must(agentbaseline.Launch(domain.StageNameReview))
	missingCodexWriter := domain.MissingLaunchCapabilities(codexWriter.LaunchCapabilities, review.RequiredCapabilities())
	if !slices.Equal(missingCodexWriter, []domain.LaunchCapability{
		domain.LaunchCapAuxiliaryInferenceControl, domain.LaunchCapReadTools,
	}) {
		t.Fatalf("review launch on the Codex writer adapter misses %v, want read tools and auxiliary-inference control",
			missingCodexWriter)
	}
	for _, adapter := range []domain.AdapterFragment{claude, codex, codexV1} {
		err := domain.ValidateAdapterLaunchCoverage(byDigest[adapter.Digest], adapter.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, review)
		if !errors.Is(err, domain.ErrLaunchCapabilityUnproved) {
			t.Fatalf("review launch on %s = %v, want %v", adapter.AdapterBuild, err, domain.ErrLaunchCapabilityUnproved)
		}
		missing := domain.MissingLaunchCapabilities(adapter.LaunchCapabilities, review.RequiredCapabilities())
		if !slices.Equal(missing, []domain.LaunchCapability{domain.LaunchCapAuxiliaryInferenceControl}) {
			t.Fatalf("review launch on %s misses %v, want only auxiliary-inference control", adapter.AdapterBuild, missing)
		}
	}
	if _, err := agentbaseline.Launch(domain.StageNameVerification); !errors.Is(err, domain.ErrInvalidStageName) {
		t.Fatalf("verification launch = %v", err)
	}
}

func TestHarnessBuildsMatchTheImagePins(t *testing.T) {
	for _, tc := range []struct{ image, arg, prefix, build string }{
		{"agent-claude", "CLAUDE_CODE_VERSION", "claude-code ", agentbaseline.ClaudeCodeHarnessBuild},
		{"agent-codex", "CODEX_VERSION", "codex-cli ", agentbaseline.CodexHarnessBuild},
		{"agent-agy", "AGY_VERSION", "agy ", agentbaseline.AntigravityHarnessBuild},
	} {
		path := filepath.Join("..", "..", "..", "images", tc.image, "Containerfile")
		body, err := os.ReadFile(path) //nolint:gosec // G304: fixed repository path
		if err != nil {
			t.Fatal(err)
		}
		match := regexp.MustCompile(`(?m)^ARG ` + tc.arg + `=(\S+)$`).FindSubmatch(body)
		if match == nil {
			t.Fatalf("%s pins no %s", path, tc.arg)
		}
		if want := tc.prefix + string(match[1]); tc.build != want {
			t.Fatalf("harness build %q, image pins %q", tc.build, want)
		}
	}
}

const claudeBuiltinPluginsMeasuredOn = "claude-code 2.1.319"

var claudeBuiltinPlugins = []string{
	"cc-plugin-sec-default", "cc-plugin-agents-md", "cc-plugin-telemetry",
	"cc-plugin-privacy", "cc-plugin-plugin-authoring", "cc-plugin-mods-guide",
	"cc-plugin-tips", "cc-plugin-mermaid", "cc-plugin-responsive-mode",
	"cc-plugin-diff", "cc-plugin-you-should-know", "cc-plugin-easel",
	"cc-plugin-claude-platform", "cc-plugin-claude-test",
}

func TestClaudeImageDisablesEveryBuiltinPlugin(t *testing.T) {
	if claudeBuiltinPluginsMeasuredOn != agentbaseline.ClaudeCodeHarnessBuild {
		t.Fatalf("the Claude CLI pin moved to %q, but the built-in plugin list was measured on %q. "+
			"List the cc-plugin-* ids the new bundle's built-in plugin registration names "+
			"(the strings of the npm linux-arm64 binary, near builtinPluginsInitialized), "+
			"set them all to false under enabledPlugins in images/agent-claude/managed-settings.json, "+
			"and update claudeBuiltinPlugins and this constant together",
			agentbaseline.ClaudeCodeHarnessBuild, claudeBuiltinPluginsMeasuredOn)
	}
	path := filepath.Join("..", "..", "..", "images", "agent-claude", "managed-settings.json")
	body, err := os.ReadFile(path) //nolint:gosec // G304: fixed repository path
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := strictjson.Decode(body, &got, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	plugins := map[string]any{}
	for _, name := range claudeBuiltinPlugins {
		plugins[name+"@builtin"] = false
	}
	want := map[string]any{
		"autoUpdates":    false,
		"env":            map[string]any{"DISABLE_AUTOUPDATER": "1"},
		"enabledPlugins": plugins,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %v, want %v", path, got, want)
	}
}

func claudeReviewRecords() (domain.ClientEnrollment, domain.AuthIdentity) {
	enrollment, identity := claudeRecords()
	enrollment.ID, enrollment.AuthIdentityID, enrollment.Route = "claude-r/claude_code", "claude-r", "anthropic_review"
	enrollment.AccountBinding = "reviewer@example.com"
	identity.ID, identity.AccountBinding = "claude-r", "reviewer@example.com"
	identity.Interim.AuthStoreVolume = "claude-review-cred"
	return enrollment, identity
}

const claudeReviewModel = "claude-review-test"

func claudeReviewInput() agentbaseline.TreeInput {
	in := input(true)
	review, _ := claudeReviewRecords()
	in.CodexEnrollment, in.ClaudeReviewEnrollment = nil, &review
	in.ReviewModel, in.ReviewEffort = claudeReviewModel, domain.EffortHigh
	return in
}

func TestBaselineTreeRunsAClaudeReviewer(t *testing.T) {
	tree := must(agentbaseline.Tree(claudeReviewInput()))
	parsed := must(agenttree.Parse(must(agenttree.Render(tree))))
	if !reflect.DeepEqual(parsed, tree) {
		t.Fatalf("baseline tree changed across its round trip:\n%+v\n%+v", parsed, tree)
	}
	claudeEnrollment, _ := claudeRecords()
	reviewEnrollment, _ := claudeReviewRecords()
	assertLines(t, parsed, map[domain.RoleName]domain.AgentSelectionNames{
		domain.RoleReviewer: names(reviewEnrollment, claudeReviewModel, "high"),
	})
	writerRoute, _ := parsed.Route(claudeEnrollment.Route)
	reviewRoute, ok := parsed.Route(reviewEnrollment.Route)
	if !ok || reviewRoute.Digest != writerRoute.Digest {
		t.Fatalf("review route %s = %+v, %t", reviewEnrollment.Route, reviewRoute, ok)
	}
	for _, adapter := range parsed.Adapters {
		if adapter.Name == agentbaseline.CodexAdapterName {
			t.Fatal("a Claude reviewer tree carries the Codex review adapter")
		}
	}
	if _, ok := parsed.Route(agentbaseline.DefaultCodexRoute); ok {
		t.Fatal("a Claude reviewer tree carries the Codex route")
	}
	codexLineup := must(must(agentbaseline.Tree(input(true))).ResolveLineup())
	lineup := must(parsed.ResolveLineup())
	for _, role := range agentbaseline.WriterRoles {
		got, _ := lineup.Line(role)
		want, _ := codexLineup.Line(role)
		if got != want {
			t.Fatalf("%s line under a Claude reviewer = %+v, want the Codex reviewer tree's %+v", role, got, want)
		}
	}

	in := claudeReviewInput()
	in.ClaudeReviewEnrollment = &claudeEnrollment
	shared := must(agentbaseline.Tree(in))
	if len(shared.Routes) != 1 {
		t.Fatalf("a Claude reviewer on the writer's enrollment added a route: %+v", shared.Routes)
	}
	assertLines(t, shared, map[domain.RoleName]domain.AgentSelectionNames{
		domain.RoleReviewer: names(claudeEnrollment, claudeReviewModel, "high"),
	})
}

func secondClaudeRecords() (domain.ClientEnrollment, domain.AuthIdentity) {
	enrollment, identity := claudeRecords()
	enrollment.ID, enrollment.AuthIdentityID = "claude-b/claude_code", "claude-b"
	enrollment.AccountBinding = "second@example.com"
	identity.ID, identity.AccountBinding = "claude-b", "second@example.com"
	identity.Interim.AuthStoreVolume = "claude-cred-second"
	return enrollment, identity
}

func secondWriterInput(escalated bool) agentbaseline.TreeInput {
	in := input(true)
	second, _ := secondClaudeRecords()
	in.SecondClaudeEnrollment = &second
	if escalated {
		in.SpecifierEscalated = &agentbaseline.Selection{Model: escalatedSpecifierModel, Effort: domain.EffortMax}
	}
	return in
}

func renderedFiles(in agentbaseline.TreeInput) agenttree.Files {
	return must(agenttree.Render(must(agentbaseline.Tree(in))))
}

func TestBaselineTreeAddsTheSecondWriterBesideTheFirst(t *testing.T) {
	for name, tc := range map[string]struct {
		escalated bool
		golden    string
	}{
		"plain":     {false, "baseline_tree_second_writer"},
		"escalated": {true, "baseline_tree_second_writer_escalated"},
	} {
		t.Run(name, func(t *testing.T) {
			in := secondWriterInput(tc.escalated)
			golden.Assert(t, tc.golden, renderedTree(t, in))

			one := in
			one.SecondClaudeEnrollment = nil
			first, both := renderedFiles(one), renderedFiles(in)
			if len(first) != len(both) {
				t.Fatalf("the second writer changed the tree's files: %d, %d", len(first), len(both))
			}
			for path, body := range first {
				if path == "lineup" && tc.escalated {
					for _, line := range strings.SplitAfter(string(body), "\n") {
						if line != "" && !strings.Contains(string(both[path]), line) {
							t.Fatalf("lineup lost the one-writer tree's line %q", line)
						}
					}
					continue
				}
				if string(both[path]) != string(body) {
					t.Fatalf("%s differs from the one-writer tree's:\n%s\n%s", path, both[path], body)
				}
			}

			tree := must(agenttree.Parse(both))
			secondEnrollment, secondIdentity := secondClaudeRecords()
			lineup := must(tree.ResolveLineup())
			counterpart, ok := lineup.EscalatedCounterpart(domain.RoleSpecifier, string(secondEnrollment.ID))
			if ok != tc.escalated {
				t.Fatalf("second specifier's escalated counterpart = %+v, %t", counterpart, ok)
			}
			if tc.escalated {
				line, _ := lineup.Line(domain.RoleSpecifier)
				if counterpart.Names != names(secondEnrollment, escalatedSpecifierModel, "max") ||
					counterpart.PromptDigest != line.PromptDigest {
					t.Fatalf("second escalated line = %+v beside the specifier line %+v", counterpart, line)
				}
				resolveLine(t, tree, counterpart.Names, must(agentbaseline.Launch(domain.StageNameSpecification)),
					secondEnrollment, secondIdentity)
			}
			for _, role := range agentbaseline.WriterRoles {
				if line, _ := lineup.Line(role); line.Names.Enrollment == string(secondEnrollment.ID) {
					t.Fatalf("role %s line names the second writer's enrollment: %+v", role, line)
				}
			}
		})
	}
}

const codexImplementerModel = "gpt-5.6-sol"

func codexImplementerInput() agentbaseline.TreeInput {
	in := claudeReviewInput()
	codex, _ := codexRecords()
	in.CodexImplementer = &codex
	in.Writers[domain.RoleImplementer] = agentbaseline.Selection{Model: codexImplementerModel, Effort: domain.EffortHigh}
	return in
}

func adapterNamed(t *testing.T, tree agenttree.Tree, name string) domain.AdapterFragment {
	t.Helper()
	for _, adapter := range tree.Adapters {
		if adapter.Name == name {
			return adapter.Fragment
		}
	}
	t.Fatalf("tree carries no adapter %s", name)
	return domain.AdapterFragment{}
}

func TestBaselineTreeRunsACodexImplementer(t *testing.T) {
	in := codexImplementerInput()
	golden.Assert(t, "baseline_tree_codex_implementer", renderedTree(t, in))
	tree := must(agentbaseline.Tree(in))
	parsed := must(agenttree.Parse(must(agenttree.Render(tree))))
	if !reflect.DeepEqual(parsed, tree) {
		t.Fatalf("baseline tree changed across its round trip:\n%+v\n%+v", parsed, tree)
	}
	claude, _ := claudeRecords()
	codex, codexIdentity := codexRecords()
	review, _ := claudeReviewRecords()
	assertLines(t, parsed, map[domain.RoleName]domain.AgentSelectionNames{
		domain.RoleSpecifier:   names(claude, specifierModel, "high"),
		domain.RoleImplementer: names(codex, codexImplementerModel, "high"),
		domain.RoleRemediator:  names(claude, implementerModel, "high"),
		domain.RoleReviewer:    names(review, claudeReviewModel, "high"),
	})
	lineup := must(parsed.ResolveLineup())
	line, _ := lineup.Line(domain.RoleImplementer)
	selection := resolveLine(t, parsed, line.Names, must(agentbaseline.Launch(domain.StageNameImplementation)),
		codex, codexIdentity)
	if selection.AdapterDigest != must(agentbaseline.CodexImplementationAdapter()).Digest {
		t.Fatalf("Codex implementer line resolves on adapter %s", selection.AdapterDigest)
	}
	if _, err := parsed.AdapterForLaunch(domain.HarnessClientCodexCLI,
		must(agentbaseline.Launch(domain.StageNameReview)), line.Names.Effort,
		domain.LaunchCapAuxiliaryInferenceControl); !errors.Is(err, domain.ErrNoAdapterForLaunch) {
		t.Fatalf("review launch on the Codex writer adapter = %v, want %v", err, domain.ErrNoAdapterForLaunch)
	}

	assertTreeExtends(t, renderedFiles(claudeReviewInput()), renderedFiles(in))
}

func assertTreeExtends(t *testing.T, base, extended agenttree.Files) {
	t.Helper()
	for path, body := range base {
		switch path {
		case "lineup":
		case "agents.lock":
			for _, line := range strings.SplitAfter(string(body), "\n") {
				if !strings.Contains(string(extended[path]), line) {
					t.Fatalf("agents.lock lost %q", line)
				}
			}
		default:
			if string(extended[path]) != string(body) {
				t.Fatalf("%s differs from the base tree's:\n%s\n%s", path, extended[path], body)
			}
		}
	}
}

func TestBaselineTreeCarriesBothCodexAdaptersOnOneRoute(t *testing.T) {
	in := input(true)
	codex, codexIdentity := codexRecords()
	in.CodexImplementer = &codex
	in.Writers[domain.RoleImplementer] = agentbaseline.Selection{Model: codexImplementerModel, Effort: domain.EffortHigh}
	tree := must(agenttree.Parse(renderedFiles(in)))
	assertTreeExtends(t, renderedFiles(input(true)), renderedFiles(in))
	var codexRoutes int
	for _, route := range tree.Routes {
		if route.Name == codex.Route {
			codexRoutes++
		}
	}
	if codexRoutes != 1 {
		t.Fatalf("tree carries %d %s routes, want one", codexRoutes, codex.Route)
	}
	lineup := must(tree.ResolveLineup())
	review, _ := lineup.Line(domain.RoleReviewer)
	reviewAdapter := must(tree.AdapterForLaunch(domain.HarnessClientCodexCLI,
		must(agentbaseline.Launch(domain.StageNameReview)), review.Names.Effort,
		domain.LaunchCapAuxiliaryInferenceControl))
	if reviewAdapter.Digest != adapterNamed(t, tree, agentbaseline.CodexAdapterName).Digest {
		t.Fatalf("review line runs on %s", reviewAdapter.AdapterBuild)
	}
	implementer, _ := lineup.Line(domain.RoleImplementer)
	selection := resolveLine(t, tree, implementer.Names, must(agentbaseline.Launch(domain.StageNameImplementation)),
		codex, codexIdentity)
	if selection.AdapterDigest != adapterNamed(t, tree, agentbaseline.CodexImplementationAdapterName).Digest {
		t.Fatalf("implementer line resolves on adapter %s", selection.AdapterDigest)
	}
}

func TestBaselineTreeRefusesAnUnfitCodexImplementer(t *testing.T) {
	claude, _ := claudeRecords()
	for name, edit := range map[string]func(*agentbaseline.TreeInput){
		"a Claude enrollment": func(in *agentbaseline.TreeInput) { in.CodexImplementer = &claude },
		"the Claude writer's route": func(in *agentbaseline.TreeInput) {
			codex := *in.CodexImplementer
			codex.Route = claude.Route
			in.CodexImplementer = &codex
		},
		"the native default effort": func(in *agentbaseline.TreeInput) {
			in.Writers[domain.RoleImplementer] = agentbaseline.Selection{
				Model: codexImplementerModel, Effort: domain.EffortHarnessDefault,
			}
		},
		"the Claude native-default model": func(in *agentbaseline.TreeInput) {
			in.Writers[domain.RoleImplementer] = agentbaseline.Selection{
				Model: domain.ClaudeCodeNativeDefaultRouteModelID, Effort: domain.EffortHigh,
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := codexImplementerInput()
			edit(&in)
			if tree, err := agentbaseline.Tree(in); err == nil {
				t.Fatalf("Tree = %+v, want a refusal", tree.Lineup)
			}
		})
	}
}
