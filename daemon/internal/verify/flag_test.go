package verify

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
)

func changed(path string) importer.Change {
	return importer.Change{Path: path, Kind: importer.ChangeModified, Mode: "100644", Digest: "sha256:0000000000000000000000000000000000000000000000000000000000000000"}
}

func TestFlagControlPathsDefaults(t *testing.T) {
	t.Parallel()
	flagged := []string{
		"go.mod",
		"go.sum",
		"go.work",
		"go.work.sum",
		"daemon/go.mod",
		"deep/nested/module/go.sum",
		"Makefile",
		"GNUmakefile",
		"makefile",
		"build/rules.mk",
		"justfile",
		"Taskfile.yml",
		"Taskfile.yaml",
		".golangci.yml",
		"daemon/.golangci.yml",
		".golangci.yaml",
		".golangci.json",
		".golangci.toml",
		"Package.swift",
		"app/Package.swift",
		"Package@swift-6.0.swift",
		"app/Package@swift-5.swift",
		"Package.resolved",
		"app/Package.resolved",
		".swiftpm/configuration/mirrors.json",
		"app/.swiftpm/configuration/mirrors.json",
		".swiftpm/configuration/registries.json",
		"Config/Debug.xcconfig",
		"app/Base.xcconfig",
		"Freeside.xcodeproj/project.pbxproj",
		"app/Freeside.xcodeproj/xcshareddata/xcschemes/FreesideMac.xcscheme",
		"app/FreesideTests/App.xctestplan",
		"Freeside.xcworkspace/contents.xcworkspacedata",
		".gitattributes",
		"pkg/.gitattributes",
		"mise.toml",
		"daemon/mise.toml",
		".mise.toml",
		"mise.local.toml",
		"mise.production.local.toml",
		".mise.local.toml",
		".config/mise.toml",
		"mise.lock",
		"mise.local.lock",
		".config/mise/mise.lock",
		"mise/config.toml",
		".config/mise/config.toml",
		".config/mise/config.local.toml",
		".mise/config.toml",
		"mise/conf.d/tools.toml",
		".config/mise/conf.d/tools/mise.toml",
		".mise/conf.d/tools.toml",
		".miserc.toml",
		".miserc.local.toml",
		".config/miserc.toml",
		".tool-versions",
		"MISE.TOML",
		testRecipePath,
		"GO.MOD",
		"MAKEFILE",
		"Makefile.",
		"Makefile ",
		"Makefile::$DATA",
		".golangci.yml\u200d",
		"daemon/.GOLANGCI.YML",
		"\ufeffgo.mod",
	}
	clean := []string{
		"README.md",
		"main.go",
		"docs/plan.md",
		"go.mod.md",
		"ago.mod",
		"Makefile.md",
		"internal/verify/verify.go",
		".golangci.yml.bak",
		"app/Sources/Freeside/App.swift",
		"Package.swift.md",
		"Package@swift-6.0.swift.md",
		"docs/pbxproj-notes.md",
		".swiftpm/configuration/other.json",
		".swiftpm/xcode/package.xcworkspace/xcuserdata/x.plist",
		"Config/Debug.xcconfig.bak",
		"docs/mise.md",
		"mise.toml.bak",
		"premise.toml",
		"mise/README.md",
		"tool-versions",
	}
	for _, p := range flagged {
		if got := flagControlPaths([]importer.Change{changed(p)}, nil, nil, testRecipePath); len(got) != 1 || got[0].Kind != FindingVerificationControlPath {
			t.Errorf("%q: findings = %v, want one verification_control_path", p, got)
		}
	}
	for _, p := range clean {
		if got := flagControlPaths([]importer.Change{changed(p)}, nil, nil, testRecipePath); len(got) != 0 {
			t.Errorf("%q: findings = %v, want none", p, got)
		}
	}
}

func TestFlagControlPathsDeletions(t *testing.T) {
	t.Parallel()
	del := importer.Change{Path: "Makefile", Kind: importer.ChangeDeleted}
	got := flagControlPaths([]importer.Change{del}, nil, nil, testRecipePath)
	if len(got) != 1 || got[0].Detail != "deleted" {
		t.Fatalf("findings = %v, want one deleted flag", got)
	}
}

