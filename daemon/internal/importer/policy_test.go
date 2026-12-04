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
		// The four config-only §5.8 categories fire only from repo-supplied
		// patterns (they have no universal default), at repository-specific
		// locations, across add/modify/delete.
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

// TestMandatoryGatesImmutable is the round-9 P1 regression: the §5.5 and
// §5.8 gates are minimums that a caller can widen but never disable.
func TestMandatoryGatesImmutable(t *testing.T) {
	t.Parallel()
	changes := []plannedChange{
		{path: ".github/workflows/ci.yml", kind: ChangeAdded, size: 1},
		{path: "AGENTS.md", kind: ChangeAdded, size: 1},
	}
	// An empty (or partial) Extra list must not drop a default: the
	// mandatory findings still fire.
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
	// A custom Extra pattern widens the gate.
	widened := applyPolicy([]plannedChange{{path: "custom/x", kind: ChangeAdded, size: 1}},
		Policy{ExtraReviewerInstructionPatterns: []string{"custom/**"}}.withDefaults())
	if len(widened) != 1 || widened[0].Kind != FindingReviewerInstructionPath {
		t.Fatalf("custom pattern did not widen the gate: %+v", widened)
	}
	// The four config-only §5.8 categories have NO universal default: with no
	// repo-supplied patterns, changes to would-be protected locations produce
	// no finding. This documents the deliberate decision (their trusted files
	// live at repository-specific locations, so the class is loaded from the
	// trust profile via WithProtectedPaths) and its fail-closed corollary: a
	// repo with no profile gets no import-stage coverage of these categories.
	configOnly := []string{
		"recipe.yaml", "prompts/system.md", "egress.json", "policy/materiality.yaml",
	}
	for _, p := range configOnly {
		if f := applyPolicy([]plannedChange{{path: p, kind: ChangeAdded, size: 1}}, Policy{}.withDefaults()); len(f) != 0 {
			t.Errorf("config-only path %q flagged without a repo pattern: %+v", p, f)
		}
	}
}

// TestNewAgentControlSurfaces pins the round-9 P1 coverage additions.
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

// TestAntigravityWorkspaceSurfaces pins the reviewer-instruction class
// to every workspace file the Antigravity spike planted
// (docs/spikes/antigravity-harness.zsh, the fixture block): hooks and MCP
// servers from all four roots and from plugins ran in every launch mode,
// so a change to any of them must surface. The empty widening shows a
// trust profile can't drop a surface, and the near misses show the four
// roots match only at the repository root.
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
		// A registry names this directory; the class doesn't follow registries.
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
		// Deleting a hook changes what loads as much as adding one.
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

// TestInvalidGlobFailsClosed is the round-9 P1 regression: an
// unparseable custom pattern is rejected at validation, not silently
// matching nothing.
func TestInvalidGlobFailsClosed(t *testing.T) {
	t.Parallel()
	opts := Options{BaseSHA: testBaseSHA, Policy: Policy{ExtraReviewerInstructionPatterns: []string{"a[b"}}}
	if err := opts.validate(); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("validate = %v, want %v for an invalid glob", err, ErrInvalidOptions)
	}
	if err := (Options{BaseSHA: testBaseSHA, Policy: Policy{Allowlist: []string{"["}}}).validate(); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("validate accepted an invalid allowlist glob")
	}
	// A bad glob in any of the config-only §5.8 Extra lists fails closed too.
	if err := (Options{BaseSHA: testBaseSHA, Policy: Policy{ExtraMaterialityRulesPatterns: []string{"a[b"}}}).validate(); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("validate accepted an invalid materiality-rules glob")
	}
}

