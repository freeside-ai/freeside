package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type contractFixture struct {
	issues   []map[string]any
	prs      []map[string]any
	closing  map[int][]map[string]any
	comments map[int][]map[string]any
}

func newContractFixture() *contractFixture {
	return &contractFixture{closing: map[int][]map[string]any{}, comments: map[int][]map[string]any{}}
}

func lastPage() map[string]any { return map[string]any{"hasNextPage": false, "endCursor": nil} }

func morePages() map[string]any { return map[string]any{"hasNextPage": true, "endCursor": "next"} }

func fixtureIssueNode(number int, body string) map[string]any {
	return map[string]any{
		"id": fmt.Sprintf("I_%d", number), "databaseId": number, "number": number,
		"title": fmt.Sprintf("Unit %d", number), "state": "OPEN",
		"updatedAt": "2026-08-25T09:00:00Z", "body": body,
	}
}

func (f *contractFixture) issue(number int, milestone string, labels ...string) {
	nodes := make([]any, 0, len(labels))
	for _, label := range labels {
		nodes = append(nodes, map[string]any{"name": label})
	}
	node := fixtureIssueNode(number, "### Dependencies\nnone")
	node["labels"] = map[string]any{"nodes": nodes, "pageInfo": lastPage()}
	node["milestone"] = nil
	if milestone != "" {
		node["milestone"] = map[string]any{"title": milestone}
	}
	f.issues = append(f.issues, node)
}

func (f *contractFixture) tracker(number int, body string) {
	f.issue(number, "", trackerLabel)
	f.issues[len(f.issues)-1]["body"] = body
}

func (f *contractFixture) pullRequest(number int, branch, repository string, closes ...int) {
	f.prs = append(f.prs, map[string]any{
		"id": fmt.Sprintf("PR_%d", number), "databaseId": number, "number": number,
		"title": fmt.Sprintf("PR %d", number), "state": "OPEN", "merged": false,
		"updatedAt": "2026-08-25T09:00:00Z", "headRefName": branch, "baseRefName": "main",
		"isDraft": false, "body": "", "headRepository": map[string]any{"nameWithOwner": repository},
		"authorAssociation": "MEMBER", "author": map[string]any{"__typename": "User", "login": "member"},
	})
	f.closing[number] = []map[string]any{}
	for _, issue := range closes {
		f.closing[number] = append(f.closing[number], fixtureIssueNode(issue, ""))
	}
}

func (f *contractFixture) comment(issue int, id int64, age time.Duration, body string) {
	created := fixedClock().Add(-age).Format(time.RFC3339)
	f.comments[issue] = append(f.comments[issue], map[string]any{
		"id": fmt.Sprintf("IC_%d", id), "databaseId": id, "body": body,
		"createdAt": created, "updatedAt": created, "authorAssociation": "MEMBER",
		"author": map[string]any{"__typename": "User", "login": "member"},
	})
}

const testAppAccountID int64 = 4242

func botAuthor(id int64) map[string]any {
	return map[string]any{"__typename": "Bot", "login": "freeside-test", "databaseId": id}
}

func (f *contractFixture) postedByBot(issue int, id int64) {
	latest := f.comments[issue][len(f.comments[issue])-1]
	latest["authorAssociation"] = "CONTRIBUTOR"
	latest["author"] = botAuthor(id)
}

func (f *contractFixture) daemonClaim(issue int, id int64, age time.Duration, task string) {
	f.comment(issue, id, age, workClaimMarker+"\n\n**Claim:** freeside-task-"+task+"\n**Expires:** none")
	f.postedByBot(issue, testAppAccountID)
}

func (f *contractFixture) openedBy(association string, author map[string]any) {
	latest := f.prs[len(f.prs)-1]
	latest["authorAssociation"] = association
	latest["author"] = author
}

// postedBy sets the author association of the issue's latest comment.
func (f *contractFixture) postedBy(issue int, association string) {
	f.comments[issue][len(f.comments[issue])-1]["authorAssociation"] = association
}

