package importer

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func TestImportExcludesBaseIgnoredBuildOutput(t *testing.T) {
	t.Parallel()
	baseFiles := map[string]string{".gitignore": "dist/\n", "src/main.ts": "old\n"}
	checkout, base := initBaseRepo(t, baseFiles)
	workspace := t.TempDir()
	for path, body := range map[string]string{
		".gitignore": "dist/\n", "src/main.ts": "new\n", "dist/main.js": "generated\n",
	} {
		full := filepath.Join(workspace, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	handoff := exportWorkspace(t, workspace)
	opts := testImportOptions(base)
	opts.Policy.Allowlist = []string{"src/*.ts"}
	clone := cloneAtBase(t, checkout)
	result, err := Import(t.Context(), handoff, clone, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Findings) != 0 || len(result.Changes) != 1 || result.Changes[0].Path != "src/main.ts" {
		t.Fatalf("candidate = %+v, want only the allowed source edit", result)
	}
	if tree := rungit(t, clone, "ls-tree", "-r", "--name-only", result.CommitSHA); strings.Contains(tree, "dist/") {
		t.Fatalf("generated output reached the commit: %s", tree)
	}
	replay, err := Import(t.Context(), handoff, cloneAtBase(t, checkout), opts)
	if err != nil || replay.CommitSHA != result.CommitSHA {
		t.Fatalf("replay = %+v, %v; want head %s", replay, err, result.CommitSHA)
	}
}

// TestImportBudgetedExportKeepsTheChange: ignored build output that
// outnumbers the exporter's blob budget, and sorts before the real change,
// still leaves a clean candidate holding that change (#3347). The exporter
// spends its budget on unignored files first, and import excludes the
// blob-omitted build output the base ignores.
func TestImportBudgetedExportKeepsTheChange(t *testing.T) {
	t.Parallel()
	baseFiles := map[string]string{"app/.gitignore": ".build/\n", "app/Sources/x.swift": "old\n"}
	checkout, base := initBaseRepo(t, baseFiles)
	workspace := t.TempDir()
	files := map[string]string{"app/.gitignore": ".build/\n", "app/Sources/x.swift": "new\n"}
	for i := range 5 {
		files[fmt.Sprintf("app/.build/obj%d.o", i)] = fmt.Sprintf("object %d\n", i)
	}
	for path, body := range files {
		full := filepath.Join(workspace, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	handoff := filepath.Join(t.TempDir(), "handoff")
	if _, err := export.Export(os.DirFS(workspace), handoff, export.Options{MaxBlobs: 2}); err != nil {
		t.Fatalf("export.Export: %v", err)
	}
	opts := testImportOptions(base)
	opts.Policy.Allowlist = []string{"app/**"}
	clone := cloneAtBase(t, checkout)
	result, err := Import(t.Context(), handoff, clone, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Findings) != 0 || len(result.Changes) != 1 || result.Changes[0].Path != "app/Sources/x.swift" {
		t.Fatalf("candidate = %+v, want only the source edit", result)
	}
	if got := rungit(t, clone, "show", result.CommitSHA+":app/Sources/x.swift"); got != "new" {
		t.Fatalf("committed x.swift = %q, want the agent's edit", got)
	}
}

//nolint:paralleltest // Serial: the "ambient rules" subtest calls t.Setenv, which panics under a parallel parent.
func TestImportIgnoredOutputKeepsScopeAndSecurityGates(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rules   string
		path    string
		body    string
		kind    FindingKind
		wantErr error
		prepare func(*testing.T, string, map[string]string, *Options)
	}{
		{name: "unignored", rules: "other/\n", path: "dist/out.js", body: "generated", kind: FindingAllowlistViolation},
		{name: "negated", rules: "dist/*\n!dist/keep.js\n", path: "dist/keep.js", body: "keep", kind: FindingAllowlistViolation},
		{
			name: "candidate rule", rules: "other/\n", path: "dist/out.js", body: "generated", kind: FindingAllowlistViolation,
			prepare: func(_ *testing.T, _ string, files map[string]string, _ *Options) { files[".gitignore"] = "*\n" },
		},
		{name: "secret", rules: "dist/\n", path: "dist/out.js", body: "sk-ant-" + strings.Repeat("X", 20), kind: FindingSecret},
		{
			name: "size", rules: "dist/\n", path: "dist/out.js", body: strings.Repeat("x", 100), wantErr: ErrBlobTooLarge,
			prepare: func(_ *testing.T, _ string, _ map[string]string, opts *Options) { opts.Policy.MaxBlobBytes = 50 },
		},
		{name: "automation", rules: ".github/\n", path: ".github/workflows/new.yml", body: "name: candidate", kind: FindingAutomationControlPath},
		{
			name: "ambient rules", rules: "other/\n", path: "dist/out.js", body: "generated", kind: FindingAllowlistViolation,
			prepare: func(t *testing.T, clone string, _ map[string]string, _ *Options) {
				for _, name := range []string{".gitignore", ".git/info/exclude"} {
					if err := os.WriteFile(filepath.Join(clone, name), []byte("*\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				global := filepath.Join(t.TempDir(), "ignore")
				if err := os.WriteFile(global, []byte("*\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				rungit(t, clone, "config", "core.excludesFile", global)
				t.Setenv("GIT_CONFIG_COUNT", "1")
				t.Setenv("GIT_CONFIG_KEY_0", "core.excludesFile")
				t.Setenv("GIT_CONFIG_VALUE_0", global)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseFiles := map[string]string{".gitignore": tc.rules, "src/main.ts": "old"}
			checkout, base := initBaseRepo(t, baseFiles)
			clone := cloneAtBase(t, checkout)
			files := maps.Clone(baseFiles)
			files[tc.path] = tc.body
			files["src/main.ts"] = "new"
			opts := testImportOptions(base)
			opts.Policy.Allowlist = []string{"src/*.ts"}
			if tc.prepare != nil {
				tc.prepare(t, clone, files, &opts)
			}
			result, err := Import(t.Context(), ignoredFixtureHandoff(t, files), clone, opts)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.Kind == tc.kind && f.Path == tc.path }) {
				t.Fatalf("findings = %+v, want %s on %s", result.Findings, tc.kind, tc.path)
			}
		})
	}
}

func TestImportIgnoredOutputPreservesTrackedFiles(t *testing.T) {
	t.Parallel()
	baseFiles := map[string]string{".gitignore": "dist/\n", "dist/tracked.js": "old", "dist/deleted.js": "delete"}
	checkout, _ := initBaseRepo(t, baseFiles)
	rungit(t, checkout, "add", "-f", "--", "dist")
	rungit(t, checkout, "commit", "-qm", "track base outputs")
	base := rungit(t, checkout, "rev-parse", "HEAD")
	files := map[string]string{".gitignore": "dist/\n", "dist/tracked.js": "new", "dist/allowed.js": "allowed", "dist/debris.js": "ignored"}
	opts := testImportOptions(base)
	opts.Policy.Allowlist = []string{"dist/allowed.js"}
	result, err := Import(t.Context(), ignoredFixtureHandoff(t, files), cloneAtBase(t, checkout), opts)
	if err != nil {
		t.Fatal(err)
	}
	// An in-scope ignored addition is excluded like out-of-scope debris; the
	// tracked modification and deletion stay.
	if len(result.Changes) != 2 || slices.ContainsFunc(result.Changes, func(c Change) bool { return c.Path == "dist/debris.js" || c.Path == "dist/allowed.js" }) {
		t.Fatalf("changes = %+v", result.Changes)
	}
	for _, name := range []string{"dist/tracked.js", "dist/deleted.js"} {
		if !slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.Kind == FindingAllowlistViolation && f.Path == name }) {
			t.Fatalf("tracked path %s lost its scope check: %+v", name, result.Findings)
		}
	}
}

func TestImportUsesNestedBaseIgnoreRules(t *testing.T) {
	t.Parallel()
	baseFiles := map[string]string{".gitignore": "*.js\n", "pkg/.gitignore": "!keep.js\n", "src/main.ts": "old"}
	checkout, base := initBaseRepo(t, baseFiles)
	files := maps.Clone(baseFiles)
	files["pkg/keep.js"], files["pkg/drop.js"], files["root.js"] = "keep", "drop", "drop"
	files["src/main.ts"] = "new"
	opts := testImportOptions(base)
	opts.Policy.Allowlist = []string{"src/*.ts"}
	result, err := Import(t.Context(), ignoredFixtureHandoff(t, files), cloneAtBase(t, checkout), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Changes) != 2 || len(result.Findings) != 1 || result.Findings[0].Path != "pkg/keep.js" {
		t.Fatalf("nested rules: %+v", result)
	}
}

func TestIgnoreMatcherDoesNotInventDirectoryCandidates(t *testing.T) {
	t.Parallel()
	baseFiles := map[string]string{".gitignore": "dist/\nhome/\n", "dist/.gitignore": "*.js\n"}
	checkout, _ := initBaseRepo(t, baseFiles)
	rungit(t, checkout, "add", "-f", "--", "dist/.gitignore")
	rungit(t, checkout, "commit", "-qm", "track nested rule")
	base := rungit(t, checkout, "rev-parse", "HEAD")
	files := map[string]string{".gitignore": baseFiles[".gitignore"], "dist": "regular file", "home": "regular file"}
	opts := testImportOptions(base)
	opts.Policy.Allowlist = []string{"dist/.gitignore"}
	result, err := Import(t.Context(), ignoredFixtureHandoff(t, files), cloneAtBase(t, checkout), opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dist", "home"} {
		if !slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.Kind == FindingAllowlistViolation && f.Path == name }) {
			t.Fatalf("directory rule incorrectly ignored file %s: %+v", name, result)
		}
	}
}

func TestIgnoredOutputKeepsNoChangesRefusalAndAppliesToSpecification(t *testing.T) {
	t.Parallel()
	for _, specification := range []bool{false, true} {
		t.Run(map[bool]string{false: "no changes", true: "specification"}[specification], func(t *testing.T) {
			files := map[string]string{".gitignore": "dist/\n"}
			checkout, base := initBaseRepo(t, files)
			files["dist/out.js"] = "generated"
			opts := testImportOptions(base)
			opts.Policy.Allowlist = []string{"src/*.ts"}
			if specification {
				profile := FindingProfileSpecification
				opts.Policy.FindingProfile = &profile
			} else {
				opts.ExpectNoChanges = true
			}
			result, err := Import(t.Context(), ignoredFixtureHandoff(t, files), cloneAtBase(t, checkout), opts)
			if !specification {
				if !errors.Is(err, ErrUnexpectedChanges) {
					t.Fatalf("no-changes error = %v", err)
				}
			} else if err != nil || len(result.Changes) != 0 || len(result.Findings) != 0 {
				t.Fatalf("specification kept ignored output: %+v, %v", result, err)
			}
		})
	}
}

func ignoredFixtureHandoff(t *testing.T, files map[string]string) string {
	t.Helper()
	var entries []export.Entry
	var bodies []string
	for name, body := range files {
		entries = append(entries, regularEntryFor(name, body, false))
		bodies = append(bodies, body)
	}
	return handoffFromEntries(t, entries, bodies...)
}

func TestIgnoredOutputRetainsNonRegularAndIntegrityChecks(t *testing.T) {
	t.Parallel()
	files := map[string]string{".gitignore": "dist/\n"}
	checkout, base := initBaseRepo(t, files)
	opts := testImportOptions(base)
	opts.Policy.Allowlist = []string{"src/*.ts"}
	entries := []export.Entry{regularEntryFor(".gitignore", files[".gitignore"], false), {Path: "dist/fifo", Kind: export.EntrySpecial}}
	result, err := Import(t.Context(), handoffFromEntries(t, entries, files[".gitignore"]), cloneAtBase(t, checkout), opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.CommitSHA != "" || !slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.Kind == FindingNonRegularChange && f.Path == "dist/fifo" }) {
		t.Fatalf("ignored special file lost its gate: %+v", result)
	}
	files["dist/out.js"] = "generated"
	handoff := ignoredFixtureHandoff(t, files)
	digest := strings.TrimPrefix(string(sha256Digest("generated")), "sha256:")
	if err := os.WriteFile(filepath.Join(handoff, "blobs", "sha256", digest), []byte("tampered!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(t.Context(), handoff, cloneAtBase(t, checkout), opts); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("ignored corrupt blob was not refused: %v", err)
	}
}

func TestIgnoreMatcherRejectsDirectoryAliases(t *testing.T) {
	t.Parallel()
	files := map[string]string{"Build/.gitignore": "*.js\n"}
	checkout, base := initBaseRepo(t, files)
	files["Build/out.js"], files["build/other.js"] = "first", "second"
	opts := testImportOptions(base)
	opts.Policy.Allowlist = []string{"src/*.ts"}
	if _, err := Import(t.Context(), ignoredFixtureHandoff(t, files), cloneAtBase(t, checkout), opts); !errors.Is(err, ErrUnsupportedRepo) {
		t.Fatalf("ambiguous directory spelling was not refused: %v", err)
	}
}

func TestIgnoreSpellingsKeepAncestorGroupsTogether(t *testing.T) {
	t.Parallel()
	eligible := map[string]bool{"Foo/out.js": true, "foo-bridge/out.js": true, "foo/sub/out.js": true}
	if err := validateIgnoreSpellings([]string{".gitignore"}, eligible, false); !errors.Is(err, ErrUnsupportedRepo) {
		t.Fatalf("ancestor spelling alias was not refused: %v", err)
	}
}

func BenchmarkIgnoreRulesDeepPaths(b *testing.B) {
	base := map[string]treeEntry{".gitignore": {mode: "100644"}}
	eligible := make(map[string]bool)
	for i := range 1000 {
		eligible[fmt.Sprintf("%04d/", i)+strings.Repeat("nested-component/", 248)+"out.js"] = true
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rules := selectIgnoreRules(base, eligible)
		if len(rules) != 1 {
			b.Fatalf("selected %d rules, want only the root rule", len(rules))
		}
		if err := validateIgnoreSpellings(rules, eligible, false); err != nil {
			b.Fatal(err)
		}
	}
}

func TestIgnoredOutputNeverEntersCommitPlan(t *testing.T) {
	t.Parallel()
	for _, namesExcluded := range []bool{false, true} {
		t.Run(fmt.Sprint(namesExcluded), func(t *testing.T) {
			paths := `"src/main.ts"`
			if namesExcluded {
				paths += `,"dist/out.js"`
			}
			plan := []byte(`{"version":"freeside.commit-plan/v1","groups":[` +
				`{"name":"source","message":"Update source","paths":[` + paths + `]},` +
				`{"name":"rest","message":"Update remaining source","remainder":true}]}`)
			result, err, clone, base := runCommitPlanImport(t,
				map[string]string{".gitignore": "dist/\n", "src/main.ts": "old"},
				map[string]string{".gitignore": "dist/\n", "src/main.ts": "new", "src/extra.ts": "added", "dist/out.js": "generated"},
				plan, domain.CommitPlanPlanPreferred, func(opts *Options, _ string) { opts.Policy.Allowlist = []string{"src/*.ts"} })
			if err != nil || result.CommitSHA == "" || len(result.Findings) != 0 {
				t.Fatalf("import = %+v, %v", result, err)
			}
			if namesExcluded {
				if !noticeIs(result, domain.CommitPlanNoticeStructural) {
					t.Fatalf("excluded path did not trigger structural fallback: %+v", result)
				}
			} else if result.CommitPlanNotice != nil || rungit(t, clone, "rev-list", "--count", base+".."+result.CommitSHA) != "2" {
				t.Fatalf("valid two-commit plan was not honored: %+v", result)
			}
			for _, commit := range strings.Fields(rungit(t, clone, "rev-list", base+".."+result.CommitSHA)) {
				if tree := rungit(t, clone, "ls-tree", "-r", "--name-only", commit); strings.Contains(tree, "dist/") {
					t.Fatalf("ignored output reached intermediate commit %s: %s", commit, tree)
				}
			}
		})
	}
}

func TestIgnoreMatcherRejectsMalformedOutput(t *testing.T) {
	t.Parallel()
	for _, output := range []string{
		"", ".gitignore\x001\x00*\x00dist/out.js", ".gitignore\x001\x00*\x00unknown.js\x00",
		".gitignore\x001\x00*\x00dist/out.js\x00.gitignore\x001\x00*\x00dist/out.js\x00",
	} {
		if _, err := decodeIgnoredAdditions([]byte(output), map[string]bool{"dist/out.js": true}, []string{".gitignore"}); !errors.Is(err, ErrGitPlumbing) {
			t.Fatalf("malformed output %q was not refused: %v", output, err)
		}
	}
}

// The run behind #3319: hydrating a Swift package leaves nested repositories,
// withheld oversized packs, and unscannable blobs under an ignored build
// directory. Under the publication and specification profiles alike, the
// exclusion drops them and the findings that only describe their content.
func TestImportExcludesIgnoredHydrationDebris(t *testing.T) {
	t.Parallel()
	for _, specification := range []bool{false, true} {
		t.Run(map[bool]string{false: "publication", true: "specification"}[specification], func(t *testing.T) {
			files := map[string]string{".gitignore": "/vendor/\n", "app/.gitignore": ".build/\n", "app/main.swift": "old"}
			checkout, base := initBaseRepo(t, files)
			pack, unscanned := strings.Repeat("p", 100), strings.Repeat("u", 40)
			// SwiftPM links .build/debug to the triple's build directory.
			debug := "arm64-apple-macosx/debug"
			entries := []export.Entry{
				regularEntryFor(".gitignore", files[".gitignore"], false),
				regularEntryFor("app/.gitignore", files["app/.gitignore"], false),
				regularEntryFor("app/main.swift", "new", false),
				{Path: "app/.build/checkouts/Yams", Kind: export.EntrySubmodule},
				{Path: "app/.build/debug", Kind: export.EntrySymlink, Target: &debug},
				{Path: "vendor", Kind: export.EntrySubmodule},
				regularEntryFor("app/.build/repositories/Yams/objects/pack/big.pack", pack, true),
				regularEntryFor("app/.build/repositories/Yams/objects/pack/mid.pack", unscanned, false),
			}
			opts := testImportOptions(base)
			opts.Policy.Allowlist = []string{"app/**"}
			opts.Policy.MaxBlobBytes = 50
			opts.Policy.SecretMaxScanBytes = 30
			if specification {
				profile := FindingProfileSpecification
				opts.Policy.FindingProfile = &profile
			}
			clone := cloneAtBase(t, checkout)
			result, err := Import(t.Context(), handoffFromEntries(t, entries, files[".gitignore"], files["app/.gitignore"], "new", unscanned), clone, opts)
			if err != nil {
				t.Fatal(err)
			}
			if result.CommitSHA == "" || len(result.Findings) != 0 || len(result.Changes) != 1 || result.Changes[0].Path != "app/main.swift" {
				t.Fatalf("hydration debris was not excluded: %+v", result)
			}
			if tree := rungit(t, clone, "ls-tree", "-r", "--name-only", result.CommitSHA); strings.Contains(tree, ".build") || strings.Contains(tree, "vendor") {
				t.Fatalf("excluded debris reached the commit: %s", tree)
			}
		})
	}
}

func TestImportExcludedAdditionKeepsSecretAndTotalSize(t *testing.T) {
	t.Parallel()
	files := map[string]string{".gitignore": "dist/\n", "src/main.ts": "old"}
	checkout, base := initBaseRepo(t, files)
	secret := "sk-ant-" + strings.Repeat("X", 20)
	entries := []export.Entry{
		regularEntryFor(".gitignore", files[".gitignore"], false),
		regularEntryFor("src/main.ts", "new", false),
		regularEntryFor("dist/out.js", secret, false),
		// The withheld blob passes intake's stored-byte cap but still counts
		// toward the change set's total, which exclusion must not shrink.
		regularEntryFor("dist/big.bin", strings.Repeat("b", 100), true),
	}
	opts := testImportOptions(base)
	opts.Policy.Allowlist = []string{"src/*.ts"}
	opts.Policy.MaxBlobBytes = 50
	opts.Policy.MaxTotalBytes = 80
	result, err := Import(t.Context(), handoffFromEntries(t, entries, files[".gitignore"], "new", secret), cloneAtBase(t, checkout), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.Kind == FindingSecret && f.Path == "dist/out.js" }) {
		t.Fatalf("secret on excluded content was dropped: %+v", result.Findings)
	}
	if !slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.Kind == FindingSizeViolation && f.Path == "" }) {
		t.Fatalf("total size counting excluded content was dropped: %+v", result.Findings)
	}
}