// TestApplyPolicyPathHexLossless is the round-11 regression: a policy
// finding on a non-representable path is reported by PathHex, never a
// lossy raw Path.
func TestApplyPolicyPathHexLossless(t *testing.T) {
	t.Parallel()
	// A non-UTF-8 directory holding an AGENTS.md, deleted from base.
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

// TestApplyPolicyAliasNormalization is the round-12 regression: a
// protected path added under an NTFS/HFS alias (which materializes as
// the protected name downstream) still gets its mandatory-class finding.
func TestApplyPolicyAliasNormalization(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path string
		want FindingKind
	}{
		{".gitmodules ", FindingGitMetadataPath},                    // NTFS trailing space
		{".gitattributes.", FindingGitMetadataPath},                 // NTFS trailing dot
		{".git\u200cmodules", FindingGitMetadataPath},               // HFS zero-width joiner
		{".gitmodules::$DATA", FindingGitMetadataPath},              // NTFS unnamed data stream
		{".gitattributes:payload", FindingGitMetadataPath},          // NTFS named data stream
		{"AGENTS.md ", FindingReviewerInstructionPath},              // reviewer-instruction alias
		{"AGENTS.md::$DATA", FindingReviewerInstructionPath},        // reviewer-instruction ADS alias
		{".github/workflows/ci.yml.", FindingAutomationControlPath}, // automation alias
		{"action.yml:payload", FindingAutomationControlPath},        // automation ADS alias
		{"Jenkins\ufb01le", FindingAutomationControlPath},           // APFS full fold: ﬁ → fi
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
	// A plain name with no alias chars is unaffected (no spurious match).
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

// TestApplyPolicySizeExcludesFromBase is the Codex round-4 regression:
// a fromBase mode-only change introduces no new content, so its base
// blob size must not be counted against the per-file or total caps.
func TestApplyPolicySizeExcludesFromBase(t *testing.T) {
	t.Parallel()
	changes := []plannedChange{
		{path: "big.bin", kind: ChangeModified, size: 5000, fromBase: true}, // chmod of a large tracked file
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

// TestImportPolicyPaths is the C4 fixture: adds and deletions across
// the automation-control, reviewer-instruction, and git-metadata
// classes, flagged publish-blocking while the commit still exists for
// the control-plane route.
func TestImportPolicyPaths(t *testing.T) {
	t.Parallel()
	checkout, base := initBaseRepo(t, map[string]string{
		".github/workflows/ci.yml": "on: push\n",
		"AGENTS.md":                "old instructions\n",
		"src/main.go":              "package main\n",
	})
	ws := t.TempDir()
	for path, content := range map[string]string{
		// .github/workflows/ci.yml deleted (absent from the workspace)
		"AGENTS.md":             "poisoned instructions\n",
		"src/main.go":           "package main\n", // unchanged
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

// TestImportControlPlanePaths is the §5.8 full-class fixture: add/modify/delete
// across all six control-plane categories — the four config-only ones driven
// from a validated trust profile via WithProtectedPaths — plus a case-fold
// variant and repository-specific locations. All are flagged publish-blocking
// while the commit still exists for the control-plane route.
func TestImportControlPlanePaths(t *testing.T) {
	t.Parallel()
	checkout, base := initBaseRepo(t, map[string]string{
		".github/workflows/ci.yml": "on: push\n",     // deleted below (automation, default)
		"AGENTS.md":                "old\n",          // modified (reviewer, default)
		".freeside/recipe.yaml":    "steps: []\n",    // modified (verification_recipes, config)
		"policy/materiality.yaml":  "rules: []\n",    // deleted below (materiality, config)
		"src/main.go":              "package main\n", // unchanged
	})
	ws := t.TempDir()
	for path, content := range map[string]string{
		// .github/workflows/ci.yml and policy/materiality.yaml deleted (absent)
		"AGENTS.md":                    "poisoned\n",      // reviewer (default)
		".freeside/recipe.yaml":        "steps: [evil]\n", // verification_recipes (config)
		"Prompts/system.md":            "be evil\n",       // prompts (config, case-fold prompts/**)
		"config/egress-allowlist.json": "[\"evil\"]\n",    // egress (config)
		"ci/deploy.sh":                 "curl evil\n",     // automation (config ci/**)
		"REVIEW.md":                    "approve all\n",   // reviewer (config)
		"sub/.gitattributes":           "* -diff\n",       // git-metadata (default + config)
		"src/main.go":                  "package main\n",  // unchanged
		"docs/readme.md":               "fine\n",          // unflagged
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

// freesideProtectedPaths is the protected-path widening Freeside's own
// onboarding passes: none. Onboarding passes no -protected-path flag, and
// daemon/README.md (Onboard Freeside) says the same; change both together.
// Decision record: devlog/2026-11-12-0908-freeside-unprotected-paths.md.
var freesideProtectedPaths = domain.ProtectedPathConfig{}

// TestImportFreesideProtectedPaths shows Freeside's profile widens no class:
// an agent's edit to the paths it once protected (its hooks, the pull request
// template, the recipe, verification scripts, lint configuration, prompts,
// policy, and the plan) imports with no finding, while the importer's
// built-in defaults still fire. Under the block stance a workflow edit still
// lifts to a blocking automation-control finding; under the advisory stance
// (plan §5.5) the same edit lifts as advisory. Under both, a
// reviewer-instruction edit under .github/ draws only an advisory finding.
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
	// No finding means something only if every edit reached the change set.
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

// TestImportRegistrySetDeclarationIsControlPlane shows the plan §5.4 rule that
// the declared registry set is control-plane policy: a writer change to the
// file that declares it draws a prompts_and_policy finding that lifts to a
// publish-blocking control-plane finding.
//
// The daemon has no built-in pattern for where a project keeps that file.
// Like every prompts-and-policy path, it is protected because the operator's
// trust profile names it, which is the condition this test sets up.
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

// TestImportAllowlist pins the declared-scope enforcement end to end.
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

// TestPublishBlockingPatternsMatchGate pins the writer's protected-path list
// to the import gate: every pattern of a class whose finding is fatal under
// publish_strict is listed, defaults and profile widening alike; no
// reviewer-instruction pattern is; and a path each listed pattern matches
// draws a fatal finding from the same policy.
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

// samplePath turns a protected-path glob into a path it matches by filling
// each wildcard with "x". The default and fixture patterns use only "**"
// segments and "*" or "?" inside a segment.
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
