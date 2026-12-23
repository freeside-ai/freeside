package collector

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	deferralLabel = "deferral"
	trackerLabel  = "tracker"

	leaseDuration = 48 * time.Hour
)

// Contract unit states, in the order deriveContractState prefers them.
const (
	ContractActiveDaemon   = "active-daemon"
	ContractActivePR       = "active-pr"
	ContractActiveLease    = "active-lease"
	ContractActivePRLegacy = "active-pr-legacy"
	ContractReserved       = "reserved"
	ContractDormant        = "dormant"
	ContractExpired        = "expired"
	ContractIdle           = "idle"
)

const (
	ClaimDaemon   = "daemon"
	ClaimPRBacked = "pr-backed"
	ClaimLive     = "live"
	ClaimExpired  = "expired"
)

type ContractClaim struct {
	CommentID int64  `json:"comment_id"`
	CreatedAt string `json:"created_at"`
	Branch    string `json:"branch"`
	Status    string `json:"status"`
	// ClosingPullRequests are the open canonical-repository PRs from the
	// claim's branch whose closing issues include the unit.
	ClosingPullRequests []int `json:"closing_pull_requests"`
	// OtherPullRequests are open canonical-repository PRs from the branch
	// that lack the close keyword. They are named and keep no lease alive.
	OtherPullRequests []int `json:"other_pull_requests"`
}

type ContractReservation struct {
	CommentID int64  `json:"comment_id"`
	CreatedAt string `json:"created_at"`
	Active    bool   `json:"active"`
}

func contractStateIsActive(state string) bool {
	return state == ContractActiveDaemon || state == ContractActivePR || state == ContractActiveLease || state == ContractActivePRLegacy
}

// sortedAmbiguities returns a copy ordered by code, subject, then detail.
func (c *collector) sortedAmbiguities() []Ambiguity {
	sorted := append([]Ambiguity{}, c.ambiguities...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Code != sorted[j].Code {
			return sorted[i].Code < sorted[j].Code
		}
		if sorted[i].Subject != sorted[j].Subject {
			return sorted[i].Subject < sorted[j].Subject
		}
		return sorted[i].Detail < sorted[j].Detail
	})
	return sorted
}

func (c *collector) countsMarker(marker MarkerComment) bool {
	subject := fmt.Sprintf("comment %d", marker.Stamp.DatabaseID)
	if postedByApp(marker.AuthorBotID, c.config.AppAccountID) {
		if daemonClaim(marker, c.config.AppAccountID) {
			return true
		}
		c.ambiguous("untrusted-marker-author", subject,
			fmt.Sprintf("%s marker on issue #%d is a Freeside App marker that is not a daemon claim (a claim naming a %s task); it is not counted", marker.Kind, marker.IssueNumber, daemonTaskPrefix))
		return false
	}
	if trustedMarkerAuthor(marker.AuthorAssociation) {
		if strings.HasPrefix(marker.Branch, daemonTaskPrefix) {
			c.ambiguous("malformed-marker-comment", subject,
				fmt.Sprintf("work claim on issue #%d names a %s task with **Expires:** none, which only the Freeside App's daemon claim may carry; it is not counted", marker.IssueNumber, daemonTaskPrefix))
			return false
		}
		return true
	}
	c.ambiguous("untrusted-marker-author", subject,
		fmt.Sprintf("%s marker on issue #%d has author association %s, not OWNER, MEMBER, or COLLABORATOR, and is not the Freeside App's daemon claim; it is not counted", marker.Kind, marker.IssueNumber, marker.AuthorAssociation))
	return false
}

func (c *collector) reportUntrustedPullRequests(closedIssue int, untrusted []OpenPullRequest) {
	for _, pr := range untrusted {
		c.ambiguous("untrusted-pr-author", fmt.Sprintf("pull request #%d", pr.Number),
			fmt.Sprintf("open PR closing issue #%d has author association %s, not OWNER, MEMBER, or COLLABORATOR, and is not the Freeside App; it is not counted as a claim", closedIssue, pr.AuthorAssociation))
	}
}

const daemonTaskPrefix = "freeside-task-"

func postedByApp(botID, appAccountID int64) bool {
	return appAccountID > 0 && botID == appAccountID
}

func daemonClaim(marker MarkerComment, appAccountID int64) bool {
	return postedByApp(marker.AuthorBotID, appAccountID) && marker.Kind == "claim" && strings.HasPrefix(marker.Branch, daemonTaskPrefix)
}

func trustedPullRequestAuthor(pr OpenPullRequest, appAccountID int64) bool {
	return trustedMarkerAuthor(pr.AuthorAssociation) || postedByApp(pr.AuthorBotID, appAccountID)
}