// An excludable non-regular addition keeps its gate when the base doesn't
// ignore it, or when it sits over tracked content the ignore rule covers.
func TestImportIgnoredNonRegularAdditionStillBlocks(t *testing.T) {
	t.Parallel()
	target := "elsewhere"
	for _, entry := range []export.Entry{
		{Path: "sub", Kind: export.EntrySubmodule},
		{Path: "sub", Kind: export.EntrySymlink, Target: &target},
	} {
		for _, tc := range []struct {
			name    string
			files   map[string]string
			tracked string
		}{
			{name: "not ignored", files: map[string]string{".gitignore": "dist/\n", "a.txt": "old"}},
			// "sub" without a slash matches a symlink and a directory alike,
			// so only the tracked-content guard keeps either candidate.
			{name: "over tracked content", files: map[string]string{".gitignore": "sub\n", "a.txt": "old", "sub/inner.txt": "data"}, tracked: "sub/inner.txt"},
		} {
			t.Run(string(entry.Kind)+"/"+tc.name, func(t *testing.T) {
				checkout, base := initBaseRepo(t, tc.files)
				if tc.tracked != "" {
					rungit(t, checkout, "add", "-f", "--", tc.tracked)
					rungit(t, checkout, "commit", "-qm", "track beneath ignored directory")
					base = rungit(t, checkout, "rev-parse", "HEAD")
				}
				entries := []export.Entry{
					regularEntryFor(".gitignore", tc.files[".gitignore"], false),
					regularEntryFor("a.txt", "new", false),
					entry,
				}
				result, err := Import(t.Context(), handoffFromEntries(t, entries, tc.files[".gitignore"], "new"), cloneAtBase(t, checkout), testImportOptions(base))
				if err != nil {
					t.Fatal(err)
				}
				if result.CommitSHA != "" || !slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.Kind == FindingNonRegularChange && f.Path == "sub" }) {
					t.Fatalf("%s lost its gate: %+v", entry.Kind, result)
				}
			})
		}
	}
}

