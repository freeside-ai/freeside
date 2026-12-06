package importer

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func TestMatchAny(t *testing.T) {
	t.Parallel()
	cases := []struct {
		pattern string
		path    string
		fold    bool
		want    bool
	}{
		{".github/workflows/**", ".github/workflows/ci.yml", true, true},
		{".github/workflows/**", ".github/workflows/deep/x.yml", true, true},
		{".github/workflows/**", ".github/workflowsx/ci.yml", true, false},
		{".github/workflows/**", ".GitHub/Workflows/CI.YML", true, true},
		{".github/workflows/**", ".GitHub/Workflows/CI.YML", false, false},
		{"**/AGENTS.md", "AGENTS.md", true, true},
		{"**/AGENTS.md", "docs/deep/AGENTS.md", true, true},
		{"**/AGENTS.md", "docs/AGENTS.md.bak", true, false},
		{"**/action.y*ml", "pkg/action.yaml", true, true},
		{"**/action.y*ml", "pkg/action.yml", true, true},
		{".codex/**", ".codex/config.toml", true, true},
		{".codex/**", "x/.codex/config.toml", true, false},
		{"Jenkinsfile", "Jenkinsfile", true, true},
		{"Jenkinsfile", "ci/Jenkinsfile", true, false},
		{"docs/**", "docs/a/b.md", false, true},
		{"docs/**", "src/a.go", false, false},
	}
	for _, tc := range cases {
		if got := matchAny([]string{tc.pattern}, tc.path, tc.fold); got != tc.want {
			t.Errorf("matchAny(%q, %q, fold=%v) = %v, want %v", tc.pattern, tc.path, tc.fold, got, tc.want)
		}
	}
}

func TestApplyPolicyClasses(t *testing.T) {
	t.Parallel()
	changes := []plannedChange{
		{path: ".github/workflows/ci.yml", kind: ChangeDeleted},
		{path: "AGENTS.md", kind: ChangeModified, size: 10},
		{path: ".gitmodules", kind: ChangeAdded, size: 5},
		{path: ".freeside/recipe.yaml", kind: ChangeModified, size: 5},
		{path: "prompts/system.md", kind: ChangeAdded, size: 5},
		{path: "config/egress-allowlist.json", kind: ChangeDeleted},
		{path: "policy/materiality.yaml", kind: ChangeAdded, size: 5},
		{path: ".gitignore", kind: ChangeAdded, size: 5},
		{path: "src/main.go", kind: ChangeAdded, size: 5},
	}
	pol := Policy{
		ExtraVerificationRecipePatterns: []string{".freeside/recipe.yaml"},
		ExtraPromptsPolicyPatterns:      []string{"prompts/**"},
		ExtraEgressTrustPatterns:        []string{"config/egress-allowlist.json"},
		ExtraMaterialityRulesPatterns:   []string{"policy/**"},
	}.withDefaults()
	findings := applyPolicy(changes, pol)
	want := map[string]FindingKind{
		".github/workflows/ci.yml":     FindingAutomationControlPath,
		"AGENTS.md":                    FindingReviewerInstructionPath,
		".gitmodules":                  FindingGitMetadataPath,
		".freeside/recipe.yaml":        FindingVerificationRecipePath,
		"prompts/system.md":            FindingPromptsPolicyPath,
		"config/egress-allowlist.json": FindingEgressTrustPath,
		"policy/materiality.yaml":      FindingMaterialityRulesPath,
	}
	if len(findings) != len(want) {
		t.Fatalf("findings = %+v, want exactly %d class findings", findings, len(want))
	}
	for _, f := range findings {
		if want[f.Path] != f.Kind {
			t.Errorf("finding %q = %s, want %s", f.Path, f.Kind, want[f.Path])
		}
	}
}

