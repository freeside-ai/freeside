package verify

import (
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

var DefaultVerificationControlPatterns = []string{
	"**/go.mod",
	"**/go.sum",
	"**/go.work",
	"**/go.work.sum",
	"**/Makefile",
	"**/GNUmakefile",
	"**/makefile",
	"**/*.mk",
	"**/justfile",
	"**/Taskfile.yml",
	"**/Taskfile.yaml",
	"**/.golangci.yml",
	"**/.golangci.yaml",
	"**/.golangci.json",
	"**/.golangci.toml",
	"**/Package.swift",
	"**/Package@swift-*.swift",
	"**/Package.resolved",
	"**/.swiftpm/configuration/mirrors.json",
	"**/.swiftpm/configuration/registries.json",
	"**/*.xcconfig",
	"**/*.pbxproj",
	"**/*.xcscheme",
	"**/*.xctestplan",
	"**/contents.xcworkspacedata",
	"**/.gitattributes",
	"**/mise.toml",
	"**/.mise.toml",
	"**/mise.*.toml",
	"**/.mise.*.toml",
	"**/mise.lock",
	"**/mise.*.lock",
	"**/mise/*.toml",
	"**/.mise/*.toml",
	"**/mise/conf.d/*.toml",
	"**/.mise/conf.d/*.toml",
	"**/.miserc.toml",
	"**/.miserc.local.toml",
	"**/.config/miserc.toml",
	"**/.tool-versions",
}

func verificationControl(extra []string, recipePath string) []string {
	patterns := make([]string, 0, len(DefaultVerificationControlPatterns)+1+len(extra))
	patterns = append(patterns, DefaultVerificationControlPatterns...)
	patterns = append(patterns, recipePath)
	return append(patterns, extra...)
}

func flagControlPaths(changes []importer.Change, extra, commandPaths []string, recipePath string) []Finding {
	patterns := verificationControl(extra, recipePath)
	entrypoints := make(map[string]struct{}, len(commandPaths))
	for _, cp := range commandPaths {
		entrypoints[pathfold.FoldPath(cp)] = struct{}{}
	}
	var findings []Finding
	for _, c := range changes {
		if c.PathHex != "" {
			findings = append(findings, Finding{
				PathHex: c.PathHex,
				Kind:    FindingVerificationControlPath,
				Detail:  string(c.Kind) + "; path is not canonical UTF-8, so it cannot be honestly matched against the class",
			})
			continue
		}
		_, isEntrypoint := entrypoints[pathfold.FoldPath(c.Path)]
		if isEntrypoint || pathfold.MatchAny(patterns, pathfold.NormalizeAliases(c.Path), true) {
			findings = append(findings, Finding{
				Path:   c.Path,
				Kind:   FindingVerificationControlPath,
				Detail: string(c.Kind),
			})
		}
	}
	return findings
}