// Git decides a directory's ignore status by its own name as a directory. A
// trailing-slash query instead tests an empty basename, which "*" matches even
// when "!sub/" re-includes the directory.
func TestIgnoreMatcherHonorsReincludedNestedRepository(t *testing.T) {
	t.Parallel()
	for _, rules := range []string{"*\n!sub/\n!.gitignore\n!a.txt\n", "*\n!*/\n!.gitignore\n!a.txt\n"} {
		files := map[string]string{".gitignore": rules, "a.txt": "old"}
		checkout, base := initBaseRepo(t, files)
		entries := []export.Entry{
			regularEntryFor(".gitignore", rules, false),
			regularEntryFor("a.txt", "new", false),
			{Path: "sub", Kind: export.EntrySubmodule},
		}
		result, err := Import(t.Context(), handoffFromEntries(t, entries, rules, "new"), cloneAtBase(t, checkout), testImportOptions(base))
		if err != nil {
			t.Fatal(err)
		}
		if result.CommitSHA != "" || !slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.Kind == FindingNonRegularChange && f.Path == "sub" }) {
			t.Fatalf("rules %q: re-included nested repository was excluded: %+v", rules, result)
		}
	}
}

// check-ignore reads its input as pathspecs, so a candidate spelled with
// pathspec magic would be matched as a different path. Such a name is never
// excluded.
func TestIgnoreMatcherRefusesPathspecMagic(t *testing.T) {
	t.Parallel()
	rules := "/vendor/\ndist/\n"
	files := map[string]string{".gitignore": rules, "a.txt": "old"}
	checkout, base := initBaseRepo(t, files)
	entries := []export.Entry{
		regularEntryFor(".gitignore", rules, false),
		regularEntryFor("a.txt", "new", false),
		regularEntryFor(":(top)dist/out.js", "generated", false),
		{Path: ":(top)vendor", Kind: export.EntrySubmodule},
	}
	opts := testImportOptions(base)
	opts.Policy.Allowlist = []string{"a.txt"}
	result, err := Import(t.Context(), handoffFromEntries(t, entries, rules, "new", "generated"), cloneAtBase(t, checkout), opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		path string
		kind FindingKind
	}{{":(top)dist/out.js", FindingAllowlistViolation}, {":(top)vendor", FindingNonRegularChange}} {
		if !slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.Kind == want.kind && f.Path == want.path }) {
			t.Fatalf("pathspec-magic name %s was excluded: %+v", want.path, result)
		}
	}
}

