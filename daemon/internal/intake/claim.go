package intake

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
)

type ClaimAuthor struct {
	ID          int64
	Login       string
	Bot         bool
	Association string
}

type CountedAuthors struct {
	AppBotUserID int64
	CanWrite     func(ClaimAuthor) (bool, error)
}

type ClaimComment struct {
	ID     int64
	Author ClaimAuthor
	Body   string
}

type ClaimPull struct {
	Number int
	Author ClaimAuthor
}

type MentioningPull struct {
	ClaimPull
	Body string
}

type ClaimEvidence struct {
	Repo            string
	IssueNumber     int
	Open            bool
	Comments        []ClaimComment
	ClosingPulls    []ClaimPull
	MentioningPulls []MentioningPull
}

type Claim struct {
	Holder           string
	ExpiresAt        *time.Time
	ExpiryUnreadable bool
	Link             string
}

var (
	claimMarkerLine  = regexp.MustCompile(`^ {0,3}<!-- work-claim:v1 -->[ \t]*$`)
	claimHolderLine  = regexp.MustCompile(`^\*\*Claim:\*\*[ \t]*(.*?)[ \t]*$`)
	claimExpiresLine = regexp.MustCompile(`^\*\*Expires:\*\*[ \t]*(.*?)[ \t]*$`)
	claimBranch      = regexp.MustCompile("^(.*\\S),[ \\t]+branch[ \\t]+`[^`]*`$")
	daemonClaimTask  = regexp.MustCompile(`^freeside-task-\S+$`)
	inlineCode       = regexp.MustCompile("`{2,}[^\n]*?`{2,}|`[^`\n]+`")
	htmlComment      = regexp.MustCompile(`(?s)<!--.*?-->`)
)

func ActiveClaim(evidence ClaimEvidence, counted CountedAuthors, now time.Time) (*Claim, error) {
	if !evidence.Open {
		return nil, nil
	}
	for _, comment := range evidence.Comments {
		for _, written := range writtenClaims(comment.Body) {
			claim := written.active(now)
			if claim == nil {
				continue
			}
			counts, err := counted.wroteClaim(comment.Author, written)
			if err != nil {
				return nil, err
			}
			if counts {
				claim.Link = fmt.Sprintf("https://github.com/%s/issues/%d#issuecomment-%d",
					evidence.Repo, evidence.IssueNumber, comment.ID)
				return claim, nil
			}
		}
	}
	pulls := slices.Clone(evidence.ClosingPulls)
	closes := closeKeyword(evidence.Repo, evidence.IssueNumber)
	for _, pull := range evidence.MentioningPulls {
		if closes.MatchString(renderedProse(pull.Body)) {
			pulls = append(pulls, pull.ClaimPull)
		}
	}
	for _, pull := range pulls {
		counts, err := counted.openedPull(pull.Author)
		if err != nil {
			return nil, err
		}
		if counts {
			return &Claim{
				Holder: fmt.Sprintf("open pull request #%d", pull.Number),
				Link:   fmt.Sprintf("https://github.com/%s/pull/%d", evidence.Repo, pull.Number),
			}, nil
		}
	}
	return nil, nil
}

func (c CountedAuthors) wroteClaim(author ClaimAuthor, claim writtenClaim) (bool, error) {
	if claim.standing() && c.isApp(author) {
		return true, nil
	}
	return c.isCollaborator(author)
}

func (c CountedAuthors) openedPull(author ClaimAuthor) (bool, error) {
	if c.isApp(author) {
		return true, nil
	}
	return c.isCollaborator(author)
}

func (c CountedAuthors) isApp(author ClaimAuthor) bool {
	return c.AppBotUserID > 0 && author.ID == c.AppBotUserID
}

func (c CountedAuthors) isCollaborator(author ClaimAuthor) (bool, error) {
	switch author.Association {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true, nil
	}
	if author.Bot || author.ID <= 0 || author.Login == "" {
		return false, nil
	}
	return c.CanWrite(author)
}

type writtenClaim struct {
	holder  string
	expires string
}

func (w writtenClaim) standing() bool {
	return daemonClaimTask.MatchString(w.holder) && w.expires == "none"
}

func (w writtenClaim) active(now time.Time) *Claim {
	if w.standing() {
		return &Claim{Holder: w.holder}
	}
	expires, ok := parseClaimExpiry(w.expires)
	if !ok {
		return &Claim{Holder: w.holder, ExpiryUnreadable: true}
	}
	if !now.Before(expires) {
		return nil
	}
	return &Claim{Holder: w.holder, ExpiresAt: &expires}
}

func parseClaimExpiry(text string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02T15:04Z", "2006-01-02T15:04:05Z"} {
		if expires, err := time.Parse(layout, text); err == nil {
			return expires, true
		}
	}
	return time.Time{}, false
}

func writtenClaims(body string) []writtenClaim {
	var claims []writtenClaim
	var holderSeen, expiresSeen bool
	for _, line := range unfencedLines(body) {
		if claimMarkerLine.MatchString(line) {
			claims = append(claims, writtenClaim{})
			holderSeen, expiresSeen = false, false
			continue
		}
		if len(claims) == 0 {
			continue
		}
		current := &claims[len(claims)-1]
		if m := claimHolderLine.FindStringSubmatch(line); m != nil && !holderSeen {
			current.holder, holderSeen = m[1], true
			if named := claimBranch.FindStringSubmatch(m[1]); named != nil {
				current.holder = named[1]
			}
		}
		if m := claimExpiresLine.FindStringSubmatch(line); m != nil && !expiresSeen {
			current.expires, expiresSeen = m[1], true
		}
	}
	return claims
}

func unfencedLines(body string) []string {
	var lines []string
	fence := ""
	for line := range strings.SplitSeq(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if fence != "" {
			if publicationtext.ClosesFence(line, fence) {
				fence = ""
			}
			continue
		}
		if fence = publicationtext.FenceOpener(line); fence == "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func renderedProse(body string) string {
	prose := strings.Join(unfencedLines(body), "\n")
	return htmlComment.ReplaceAllString(inlineCode.ReplaceAllString(prose, " "), " ")
}

func closeKeyword(repo string, issue int) *regexp.Regexp {
	quoted := regexp.QuoteMeta(repo)
	return regexp.MustCompile(fmt.Sprintf(
		`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?):?\s+(?:#|%s#|https://github\.com/%s/issues/)%d\b`,
		quoted, quoted, issue))
}
