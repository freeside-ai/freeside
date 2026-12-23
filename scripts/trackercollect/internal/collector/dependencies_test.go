package collector

import (
	"fmt"
	"strings"
	"testing"
)

func dependenciesSection(lines ...string) string {
	return "### Dependencies\n\n" + strings.Join(lines, "\n")
}

func TestDependencyLinesParseTheSpellingsOpenIssuesUse(t *testing.T) {
	cases := []struct{ line, relationship, targets string }{
		{"- `starts-after` #1709: reuses the resolver that PR adds", "starts-after", "#1709"},
		{"- `starts-after`: #502 (the state is introduced there)", "starts-after", "#502"},
		{"- `starts-after` #1207, because PR #1325 changes the same helper.", "starts-after", "#1207"},
		{"starts-after: #1563", "starts-after", "#1563"},
		{"`starts-after: #1134`", "starts-after", "#1134"},
		{"- `merges-after: #853` while both units remain open", "merges-after", "#853"},
		{"- `merges-after`: #1033. Same card and same budget test.", "merges-after", "#1033"},
		{"- `merges-after` #1146. Both edit the race step.", "merges-after", "#1146"},
		{"- starts-after: #990 / PR #1085.", "starts-after", "#990, PR #1085"},
		{"merges-after: PR #823 (salvaged form). exclusive-with: #824", "merges-after", "PR #823"},
		{"* stacked-on #91", "stacked-on", "#91"},
		{"1. `starts-after` #10, #11 and #12, and #13 & #14", "starts-after", "#10, #11, #12, #13, #14"},
		{"- Starts-After #7", "starts-after", "#7"},
		{fmt.Sprintf("- starts-after #%d", MaxGraphQLInt), "starts-after", fmt.Sprintf("#%d", MaxGraphQLInt)},
	}
	for _, tc := range cases {
		entries := parseDependencies(dependenciesSection(tc.line))
		if len(entries) != 1 {
			t.Fatalf("%q: entries = %#v", tc.line, entries)
		}
		entry := entries[0]
		if entry.kind != DependencyTyped || entry.relationship != tc.relationship || dependencyTargetList(entry.targets) != tc.targets || entry.line != tc.line {
			t.Errorf("%q: kind=%s relationship=%s targets=%s line=%q", tc.line, entry.kind, entry.relationship, dependencyTargetList(entry.targets), entry.line)
		}
	}
}

func TestDependencyNoneLinesAreRecognized(t *testing.T) {
	for _, line := range []string{
		"none", "- none.", "**None**", "_None._",
		"None. Discovered during #1129.",
		"- None (`starts-after`, `merges-after`, `stacked-on`, `exclusive-with` empty).",
		"- `merges-after`: none.",
		"- stacked-on none",
	} {
		entries := parseDependencies(dependenciesSection(line))
		if len(entries) != 1 || entries[0].kind != DependencyNone || len(entries[0].targets) != 0 || entries[0].line != line {
			t.Errorf("%q: entries = %#v", line, entries)
		}
	}
}

func TestDependencyLinesThatAreNotTypedStayUnknownWordForWord(t *testing.T) {
	cases := []struct{ line, reason string }{
		// An untyped issue reference.
		{"Refs #12, #13.", reasonUntyped},
		{"- #869 starts-after this unit", reasonUntyped},
		// Prose, including prose that mentions a keyword past the line's lead.
		{"- No `starts-after`, `merges-after`, `stacked-on`, or `exclusive-with`.", reasonUntyped},
		{"- Contract regime: exclusive with every other open `kind:contract` unit.", reasonUntyped},
		{"This unit is exclusive-with #5 in practice.", reasonUntyped},
		{"- See the contract assessment on #1600.", reasonUntyped},
		{"nonexistent prerequisite", reasonUntyped},
		{"- **starts-after** #5", reasonUntyped},
		// A relationship keyword with no target.
		{"- `merges-after`: every other open `kind:contract` unit while active", reasonNoTarget},
		{"- merges-after every other open `kind:contract` unit", reasonNoTarget},
		{"- starts-after the store migration (#12)", reasonNoTarget},
		{"- starts-after #12abc", reasonNoTarget},
		// A target the forge cannot hold.
		{"- starts-after #0", reasonTargetOutRange},
		{fmt.Sprintf("- starts-after #5, #%d", MaxGraphQLInt+1), reasonTargetOutRange},
		{"- merges-after #99999999999999999999", reasonTargetOutRange},
	}
	for _, tc := range cases {
		entries := parseDependencies(dependenciesSection(tc.line))
		if len(entries) != 1 {
			t.Fatalf("%q: entries = %#v", tc.line, entries)
		}
		entry := entries[0]
		if entry.kind != dependencyUnknown || entry.reason != tc.reason || entry.line != tc.line || len(entry.targets) != 0 {
			t.Errorf("%q: kind=%s reason=%q line=%q targets=%v", tc.line, entry.kind, entry.reason, entry.line, entry.targets)
		}
	}
}