func (f *contractFixture) claim(issue int, id int64, age time.Duration, branch string) {
	posted := fixedClock().Add(-age)
	expires := posted.Add(leaseDuration)
	if rounded := expires.Truncate(time.Minute); rounded.Before(expires) {
		expires = rounded.Add(time.Minute)
	}
	f.claimExpiring(issue, id, age, branch, expires.Format(workClaimExpiryLayout))
}

func (f *contractFixture) claimExpiring(issue int, id int64, age time.Duration, branch, expires string) {
	f.comment(issue, id, age, fmt.Sprintf("%s\n\n**Claim:** test session, branch `%s`\n**Expires:** %s", workClaimMarker, branch, expires))
}

func (f *contractFixture) reservation(issue int, id int64, age time.Duration) {
	f.comment(issue, id, age, fmt.Sprintf("%s\nPlan: #%d", reservationMarker, issue))
}

func (f *contractFixture) runner(t *testing.T) *fixtureRunner {
	t.Helper()
	responses := map[string]json.RawMessage{}
	put := func(key string, value any) {
		raw, err := json.Marshal(map[string]any{"data": map[string]any{"repository": value}})
		if err != nil {
			t.Fatal(err)
		}
		responses[key] = raw
	}
	nodes := func(items []map[string]any) []any {
		result := make([]any, 0, len(items))
		for _, item := range items {
			result = append(result, item)
		}
		return result
	}
	put("OpenIssues::", map[string]any{"issues": map[string]any{"nodes": nodes(f.issues), "pageInfo": lastPage()}})
	put("OpenPullRequests::", map[string]any{"pullRequests": map[string]any{"nodes": nodes(f.prs), "pageInfo": lastPage()}})
	for _, pr := range f.prs {
		number := pr["number"].(int)
		put(fmt.Sprintf("PullRequestClosingIssues:%d:", number), map[string]any{"pullRequest": map[string]any{
			"id": pr["id"], "databaseId": number, "number": number, "updatedAt": pr["updatedAt"],
			"closingIssuesReferences": map[string]any{"nodes": nodes(f.closing[number]), "pageInfo": lastPage()},
		}})
	}
	for _, issue := range f.issues {
		number := issue["number"].(int)
		put(fmt.Sprintf("IssueComments:%d:", number), map[string]any{"issue": map[string]any{
			"id": issue["id"], "databaseId": number, "number": number, "updatedAt": issue["updatedAt"],
			"comments": map[string]any{"nodes": nodes(f.comments[number]), "pageInfo": lastPage()},
		}})
	}
	return &fixtureRunner{responses: responses}
}

const canonicalRepository = "freeside-ai/freeside"

func claimStateOf(t *testing.T, fixture *contractFixture, issue int) UnitMember {
	t.Helper()
	snapshot := collectUnit(t, fixture, issue)
	if !snapshot.Complete {
		t.Fatalf("unknowns = %#v", snapshot.Unknowns)
	}
	return snapshot.ClaimState
}

func TestContractActiveLease(t *testing.T) {
	fixture := newContractFixture()
	fixture.issue(10, "Wave 8")
	fixture.claim(10, 1000, 48*time.Hour-time.Second, "feat/ten")

	unit := claimStateOf(t, fixture, 10)
	if unit.State != ContractActiveLease || unit.OrderingClaim == nil || unit.OrderingClaim.CommentID != 1000 || unit.Claims[0].Status != ClaimLive {
		t.Fatalf("unit = %#v", unit)
	}
}

func TestContractExpiredLease(t *testing.T) {
	fixture := newContractFixture()
	fixture.issue(10, "Wave 8")
	fixture.claim(10, 1000, 48*time.Hour, "feat/ten")
	// An open PR from the claimed branch that lacks the close keyword is
	// named and keeps no lease alive.
	fixture.pullRequest(400, "feat/ten", canonicalRepository)

	unit := claimStateOf(t, fixture, 10)
	if unit.State != ContractExpired || unit.OrderingClaim != nil || unit.Claims[0].Status != ClaimExpired {
		t.Fatalf("unit = %#v", unit)
	}
	if len(unit.Claims[0].OtherPullRequests) != 1 || unit.Claims[0].OtherPullRequests[0] != 400 || len(unit.Claims[0].ClosingPullRequests) != 0 {
		t.Fatalf("claim = %#v", unit.Claims[0])
	}
	if report := RenderUnitReport(collectUnit(t, fixture, 10)); !strings.Contains(report, "open PR from the branch without the close keyword: #400") {
		t.Fatalf("report does not name the unlinked PR: %s", report)
	}
}

