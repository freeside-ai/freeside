package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// dependencies replaces a fixture issue's body with a Dependencies section
// holding the lines.
func (f *forgeFixture) dependencies(number int, lines ...string) {
	for _, issue := range f.issues {
		if issue["number"] == number {
			issue["body"] = "### Dependencies\n\n" + strings.Join(lines, "\n")
		}
	}
}

func unitConfig(output string, issue int) UnitConfig {
	return UnitConfig{
		Repository:   Repository{Host: "github.com", Owner: "freeside-ai", Name: "freeside"},
		Issue:        issue,
		OutputDir:    output,
		PageSize:     100,
		PageCap:      10,
		AppAccountID: testAppAccountID,
	}
}

func collectUnit(t *testing.T, fixture *forgeFixture, issue int) UnitSnapshot {
	t.Helper()
	snapshot, err := CollectUnit(context.Background(), unitConfig("", issue), fixture.runner(t), fixedClock)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func unknownRelationshipLines(snapshot UnitSnapshot) []string {
	lines := make([]string, 0, len(snapshot.UnknownRelationships))
	for _, unknown := range snapshot.UnknownRelationships {
		lines = append(lines, fmt.Sprintf("#%d|%s|%s", unknown.Issue, unknown.Line, unknown.Reason))
	}
	return lines
}

func unknownCodes(snapshot UnitSnapshot) string {
	parts := make([]string, 0, len(snapshot.Unknowns))
	for _, unknown := range snapshot.Unknowns {
		parts = append(parts, fmt.Sprintf("%s(%s)", unknown.Code, unknown.Subject))
	}
	return strings.Join(parts, " ")
}

func TestUnitDependenciesAreTypedOrUnknown(t *testing.T) {
	fixture := newForgeFixture()
	fixture.issue(10, "", "kind:feature")
	fixture.dependencies(10,
		"- `starts-after` #5: the resolver lands there",
		"- merges-after: PR #6 / #7.",
		"- `stacked-on`: none.",
		"- Builds on merged #302.",
		"Refs #12.",
		"- starts-after the store migration",
	)
	snapshot := collectUnit(t, fixture, 10)

	want := []UnitDependency{
		{Kind: DependencyTyped, Relationship: "starts-after", Targets: []DependencyTarget{{TargetIssue, 5}}, Line: "- `starts-after` #5: the resolver lands there"},
		{Kind: DependencyTyped, Relationship: "merges-after", Targets: []DependencyTarget{{TargetPullRequest, 6}, {TargetIssue, 7}}, Line: "- merges-after: PR #6 / #7."},
		{Kind: DependencyNone, Relationship: "stacked-on", Targets: []DependencyTarget{}, Line: "- `stacked-on`: none."},
	}
	if !reflect.DeepEqual(snapshot.Dependencies, want) {
		t.Errorf("dependencies = %#v", snapshot.Dependencies)
	}
	wantUnknown := []string{
		"#10|- Builds on merged #302.|" + reasonUntyped,
		"#10|Refs #12.|" + reasonUntyped,
		"#10|- starts-after the store migration|" + reasonNoTarget,
	}
	if got := unknownRelationshipLines(snapshot); !reflect.DeepEqual(got, wantUnknown) {
		t.Errorf("unknown relationships = %q", got)
	}
	if !snapshot.Complete || snapshot.ClaimState.State != ClaimStateIdle {
		t.Errorf("complete=%v state=%s unknowns=%s", snapshot.Complete, snapshot.ClaimState.State, unknownCodes(snapshot))
	}

	t.Run("retired lines are ignored", func(t *testing.T) {
		fixture := newForgeFixture()
		fixture.issue(10, "", "kind:feature")
		fixture.dependencies(10,
			"- `exclusive-with: #20` while both stay open",
			"- `exclusive-with`: every other open `kind:contract` unit",
			"exclusive-with #21: both edit the card",
			"  that #22 introduced.",
			"- Contract assessment, #397 (spine, 2026-10-05, at `8d834525`):",
			"  independent, though Refs #23.",
			"  - `starts-after` #5: the resolver",
			"    lands there",
			"1. contract assessments: none recorded",
			"- `merges-after` #6",
		)
		snapshot := collectUnit(t, fixture, 10)
		want := []UnitDependency{
			{Kind: DependencyTyped, Relationship: "starts-after", Targets: []DependencyTarget{{TargetIssue, 5}}, Line: "- `starts-after` #5: the resolver\nlands there"},
			{Kind: DependencyTyped, Relationship: "merges-after", Targets: []DependencyTarget{{TargetIssue, 6}}, Line: "- `merges-after` #6"},
		}
		if !reflect.DeepEqual(snapshot.Dependencies, want) || len(snapshot.UnknownRelationships) != 0 {
			t.Errorf("dependencies=%#v unknown=%q", snapshot.Dependencies, unknownRelationshipLines(snapshot))
		}
	})

	t.Run("a none line", func(t *testing.T) {
		fixture := newForgeFixture()
		fixture.issue(10, "", "kind:feature")
		snapshot := collectUnit(t, fixture, 10)
		want := []UnitDependency{{Kind: DependencyNone, Targets: []DependencyTarget{}, Line: "none"}}
		if !reflect.DeepEqual(snapshot.Dependencies, want) || len(snapshot.UnknownRelationships) != 0 {
			t.Errorf("dependencies=%#v unknown=%q", snapshot.Dependencies, unknownRelationshipLines(snapshot))
		}
	})
	for name, body := range map[string]string{
		"a missing section":  "### Objective\n\n- `starts-after` #20",
		"a repeated section": "### Dependencies\n\nnone\n\n### Dependencies\n\n- `starts-after` #20",
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newForgeFixture()
			fixture.issue(10, "", "kind:feature")
			fixture.issues[0]["body"] = body
			snapshot := collectUnit(t, fixture, 10)
			got := unknownRelationshipLines(snapshot)
			if len(got) != 1 || !strings.HasPrefix(got[0], "#10||expected exactly one Dependencies section, found ") {
				t.Errorf("unknown relationships = %q", got)
			}
			if wantRead := name == "a repeated section"; (len(snapshot.Dependencies) == 2) != wantRead {
				t.Errorf("dependencies = %#v", snapshot.Dependencies)
			}
		})
	}
}