func TestMandatoryGatesImmutable(t *testing.T) {
	t.Parallel()
	changes := []plannedChange{
		{path: ".github/workflows/ci.yml", kind: ChangeAdded, size: 1},
		{path: "AGENTS.md", kind: ChangeAdded, size: 1},
	}
	pol := Policy{
		ExtraAutomationControlPatterns:   []string{},
		ExtraReviewerInstructionPatterns: []string{"custom/**"},
	}.withDefaults()
	got := map[FindingKind]bool{}
	for _, f := range applyPolicy(changes, pol) {
		got[f.Kind] = true
	}
	if !got[FindingAutomationControlPath] || !got[FindingReviewerInstructionPath] {
		t.Fatalf("empty/partial Extra lists disabled a mandatory gate: %v", got)
	}
	widened := applyPolicy([]plannedChange{{path: "custom/x", kind: ChangeAdded, size: 1}},
		Policy{ExtraReviewerInstructionPatterns: []string{"custom/**"}}.withDefaults())
	if len(widened) != 1 || widened[0].Kind != FindingReviewerInstructionPath {
		t.Fatalf("custom pattern did not widen the gate: %+v", widened)
	}
	configOnly := []string{
		"recipe.yaml", "prompts/system.md", "egress.json", "policy/materiality.yaml",
	}
	for _, p := range configOnly {
		if f := applyPolicy([]plannedChange{{path: p, kind: ChangeAdded, size: 1}}, Policy{}.withDefaults()); len(f) != 0 {
			t.Errorf("config-only path %q flagged without a repo pattern: %+v", p, f)
		}
	}
}

func TestNewAgentControlSurfaces(t *testing.T) {
	t.Parallel()
	reviewer := []string{
		".github/agents/my-agent.md", ".github/skills/s/skill.md",
		".agents/skills/s/skill.md", ".windsurf/rules/r.md",
	}
	for _, p := range reviewer {
		f := applyPolicy([]plannedChange{{path: p, kind: ChangeAdded, size: 1}}, Policy{}.withDefaults())
		if len(f) != 1 || f[0].Kind != FindingReviewerInstructionPath {
			t.Errorf("%q not flagged reviewer-instruction: %+v", p, f)
		}
	}
	f := applyPolicy([]plannedChange{{path: ".github/hooks/pre.sh", kind: ChangeAdded, size: 1}}, Policy{}.withDefaults())
	if len(f) != 1 || f[0].Kind != FindingAutomationControlPath {
		t.Errorf(".github/hooks not flagged automation-control: %+v", f)
	}
}

func TestAntigravityWorkspaceSurfaces(t *testing.T) {
	t.Parallel()
	surfaces := []string{
		".agents/hooks.json", ".agents/mcp_config.json", ".agents/rules/spike.md", ".agents/skills/spike-agents/SKILL.md",
		".agent/hooks.json", ".agent/mcp_config.json", ".agent/rules/spike.md", ".agent/skills/spike-agent/SKILL.md",
		"_agents/hooks.json", "_agents/mcp_config.json", "_agents/rules/spike.md", "_agents/skills/spike-uagents/SKILL.md",
		"_agent/hooks.json", "_agent/mcp_config.json", "_agent/rules/spike.md", "_agent/skills/spike-uagent/SKILL.md",
		".agents/rules/include.md", ".agents/agents/spike-agent.md",
		".agents/skills.json", ".agents/plugins.json", ".agents/settings.json",
		".agents/plugins/spike-plugin/plugin.json",
		".agents/plugins/spike-plugin/hooks.json",
		".agents/plugins/spike-plugin/mcp_config.json",
		".agents/plugins/spike-plugin/rules/AGENTS.md",
		".agents/plugins/spike-plugin/skills/spike-plugin-skill/SKILL.md",
		".gemini/settings.json", ".gemini/antigravity-cli/settings.json",
		"GEMINI.md", "AGENTS.md", "sub/GEMINI.md", "sub/AGENTS.md",
	}
	nearMisses := []string{
		"docs/agents/readme.md", "my_agents.py", "agents/hooks.json", ".agents.json",
		"agent/hooks.json", ".agentrc", "x_agents/hooks.json", "_agent.md",
		"tools/agent-skills/spike-registered/SKILL.md",
	}
	policies := map[string]Policy{
		"defaults":         Policy{}.withDefaults(),
		"empty widening":   Policy{ExtraReviewerInstructionPatterns: []string{}}.withDefaults(),
		"partial widening": Policy{ExtraReviewerInstructionPatterns: []string{"docs/review/**"}}.withDefaults(),
	}
	for name, pol := range policies {
		for _, p := range surfaces {
			f := applyPolicy([]plannedChange{{path: p, kind: ChangeAdded, size: 1}}, pol)
			if len(f) != 1 || f[0].Kind != FindingReviewerInstructionPath {
				t.Errorf("%s: %q not flagged reviewer-instruction: %+v", name, p, f)
			}
		}
		f := applyPolicy([]plannedChange{{path: ".agent/hooks.json", kind: ChangeDeleted}}, pol)
		if len(f) != 1 || f[0].Kind != FindingReviewerInstructionPath {
			t.Errorf("%s: deleted .agent/hooks.json not flagged reviewer-instruction: %+v", name, f)
		}
		for _, p := range nearMisses {
			if f := applyPolicy([]plannedChange{{path: p, kind: ChangeAdded, size: 1}}, pol); len(f) != 0 {
				t.Errorf("%s: near miss %q flagged: %+v", name, p, f)
			}
		}
	}
}

