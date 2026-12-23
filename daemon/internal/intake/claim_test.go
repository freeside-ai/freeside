package intake_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/intake"
)

func TestActiveClaimCountsOnlyValidClaims(t *testing.T) {
	t.Parallel()
	const (
		appBot   = int64(900)
		otherBot = int64(901)
		issueURL = "https://github.com/owner/name/issues/7"
	)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	later := time.Date(2026, 12, 6, 18, 30, 0, 0, time.UTC)
	owner := intake.ClaimAuthor{ID: 1, Association: "OWNER"}
	outsider := intake.ClaimAuthor{ID: 2, Login: "outsider", Association: "CONTRIBUTOR"}
	privateMember := intake.ClaimAuthor{ID: 4, Login: "private-member", Association: "CONTRIBUTOR"}
	unreadableMember := intake.ClaimAuthor{ID: 5, Login: "unreadable", Association: "CONTRIBUTOR"}
	errUnreadable := errors.New("permission unreadable")
	counted := intake.CountedAuthors{AppBotUserID: appBot, CanWrite: func(a intake.ClaimAuthor) (bool, error) {
		if a == unreadableMember {
			return false, errUnreadable
		}
		return a == privateMember, nil
	}}
	app := intake.ClaimAuthor{ID: appBot, Association: "NONE"}
	handRun := func(expires string) string {
		return "<!-- work-claim:v1 -->\r\n\r\n**Claim:** hand-run session, branch `fix/x`\r\n" + expires
	}
	current := handRun("**Expires:** 2026-12-06T18:30Z")
	const daemonClaim = "<!-- work-claim:v1 -->\n\n**Claim:** freeside-task-9\n**Expires:** none\n\nSpecification"
	comment := func(author intake.ClaimAuthor, body string) intake.ClaimEvidence {
		return intake.ClaimEvidence{Comments: []intake.ClaimComment{{ID: 3, Author: author, Body: body}}}
	}
	closing := func(author intake.ClaimAuthor) intake.ClaimEvidence {
		return intake.ClaimEvidence{ClosingPulls: []intake.ClaimPull{{Number: 12, Author: author}}}
	}
	mentioning := func(author intake.ClaimAuthor, body string) intake.ClaimEvidence {
		return intake.ClaimEvidence{MentioningPulls: []intake.MentioningPull{{
			ClaimPull: intake.ClaimPull{Number: 12, Author: author}, Body: body,
		}}}
	}
	commentLink := issueURL + "#issuecomment-3"
	pull := &intake.Claim{Holder: "open pull request #12", Link: "https://github.com/owner/name/pull/12"}
	held := &intake.Claim{Holder: "hand-run session", ExpiresAt: &later, Link: commentLink}
	unreadable := &intake.Claim{Holder: "hand-run session", ExpiryUnreadable: true, Link: commentLink}
	daemon := &intake.Claim{Holder: "freeside-task-9", Link: commentLink}

	for name, tc := range map[string]struct {
		evidence intake.ClaimEvidence
		closed   bool
		want     *intake.Claim
		wantErr  error
	}{
		"no evidence":                      {},
		"current claim":                    {evidence: comment(owner, current), want: held},
		"closed issue":                     {evidence: comment(owner, current), closed: true},
		"expired claim":                    {evidence: comment(owner, handRun("**Expires:** 2026-12-05T12:00Z"))},
		"malformed expiry":                 {evidence: comment(owner, handRun("**Expires:** tomorrow")), want: unreadable},
		"missing expiry":                   {evidence: comment(owner, handRun("")), want: unreadable},
		"none on a hand-run claim":         {evidence: comment(owner, handRun("**Expires:** none")), want: unreadable},
		"outsider's claim":                 {evidence: comment(outsider, current)},
		"outsider's unreadable claim":      {evidence: comment(outsider, handRun(""))},
		"outsider's daemon claim":          {evidence: comment(outsider, daemonClaim)},
		"fenced marker":                    {evidence: comment(owner, "```markdown\n"+current+"\n```\n")},
		"claim after a fenced example":     {evidence: comment(owner, "~~~\nexample\n~~~\n"+current), want: held},
		"quoted marker":                    {evidence: comment(owner, "> "+strings.ReplaceAll(current, "\n", "\n> "))},
		"marker inside a sentence":         {evidence: comment(owner, "The marker is <!-- work-claim:v1 --> here.")},
		"expired claim, then current":      {evidence: comment(owner, handRun("**Expires:** 2026-12-01T00:00Z")+"\n"+current), want: held},
		"daemon claim":                     {evidence: comment(app, daemonClaim), want: daemon},
		"daemon claim released":            {evidence: comment(app, strings.TrimPrefix(daemonClaim, "<!-- work-claim:v1 -->"))},
		"daemon claim from another bot":    {evidence: comment(intake.ClaimAuthor{ID: otherBot, Login: "other", Bot: true, Association: "NONE"}, daemonClaim)},
		"hand-run claim from the App":      {evidence: comment(app, current)},
		"closing pull request":             {evidence: closing(owner), want: pull},
		"the App's closing pull request":   {evidence: closing(app), want: pull},
		"outsider's closing pull request":  {evidence: closing(outsider)},
		"stacked pull request":             {evidence: mentioning(owner, "Why.\n\nCloses #7."), want: pull},
		"stacked pull request, full name":  {evidence: mentioning(app, "fixed: Owner/Name#7"), want: pull},
		"stacked pull request, by URL":     {evidence: mentioning(owner, "Resolves "+issueURL), want: pull},
		"pull request that mentions it":    {evidence: mentioning(owner, "Refs #7")},
		"pull request closing another":     {evidence: mentioning(owner, "Closes #70, closes other/name#7")},
		"pull request with a fenced close": {evidence: mentioning(owner, "```\nCloses #7\n```")},
		"outsider's stacked pull request":  {evidence: mentioning(outsider, "Closes #7")},
		"pull request quoting a close":     {evidence: mentioning(owner, "Refs #7, not `Closes #7`.\n<!-- e.g.\nCloses #7 -->")},
		"close between code spans":         {evidence: mentioning(owner, "See ``x``. Closes #7 via ```y``` and `z`."), want: pull},
		"private member's claim":           {evidence: comment(privateMember, current), want: held},
		"private member's pull request":    {evidence: closing(privateMember), want: pull},
		"author's permission unreadable":   {evidence: comment(unreadableMember, current), wantErr: errUnreadable},
		"unread permission, expired claim": {evidence: comment(unreadableMember, handRun("**Expires:** 2026-12-05T12:00Z"))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			evidence := tc.evidence
			evidence.Repo, evidence.IssueNumber, evidence.Open = "owner/name", 7, !tc.closed
			got, err := intake.ActiveClaim(evidence, counted, now)
			if !reflect.DeepEqual(got, tc.want) || !errors.Is(err, tc.wantErr) {
				t.Fatalf("claim = %+v, %v; want %+v, %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
	t.Run("deleted author when no App bot was resolved", func(t *testing.T) {
		t.Parallel()
		evidence := comment(intake.ClaimAuthor{Association: "NONE"}, daemonClaim)
		evidence.Repo, evidence.IssueNumber, evidence.Open = "owner/name", 7, true
		if got, err := intake.ActiveClaim(evidence, intake.CountedAuthors{}, now); got != nil || err != nil {
			t.Fatalf("claim = %+v, %v; want none", got, err)
		}
	})
}