func TestUnitClaimStates(t *testing.T) {
	fixture := newForgeFixture()
	fixture.issue(10, "", "kind:feature")
	fixture.claim(10, 1000, time.Hour, "feat/ten")
	fixture.issue(11, "1B")
	fixture.claim(11, 1100, 48*time.Hour, "feat/eleven")
	fixture.issue(12, "1B")
	fixture.claim(12, 1200, 72*time.Hour, "feat/twelve")
	fixture.pullRequest(412, "feat/twelve", canonicalRepository, 12)
	fixture.issue(13, "1B")
	fixture.pullRequest(413, "feat/thirteen", canonicalRepository, 13)
	fixture.issue(16, "1B")
	fixture.reservation(16, 1600, time.Hour)
	fixture.issue(17, "1B")
	fixture.reservation(17, 1700, 48*time.Hour)
	fixture.issue(18, "", deferralLabel)
	fixture.issue(19, "1B")

	states := map[int]UnitClaimState{}
	var reports strings.Builder
	for number, state := range map[int]string{
		10: ClaimStateActiveLease, 11: ClaimStateExpired, 12: ClaimStateActivePR, 13: ClaimStateActivePRLegacy,
		16: ClaimStateReserved, 17: ClaimStateIdle, 18: ClaimStateDormant, 19: ClaimStateIdle,
	} {
		snapshot := collectUnit(t, fixture, number)
		if !snapshot.Complete {
			t.Fatalf("#%d unknowns = %s", number, unknownCodes(snapshot))
		}
		member := snapshot.ClaimState
		if member.Number != number || member.State != state {
			t.Errorf("#%d state = %s on #%d, want %s", number, member.State, member.Number, state)
		}
		states[number] = member
		reports.WriteString(RenderUnitReport(snapshot))
	}

	created := func(age time.Duration) string { return fixedClock().Add(-age).Format(time.RFC3339) }
	leased := states[10]
	if leased.OrderingClaim == nil || leased.OrderingClaim.CommentID != 1000 || leased.OrderingClaim.CreatedAt != created(time.Hour) {
		t.Errorf("ordering claim = %#v", leased.OrderingClaim)
	}
	backed := states[12]
	if len(backed.Claims) != 1 || backed.Claims[0].CommentID != 1200 || backed.Claims[0].CreatedAt != created(72*time.Hour) ||
		backed.Claims[0].Status != ClaimPRBacked || !reflect.DeepEqual(backed.Claims[0].ClosingPullRequests, []int{412}) {
		t.Errorf("PR-backed claims = %#v", backed.Claims)
	}
	if legacy := states[13]; !reflect.DeepEqual(legacy.LegacyPullRequests, []int{413}) {
		t.Errorf("legacy PRs = %#v", legacy.LegacyPullRequests)
	}
	wantReservation := []ReportedReservation{{CommentID: 1600, CreatedAt: created(time.Hour), Active: true}}
	if reserved := states[16]; !reflect.DeepEqual(reserved.Reservations, wantReservation) {
		t.Errorf("reservation = %#v", reserved.Reservations)
	}
	if lapsed := states[17]; len(lapsed.Reservations) != 1 || lapsed.Reservations[0].Active || lapsed.Reservations[0].CommentID != 1700 {
		t.Errorf("expired reservation = %#v", lapsed.Reservations)
	}

	report := reports.String()
	for _, want := range []string{
		"## Claim State\n\n- #12 Unit 12: `active-pr`, milestone: 1B\n",
		"  - Ordering key: claim comment 1200, created " + created(72*time.Hour) + ".",
		"  - Claim comment 1200 at " + created(72*time.Hour) + " on `feat/twelve`: pr-backed, open PR closing the issue: #412.",
		"  - Open PR closing the issue with no claim comment behind it: #413.",
		"  - Planning reservation comment 1600 at " + created(time.Hour) + ": active.",
		"  - Planning reservation comment 1700 at " + created(48*time.Hour) + ": expired.",
		"- #18 Unit 18: `dormant`, milestone: none, deferral\n",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
}

// assertIncompleteUnitReport checks that a report over incomplete evidence
// says so and calls no list empty.
func assertIncompleteUnitReport(t *testing.T, directory string) UnitSnapshot {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(directory, "unit.md"))
	if err != nil {
		t.Fatal(err)
	}
	report := string(raw)
	if strings.Contains(report, "\nNone.\n") {
		t.Errorf("report over incomplete evidence calls a list empty:\n%s", report)
	}
	if want := "The evidence is incomplete."; !strings.Contains(report, want) {
		t.Errorf("report lacks %q:\n%s", want, report)
	}
	var snapshot UnitSnapshot
	rawJSON, err := os.ReadFile(filepath.Join(directory, "unit.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawJSON, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Complete || len(snapshot.Unknowns) == 0 {
		t.Errorf("snapshot complete=%v unknowns=%#v", snapshot.Complete, snapshot.Unknowns)
	}
	member := snapshot.ClaimState
	heading := fmt.Sprintf("- #%d %s: `UNKNOWN`", member.Number, member.Title)
	if member.State == ClaimStateUnknown && (member.OrderingClaim != nil || !strings.Contains(report, heading)) {
		t.Errorf("UNKNOWN claim state carries an ordering claim or is not marked in the report:\n%s", report)
	}
	return snapshot
}

func incompleteUnitFixture() *forgeFixture {
	fixture := newForgeFixture()
	fixture.issue(10, "", "kind:feature")
	fixture.claim(10, 1000, time.Hour, "feat/ten")
	fixture.pullRequest(400, "feat/unrelated", canonicalRepository)
	return fixture
}

func runIncompleteUnit(t *testing.T, runner *fixtureRunner, wantUnknown, wantState string) {
	t.Helper()
	directory := t.TempDir()
	config := unitConfig(directory, 10)
	config.PageCap = 1
	exit, err := RunUnit(context.Background(), config, runner, fixedClock)
	if err != nil || exit != 2 {
		t.Fatalf("exit=%d error=%v", exit, err)
	}
	snapshot := assertIncompleteUnitReport(t, directory)
	if got := unknownCodes(snapshot); got != wantUnknown {
		t.Errorf("unknowns = %s, want %s", got, wantUnknown)
	}
	if got := snapshot.ClaimState.State; got != wantState {
		t.Errorf("state = %s, want %s", got, wantState)
	}
}

func TestUnitCompleteEvidenceOverTheIncompleteFixtureExitsZero(t *testing.T) {
	directory := t.TempDir()
	exit, err := RunUnit(context.Background(), unitConfig(directory, 10), incompleteUnitFixture().runner(t), fixedClock)
	if err != nil || exit != 0 {
		t.Fatalf("exit=%d error=%v", exit, err)
	}
	if got := collectUnit(t, incompleteUnitFixture(), 10).ClaimState.State; got != ClaimStateActiveLease {
		t.Errorf("state = %s", got)
	}
}

func TestUnitPageCapsKeepPartialEvidenceAndExitTwo(t *testing.T) {
	t.Run("open-issue inventory", func(t *testing.T) {
		runner := incompleteUnitFixture().runner(t)
		setFixturePageInfo(t, runner, "OpenIssues::", []string{"data", "repository", "issues"}, morePages())
		runIncompleteUnit(t, runner, "page-cap-truncation(open issues)", ClaimStateActiveLease)
	})
	t.Run("open-PR list", func(t *testing.T) {
		runner := incompleteUnitFixture().runner(t)
		setFixturePageInfo(t, runner, "OpenPullRequests::", []string{"data", "repository", "pullRequests"}, morePages())
		runIncompleteUnit(t, runner, "page-cap-truncation(open pull requests)", ClaimStateUnknown)
	})
	t.Run("a PR's closing issues", func(t *testing.T) {
		runner := incompleteUnitFixture().runner(t)
		setFixturePageInfo(t, runner, "PullRequestClosingIssues:400:", []string{"data", "repository", "pullRequest", "closingIssuesReferences"}, morePages())
		runIncompleteUnit(t, runner, "page-cap-truncation(pull request #400 linked issues)", ClaimStateUnknown)
	})
	t.Run("the issue's comments", func(t *testing.T) {
		runner := incompleteUnitFixture().runner(t)
		setFixturePageInfo(t, runner, "IssueComments:10:", []string{"data", "repository", "issue", "comments"}, morePages())
		runIncompleteUnit(t, runner, "page-cap-truncation(issue #10 comments)", ClaimStateUnknown)
	})
}

func TestUnitNeverShowsAnUnreadIssueAsUnclaimed(t *testing.T) {
	t.Run("the comment read fails", func(t *testing.T) {
		runner := incompleteUnitFixture().runner(t)
		delete(runner.responses, "IssueComments:10:")
		runIncompleteUnit(t, runner, "read-failure(issue #10 comments)", ClaimStateUnknown)
	})
	t.Run("a malformed marker among the comments", func(t *testing.T) {
		fixture := incompleteUnitFixture()
		fixture.comment(10, 1001, time.Hour, workClaimMarker+"\n\n**Claim:** s, branch `feat/ten`")
		runIncompleteUnit(t, fixture.runner(t), "malformed-marker-comment(comment 1001)", ClaimStateUnknown)
	})
	t.Run("a marker from an untrusted author", func(t *testing.T) {
		fixture := incompleteUnitFixture()
		fixture.claim(10, 1001, time.Hour, "feat/ten")
		fixture.postedBy(10, "NONE")
		runIncompleteUnit(t, fixture.runner(t), "untrusted-marker-author(comment 1001)", ClaimStateUnknown)
	})
	t.Run("the open-PR read fails", func(t *testing.T) {
		runner := incompleteUnitFixture().runner(t)
		delete(runner.responses, "OpenPullRequests::")
		runIncompleteUnit(t, runner, "read-failure(open pull requests)", ClaimStateUnknown)
	})
	t.Run("a closing-issue read fails", func(t *testing.T) {
		runner := incompleteUnitFixture().runner(t)
		delete(runner.responses, "PullRequestClosingIssues:400:")
		runIncompleteUnit(t, runner, "read-failure(pull request #400 linked issues)", ClaimStateUnknown)
	})
	t.Run("retained claims stay beside an UNKNOWN state", func(t *testing.T) {
		runner := incompleteUnitFixture().runner(t)
		delete(runner.responses, "PullRequestClosingIssues:400:")
		snapshot, err := CollectUnit(context.Background(), unitConfig("", 10), runner, fixedClock)
		if err != nil {
			t.Fatal(err)
		}
		member := snapshot.ClaimState
		if member.State != ClaimStateUnknown || member.OrderingClaim != nil || len(member.Claims) != 1 || member.Claims[0].CommentID != 1000 {
			t.Errorf("member = %#v", member)
		}
		if report := RenderUnitReport(snapshot); !strings.Contains(report, "  - Claim state not established; see **UNKNOWN**. Any claim, PR, or reservation below is retained evidence only.\n  - Claim comment 1000") {
			t.Errorf("report = %s", report)
		}
	})
}

func TestUnitTrackersListingTheIssue(t *testing.T) {
	base := func() *forgeFixture {
		fixture := newForgeFixture()
		fixture.issue(10, "1B", "kind:feature")
		fixture.tracker(100, "## Units\n- [ ] #10\n- [ ] #10\n- [x] #11\n\n## Notes\n- [ ] #12")
		fixture.issues[len(fixture.issues)-1]["milestone"] = map[string]any{"title": "1B"}
		fixture.tracker(101, "## Units\n- [x] #10")
		// Listed under Notes only, on another tracker, and on an issue
		// without the tracker label: none lists #10.
		fixture.tracker(102, "## Units\n- [ ] #11\n\n## Notes\n- [ ] #10")
		fixture.issue(103, "", "kind:feature")
		fixture.issues[len(fixture.issues)-1]["body"] = "## Units\n- [ ] #10"
		return fixture
	}
	snapshot := collectUnit(t, base(), 10)
	want := []UnitTracker{{Number: 100, Title: "Unit 100", Milestone: "1B"}, {Number: 101, Title: "Unit 101"}}
	if !snapshot.Complete || !reflect.DeepEqual(snapshot.Trackers, want) {
		t.Errorf("trackers = %#v unknowns = %s", snapshot.Trackers, unknownCodes(snapshot))
	}
	for name, tc := range map[string]struct{ body, unknown string }{
		"no Units section":        {"## Status\nActive\n\n- [ ] #10", "tracker-structure(issue #104)"},
		"an invalid issue number": {"## Units\n- [ ] #10\n- [ ] #0", "malformed-tracker-entry(issue #104)"},
	} {
		t.Run("a tracker with "+name, func(t *testing.T) {
			fixture := base()
			fixture.tracker(104, tc.body)
			directory := t.TempDir()
			exit, err := RunUnit(context.Background(), unitConfig(directory, 10), fixture.runner(t), fixedClock)
			if err != nil || exit != 2 {
				t.Fatalf("exit=%d error=%v", exit, err)
			}
			snapshot := assertIncompleteUnitReport(t, directory)
			if got := unknownCodes(snapshot); got != tc.unknown || len(snapshot.Trackers) != 2 {
				t.Errorf("unknowns = %s trackers = %#v", got, snapshot.Trackers)
			}
		})
	}
	t.Run("no tracker over an unreadable one is not called none", func(t *testing.T) {
		fixture := newForgeFixture()
		fixture.issue(10, "", "kind:feature")
		fixture.tracker(104, "## Status\nActive")
		snapshot := collectUnit(t, fixture, 10)
		if report := RenderUnitReport(snapshot); !strings.Contains(report, "## Open Trackers Listing #10\n\nNone in the retained evidence.\n") {
			t.Errorf("report = %s", report)
		}
	})
}

func TestUnitContractIssueWithTypedDependenciesExitsZero(t *testing.T) {
	fixture := newForgeFixture()
	fixture.issue(10, "1B", "kind:contract")
	fixture.dependencies(10, "- `starts-after` #5", "- Contract assessment, #11 (spine): independent.")
	fixture.issue(11, "1B")
	fixture.claim(11, 1100, time.Hour, "feat/eleven")
	exit, err := RunUnit(context.Background(), unitConfig(t.TempDir(), 10), fixture.runner(t), fixedClock)
	if err != nil || exit != 0 {
		t.Fatalf("exit=%d error=%v", exit, err)
	}

	t.Run("truncated labels leave the classification unknown", func(t *testing.T) {
		for index, want := range []string{"label-truncation(issue #10 labels)", "label-truncation(issue #11 labels)"} {
			fixture := newForgeFixture()
			fixture.issue(10, "", "kind:feature")
			fixture.issue(11, "", "kind:feature")
			fixture.issues[index]["labels"].(map[string]any)["pageInfo"] = morePages()
			if got := unknownCodes(collectUnit(t, fixture, 10)); got != want {
				t.Errorf("unknowns = %s, want %s", got, want)
			}
		}
	})
}

func TestUnitExitCodes(t *testing.T) {
	artifacts := func(t *testing.T, directory string, want bool) {
		t.Helper()
		for _, name := range []string{"unit.json", "unit.md"} {
			_, err := os.Stat(filepath.Join(directory, name))
			if (err == nil) != want {
				t.Errorf("%s present=%v, want %v", name, err == nil, want)
			}
		}
	}
	run := func(t *testing.T, config UnitConfig, runner *fixtureRunner, wantExit int) {
		t.Helper()
		exit, err := RunUnit(context.Background(), config, runner, fixedClock)
		if exit != wantExit || (err != nil) != (wantExit == 1) {
			t.Fatalf("exit=%d error=%v, want exit %d", exit, err, wantExit)
		}
		artifacts(t, config.OutputDir, wantExit != 1)
	}
	typed := func() *forgeFixture {
		fixture := newForgeFixture()
		fixture.issue(10, "", "kind:feature")
		fixture.dependencies(10, "- `starts-after` #5")
		return fixture
	}
	t.Run("0 when every read finished and every line is typed", func(t *testing.T) {
		directory := t.TempDir()
		run(t, unitConfig(directory, 10), typed().runner(t), 0)
		raw, _ := os.ReadFile(filepath.Join(directory, "unit.md"))
		for _, want := range []string{"## UNKNOWN\n\nNone.\n", "## UNKNOWN Relationships\n\nNone.\n", "- `starts-after` #5\n  - `` - `starts-after` #5 ``\n", "- #10 Unit 10: `idle`, milestone: none\n"} {
			if !strings.Contains(string(raw), want) {
				t.Errorf("report lacks %q:\n%s", want, raw)
			}
		}
	})
	t.Run("3 when a line of the issue is an UNKNOWN relationship", func(t *testing.T) {
		fixture := typed()
		fixture.dependencies(10, "- `starts-after` #5", "Refs #6.")
		run(t, unitConfig(t.TempDir(), 10), fixture.runner(t), 3)
	})
	t.Run("0 when the only line that is not typed is on another issue", func(t *testing.T) {
		fixture := typed()
		fixture.issue(11, "", "kind:contract")
		fixture.dependencies(11, "- exclusive-with every other open `kind:contract` unit", "Refs #10.")
		run(t, unitConfig(t.TempDir(), 10), fixture.runner(t), 0)
	})
	t.Run("2 for any other UNKNOWN entry, even beside an UNKNOWN relationship", func(t *testing.T) {
		fixture := typed()
		fixture.dependencies(10, "Refs #6.")
		runner := fixture.runner(t)
		delete(runner.responses, "IssueComments:10:")
		directory := t.TempDir()
		run(t, unitConfig(directory, 10), runner, 2)
		assertIncompleteUnitReport(t, directory)
	})
	t.Run("1 when the open-issue inventory read fails", func(t *testing.T) {
		runner := typed().runner(t)
		delete(runner.responses, "OpenIssues::")
		run(t, unitConfig(t.TempDir(), 10), runner, 1)
	})
	t.Run("1 when the issue is closed or missing", func(t *testing.T) {
		directory := t.TempDir()
		exit, err := RunUnit(context.Background(), unitConfig(directory, 99), typed().runner(t), fixedClock)
		if exit != 1 || err == nil || !strings.Contains(err.Error(), "issue #99 is not an open issue") {
			t.Fatalf("exit=%d error=%v", exit, err)
		}
		artifacts(t, directory, false)
	})
	t.Run("1 when a truncated inventory does not hold the issue", func(t *testing.T) {
		runner := typed().runner(t)
		setFixturePageInfo(t, runner, "OpenIssues::", []string{"data", "repository", "issues"}, morePages())
		config := unitConfig(t.TempDir(), 99)
		config.PageCap = 1
		exit, err := RunUnit(context.Background(), config, runner, fixedClock)
		if exit != 1 || err == nil || !strings.Contains(err.Error(), "stopped at the page cap") {
			t.Fatalf("exit=%d error=%v", exit, err)
		}
		artifacts(t, config.OutputDir, false)
	})
	t.Run("1 when the issue number does not fit the forge's integer", func(t *testing.T) {
		for _, number := range []int{0, -1, MaxGraphQLInt + 1} {
			runner := typed().runner(t)
			run(t, unitConfig(t.TempDir(), number), runner, 1)
			if len(runner.queries) != 0 {
				t.Errorf("issue %d reached the forge", number)
			}
		}
	})
	t.Run("1 when the output directory is missing", func(t *testing.T) {
		exit, err := RunUnit(context.Background(), unitConfig("", 10), typed().runner(t), fixedClock)
		if err == nil || exit != 1 {
			t.Fatalf("exit=%d error=%v", exit, err)
		}
	})
}

func TestUnitModeReadsOnlyQueriesAndOnlyItsIssue(t *testing.T) {
	fixture := incompleteUnitFixture()
	fixture.issue(12, "", "kind:feature")
	fixture.claim(12, 1200, time.Hour, "feat/twelve")
	runner := fixture.runner(t)
	delete(runner.responses, "IssueComments:12:")
	snapshot, err := CollectUnit(context.Background(), unitConfig("", 10), runner, fixedClock)
	if err != nil || !snapshot.Complete {
		t.Fatalf("error=%v unknowns=%s", err, unknownCodes(snapshot))
	}
	if len(runner.queries) != 4 {
		t.Fatalf("queries = %d", len(runner.queries))
	}
	for index, want := range []string{
		"issues(first: $pageSize, after: $cursor, states: OPEN, orderBy",
		"query OpenPullRequests", "query PullRequestClosingIssues", "query IssueComments",
	} {
		if !strings.Contains(runner.queries[index], want) {
			t.Errorf("query %d lacks %q: %s", index, want, runner.queries[index])
		}
	}
}

func TestUnitReportQuotesIssueTextAndStatesNoVerdict(t *testing.T) {
	fixture := newForgeFixture()
	fixture.issue(10, "", "kind:feature")
	fixture.dependencies(10,
		"- `starts-after` #5",
		"- see ``` and `` here, startable and clear to claim",
		"## not a heading in the report",
	)
	report := RenderUnitReport(collectUnit(t, fixture, 10))
	for _, want := range []string{
		"  - ```` - see ``` and `` here, startable and clear to claim ````\n",
		"- **UNKNOWN relationship** on #10: " + reasonUntyped + ".\n",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
	// The report's own words never decide; an issue's quoted text may say
	// anything, so it is cut before the check.
	var own []string
	for _, line := range strings.Split(report, "\n") {
		if !strings.HasPrefix(line, "  - `") {
			own = append(own, strings.ToLower(line))
		}
	}
	for _, forbidden := range []string{"startable", "may claim", "may start", "clear", "safe to", "no active claim", "unclaimed"} {
		if strings.Contains(strings.Join(own, "\n"), forbidden) {
			t.Errorf("report states a verdict (%q):\n%s", forbidden, report)
		}
	}
}

func TestUnitReportsADaemonClaim(t *testing.T) {
	fixture := newForgeFixture()
	fixture.issue(10, "Wave 8")
	fixture.claim(10, 1000, 2*time.Hour, "feat/ten")
	fixture.daemonClaim(10, 1001, 3*leaseDuration, "abc")
	snapshot := collectUnit(t, fixture, 10)
	if !snapshot.Complete {
		t.Fatalf("unknowns = %s", unknownCodes(snapshot))
	}
	member := snapshot.ClaimState
	if member.State != ClaimStateActiveDaemon || member.OrderingClaim == nil || member.OrderingClaim.CommentID != 1001 {
		t.Fatalf("member = %#v", member)
	}
}

func TestUnitClosedByAnOutsidersPullRequestIsUnknown(t *testing.T) {
	fixture := newForgeFixture()
	fixture.issue(10, "Wave 8")
	fixture.pullRequest(400, "feat/ten", canonicalRepository, 10)
	fixture.openedBy("NONE", map[string]any{"__typename": "User", "login": "someone"})
	snapshot := collectUnit(t, fixture, 10)
	if got := unknownCodes(snapshot); got != "untrusted-pr-author(pull request #400)" {
		t.Fatalf("unknowns = %s", got)
	}
	if member := snapshot.ClaimState; member.State != ClaimStateUnknown || len(member.LegacyPullRequests) != 0 {
		t.Fatalf("member = %#v", member)
	}
}
