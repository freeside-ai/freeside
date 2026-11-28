package collector

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const ClaimsSchemaVersion = 1

// Claims findings. Each is a claim state a tracker's text can't show
// (docs/coordination.md, Claiming and Tracking Issues).
const (
	// FindingFencedButClaimed is a unit the tracker's diagram marks fenced
	// while an active claim says someone is working on it, which often means
	// a fence was lifted somewhere the tracker doesn't record.
	FindingFencedButClaimed = "fenced-but-claimed"
	// FindingStaleClaim is a unit whose claim lease ran out with no PR, and
	// that no live or PR-backed claim has replaced.
	FindingStaleClaim = "stale-claim"
)

const (
	trackerStructureCode = "tracker-structure"
	fencedClass          = "fenced"
)

var (
	// A node standing on its own line, as tracker-refresh.sh reads it:
	// id["label"] or the merged form id[["label"]].
	mermaidNodePattern = regexp.MustCompile(`^[ \t]*([A-Za-z0-9_-]+)(?:\[\["([^"]*)"\]\]|\["([^"]*)"\])[ \t]*;?[ \t]*$`)
	// The first issue reference in a label. A reference qualified with a
	// repository names no unit of this one.
	mermaidReferencePattern = regexp.MustCompile(`([A-Za-z0-9_.-]+/)?[A-Za-z0-9_.-]*#([0-9]+)`)
	mermaidClassStart       = regexp.MustCompile(`^[ \t]*class[ \t]`)
	// Any task-list line, as tracker-refresh.sh detects one. A line like
	// this that parseCheckboxEntries rejects could hide a unit.
	checkboxLinePattern = regexp.MustCompile(`^[ \t]*[-*+][ \t]+\[[ xX]\]`)
	mermaidClassPattern = regexp.MustCompile(`^[ \t]*class[ \t]+([A-Za-z0-9_-]+(?:,[A-Za-z0-9_-]+)*)[ \t]+([A-Za-z0-9_-]+)[ \t]*;?[ \t]*$`)
)

type ClaimsConfig struct {
	Repository Repository
	OutputDir  string
	PageSize   int
	PageCap    int
}

type ClaimsSnapshot struct {
	SchemaVersion int       `json:"schema_version"`
	Repository    string    `json:"repository"`
	StartedAt     time.Time `json:"started_at"`
	CompletedAt   time.Time `json:"completed_at"`
	// Complete is false when any UNKNOWN entry exists. The trackers and
	// findings then cover retained evidence only and support no verdict.
	Complete bool            `json:"complete"`
	Trackers []ClaimsTracker `json:"trackers"`
	Unknowns []Ambiguity     `json:"unknowns"`
}

// ClaimsTracker is one open tracker whose listing and diagram were read.
// A tracker whose structure could not be read is an UNKNOWN entry instead.
type ClaimsTracker struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	// Units are the open units its Units section lists, Owner-run included.
	Units []int `json:"units"`
	// Fenced are the open listed units the Status diagram puts in the
	// fenced class.
	Fenced   []int           `json:"fenced"`
	Findings []ClaimsFinding `json:"findings"`
}

type ClaimsFinding struct {
	Code  string `json:"code"`
	Unit  int    `json:"unit"`
	Title string `json:"title"`
	State string `json:"state"`
	// Claims are the claim comments the finding rests on: the active ones
	// for fenced-but-claimed, the expired ones for stale-claim.
	Claims             []ContractClaim `json:"claims"`
	LegacyPullRequests []int           `json:"legacy_pull_requests"`
	Detail             string          `json:"detail"`
}

// RunClaims collects the tracker claims report and writes its artifacts. It
// returns 0 for complete evidence with no findings, 3 for complete evidence
// with findings, 2 when any UNKNOWN entry exists (artifacts are still
// written, findings included), and 1 with an error for a hard failure.
func RunClaims(ctx context.Context, config ClaimsConfig, runner QueryRunner, clock func() time.Time) (int, error) {
	snapshot, err := CollectClaims(ctx, config, runner, clock)
	if err != nil {
		return 1, err
	}
	if err := WriteClaimsArtifacts(config.OutputDir, snapshot); err != nil {
		return 1, err
	}
	if len(snapshot.Unknowns) > 0 {
		return 2, nil
	}
	for _, tracker := range snapshot.Trackers {
		if len(tracker.Findings) > 0 {
			return 3, nil
		}
	}
	return 0, nil
}