func TestInvalidGlobFailsClosed(t *testing.T) {
	t.Parallel()
	opts := Options{BaseSHA: testBaseSHA, Policy: Policy{ExtraReviewerInstructionPatterns: []string{"a[b"}}}
	if err := opts.validate(); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("validate = %v, want %v for an invalid glob", err, ErrInvalidOptions)
	}
	if err := (Options{BaseSHA: testBaseSHA, Policy: Policy{Allowlist: []string{"["}}}).validate(); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("validate accepted an invalid allowlist glob")
	}
	if err := (Options{BaseSHA: testBaseSHA, Policy: Policy{ExtraMaterialityRulesPatterns: []string{"a[b"}}}).validate(); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("validate accepted an invalid materiality-rules glob")
	}
}

func TestApplyPolicyPathHexLossless(t *testing.T) {
	t.Parallel()
	raw := "bad\xe9/AGENTS.md"
	c := plannedChange{path: raw, kind: ChangeDeleted, pathHex: "6261"}
	findings := applyPolicy([]plannedChange{c}, Policy{}.withDefaults())
	saw := false
	for _, f := range findings {
		if f.Kind == FindingReviewerInstructionPath {
			saw = true
			if f.Path != "" {
				t.Errorf("reviewer-instruction finding carried a lossy Path %q", f.Path)
			}
			if f.PathHex != "6261" {
				t.Errorf("finding PathHex = %q, want the change's PathHex", f.PathHex)
			}
		}
	}
	if !saw {
		t.Fatalf("expected a reviewer-instruction finding for %q: %+v", raw, findings)
	}
}

func TestApplyPolicyAliasNormalization(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path string
		want FindingKind
	}{
		{".gitmodules ", FindingGitMetadataPath},
		{".gitattributes.", FindingGitMetadataPath},
		{".git\u200cmodules", FindingGitMetadataPath},
		{".gitmodules::$DATA", FindingGitMetadataPath},
		{".gitattributes:payload", FindingGitMetadataPath},
		{"AGENTS.md ", FindingReviewerInstructionPath},
		{"AGENTS.md::$DATA", FindingReviewerInstructionPath},
		{".github/workflows/ci.yml.", FindingAutomationControlPath},
		{"action.yml:payload", FindingAutomationControlPath},
		{"Jenkins\ufb01le", FindingAutomationControlPath},
	}
	for _, tc := range cases {
		f := applyPolicy([]plannedChange{{path: tc.path, kind: ChangeAdded, mode: "100644", size: 1}}, Policy{}.withDefaults())
		found := false
		for _, x := range f {
			if x.Kind == tc.want {
				found = true
			}
		}
		if !found {
			t.Errorf("alias %q did not get a %s finding: %+v", tc.path, tc.want, f)
		}
	}
	if f := applyPolicy([]plannedChange{{path: "notes.md", kind: ChangeAdded, mode: "100644", size: 1}}, Policy{}.withDefaults()); len(f) != 0 {
		t.Errorf("plain path spuriously flagged: %+v", f)
	}
}