func TestIgnoreMatcherJudgesASymlinkByItsNameNotItsTarget(t *testing.T) {
	t.Parallel()
	rules := "sub/\n"
	files := map[string]string{".gitignore": rules, "a.txt": "old"}
	checkout, base := initBaseRepo(t, files)
	target := "a-directory/"
	entries := []export.Entry{
		regularEntryFor(".gitignore", rules, false),
		regularEntryFor("a.txt", "new", false),
		{Path: "sub", Kind: export.EntrySymlink, Target: &target},
	}
	result, err := Import(t.Context(), handoffFromEntries(t, entries, rules, "new"), cloneAtBase(t, checkout), testImportOptions(base))
	if err != nil {
		t.Fatal(err)
	}
	if result.CommitSHA != "" || !slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.Kind == FindingNonRegularChange && f.Path == "sub" }) {
		t.Fatalf("a directory-only rule excluded a symlink: %+v", result)
	}
}

func TestMaterializeCandidateDirectoryRefusesGitMetadata(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{"vendor/.git", ".git/hooks", "a/GIT~1"} {
		if err := materializeCandidateDirectory(root, name, Policy{}.withDefaults()); !errors.Is(err, ErrUnsupportedRepo) {
			t.Errorf("materializeCandidateDirectory(%q) = %v, want %v", name, err, ErrUnsupportedRepo)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("root holds %v (err %v), want nothing created", entries, err)
	}
}

func TestSelectIgnoreRulesSkipsASymlinkGitignore(t *testing.T) {
	t.Parallel()
	base := map[string]treeEntry{
		".gitignore":     {mode: "120000"},
		"src/.gitignore": {mode: "100644"},
	}
	got := selectIgnoreRules(base, map[string]bool{"src/out.js": true})
	if !slices.Equal(got, []string{"src/.gitignore"}) {
		t.Fatalf("rules = %q, want only the regular src/.gitignore", got)
	}
}

func TestDecodeIgnoredAdditionsRefusesARuleOutsideTheAncestors(t *testing.T) {
	t.Parallel()
	rules := []string{".gitignore", "app/.gitignore"}
	eligible := map[string]bool{"lib/out.js": true, "x/out.js": true, "y/out.js": true}
	out := "app/.gitignore\x001\x00*.js\x00lib/out.js\x00" + "App/.gitignore\x001\x00*.js\x00x/out.js\x00" +
		"y/.gitignore\x001\x00*.js\x00y/out.js\x00"
	got, err := decodeIgnoredAdditions([]byte(out), eligible, rules)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("ignored = %v, want none", got)
	}
}