// claimsUnit is one listed unit's claim state, read once per run however
// many trackers list it.
type claimsUnit struct {
	member  UnitMember
	open    bool
	unknown bool
}

// CollectClaims reads every open tracker's Units section and Status diagram
// and each listed open unit's claim state, and reports a fenced unit with an
// active claim and a claim that expired with no PR. It never writes to the
// forge, repairs nothing, and decides no authorization or startability;
// claims are still read live before claiming (docs/coordination.md,
// Claiming).
//
// Claim state comes from collectMember, so the claim, release, and
// marker-author rules are the unit and contracts subcommands' rules. Only a
// failed open-issue inventory ends the run. Every other read that fails or
// stops at the page cap is an UNKNOWN entry, and nothing that rests on it
// becomes a finding.
func CollectClaims(ctx context.Context, config ClaimsConfig, runner QueryRunner, clock func() time.Time) (ClaimsSnapshot, error) {
	if config.PageSize <= 0 {
		config.PageSize = defaultPageSize
	}
	if config.PageCap <= 0 {
		config.PageCap = defaultPageCap
	}
	c := &collector{
		config: Config{Repository: config.Repository, PageSize: config.PageSize, PageCap: config.PageCap},
		runner: runner,
	}
	// Leases are judged against the clock at collection start, so one run
	// reads every unit at the same instant.
	startedAt := clock().UTC()

	openIssues, err := c.fetchOpenIssues(ctx)
	if err != nil {
		return ClaimsSnapshot{}, err
	}
	inventoryComplete := !c.hasAmbiguity("page-cap-truncation", "open issues")
	open := make(map[int]graphIssue, len(openIssues))
	truncatedLabels := make(map[int]bool)
	for _, issue := range openIssues {
		open[issue.Number] = issue
		if *issue.Labels.PageInfo.HasNextPage {
			truncatedLabels[issue.Number] = true
			c.ambiguous("label-truncation", fmt.Sprintf("issue #%d labels", issue.Number), "more labels exist than one page holds; its classification is unknown")
		}
	}
	trackers := []graphIssue{}
	for _, issue := range openIssues {
		if issue.hasLabel(trackerLabel) {
			trackers = append(trackers, issue)
		}
	}
	sort.Slice(trackers, func(i, j int) bool { return trackers[i].Number < trackers[j].Number })

	snapshot := ClaimsSnapshot{
		SchemaVersion: ClaimsSchemaVersion,
		Repository:    config.Repository.String(),
		StartedAt:     startedAt,
		Trackers:      []ClaimsTracker{},
	}
	var openPullRequests []OpenPullRequest
	pullRequestsRead, pullRequestsComplete := false, false
	units := make(map[int]claimsUnit)
	readUnit := func(number int) claimsUnit {
		if unit, seen := units[number]; seen {
			return unit
		}
		subject := fmt.Sprintf("issue #%d", number)
		issue, isOpen := open[number]
		var unit claimsUnit
		switch {
		case !isOpen && inventoryComplete:
			// Closed, or a pull request: no claim to report.
		case !isOpen:
			unit.unknown = true
			c.ambiguous("unit-not-in-inventory", subject, "not in the open-issue inventory, which stopped at the page cap; its claim state is unknown")
		case truncatedLabels[number]:
			unit.open, unit.unknown = true, true
		default:
			if !pullRequestsRead {
				openPullRequests, pullRequestsComplete = c.fetchClaimingPullRequests(ctx)
				pullRequestsRead = true
			}
			member, err := c.collectMember(ctx, issue, openPullRequests, pullRequestsComplete, startedAt)
			if err != nil {
				c.ambiguous(readFailureCode, subject+" claims", err.Error())
				member.State = MemberUnknown
			}
			unit = claimsUnit{member: member, open: true, unknown: member.State == MemberUnknown}
		}
		units[number] = unit
		return unit
	}

	for _, issue := range trackers {
		listed, fenced, code, detail := readTrackerFences(issue.Body)
		if code != "" {
			c.ambiguous(code, fmt.Sprintf("issue #%d", issue.Number), detail)
			continue
		}
		if len(listed) == 0 {
			continue
		}
		tracker := ClaimsTracker{
			Number: issue.Number, Title: issue.Title,
			Units: []int{}, Fenced: []int{}, Findings: []ClaimsFinding{},
		}
		for _, number := range listed {
			unit := readUnit(number)
			if !unit.open {
				continue
			}
			tracker.Units = append(tracker.Units, number)
			if fenced[number] {
				tracker.Fenced = append(tracker.Fenced, number)
			}
			if unit.unknown {
				continue
			}
			tracker.Findings = append(tracker.Findings, claimsFindings(unit.member, fenced[number])...)
		}
		snapshot.Trackers = append(snapshot.Trackers, tracker)
	}

	snapshot.Unknowns = c.sortedAmbiguities()
	snapshot.Complete = len(snapshot.Unknowns) == 0
	snapshot.CompletedAt = clock().UTC()
	return snapshot, nil
}

