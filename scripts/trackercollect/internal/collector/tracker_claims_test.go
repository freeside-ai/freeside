package collector

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// claimsTracker is a tracker body on the shared format: the diagram's class
// lines are the only fence the command reads.
func claimsTracker(classLines string, units ...int) string {
	var body strings.Builder
	body.WriteString("## Status\n\n```mermaid\nflowchart LR\n")
	for _, unit := range units {
		fmt.Fprintf(&body, "    i%d[\"#%d Unit %d\"]\n", unit, unit, unit)
	}
	body.WriteString(classLines)
	body.WriteString("```\n\n- **Startable now:** none.\n\n## Units\n\n")
	for _, unit := range units {
		fmt.Fprintf(&body, "- [ ] #%d\n", unit)
	}
	return body.String()
}

func runClaims(t *testing.T, fixture *contractFixture, wantExit int) ClaimsSnapshot {
	t.Helper()
	return runClaimsWith(t, fixture.runner(t), wantExit)
}

func runClaimsWith(t *testing.T, runner *fixtureRunner, wantExit int) ClaimsSnapshot {
	t.Helper()
	directory := t.TempDir()
	config := ClaimsConfig{
		Repository:   Repository{Host: "github.com", Owner: "freeside-ai", Name: "freeside"},
		OutputDir:    directory,
		AppAccountID: testAppAccountID,
	}
	exit, err := RunClaims(context.Background(), config, runner, fixedClock)
	if exit != wantExit || (err != nil) != (wantExit == 1) {
		t.Fatalf("exit=%d error=%v, want exit %d", exit, err, wantExit)
	}
	if wantExit == 1 {
		return ClaimsSnapshot{}
	}
	snapshot, err := CollectClaims(context.Background(), config, runner, fixedClock)
	if err != nil {
		t.Fatal(err)
	}
	report, err := os.ReadFile(filepath.Join(directory, "claims.md"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory, "claims.json")); err != nil {
		t.Fatal(err)
	}
	if !snapshot.Complete && !strings.Contains(string(report), "No finding count or verdict") {
		t.Errorf("report over incomplete evidence states a verdict:\n%s", report)
	}
	return snapshot
}

// claimsResults renders every finding as code#unit and every UNKNOWN entry
// as code(subject), in report order.
func claimsResults(snapshot ClaimsSnapshot) string {
	var parts []string
	for _, tracker := range snapshot.Trackers {
		for _, finding := range tracker.Findings {
			parts = append(parts, fmt.Sprintf("%s#%d", finding.Code, finding.Unit))
		}
	}
	for _, unknown := range snapshot.Unknowns {
		parts = append(parts, fmt.Sprintf("%s(%s)", unknown.Code, unknown.Subject))
	}
	return strings.Join(parts, ",")
}

func TestClaimsFencedButClaimed(t *testing.T) {
	// #10 is fenced and claimed, #12 is fenced with no claim, and #11 is
	// claimed with no fence. The merged-node form and an Owner-run entry
	// are read like any other.
	fixture := newContractFixture()
	body := strings.Replace(claimsTracker("    class i10,i12 fenced\n", 10, 11, 12), `i10["#10 Unit 10"]`, `i10[["#10 Unit 10"]]`, 1)
	body = strings.Replace(body, "- [ ] #11\n", "### Owner-run\n\n- [ ] #11\n", 1)
	fixture.tracker(100, body)
	fixture.issue(10, "Wave 8")
	fixture.claim(10, 1000, time.Hour, "feat/ten")
	fixture.issue(11, "")
	fixture.claim(11, 1100, time.Hour, "feat/eleven")
	fixture.issue(12, "Wave 8")
	snapshot := runClaims(t, fixture, 3)
	if got := claimsResults(snapshot); got != FindingFencedButClaimed+"#10" {
		t.Fatalf("results = %s", got)
	}
	tracker := snapshot.Trackers[0]
	if fmt.Sprint(tracker.Units, tracker.Fenced) != "[10 11 12] [10 12]" {
		t.Fatalf("units=%v fenced=%v", tracker.Units, tracker.Fenced)
	}
	if claims := tracker.Findings[0].Claims; len(claims) != 1 || claims[0].CommentID != 1000 {
		t.Fatalf("claims = %#v", claims)
	}
}

func TestClaimsStaleClaim(t *testing.T) {
	// #10's only claim expired with no PR. #11's expired claim is behind a
	// live one, so the unit is occupied and the old claim is noise.
	fixture := newContractFixture()
	fixture.tracker(100, claimsTracker("", 10, 11))
	fixture.issue(10, "Wave 8")
	fixture.claim(10, 1000, leaseDuration+time.Hour, "feat/ten")
	fixture.issue(11, "Wave 8")
	fixture.claim(11, 1100, 3*leaseDuration, "feat/eleven")
	fixture.claim(11, 1101, time.Hour, "feat/eleven-again")
	snapshot := runClaims(t, fixture, 3)
	if got := claimsResults(snapshot); got != FindingStaleClaim+"#10" {
		t.Fatalf("results = %s", got)
	}
	created := fixedClock().Add(-leaseDuration - time.Hour).Format(time.RFC3339)
	want := fmt.Sprintf("claim comment 1000 on `feat/ten`, created %s", created)
	if detail := snapshot.Trackers[0].Findings[0].Detail; !strings.Contains(detail, want) {
		t.Fatalf("detail = %q, want it to name %q", detail, want)
	}
}