func TestFlagControlPathsNonUTF8(t *testing.T) {
	t.Parallel()
	raw := importer.Change{PathHex: "676f2e6d6f64ff", Kind: importer.ChangeAdded}
	got := flagControlPaths([]importer.Change{raw}, nil, nil, testRecipePath)
	if len(got) != 1 || got[0].PathHex != raw.PathHex || got[0].Path != "" {
		t.Fatalf("findings = %v, want one path_hex flag", got)
	}
}

func TestVerificationControlWidenOnly(t *testing.T) {
	t.Parallel()
	for _, extra := range [][]string{nil, {}, {"**/scripts/verify.sh"}} {
		patterns := verificationControl(extra, testRecipePath)
		for _, want := range DefaultVerificationControlPatterns {
			if !slices.Contains(patterns, want) {
				t.Errorf("extra %v: class dropped default %q", extra, want)
			}
		}
		if !slices.Contains(patterns, testRecipePath) {
			t.Errorf("extra %v: class dropped the recipe path", extra)
		}
	}
	got := flagControlPaths([]importer.Change{changed("scripts/verify.sh"), changed("go.mod")}, []string{"**/scripts/verify.sh"}, nil, testRecipePath)
	if len(got) != 2 {
		t.Fatalf("findings = %v, want the widened path and the default both flagged", got)
	}
}

func TestFlagControlPathsGolden(t *testing.T) {
	t.Parallel()
	changes := []importer.Change{
		changed("go.mod"),
		{Path: "Makefile", Kind: importer.ChangeDeleted},
		changed(testRecipePath),
		changed("README.md"),
		{PathHex: "676f2e6d6f64ff", Kind: importer.ChangeAdded},
	}
	findings := flagControlPaths(changes, nil, nil, testRecipePath)
	got, err := json.MarshalIndent(findings, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	golden.Assert(t, "flag_control_paths", append(got, '\n'))
}

func TestFlagControlPathsCommandEntrypoints(t *testing.T) {
	t.Parallel()
	commandPaths := imageRecipe([][]string{{"bash", "scripts/verify.sh"}, {"./tools/lint"}}).CommandPaths()
	flagged := flagControlPaths([]importer.Change{
		changed("scripts/verify.sh"),
		{Path: "tools/lint", Kind: importer.ChangeDeleted},
		changed("README.md"),
	}, nil, commandPaths, testRecipePath)
	if len(flagged) != 2 {
		t.Fatalf("findings = %v, want the script and the deleted entrypoint flagged", flagged)
	}
	for _, f := range flagged {
		if f.Path == "README.md" {
			t.Errorf("unreferenced README flagged as a control path")
		}
	}
}

func TestCommandEntrypointFilenameEnumeration(t *testing.T) {
	t.Parallel()
	names := []string{
		"scripts/verify.sh",
		"scripts/check[fast].sh",
		"scripts/check*.sh",
		"scripts/check?.sh",
		"scripts/check...sh",
		"scripts/check:fast.sh",
		"deep/nested/dir/build.py",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			cp := imageRecipe([][]string{{"./" + name}}).CommandPaths()
			if got := flagControlPaths([]importer.Change{changed(name)}, nil, cp, testRecipePath); len(got) != 1 || got[0].Path != name {
				t.Fatalf("entrypoint %q change not flagged: %v", name, got)
			}
		})
	}

	if cp := imageRecipe([][]string{{"./scripts/weird .sh"}}).CommandPaths(); len(cp) != 0 {
		t.Errorf("whitespace-bearing entrypoint classified: %v", cp)
	}
	if got := flagControlPaths([]importer.Change{changed("scripts/weird .sh")}, nil,
		imageRecipe([][]string{{"./scripts/weird .sh"}}).CommandPaths(), testRecipePath); len(got) != 0 {
		t.Errorf("whitespace-bearing entrypoint change flagged: %v", got)
	}

	cp := imageRecipe([][]string{{"./scripts/check[fast].sh"}}).CommandPaths()
	if got := flagControlPaths([]importer.Change{changed("scripts/checkf.sh")}, nil, cp, testRecipePath); len(got) != 0 {
		t.Errorf("literal entrypoint over-matched a glob expansion: %v", got)
	}

	if paths := imageRecipe([][]string{{"go", "test", "./..."}, {"go", "build", "./internal/..."}}).CommandPaths(); len(paths) != 0 {
		t.Errorf("Go package patterns leaked into command paths: %v", paths)
	}
}