// claimsFindings applies the two claim findings to one unit whose claim
// state is established.
func claimsFindings(member UnitMember, fenced bool) []ClaimsFinding {
	var findings []ClaimsFinding
	finding := func(code, detail string, claims []ContractClaim) {
		findings = append(findings, ClaimsFinding{
			Code: code, Unit: member.Number, Title: member.Title, State: member.State,
			Claims: claims, LegacyPullRequests: append([]int{}, member.LegacyPullRequests...), Detail: detail,
		})
	}
	if fenced && contractStateIsActive(member.State) {
		active := []ContractClaim{}
		for _, claim := range member.Claims {
			if claim.Status == ClaimLive || claim.Status == ClaimPRBacked {
				active = append(active, claim)
			}
		}
		detail := "the Status diagram marks it fenced, and it holds an active claim"
		if len(active) == 0 {
			detail = fmt.Sprintf("the Status diagram marks it fenced, and open PR %s closes it", issueNumberList(member.LegacyPullRequests))
		}
		finding(FindingFencedButClaimed, detail, active)
	}
	// An expired claim behind a live or PR-backed one is noise: the unit is
	// occupied. So is one beside an open PR closing the issue.
	expired := []ContractClaim{}
	occupied := len(member.LegacyPullRequests) > 0
	for _, claim := range member.Claims {
		switch claim.Status {
		case ClaimExpired:
			expired = append(expired, claim)
		case ClaimLive, ClaimPRBacked:
			occupied = true
		}
	}
	if len(expired) > 0 && !occupied {
		parts := make([]string, 0, len(expired))
		for _, claim := range expired {
			parts = append(parts, fmt.Sprintf("claim comment %d on `%s`, created %s", claim.CommentID, claim.Branch, claim.CreatedAt))
		}
		finding(FindingStaleClaim, fmt.Sprintf("its lease ran out with no open PR closing the issue: %s", strings.Join(parts, "; ")), expired)
	}
	return findings
}