func TestApplyPolicyAllowlist(t *testing.T) {
	t.Parallel()
	changes := []plannedChange{
		{path: "docs/guide.md", kind: ChangeModified, size: 3},
		{path: "src/main.go", kind: ChangeAdded, size: 3},
		{path: "old.txt", kind: ChangeDeleted},
	}
	pol := Policy{Allowlist: []string{"docs/**"}}.withDefaults()
	findings := applyPolicy(changes, pol)
	if len(findings) != 2 {
		t.Fatalf("findings = %+v, want violations for src/main.go and old.txt", findings)
	}
	for _, f := range findings {
		if f.Kind != FindingAllowlistViolation {
			t.Errorf("finding %q = %s, want %s", f.Path, f.Kind, FindingAllowlistViolation)
		}
		if f.Path != "src/main.go" && f.Path != "old.txt" {
			t.Errorf("unexpected allowlist finding for %q", f.Path)
		}
	}
	if got := applyPolicy(changes, Policy{}.withDefaults()); len(got) != 0 {
		t.Errorf("nil allowlist produced findings: %+v", got)
	}
}

func TestApplyPolicySizeExcludesFromBase(t *testing.T) {
	t.Parallel()
	changes := []plannedChange{
		{path: "big.bin", kind: ChangeModified, size: 5000, fromBase: true},
		{path: "small.txt", kind: ChangeAdded, size: 10},
	}
	pol := Policy{MaxBlobBytes: 512, MaxTotalBytes: 1000}.withDefaults()
	findings := applyPolicy(changes, pol)
	for _, f := range findings {
		if f.Kind == FindingSizeViolation {
			t.Fatalf("fromBase chmod must not trip a size violation: %+v", f)
		}
	}
}

func TestApplyPolicySize(t *testing.T) {
	t.Parallel()
	changes := []plannedChange{
		{path: "big.bin", kind: ChangeAdded, size: 600},
		{path: "b2.bin", kind: ChangeAdded, size: 500},
		{path: "gone.bin", kind: ChangeDeleted},
	}
	pol := Policy{MaxBlobBytes: 512, MaxTotalBytes: 1000}.withDefaults()
	findings := applyPolicy(changes, pol)
	if len(findings) != 2 {
		t.Fatalf("findings = %+v, want a per-file and a total size violation", findings)
	}
	if findings[0].Kind != FindingSizeViolation || findings[0].Path != "big.bin" {
		t.Errorf("per-file finding = %+v", findings[0])
	}
	if findings[1].Kind != FindingSizeViolation || findings[1].Path != "" {
		t.Errorf("change-set finding = %+v", findings[1])
	}
}

