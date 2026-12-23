package collector

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	RelationshipStartsAfter = "starts-after"
	RelationshipMergesAfter = "merges-after"
	RelationshipStackedOn   = "stacked-on"
)

const (
	DependencyTyped   = "typed"
	DependencyNone    = "none"
	dependencyUnknown = "unknown"
	dependencyRetired = "retired"
)

const (
	TargetIssue       = "issue"
	TargetPullRequest = "pull_request"
)

const (
	reasonUntyped        = "does not lead with a typed relationship or none"
	reasonNoTarget       = "relationship keyword with no #N or PR #N target"
	reasonTargetOutRange = "target number is zero or exceeds the forge's integer range"
)

var (
	dependencyLeadPattern        = regexp.MustCompile("(?i)^(?:(?:[-*+]|[0-9]+[.)])[ \t]+)?`?(starts-after|merges-after|stacked-on)\\b`?[ \t]*:?[ \t]*(.*)$")
	dependencyRetiredLeadPattern = regexp.MustCompile("(?i)^(?:(?:[-*+]|[0-9]+[.)])[ \t]+)?`?(?:exclusive-with|contract assessments?)\\b")
	// dependencyNonePattern matches a line whose first word is "none".
	dependencyNonePattern       = regexp.MustCompile("(?i)^(?:(?:[-*+]|[0-9]+[.)])[ \t]+)?[*_`]*none\\b")
	dependencyKeywordNone       = regexp.MustCompile("(?i)^[*_`]*none\\b")
	dependencyTargetPattern     = regexp.MustCompile("(?i)^(?:(PR)[ \t]+)?#([0-9]+)\\b`?")
	dependencySeparatorPattern  = regexp.MustCompile(`(?i)^[ \t]*(?:,[ \t]*and\b|,|/|&|and\b)[ \t]*`)
	dependencyAnnotationPattern = regexp.MustCompile(`^[ \t]*\([^)]*\)`)
	codeIndentPattern           = regexp.MustCompile(`(?m)^(?:    |\t)[ \t]*`)
)

type DependencyTarget struct {
	Kind   string `json:"kind"`
	Number int    `json:"number"`
}

func dependencyTargetList(targets []DependencyTarget) string {
	parts := make([]string, 0, len(targets))
	for _, target := range targets {
		if target.Kind == TargetPullRequest {
			parts = append(parts, fmt.Sprintf("PR #%d", target.Number))
		} else {
			parts = append(parts, fmt.Sprintf("#%d", target.Number))
		}
	}
	return strings.Join(parts, ", ")
}

type dependencyEntry struct {
	kind         string
	relationship string
	targets      []DependencyTarget
	line         string
	reason       string
}

func parseDependencies(section string) []dependencyEntry {
	rawLines := strings.Split(section, "\n")
	evidenceLines := strings.Split(markdownEvidence(section), "\n")
	dedentedLines := strings.Split(markdownEvidence(codeIndentPattern.ReplaceAllString(section, "")), "\n")
	var entries []dependencyEntry
	for index := 1; index < len(evidenceLines); index++ {
		evidence := strings.TrimRight(evidenceLines[index], " \t\r")
		trimmed := strings.TrimLeft(evidence, " \t")
		indented := len(trimmed) != len(evidence)
		if trimmed == "" && hasCodeIndent(rawLines[index]) {
			trimmed = strings.TrimSpace(dedentedLines[index])
			indented = true
		}
		if trimmed == "" {
			continue
		}
		raw := strings.TrimSpace(rawLines[index])
		lead := dependencyLeadPattern.FindStringSubmatch(trimmed)
		if indented && lead == nil && len(entries) > 0 {
			entries[len(entries)-1].line += "\n" + raw
			continue
		}
		entry := dependencyEntry{line: raw}
		switch {
		case lead != nil:
			entry.relationship = strings.ToLower(lead[1])
			entry.kind, entry.targets, entry.reason = parseDependencyTargets(lead[2])
		case dependencyNonePattern.MatchString(trimmed):
			entry.kind = DependencyNone
		case dependencyRetiredLeadPattern.MatchString(trimmed):
			entry.kind = dependencyRetired
		default:
			entry.kind, entry.reason = dependencyUnknown, reasonUntyped
		}
		entries = append(entries, entry)
	}
	return entries
}

// parseDependencyTargets reads the targets that follow a relationship
// keyword: one #N or PR #N, then more after a comma, slash, ampersand, or
// "and", past a parenthetical between two targets. It stops at the first
// other text that is not a target, which is the line's rationale.
func parseDependencyTargets(rest string) (string, []DependencyTarget, string) {
	if dependencyKeywordNone.MatchString(rest) {
		return DependencyNone, nil, ""
	}
	var targets []DependencyTarget
	for {
		match := dependencyTargetPattern.FindStringSubmatch(rest)
		if match == nil {
			break
		}
		parsed, err := strconv.ParseInt(match[2], 10, 32)
		if err != nil || parsed <= 0 {
			return dependencyUnknown, nil, reasonTargetOutRange
		}
		kind := TargetIssue
		if match[1] != "" {
			kind = TargetPullRequest
		}
		targets = append(targets, DependencyTarget{Kind: kind, Number: int(parsed)})
		rest = rest[len(match[0]):]
		// A parenthetical may annotate one target before the next, as in
		// "#10 (the record) and #11". Stopping at it would drop #11 without
		// a report, so it is skipped when another target follows it.
		if annotation := dependencyAnnotationPattern.FindString(rest); annotation != "" {
			after := rest[len(annotation):]
			if separator := dependencySeparatorPattern.FindString(after); separator != "" && dependencyTargetPattern.MatchString(after[len(separator):]) {
				rest = after
			}
		}
		separator := dependencySeparatorPattern.FindString(rest)
		if separator == "" {
			break
		}
		rest = rest[len(separator):]
	}
	if len(targets) == 0 {
		return dependencyUnknown, nil, reasonNoTarget
	}
	return DependencyTyped, targets, ""
}