// readTrackerFences reads a tracker's listed units, Owner-run included, and
// the listed units its Status diagram puts in the fenced class. Fences come
// from the diagram's class lines alone, the way tracker-refresh.sh reads
// them: the Fenced bullet is prose. A nonempty code reports why the tracker
// can't be read; nothing from it is then a finding.
func readTrackerFences(body string) (listed []int, fenced map[int]bool, code, detail string) {
	sections := extractSections(body, "Units")
	if len(sections) > 1 {
		return nil, nil, trackerStructureCode, fmt.Sprintf("expected at most one Units section, found %d", len(sections))
	}
	if len(sections) == 0 {
		return nil, nil, "", ""
	}
	entries, invalid := parseCheckboxEntries(sections[0])
	if len(invalid) > 0 {
		return nil, nil, "malformed-tracker-entry", fmt.Sprintf("invalid issue numbers: %s", strings.Join(invalid, ", "))
	}
	for _, line := range strings.Split(markdownEvidence(sections[0]), "\n") {
		if checkboxLinePattern.MatchString(line) && !checkboxPattern.MatchString(line) {
			return nil, nil, trackerStructureCode, fmt.Sprintf("unit line is not `- [ ] #N`: %s", strings.TrimSpace(line))
		}
	}
	seen := make(map[int]bool)
	for _, entry := range entries {
		if !seen[entry.UnitNumber] {
			seen[entry.UnitNumber] = true
			listed = append(listed, entry.UnitNumber)
		}
	}
	if len(listed) == 0 {
		return nil, nil, "", ""
	}
	sort.Ints(listed)

	status := extractSections(body, "Status")
	if len(status) != 1 {
		return nil, nil, trackerStructureCode, fmt.Sprintf("expected exactly one Status section, found %d", len(status))
	}
	blocks := mermaidBlocks(status[0])
	if len(blocks) != 1 {
		return nil, nil, trackerStructureCode, fmt.Sprintf("expected exactly one mermaid block in the Status section, found %d", len(blocks))
	}
	nodeUnit := make(map[string]int)
	var fencedIDs []string
	for _, line := range blocks[0] {
		if match := mermaidClassPattern.FindStringSubmatch(line); match != nil {
			if match[2] == fencedClass {
				fencedIDs = append(fencedIDs, strings.Split(match[1], ",")...)
			}
			continue
		}
		if mermaidClassStart.MatchString(line) {
			// A fence could hide in a class line this tool can't read.
			return nil, nil, trackerStructureCode, fmt.Sprintf("class line does not parse: %s", strings.TrimSpace(line))
		}
		match := mermaidNodePattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		reference := mermaidReferencePattern.FindStringSubmatch(match[2] + match[3])
		if reference == nil || reference[1] != "" || !strings.HasPrefix(reference[0], "#") {
			continue
		}
		number, err := strconv.Atoi(reference[2])
		if err != nil || number <= 0 {
			continue
		}
		if previous, mapped := nodeUnit[match[1]]; mapped && previous != number {
			return nil, nil, trackerStructureCode, fmt.Sprintf("node %s is labeled with both #%d and #%d", match[1], previous, number)
		}
		nodeUnit[match[1]] = number
	}
	drawn := make(map[int]bool, len(nodeUnit))
	for _, number := range nodeUnit {
		drawn[number] = true
	}
	for _, number := range listed {
		if !drawn[number] {
			// A unit drawn inline on an edge or with a `:::` class could
			// carry a fence this tool can't see.
			return nil, nil, trackerStructureCode, fmt.Sprintf("unit #%d has no node line of the form id[\"#N ...\"]", number)
		}
	}
	fenced = make(map[int]bool)
	for _, id := range fencedIDs {
		if number, mapped := nodeUnit[id]; mapped && seen[number] {
			fenced[number] = true
		}
	}
	return listed, fenced, "", ""
}

// mermaidBlocks returns the lines of each fenced code block in a section
// whose info string is mermaid. A block left open runs to the section's end,
// since an open fence also hides the headings that would end the section.
func mermaidBlocks(section string) [][]string {
	var blocks [][]string
	var current []string
	inFence, mermaid := false, false
	fenceCharacter, fenceLength := byte(0), 0
	for _, line := range strings.Split(section, "\n") {
		character, length, closing, isFence := markdownFence(line, inFence, fenceCharacter, fenceLength)
		switch {
		case !inFence && isFence:
			inFence, fenceCharacter, fenceLength = true, character, length
			info := strings.Fields(strings.TrimLeft(strings.TrimSpace(line), string(character)))
			mermaid = len(info) > 0 && info[0] == "mermaid"
			current = []string{}
		case inFence && closing:
			if mermaid {
				blocks = append(blocks, current)
			}
			inFence, mermaid = false, false
		case inFence:
			current = append(current, strings.TrimRight(line, "\r"))
		}
	}
	if inFence && mermaid {
		blocks = append(blocks, current)
	}
	return blocks
}