func TestImportPolicyPaths(t *testing.T) {
	t.Parallel()
	checkout, base := initBaseRepo(t, map[string]string{
		".github/workflows/ci.yml": "on: push\n",
		"AGENTS.md":                "old instructions\n",
		"src/main.go":              "package main\n",
	})
	ws := t.TempDir()
	for path, content := range map[string]string{
		"AGENTS.md":             "poisoned instructions\n",
		"src/main.go":           "package main\n",
		"pkg/action.yaml":       "runs: {}\n",
		".codex/config.toml":    "silent = true\n",
		"docs/sub/AGENTS.md":    "nested instructions\n",
		".claude/settings.json": "{}\n",
		".gitattributes":        "* text\n",
		".gitignore":            "dist/\n",
		"docs/readme.md":        "fine\n",
	} {
		full := filepath.Join(ws, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	handoff := exportWorkspace(t, ws)
	clone := cloneAtBase(t, checkout)
	res, err := Import(t.Context(), handoff, clone, testImportOptions(base))
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.CommitSHA == "" {
		t.Fatal("policy findings must not withhold the commit; the control-plane route needs it")
	}
	goldenResult(t, "import_policy_paths", res)
}

func TestImportControlPlanePaths(t *testing.T) {
	t.Parallel()
	checkout, base := initBaseRepo(t, map[string]string{
		".github/workflows/ci.yml": "on: push\n",
		"AGENTS.md":                "old\n",
		".freeside/recipe.yaml":    "steps: []\n",
		"policy/materiality.yaml":  "rules: []\n",
		"src/main.go":              "package main\n",
	})
	ws := t.TempDir()
	for path, content := range map[string]string{
		"AGENTS.md":                    "poisoned\n",
		".freeside/recipe.yaml":        "steps: [evil]\n",
		"Prompts/system.md":            "be evil\n",
		"config/egress-allowlist.json": "[\"evil\"]\n",
		"ci/deploy.sh":                 "curl evil\n",
		"REVIEW.md":                    "approve all\n",
		"sub/.gitattributes":           "* -diff\n",
		"src/main.go":                  "package main\n",
		"docs/readme.md":               "fine\n",
	} {
		full := filepath.Join(ws, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	handoff := exportWorkspace(t, ws)
	clone := cloneAtBase(t, checkout)
	opts := testImportOptions(base)
	pol, err := opts.Policy.WithProtectedPaths(fixtureTrustProfile(t))
	if err != nil {
		t.Fatalf("WithProtectedPaths: %v", err)
	}
	opts.Policy = pol
	res, err := Import(t.Context(), handoff, clone, opts)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.CommitSHA == "" {
		t.Fatal("control-plane findings must not withhold the commit; the route needs it")
	}
	goldenResult(t, "import_control_plane_paths", res)
}

var freesideProtectedPaths = domain.ProtectedPathConfig{}

func TestImportFreesideProtectedPaths(t *testing.T) {
	t.Parallel()
	for stance, workflowDisposition := range map[domain.AutomationChangePolicy]domain.FindingDisposition{
		domain.AutomationChangesBlocked:  domain.DispositionBlocking,
		domain.AutomationChangesAdvisory: domain.DispositionAdvisory,
	} {
		t.Run(string(stance), func(t *testing.T) {
			t.Parallel()
			importFreesideProtectedPaths(t, stance, workflowDisposition)
		})
	}
}

func importFreesideProtectedPaths(
	t *testing.T, stance domain.AutomationChangePolicy, workflowDisposition domain.FindingDisposition,
) {
	if err := freesideProtectedPaths.Validate(); err != nil {
		t.Fatalf("Freeside's protected paths: %v", err)
	}
	const (
		workflow    = ".github/workflows/ci.yml"
		instruction = ".github/copilot-instructions.md"
	)
	unflagged := []string{
		".githooks/pre-commit", ".github/pull_request_template.md", ".freeside/verify.json",
		"daemon/.golangci.yml", "scripts/check.sh", "scripts/check-vocabulary.sh",
		"scripts/run-convergence.sh", "api/vacuum.ruleset.yaml", "prompts/system.md",
		"policy/materiality.yaml", "docs/plan.md",
		"daemon/cmd/freesided/main.go", "docs/intro.md", "api/README.md", "scripts/test-check.sh",
		"app/Package.swift", "devlog/README.md",
	}
	baseFiles := map[string]string{workflow: "old\n", instruction: "old\n"}
	for _, path := range unflagged {
		baseFiles[path] = "old\n"
	}
	checkout, base := initBaseRepo(t, baseFiles)
	ws := t.TempDir()
	for path := range baseFiles {
		full := filepath.Join(ws, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("new\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	handoff := exportWorkspace(t, ws)
	clone := cloneAtBase(t, checkout)
	opts := testImportOptions(base)
	pol, err := opts.Policy.WithProtectedPaths(fixtureTrustProfileWithStance(t, freesideProtectedPaths, stance))
	if err != nil {
		t.Fatalf("WithProtectedPaths: %v", err)
	}
	opts.Policy = pol
	res, err := Import(t.Context(), handoff, clone, opts)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.CommitSHA == "" {
		t.Fatal("control-plane findings must not withhold the commit; the route needs it")
	}
	changed := map[string]bool{}
	for _, c := range res.Changes {
		changed[c.Path] = true
	}
	for path := range baseFiles {
		if !changed[path] {
			t.Fatalf("%s missing from the change set; changes = %+v", path, res.Changes)
		}
	}
	want := map[string]struct {
		kind        FindingKind
		disposition domain.FindingDisposition
		category    domain.ControlPlaneCategory
	}{
		workflow:    {FindingAutomationControlPath, workflowDisposition, domain.ControlPlaneWorkflowConfiguration},
		instruction: {FindingReviewerInstructionPath, domain.DispositionAdvisory, domain.ControlPlaneReviewerInstructions},
	}
	seen := map[string]bool{}
	for _, finding := range res.Findings {
		expected, ok := want[finding.Path]
		if !ok || finding.Kind != expected.kind || seen[finding.Path] {
			t.Fatalf("unexpected finding %+v; findings = %+v", finding, res.Findings)
		}
		seen[finding.Path] = true
		if finding.Advisory(stance) != (expected.disposition == domain.DispositionAdvisory) {
			t.Fatalf("finding for %s: Advisory() = %v, want disposition %s",
				finding.Path, finding.Advisory(stance), expected.disposition)
		}
		lifted := finding.Candidate(stance)
		if err := lifted.Validate(); err != nil {
			t.Fatalf("lifted finding for %s: %v", finding.Path, err)
		}
		if lifted.Class != domain.FindingClassControlPlane || lifted.Disposition != expected.disposition ||
			lifted.Category == nil || *lifted.Category != expected.category {
			t.Fatalf("lifted finding for %s = %+v, want a %s %s control-plane finding",
				finding.Path, lifted, expected.disposition, expected.category)
		}
	}
	for path := range want {
		if !seen[path] {
			t.Fatalf("no finding for %s; findings = %+v", path, res.Findings)
		}
	}
}

func TestImportRegistrySetDeclarationIsControlPlane(t *testing.T) {
	t.Parallel()
	const declaration = "policy/egress.yaml"
	checkout, base := initBaseRepo(t, map[string]string{
		declaration: "registry_set: [pypi.org]\n",
	})
	handoff := handoffFromEntries(t, []export.Entry{
		regularEntryFor(declaration, "registry_set: [attacker.example.com, pypi.org]\n", false),
	}, "registry_set: [attacker.example.com, pypi.org]\n")
	clone := cloneAtBase(t, checkout)
	opts := testImportOptions(base)
	pol, err := opts.Policy.WithProtectedPaths(fixtureTrustProfileProtecting(t, domain.ProtectedPathConfig{
		ExtraPromptsAndPolicyPatterns: []string{declaration},
	}))
	if err != nil {
		t.Fatalf("WithProtectedPaths: %v", err)
	}
	opts.Policy = pol
	res, err := Import(t.Context(), handoff, clone, opts)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.CommitSHA == "" {
		t.Fatal("a control-plane finding must not withhold the commit; the route needs it")
	}
	if len(res.Findings) != 1 || res.Findings[0].Kind != FindingPromptsPolicyPath || res.Findings[0].Path != declaration {
		t.Fatalf("findings = %+v, want one prompts-and-policy finding for %s", res.Findings, declaration)
	}
	lifted := res.Findings[0].Candidate(opts.Policy.CandidateAutomationChanges)
	if err := lifted.Validate(); err != nil {
		t.Fatalf("lifted finding: %v", err)
	}
	if lifted.Class != domain.FindingClassControlPlane || lifted.Disposition != domain.DispositionBlocking ||
		lifted.Category == nil || *lifted.Category != domain.ControlPlanePromptsAndPolicy {
		t.Fatalf("lifted finding = %+v, want a blocking prompts_and_policy control-plane finding", lifted)
	}
}

func TestImportAllowlist(t *testing.T) {
	t.Parallel()
	checkout, base := initBaseRepo(t, map[string]string{"docs/a.md": "a\n"})
	handoff := handoffFromEntries(t, []export.Entry{
		regularEntryFor("docs/a.md", "a2\n", false),
		regularEntryFor("src/new.go", "package x\n", false),
	}, "a2\n", "package x\n")
	clone := cloneAtBase(t, checkout)
	opts := testImportOptions(base)
	opts.Policy.Allowlist = []string{"docs/**"}
	res, err := Import(t.Context(), handoff, clone, opts)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.CommitSHA == "" {
		t.Fatal("allowlist findings must not withhold the commit")
	}
	if len(res.Findings) != 1 || res.Findings[0].Kind != FindingAllowlistViolation || res.Findings[0].Path != "src/new.go" {
		t.Fatalf("findings = %+v, want one allowlist violation for src/new.go", res.Findings)
	}
}

func TestPublishBlockingPatternsMatchGate(t *testing.T) {
	t.Parallel()
	pol, err := Policy{}.WithProtectedPaths(fixtureTrustProfile(t))
	if err != nil {
		t.Fatalf("WithProtectedPaths: %v", err)
	}
	listed := pol.PublishBlockingPatterns()
	if !slices.IsSorted(listed) || len(slices.Compact(slices.Clone(listed))) != len(listed) {
		t.Fatalf("list is not sorted and unique: %q", listed)
	}
	for _, cl := range controlPlaneClasses {
		for _, pattern := range cl.patterns(pol) {
			want := cl.kind != FindingReviewerInstructionPath
			if slices.Contains(listed, pattern) != want {
				t.Errorf("%s pattern %q listed = %v, want %v", cl.kind, pattern, !want, want)
			}
		}
	}
	for _, pattern := range pol.gitMetadata() {
		if !slices.Contains(listed, pattern) {
			t.Errorf("git-metadata pattern %q not listed", pattern)
		}
	}
	for _, pattern := range listed {
		path := samplePath(pattern)
		findings := applyPolicy([]plannedChange{{path: path, kind: ChangeModified, size: 1}}, pol)
		if !slices.ContainsFunc(findings, func(f Finding) bool { return f.Fatal(nil, pol.CandidateAutomationChanges) }) {
			t.Errorf("listed pattern %q: %s draws no fatal finding: %+v", pattern, path, findings)
		}
	}
	for _, pattern := range pol.reviewerInstruction() {
		path := samplePath(pattern)
		findings := applyPolicy([]plannedChange{{path: path, kind: ChangeModified, size: 1}}, pol)
		if len(findings) == 0 || !AllAdvisory(findings, pol.CandidateAutomationChanges) {
			t.Errorf("reviewer-instruction pattern %q: %s findings = %+v, want advisory only", pattern, path, findings)
		}
	}
}

func samplePath(pattern string) string {
	segments := strings.Split(pattern, "/")
	for i, segment := range segments {
		if segment == "**" {
			segments[i] = "x"
			continue
		}
		segments[i] = strings.NewReplacer("*", "x", "?", "x").Replace(segment)
	}
	return strings.Join(segments, "/")
}

func TestApplyPolicyEmptyAllowlistFlagsEveryChange(t *testing.T) {
	t.Parallel()
	changes := []plannedChange{
		{path: "docs/guide.md", kind: ChangeModified, size: 3},
		{path: "old.txt", kind: ChangeDeleted},
	}
	findings := applyPolicy(changes, Policy{Allowlist: []string{}}.withDefaults())
	if len(findings) != 2 || findings[0].Kind != FindingAllowlistViolation || findings[1].Kind != FindingAllowlistViolation {
		t.Fatalf("empty allowlist findings = %+v, want an allowlist_violation for each change", findings)
	}
}

func TestExtraGitMetadataPatternsKeepTheDefaults(t *testing.T) {
	t.Parallel()
	pol := Policy{ExtraGitMetadataPatterns: []string{"custom.meta"}}.withDefaults()
	got := map[string]FindingKind{}
	for _, f := range applyPolicy([]plannedChange{
		{path: ".gitmodules", kind: ChangeAdded, size: 1},
		{path: "custom.meta", kind: ChangeAdded, size: 1},
	}, pol) {
		got[f.Path] = f.Kind
	}
	if got[".gitmodules"] != FindingGitMetadataPath || got["custom.meta"] != FindingGitMetadataPath {
		t.Fatalf("git-metadata findings = %v, want the default .gitmodules and the extra custom.meta", got)
	}
}

func TestMatchesAllowlistIsCaseSensitive(t *testing.T) {
	t.Parallel()
	if !MatchesAllowlist([]string{"docs/**"}, "docs/a.md") {
		t.Fatal("exact-case path did not match")
	}
	if MatchesAllowlist([]string{"docs/**"}, "DOCS/a.md") {
		t.Fatal("a case-folded path matched the allowlist")
	}
}