func trustedMarkerAuthor(association string) bool {
	switch association {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	default:
		return false
	}
}

func (c *collector) dropAmbiguities(code string) {
	kept := c.ambiguities[:0]
	for _, ambiguity := range c.ambiguities {
		if ambiguity.Code != code {
			kept = append(kept, ambiguity)
		}
	}
	c.ambiguities = kept
}

// contractTrackers maps a unit number to the open trackers whose Units section
// lists it. Membership comes from Units alone, as in buildContainingTrackers:
// Exit and Notes may cite a unit without listing it. A tracker whose listing
// cannot be read is ambiguous, because any unit might be on it.
func (c *collector) contractTrackers(openIssues []graphIssue) map[int][]int {
	listedBy := make(map[int][]int)
	for _, issue := range openIssues {
		if !issue.hasLabel(trackerLabel) {
			continue
		}
		subject := fmt.Sprintf("issue #%d", issue.Number)
		units := extractSections(issue.Body, "Units")
		if len(units) != 1 {
			c.ambiguous("tracker-structure", subject, fmt.Sprintf("expected exactly one Units section, found %d", len(units)))
			continue
		}
		entries, invalidNumbers := parseCheckboxEntries(units[0])
		if len(invalidNumbers) > 0 {
			c.ambiguous("malformed-tracker-entry", subject, fmt.Sprintf("invalid issue numbers: %s", strings.Join(invalidNumbers, ", ")))
			continue
		}
		seen := make(map[int]bool)
		for _, entry := range entries {
			if !seen[entry.UnitNumber] {
				seen[entry.UnitNumber] = true
				listedBy[entry.UnitNumber] = append(listedBy[entry.UnitNumber], issue.Number)
			}
		}
	}
	for number := range listedBy {
		sort.Ints(listedBy[number])
	}
	return listedBy
}

func deriveContractState(issue graphIssue, markers []MarkerComment, openPullRequests []OpenPullRequest, appAccountID int64, now time.Time) (UnitMember, []OpenPullRequest, error) {
	unit := UnitMember{
		Number:             issue.Number,
		Title:              issue.Title,
		Deferral:           issue.hasLabel(deferralLabel),
		Claims:             []ContractClaim{},
		LegacyPullRequests: []int{},
		Reservations:       []ContractReservation{},
		Stamp:              issueStamp(issue),
	}
	if issue.Milestone != nil {
		unit.Milestone = issue.Milestone.Title
	}

	closesUnit := make(map[int]bool)
	var untrusted []OpenPullRequest
	for _, pr := range openPullRequests {
		if !pullRequestClosesIssue(pr, issue) {
			continue
		}
		if trustedPullRequestAuthor(pr, appAccountID) {
			closesUnit[pr.Number] = true
		} else {
			untrusted = append(untrusted, pr)
		}
	}

	backing := make(map[int]bool)
	reserved := false
	for _, marker := range markers {
		switch marker.Kind {
		case "claim":
			if marker.Branch == "" {
				continue
			}
			claim := ContractClaim{
				CommentID: marker.Stamp.DatabaseID, CreatedAt: marker.CreatedAt, Branch: marker.Branch,
				ClosingPullRequests: []int{}, OtherPullRequests: []int{},
			}
			for _, number := range marker.MatchedOpenPullRequests {
				if closesUnit[number] {
					claim.ClosingPullRequests = append(claim.ClosingPullRequests, number)
				} else {
					claim.OtherPullRequests = append(claim.OtherPullRequests, number)
				}
			}
			switch {
			case daemonClaim(marker, appAccountID):
				claim.Status = ClaimDaemon
			case len(claim.ClosingPullRequests) > 0:
				claim.Status = ClaimPRBacked
				for _, number := range claim.ClosingPullRequests {
					backing[number] = true
				}
			case now.Before(marker.Expires):
				claim.Status = ClaimLive
			default:
				claim.Status = ClaimExpired
			}
			unit.Claims = append(unit.Claims, claim)
		case "planning-reservation":
			if marker.PlanIssueNumber != issue.Number {
				continue
			}
			live, err := withinLease(marker, now)
			if err != nil {
				return UnitMember{}, nil, err
			}
			unit.Reservations = append(unit.Reservations, ContractReservation{
				CommentID: marker.Stamp.DatabaseID, CreatedAt: marker.CreatedAt, Active: live,
			})
			reserved = reserved || live
		}
	}
	sort.Slice(unit.Claims, func(i, j int) bool {
		if unit.Claims[i].CreatedAt != unit.Claims[j].CreatedAt {
			return unit.Claims[i].CreatedAt < unit.Claims[j].CreatedAt
		}
		return unit.Claims[i].CommentID < unit.Claims[j].CommentID
	})
	for number := range closesUnit {
		if !backing[number] {
			unit.LegacyPullRequests = append(unit.LegacyPullRequests, number)
		}
	}
	sort.Ints(unit.LegacyPullRequests)

	daemon, prBacked, expired := false, false, false
	for _, claim := range unit.Claims {
		if claim.Status == ClaimDaemon && !daemon {
			ordering := claim
			unit.OrderingClaim = &ordering
			daemon = true
		}
	}
	for _, claim := range unit.Claims {
		active := claim.Status == ClaimPRBacked || claim.Status == ClaimLive
		if active && unit.OrderingClaim == nil {
			ordering := claim
			unit.OrderingClaim = &ordering
		}
		prBacked = prBacked || claim.Status == ClaimPRBacked
		expired = expired || claim.Status == ClaimExpired
	}
	switch {
	case daemon:
		unit.State = ContractActiveDaemon
	case prBacked:
		unit.State = ContractActivePR
	case unit.OrderingClaim != nil:
		unit.State = ContractActiveLease
	case len(unit.LegacyPullRequests) > 0:
		unit.State = ContractActivePRLegacy
	case reserved:
		unit.State = ContractReserved
	case unit.Deferral && unit.Milestone == "":
		unit.State = ContractDormant
	case expired:
		unit.State = ContractExpired
	default:
		unit.State = ContractIdle
	}
	return unit, untrusted, nil
}