func TestDependencyTargetsReadPastAnAnnotatedTarget(t *testing.T) {
	// The first two are spellings wave 9 issues used until 2026-10-29, when
	// the parser read only the first target of each.
	cases := []struct{ line, targets string }{
		{"- `starts-after` #2382 (Freeside onboarded) and #2392 (both subscriptions enrolled), both owner-run.", "#2382, #2392"},
		{"- `starts-after`: #894 (merged, PR #903) and #898 (review admission and provenance).", "#894, #898"},
		{"- starts-after #10 (the record), #11", "#10, #11"},
		{"- starts-after #10 (the record), which #11 reads", "#10"},
	}
	for _, tc := range cases {
		entries := parseDependencies(dependenciesSection(tc.line))
		if len(entries) != 1 || entries[0].kind != DependencyTyped || dependencyTargetList(entries[0].targets) != tc.targets {
			t.Errorf("%q: entries = %#v", tc.line, entries)
		}
	}
}

func TestDependencyIndentedLinesContinueTheEntryAbove(t *testing.T) {
	entries := parseDependencies(dependenciesSection(
		"- `starts-after` #10: the resolver",
		"  it reuses lands there.",
		"",
		"  A second paragraph of the same item.",
		"- none of this is typed",
		"  - merges-after #20",
		"wrapped prose with no indent",
	))
	if len(entries) != 4 {
		t.Fatalf("entries = %#v", entries)
	}
	if entries[0].kind != DependencyTyped || entries[0].line != "- `starts-after` #10: the resolver\nit reuses lands there.\nA second paragraph of the same item." {
		t.Errorf("continued entry = %#v", entries[0])
	}
	if entries[1].kind != DependencyNone {
		t.Errorf("entry 1 = %#v", entries[1])
	}
	if entries[2].kind != DependencyTyped || dependencyTargetList(entries[2].targets) != "#20" {
		t.Errorf("indented declaration = %#v", entries[2])
	}
	if entries[3].kind != dependencyUnknown || entries[3].line != "wrapped prose with no indent" {
		t.Errorf("unindented line = %#v", entries[3])
	}
}

func TestDependencyCodeCommentsAndCarriageReturnsReadAsElsewhere(t *testing.T) {
	section := "### Dependencies\r\n\r\n" +
		"- `starts-after` #10\r\n" +
		"<!-- merges-after #30 -->\r\n" +
		"```text\r\n- merges-after #31\r\n```\r\n" +
		"- none of the above <!-- merges-after #32 -->\r\n"
	entries := parseDependencies(section)
	if len(entries) != 2 {
		t.Fatalf("entries = %#v", entries)
	}
	if entries[0].kind != DependencyTyped || dependencyTargetList(entries[0].targets) != "#10" || entries[0].line != "- `starts-after` #10" {
		t.Errorf("entry 0 = %#v", entries[0])
	}
	if entries[1].kind != DependencyNone || !strings.Contains(entries[1].line, "#32") {
		t.Errorf("entry 1 = %#v", entries[1])
	}
}

func TestDependencyDeeplyIndentedLinesAreReadAsTheForgeRendersThem(t *testing.T) {
	// The forge renders a line indented four spaces or a tab under a list
	// item as text, so it can hold a declaration.
	entries := parseDependencies(dependenciesSection(
		"- starts-after #5",
		"    - merges-after #10",
		"\t- merges-after #11",
		"1. none",
		"    wrapped text naming #12",
		"    ```",
		"    - merges-after #13",
		"    ```",
		"    <!-- merges-after #14 -->",
	))
	if len(entries) != 4 {
		t.Fatalf("entries = %#v", entries)
	}
	if dependencyTargetList(entries[1].targets) != "#10" || entries[1].line != "- merges-after #10" || dependencyTargetList(entries[2].targets) != "#11" {
		t.Errorf("nested declarations = %#v %#v", entries[1], entries[2])
	}
	if entries[3].kind != DependencyNone || entries[3].line != "1. none\nwrapped text naming #12" {
		t.Errorf("continued entry = %#v", entries[3])
	}
	alone := parseDependencies(dependenciesSection("    indented prose with no item above"))
	if len(alone) != 1 || alone[0].kind != dependencyUnknown || alone[0].line != "indented prose with no item above" {
		t.Errorf("entries = %#v", alone)
	}
}