func TestClaimsUnreadableCommentsAreUnknown(t *testing.T) {
	// With its comments read, #10 is fenced-but-claimed. Unread, it is
	// UNKNOWN and no finding, while #11 on the same tracker still reports.
	fixture := newContractFixture()
	fixture.tracker(100, claimsTracker("    class i10 fenced\n", 10, 11))
	fixture.issue(10, "Wave 8")
	fixture.claim(10, 1000, time.Hour, "feat/ten")
	fixture.issue(11, "Wave 8")
	fixture.claim(11, 1100, leaseDuration+time.Hour, "feat/eleven")
	runner := fixture.runner(t)
	delete(runner.responses, "IssueComments:10:")
	snapshot := runClaimsWith(t, runner, 2)
	if got := claimsResults(snapshot); got != FindingStaleClaim+"#11,read-failure(issue #10 comments)" {
		t.Fatalf("results = %s", got)
	}
}

func TestClaimsUnreadableTrackerIsUnknown(t *testing.T) {
	// Each body could hide a fence or a unit from this tool, so the whole
	// tracker reports nothing; another tracker still does.
	bodies := map[string]string{
		"class line that does not parse": claimsTracker("    class i10 fenced extra\n", 10),
		"unit fenced inline with no node line": strings.Replace(claimsTracker("", 10),
			`i10["#10 Unit 10"]`, `i10["#10 Unit 10"]:::fenced`, 1),
		"unit line the parser can't read": strings.Replace(claimsTracker("", 10), "- [ ] #10", "* [ ] #10", 1),
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			fixture := newContractFixture()
			fixture.tracker(100, body)
			fixture.tracker(101, claimsTracker("", 11))
			fixture.issue(10, "Wave 8")
			fixture.claim(10, 1000, leaseDuration+time.Hour, "feat/ten")
			fixture.issue(11, "Wave 8")
			fixture.claim(11, 1100, leaseDuration+time.Hour, "feat/eleven")
			snapshot := runClaims(t, fixture, 2)
			if got := claimsResults(snapshot); got != FindingStaleClaim+"#11,"+trackerStructureCode+"(issue #100)" {
				t.Fatalf("results = %s", got)
			}
			if len(snapshot.Trackers) != 1 || snapshot.Trackers[0].Number != 101 {
				t.Fatalf("trackers = %#v", snapshot.Trackers)
			}
		})
	}
}

func TestClaimsExitCodes(t *testing.T) {
	t.Run("0 with no findings and no unknowns", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.tracker(100, claimsTracker("    class i11 fenced\n", 10, 11))
		fixture.issue(10, "Wave 8")
		fixture.claim(10, 1000, time.Hour, "feat/ten")
		fixture.issue(11, "Wave 8")
		if got := claimsResults(runClaims(t, fixture, 0)); got != "" {
			t.Fatalf("results = %s", got)
		}
	})
	t.Run("2 for a listed unit missing from a truncated inventory", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.tracker(100, claimsTracker("", 10))
		runner := fixture.runner(t)
		setFixturePageInfo(t, runner, "OpenIssues::", []string{"data", "repository", "issues"}, morePages())
		config := ClaimsConfig{Repository: Repository{Host: "github.com", Owner: "freeside-ai", Name: "freeside"}, OutputDir: t.TempDir(), PageCap: 1}
		exit, err := RunClaims(context.Background(), config, runner, fixedClock)
		if err != nil || exit != 2 {
			t.Fatalf("exit=%d error=%v", exit, err)
		}
		snapshot, _ := CollectClaims(context.Background(), config, runner, fixedClock)
		if got := claimsResults(snapshot); got != "page-cap-truncation(open issues),unit-not-in-inventory(issue #10)" {
			t.Fatalf("results = %s", got)
		}
	})
	t.Run("1 when the open-issue inventory can't be read", func(t *testing.T) {
		runner := newContractFixture().runner(t)
		delete(runner.responses, "OpenIssues::")
		runClaimsWith(t, runner, 1)
	})
}

func TestClaimsDaemonClaimIsAnActiveClaim(t *testing.T) {
	// #10 is fenced and holds only a daemon claim. #11's expired claim sits
	// beside a daemon claim, so the unit is occupied and the old claim is
	// noise.
	fixture := newContractFixture()
	fixture.tracker(100, claimsTracker("    class i10 fenced\n", 10, 11))
	fixture.issue(10, "Wave 8")
	fixture.daemonClaim(10, 1000, 3*leaseDuration, "ten")
	fixture.issue(11, "Wave 8")
	fixture.claim(11, 1100, 3*leaseDuration, "feat/eleven")
	fixture.daemonClaim(11, 1101, 2*leaseDuration, "eleven")
	snapshot := runClaims(t, fixture, 3)
	if got := claimsResults(snapshot); got != FindingFencedButClaimed+"#10" {
		t.Fatalf("results = %s", got)
	}
	if claims := snapshot.Trackers[0].Findings[0].Claims; len(claims) != 1 || claims[0].CommentID != 1000 || claims[0].Status != ClaimDaemon {
		t.Fatalf("claims = %#v", claims)
	}
}