func TestContractPullRequestBackedClaim(t *testing.T) {
	fixture := newContractFixture()
	fixture.issue(10, "Wave 8")
	// The later claim is PR-backed; the earlier one expired. The backed
	// claim's own created_at and comment ID stay the ordering key.
	fixture.claim(10, 900, 40*24*time.Hour, "feat/abandoned")
	fixture.claim(10, 1000, 30*24*time.Hour, "feat/ten")
	fixture.pullRequest(400, "feat/ten", "FREESIDE-AI/FREESIDE", 10)

	unit := claimStateOf(t, fixture, 10)
	if unit.State != ContractActivePR || unit.OrderingClaim == nil {
		t.Fatalf("unit = %#v", unit)
	}
	wantCreated := fixedClock().Add(-30 * 24 * time.Hour).Format(time.RFC3339)
	if unit.OrderingClaim.CommentID != 1000 || unit.OrderingClaim.CreatedAt != wantCreated || unit.OrderingClaim.ClosingPullRequests[0] != 400 {
		t.Fatalf("ordering claim = %#v", unit.OrderingClaim)
	}
	if len(unit.LegacyPullRequests) != 0 {
		t.Fatalf("unit = %#v", unit)
	}

	t.Run("a fork PR from the same branch name does not back the claim", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.claim(10, 1000, 30*24*time.Hour, "feat/ten")
		fixture.pullRequest(400, "feat/ten", "someone/freeside", 10)
		unit := claimStateOf(t, fixture, 10)
		// The fork PR still closes the issue, so the unit is active, but
		// through no claim comment: the claim itself has expired.
		if unit.State != ContractActivePRLegacy || unit.OrderingClaim != nil || unit.Claims[0].Status != ClaimExpired || len(unit.Claims[0].ClosingPullRequests) != 0 {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("a stacked PR is read by the close keyword in its body", func(t *testing.T) {
		// The forge lists no closing issue for a PR based on another branch.
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.claim(10, 1000, 30*24*time.Hour, "feat/ten")
		fixture.pullRequest(400, "feat/ten", canonicalRepository)
		fixture.prs[0]["baseRefName"] = "feat/base"
		fixture.prs[0]["body"] = "## Why\r\n\r\nCloses #10\r\n"
		fixture.issue(11, "Wave 8")
		fixture.claim(11, 1100, 30*24*time.Hour, "feat/eleven")
		fixture.pullRequest(401, "feat/eleven", canonicalRepository)
		fixture.prs[1]["body"] = "Refs #11. Closes other/repo#11.\n```\nCloses #11\n```"
		if unit := claimStateOf(t, fixture, 10); unit.State != ContractActivePR || unit.Claims[0].ClosingPullRequests[0] != 400 {
			t.Fatalf("unit = %#v", unit)
		}
		if unit := claimStateOf(t, fixture, 11); unit.State != ContractExpired || unit.Claims[0].OtherPullRequests[0] != 401 {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("a close keyword quoted in a code span closes nothing", func(t *testing.T) {
		state := func(body string) string {
			t.Helper()
			fixture := newContractFixture()
			fixture.issue(10, "Wave 8")
			fixture.claim(10, 1000, 30*24*time.Hour, "feat/ten")
			fixture.pullRequest(400, "feat/ten", canonicalRepository)
			fixture.prs[0]["baseRefName"] = "feat/base"
			fixture.prs[0]["body"] = body
			return claimStateOf(t, fixture, 10).State
		}
		for _, body := range []string{
			"Refs #10. Write `Closes #10` to close it.",
			"Refs #10. Write ``Closes #10`` to close it.",
			"Use `x` or `Fixes #10`, never both.",
		} {
			if got := state(body); got != ContractExpired {
				t.Errorf("body %q: state = %s, want %s", body, got, ContractExpired)
			}
		}
		for _, body := range []string{
			"See `main.go`. Closes #10, as `Refs` would not.",
			// A stray backtick on another line opens no span.
			"A stray ` here.\nCloses #10\nAnother ` there.",
			// Runs of different lengths don't pair.
			"A `` run. Closes #10 ` here.",
			// An escaped backtick is a literal one.
			"\\`Closes #10\\`",
		} {
			if got := state(body); got != ContractActivePR {
				t.Errorf("body %q: state = %s, want %s", body, got, ContractActivePR)
			}
		}
	})
	t.Run("an earlier live claim keeps the ordering key", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.claim(10, 900, 2*time.Hour, "feat/first")
		fixture.claim(10, 1000, time.Hour, "feat/ten")
		fixture.pullRequest(400, "feat/ten", canonicalRepository, 10)
		unit := claimStateOf(t, fixture, 10)
		if unit.State != ContractActivePR || unit.OrderingClaim == nil || unit.OrderingClaim.CommentID != 900 {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("posting time orders claims before comment ID", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.claim(10, 1000, 2*time.Hour, "feat/second")
		fixture.claim(10, 1001, 3*time.Hour, "feat/first")
		unit := claimStateOf(t, fixture, 10)
		if unit.OrderingClaim == nil || unit.OrderingClaim.CommentID != 1001 {
			t.Fatalf("unit = %#v", unit)
		}
	})
}

func TestContractPlanningReservation(t *testing.T) {
	fixture := newContractFixture()
	fixture.issue(10, "Wave 8")
	fixture.reservation(10, 1000, 48*time.Hour-time.Second)
	fixture.issue(11, "Wave 8")
	fixture.reservation(11, 1100, 48*time.Hour)

	if unit := claimStateOf(t, fixture, 10); unit.State != ContractReserved || !unit.Reservations[0].Active {
		t.Fatalf("unit = %#v", unit)
	}
	if unit := claimStateOf(t, fixture, 11); unit.State != ContractIdle || unit.Reservations[0].Active {
		t.Fatalf("unit = %#v", unit)
	}
}

func TestContractLegacyPullRequestClaim(t *testing.T) {
	fixture := newContractFixture()
	fixture.issue(10, "Wave 8")
	fixture.pullRequest(400, "feat/legacy", canonicalRepository, 10)

	unit := claimStateOf(t, fixture, 10)
	if unit.State != ContractActivePRLegacy || len(unit.Claims) != 0 || unit.OrderingClaim != nil || unit.LegacyPullRequests[0] != 400 {
		t.Fatalf("unit = %#v", unit)
	}
}

func TestContractLegacyPullRequestBesideAnExpiredClaim(t *testing.T) {
	fixture := newContractFixture()
	fixture.issue(10, "Wave 8")
	fixture.claim(10, 1000, 72*time.Hour, "feat/abandoned")
	fixture.pullRequest(400, "feat/successor", canonicalRepository, 10)
	unit := claimStateOf(t, fixture, 10)
	if unit.State != ContractActivePRLegacy || unit.Claims[0].Status != ClaimExpired || unit.LegacyPullRequests[0] != 400 {
		t.Fatalf("unit = %#v", unit)
	}
}

func TestContractClosingIssueInAnotherRepositoryIsNotThisUnit(t *testing.T) {
	fixture := newContractFixture()
	fixture.issue(10, "Wave 8")
	fixture.pullRequest(400, "feat/elsewhere", canonicalRepository)
	foreign := fixtureIssueNode(10, "")
	foreign["id"] = "I_other_repository_10"
	fixture.closing[400] = []map[string]any{foreign}
	if unit := claimStateOf(t, fixture, 10); unit.State != ContractIdle || len(unit.LegacyPullRequests) != 0 {
		t.Fatalf("unit = %#v", unit)
	}
}

func TestContractDeferralHandling(t *testing.T) {
	fixture := newContractFixture()
	fixture.issue(10, "", deferralLabel)
	fixture.claim(10, 1000, 72*time.Hour, "feat/old")
	fixture.issue(11, "Wave 8", deferralLabel)
	fixture.issue(12, "", deferralLabel)
	fixture.claim(12, 1200, time.Hour, "feat/twelve")
	fixture.issue(13, "", deferralLabel)
	fixture.reservation(13, 1300, time.Hour)
	fixture.issue(14, "")

	want := map[int]string{
		10: ContractDormant,     // unmilestoned, only an expired claim
		11: ContractIdle,        // milestoned: treated like any unit
		12: ContractActiveLease, // actively claimed: treated like any unit
		13: ContractReserved,
		14: ContractIdle, // unmilestoned but not a deferral
	}
	for number, state := range want {
		if unit := claimStateOf(t, fixture, number); unit.State != state {
			t.Errorf("#%d state = %s, want %s", number, unit.State, state)
		}
	}
}

func setFixturePageInfo(t *testing.T, runner *fixtureRunner, key string, path []string, pageInfo map[string]any) {
	t.Helper()
	var response map[string]any
	if err := json.Unmarshal(runner.responses[key], &response); err != nil {
		t.Fatal(err)
	}
	current := response
	for _, part := range path {
		current = current[part].(map[string]any)
	}
	current["pageInfo"] = pageInfo
	runner.responses[key], _ = json.Marshal(response)
}

func TestContractMarkerFromOutsideTheTrustBoundaryIsAmbiguous(t *testing.T) {
	claimed := func(association string) *contractFixture {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.claim(10, 1000, time.Hour, "feat/ten")
		fixture.postedBy(10, association)
		return fixture
	}

	for _, association := range []string{"OWNER", "MEMBER", "COLLABORATOR"} {
		t.Run("a claim by "+association+" counts", func(t *testing.T) {
			if unit := runUnitWith(t, unitConfig("", 10), claimed(association), 0).ClaimState; unit.State != ContractActiveLease {
				t.Fatalf("unit = %#v", unit)
			}
		})
	}
	// UNLISTED stands for an association this tool does not know.
	for _, association := range []string{"CONTRIBUTOR", "UNLISTED"} {
		t.Run("a claim by "+association+" is not counted", func(t *testing.T) {
			snapshot := runUnitWith(t, unitConfig("", 10), claimed(association), 2)
			onlyAmbiguity(t, snapshot.Unknowns, "untrusted-marker-author", "comment 1000", "claim marker on issue #10 has author association "+association+",")
			if unit := snapshot.ClaimState; unit.State != MemberUnknown || len(unit.Claims) != 0 {
				t.Fatalf("unit = %#v", unit)
			}
		})
	}
	t.Run("an outsider's reservation is not counted", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.reservation(10, 1000, time.Hour)
		if unit := runUnitWith(t, unitConfig("", 10), fixture, 0).ClaimState; unit.State != ContractReserved {
			t.Fatalf("collaborator reservation: unit = %#v", unit)
		}
		fixture.postedBy(10, "NONE")
		snapshot := runUnitWith(t, unitConfig("", 10), fixture, 2)
		onlyAmbiguity(t, snapshot.Unknowns, "untrusted-marker-author", "comment 1000", "planning-reservation marker on issue #10 has author association NONE,")
		if unit := snapshot.ClaimState; unit.State != MemberUnknown || len(unit.Reservations) != 0 {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("a comment without a marker is not judged", func(t *testing.T) {
		fixture := claimed("MEMBER")
		fixture.comment(10, 1001, time.Hour, "Is this unit still in progress?")
		fixture.postedBy(10, "NONE")
		runUnitWith(t, unitConfig("", 10), fixture, 0)
	})
}

func TestContractScopeCollisionsAreNotThisReportsAmbiguity(t *testing.T) {
	fixture := newContractFixture()
	fixture.issue(10, "Wave 8")
	fixture.pullRequest(400, "feat/unrelated", canonicalRepository)
	fixture.prs[0]["body"] = "Scope: docs/\nScope: scripts/"
	claimStateOf(t, fixture, 10)
}

func runUnitWith(t *testing.T, config UnitConfig, fixture *contractFixture, wantExit int) UnitSnapshot {
	t.Helper()
	config.OutputDir = t.TempDir()
	exit, err := RunUnit(context.Background(), config, fixture.runner(t), fixedClock)
	if err != nil || exit != wantExit {
		t.Fatalf("exit=%d error=%v, want exit %d", exit, err, wantExit)
	}
	raw, err := os.ReadFile(filepath.Join(config.OutputDir, "unit.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot UnitSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func onlyAmbiguity(t *testing.T, ambiguities []Ambiguity, code, subject, detail string) {
	t.Helper()
	if len(ambiguities) != 1 || ambiguities[0].Code != code || ambiguities[0].Subject != subject || !strings.HasPrefix(ambiguities[0].Detail, detail) {
		t.Fatalf("ambiguities = %#v, want one %s on %s starting %q", ambiguities, code, subject, detail)
	}
}

func TestContractFreesideAppMarkerCountsOnlyAsADaemonClaim(t *testing.T) {
	notDaemon := "is a Freeside App marker that is not a daemon claim"
	t.Run("the App's daemon claim counts", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.daemonClaim(10, 1000, time.Hour, "abc")
		snapshot := runUnitWith(t, unitConfig("", 10), fixture, 0)
		unit := snapshot.ClaimState
		if unit.State != ContractActiveDaemon || unit.Claims[0].Status != ClaimDaemon || unit.Claims[0].Branch != "freeside-task-abc" || unit.OrderingClaim == nil || unit.OrderingClaim.CommentID != 1000 {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("the App's reservation is not counted", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.reservation(10, 1000, time.Hour)
		fixture.postedByBot(10, testAppAccountID)
		snapshot := runUnitWith(t, unitConfig("", 10), fixture, 2)
		onlyAmbiguity(t, snapshot.Unknowns, "untrusted-marker-author", "comment 1000", "planning-reservation marker on issue #10 "+notDaemon)
		if unit := snapshot.ClaimState; unit.State != MemberUnknown || len(unit.Reservations) != 0 {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("the App's claim naming a branch is not counted", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.claim(10, 1000, time.Hour, "feat/ten")
		fixture.postedByBot(10, testAppAccountID)
		snapshot := runUnitWith(t, unitConfig("", 10), fixture, 2)
		onlyAmbiguity(t, snapshot.Unknowns, "untrusted-marker-author", "comment 1000", "claim marker on issue #10 "+notDaemon)
		if unit := snapshot.ClaimState; unit.State != MemberUnknown || len(unit.Claims) != 0 {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("the App's claim needs the daemon form even under a trusted association", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.claim(10, 1000, time.Hour, "feat/ten")
		fixture.postedByBot(10, testAppAccountID)
		fixture.postedBy(10, "MEMBER")
		snapshot := runUnitWith(t, unitConfig("", 10), fixture, 2)
		onlyAmbiguity(t, snapshot.Unknowns, "untrusted-marker-author", "comment 1000", "claim marker on issue #10 "+notDaemon)
	})
	t.Run("another bot's daemon-form claim is not counted", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.daemonClaim(10, 1000, time.Hour, "abc")
		fixture.postedByBot(10, testAppAccountID+1)
		snapshot := runUnitWith(t, unitConfig("", 10), fixture, 2)
		onlyAmbiguity(t, snapshot.Unknowns, "untrusted-marker-author", "comment 1000", "claim marker on issue #10 has author association CONTRIBUTOR,")
		if unit := snapshot.ClaimState; unit.State != MemberUnknown {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("App account ID 0 trusts no App", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.daemonClaim(10, 1000, time.Hour, "abc")
		config := unitConfig("", 10)
		config.AppAccountID = 0
		snapshot := runUnitWith(t, config, fixture, 2)
		onlyAmbiguity(t, snapshot.Unknowns, "untrusted-marker-author", "comment 1000", "claim marker on issue #10 has author association CONTRIBUTOR,")
		if unit := snapshot.ClaimState; unit.State != MemberUnknown {
			t.Fatalf("unit = %#v", unit)
		}
	})
}

func TestContractDaemonClaim(t *testing.T) {
	t.Run("it has no expiry", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.daemonClaim(10, 1000, 30*leaseDuration, "abc")
		if unit := claimStateOf(t, fixture, 10); unit.State != ContractActiveDaemon || unit.Claims[0].Status != ClaimDaemon {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("it wins arbitration over an earlier hand-run claim", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.claim(10, 1000, 2*time.Hour, "feat/ten")
		fixture.daemonClaim(10, 1001, time.Hour, "abc")
		unit := claimStateOf(t, fixture, 10)
		if unit.State != ContractActiveDaemon || unit.OrderingClaim == nil || unit.OrderingClaim.CommentID != 1001 || unit.Claims[0].Status != ClaimLive {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("it ends when an edit removes the marker", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.comment(10, 1000, time.Hour, "**Claim:** freeside-task-abc\n**Expires:** none")
		fixture.postedByBot(10, testAppAccountID)
		if unit := claimStateOf(t, fixture, 10); unit.State != ContractIdle || len(unit.Claims) != 0 {
			t.Fatalf("unit = %#v", unit)
		}
	})
}

func TestContractClosingPullRequestCountsOnlyFromATrustedAuthor(t *testing.T) {
	closedBy := func(association string, author map[string]any) *contractFixture {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.issue(20, "Wave 8")
		fixture.pullRequest(400, "feat/ten", canonicalRepository, 10)
		fixture.openedBy(association, author)
		return fixture
	}
	user := map[string]any{"__typename": "User", "login": "someone"}
	t.Run("an outsider's PR is reported and not counted", func(t *testing.T) {
		snapshot := runUnitWith(t, unitConfig("", 10), closedBy("CONTRIBUTOR", user), 2)
		onlyAmbiguity(t, snapshot.Unknowns, "untrusted-pr-author", "pull request #400", "open PR closing issue #10 has author association CONTRIBUTOR,")
		if unit := snapshot.ClaimState; unit.State != MemberUnknown || len(unit.LegacyPullRequests) != 0 {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("the App's PR counts", func(t *testing.T) {
		snapshot := runUnitWith(t, unitConfig("", 10), closedBy("CONTRIBUTOR", botAuthor(testAppAccountID)), 0)
		if unit := snapshot.ClaimState; unit.State != ContractActivePRLegacy || fmt.Sprint(unit.LegacyPullRequests) != "[400]" {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("a collaborator's PR counts", func(t *testing.T) {
		snapshot := runUnitWith(t, unitConfig("", 10), closedBy("COLLABORATOR", user), 0)
		if unit := snapshot.ClaimState; unit.State != ContractActivePRLegacy {
			t.Fatalf("unit = %#v", unit)
		}
	})
	t.Run("an outsider's PR closing another issue is not reported", func(t *testing.T) {
		fixture := closedBy("COLLABORATOR", user)
		fixture.pullRequest(401, "feat/twenty", canonicalRepository, 20)
		fixture.openedBy("NONE", user)
		runUnitWith(t, unitConfig("", 10), fixture, 0)
	})
}

func TestContractWorkClaimLivesUntilItsWrittenExpiry(t *testing.T) {
	state := func(t *testing.T, expires string) UnitMember {
		t.Helper()
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.claimExpiring(10, 1000, 72*time.Hour, "feat/ten", expires)
		return claimStateOf(t, fixture, 10)
	}
	if unit := state(t, "2026-08-25T12:01Z"); unit.State != ContractActiveLease || unit.Claims[0].Status != ClaimLive {
		t.Fatalf("before its expiry: unit = %#v", unit)
	}
	if unit := state(t, "2026-08-25T12:00Z"); unit.State != ContractExpired || unit.Claims[0].Status != ClaimExpired {
		t.Fatalf("at its expiry: unit = %#v", unit)
	}
}

func TestContractWorkClaimExtendedByEditKeepsItsOrderingKey(t *testing.T) {
	fixture := newContractFixture()
	fixture.issue(10, "Wave 8")
	fixture.claimExpiring(10, 900, 50*time.Hour, "feat/first", "2026-08-26T12:00Z")
	fixture.comments[10][0]["updatedAt"] = fixedClock().Add(-time.Minute).Format(time.RFC3339)
	fixture.claim(10, 1000, time.Hour, "feat/second")
	unit := claimStateOf(t, fixture, 10)
	if unit.State != ContractActiveLease || unit.OrderingClaim == nil || unit.OrderingClaim.CommentID != 900 || unit.Claims[0].Status != ClaimLive {
		t.Fatalf("unit = %#v", unit)
	}
}

func TestContractMalformedWorkClaimIsReportedAndNotCounted(t *testing.T) {
	for _, test := range []struct {
		name, body, detail string
	}{
		{"no expiry line", "**Claim:** s, branch `feat/ten`", "work-claim marker must have exactly one **Claim:** line and exactly one **Expires:** line"},
		{"two expiry lines", "**Claim:** s, branch `feat/ten`\n**Expires:** 2026-08-26T12:00Z\n**Expires:** 2026-08-27T12:00Z", "work-claim marker must have exactly one"},
		{"two claim lines", "**Claim:** s, branch `feat/ten`\n**Claim:** s, branch `feat/eleven`\n**Expires:** 2026-08-26T12:00Z", "work-claim marker must have exactly one"},
		{"an unparseable expiry", "**Claim:** s, branch `feat/ten`\n**Expires:** 2026-08-26 12:00", "**Expires:** \"2026-08-26 12:00\" on a branch claim must be a UTC time"},
		{"none on a branch claim", "**Claim:** s, branch `feat/ten`\n**Expires:** none", "**Expires:** \"none\" on a branch claim must be a UTC time"},
		{"a branch named like a daemon task", "**Claim:** s, branch `freeside-task-abc`\n**Expires:** 2026-08-26T12:00Z", "a branch claim's branch must not start with freeside-task-"},
		{"a branch outside a code span", "**Claim:** s, branch feat/ten\n**Expires:** 2026-08-26T12:00Z", "**Claim:** line must name a holder and a branch"},
		{"a claim line without bold", "Claim: feat/ten\n**Expires:** 2026-08-26T12:00Z", "work-claim marker must have exactly one"},
		{"a member's daemon-form claim", "**Claim:** freeside-task-abc\n**Expires:** none", "work claim on issue #10 names a freeside-task- task with **Expires:** none, which only the Freeside App's daemon claim may carry"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newContractFixture()
			fixture.issue(10, "Wave 8")
			fixture.comment(10, 1000, time.Hour, workClaimMarker+"\n\n"+test.body)
			snapshot := runUnitWith(t, unitConfig("", 10), fixture, 2)
			onlyAmbiguity(t, snapshot.Unknowns, "malformed-marker-comment", "comment 1000", test.detail)
			if unit := snapshot.ClaimState; unit.State != MemberUnknown || len(unit.Claims) != 0 {
				t.Fatalf("unit = %#v", unit)
			}
		})
	}
	t.Run("a dated daemon claim from the App", func(t *testing.T) {
		fixture := newContractFixture()
		fixture.issue(10, "Wave 8")
		fixture.comment(10, 1000, time.Hour, workClaimMarker+"\n\n**Claim:** freeside-task-abc\n**Expires:** 2026-08-26T12:00Z")
		fixture.postedByBot(10, testAppAccountID)
		snapshot := runUnitWith(t, unitConfig("", 10), fixture, 2)
		if len(snapshot.Unknowns) == 0 || snapshot.Unknowns[0].Code != "malformed-marker-comment" ||
			!strings.HasPrefix(snapshot.Unknowns[0].Detail, "a work claim naming a freeside-task- task must have **Expires:** none") {
			t.Fatalf("ambiguities = %#v", snapshot.Unknowns)
		}
		if unit := snapshot.ClaimState; unit.State != MemberUnknown || len(unit.Claims) != 0 {
			t.Fatalf("unit = %#v", unit)
		}
	})
}