// closeKeywordPattern matches GitHub's closing keywords before a same-repository
// issue reference.
var closeKeywordPattern = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?):?[ \t]+#([0-9]+)\b`)

// pullRequestClosesIssue reports whether an open PR carries the issue's close
// keyword. The forge's closing-issue list is matched by node ID, since a PR may
// close a same-numbered issue in another repository. That list is empty for a
// PR based on a branch other than the default one, so a stacked PR is read by
// the keyword in its body instead. A keyword quoted in a code block or code
// span is text about the keyword, as it is to the forge, and closes nothing.
func pullRequestClosesIssue(pr OpenPullRequest, issue graphIssue) bool {
	for _, linked := range pr.LinkedIssues {
		if linked.Stamp.NodeID == issue.ID {
			return true
		}
	}
	for _, match := range closeKeywordPattern.FindAllStringSubmatch(maskInlineCode(markdownEvidence(pr.Body)), -1) {
		if match[1] == strconv.Itoa(issue.Number) {
			return true
		}
	}
	return false
}

// maskInlineCode blanks each code span that opens and closes on one line: a
// run of backticks up to the next run of the same length. A span that crosses
// a line break is left as it is, so a stray backtick on another line can
// never hide a close keyword; the cost is reading a keyword inside such a
// span.
func maskInlineCode(text string) string {
	var result strings.Builder
	for _, line := range strings.SplitAfter(text, "\n") {
		for index := 0; index < len(line); {
			if line[index] == '\\' && index+1 < len(line) {
				// A backslash escapes the next character outside a code
				// span, so an escaped backtick opens nothing.
				result.WriteString(line[index : index+2])
				index += 2
				continue
			}
			if line[index] != '`' {
				result.WriteByte(line[index])
				index++
				continue
			}
			length := backtickRun(line, index)
			end := closingBacktickRun(line, index+length, length)
			if end < 0 {
				result.WriteString(line[index : index+length])
				index += length
				continue
			}
			result.WriteString(strings.Repeat(" ", end-index))
			index = end
		}
	}
	return result.String()
}

func backtickRun(line string, start int) int {
	length := 0
	for start+length < len(line) && line[start+length] == '`' {
		length++
	}
	return length
}

// closingBacktickRun returns the index just past the next run of exactly
// length backticks at or after start, or -1 when the line holds none.
func closingBacktickRun(line string, start, length int) int {
	for index := start; index < len(line); {
		if line[index] != '`' {
			index++
			continue
		}
		run := backtickRun(line, index)
		if run == length {
			return index + run
		}
		index += run
	}
	return -1
}

func withinLease(marker MarkerComment, now time.Time) (bool, error) {
	created, err := time.Parse(time.RFC3339, marker.CreatedAt)
	if err != nil {
		return false, fmt.Errorf("issue #%d comment %d has malformed createdAt %q", marker.IssueNumber, marker.Stamp.DatabaseID, marker.CreatedAt)
	}
	return now.Sub(created) < leaseDuration, nil
}
