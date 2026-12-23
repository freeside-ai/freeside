package collector

import (
	"context"
	"fmt"
	"sort"
	"time"
)

const (
	UnitSchemaVersion = 2

	MemberUnknown = "UNKNOWN"
)

const readFailureCode = "read-failure"

type UnitConfig struct {
	Repository   Repository
	Issue        int
	OutputDir    string
	PageSize     int
	PageCap      int
	AppAccountID int64
}

type UnitSnapshot struct {
	SchemaVersion        int                   `json:"schema_version"`
	Repository           string                `json:"repository"`
	StartedAt            time.Time             `json:"started_at"`
	CompletedAt          time.Time             `json:"completed_at"`
	Issue                int                   `json:"issue"`
	Title                string                `json:"title"`
	Complete             bool                  `json:"complete"`
	Dependencies         []UnitDependency      `json:"dependencies"`
	UnknownRelationships []UnknownRelationship `json:"unknown_relationships"`
	ClaimState           UnitMember            `json:"claim_state"`
	Trackers             []UnitTracker         `json:"trackers"`
	Unknowns             []Ambiguity           `json:"unknowns"`
}

type UnitDependency struct {
	Kind         string             `json:"kind"`
	Relationship string             `json:"relationship"`
	Targets      []DependencyTarget `json:"targets"`
	Line         string             `json:"line"`
}

type UnknownRelationship struct {
	Issue  int    `json:"issue"`
	Line   string `json:"line"`
	Reason string `json:"reason"`
}

type UnitMember struct {
	Number             int                   `json:"number"`
	Title              string                `json:"title"`
	State              string                `json:"state"`
	Milestone          string                `json:"milestone"`
	Deferral           bool                  `json:"deferral"`
	OrderingClaim      *ContractClaim        `json:"ordering_claim"`
	Claims             []ContractClaim       `json:"claims"`
	LegacyPullRequests []int                 `json:"legacy_pull_requests"`
	Reservations       []ContractReservation `json:"reservations"`
	Stamp              ForgeStamp            `json:"stamp"`
}

type UnitTracker struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Milestone string `json:"milestone"`
}

// RunUnit collects the coordination report for one issue and writes its
// artifacts. It returns 0 when every read finished and every Dependencies
// line was typed, 3 when every read finished and at least one line is an
// UNKNOWN relationship, 2 when any other UNKNOWN entry exists (artifacts are
// still written), and 1 with an error for a hard failure.
func RunUnit(ctx context.Context, config UnitConfig, runner QueryRunner, clock func() time.Time) (int, error) {
	snapshot, err := CollectUnit(ctx, config, runner, clock)
	if err != nil {
		return 1, err
	}
	if err := WriteUnitArtifacts(config.OutputDir, snapshot); err != nil {
		return 1, err
	}
	if len(snapshot.Unknowns) > 0 {
		return 2, nil
	}
	if len(snapshot.UnknownRelationships) > 0 {
		return 3, nil
	}
	return 0, nil
}

func CollectUnit(ctx context.Context, config UnitConfig, runner QueryRunner, clock func() time.Time) (UnitSnapshot, error) {
	if config.Issue <= 0 || config.Issue > MaxGraphQLInt {
		return UnitSnapshot{}, fmt.Errorf("issue number must be between 1 and %d", MaxGraphQLInt)
	}
	if config.PageSize <= 0 {
		config.PageSize = defaultPageSize
	}
	if config.PageCap <= 0 {
		config.PageCap = defaultPageCap
	}
	c := &collector{
		config: Config{Repository: config.Repository, PageSize: config.PageSize, PageCap: config.PageCap, AppAccountID: config.AppAccountID},
		runner: runner,
	}
	startedAt := clock().UTC()

	openIssues, err := c.fetchOpenIssues(ctx)
	if err != nil {
		return UnitSnapshot{}, err
	}
	inventoryComplete := !c.hasAmbiguity("page-cap-truncation", "open issues")
	open := make(map[int]graphIssue, len(openIssues))
	for _, issue := range openIssues {
		open[issue.Number] = issue
		if *issue.Labels.PageInfo.HasNextPage {
			c.ambiguous("label-truncation", fmt.Sprintf("issue #%d labels", issue.Number), "more labels exist than one page holds; its classification is unknown")
		}
	}
	assigned, found := open[config.Issue]
	if !found {
		if !inventoryComplete {
			return UnitSnapshot{}, fmt.Errorf("issue #%d is not in the open-issue inventory, which stopped at the page cap", config.Issue)
		}
		return UnitSnapshot{}, fmt.Errorf("issue #%d is not an open issue", config.Issue)
	}
	openPullRequests, pullRequestsComplete := c.fetchClaimingPullRequests(ctx)

	snapshot := UnitSnapshot{
		SchemaVersion: UnitSchemaVersion,
		Repository:    config.Repository.String(),
		StartedAt:     startedAt,
		Issue:         config.Issue,
		Title:         assigned.Title,
		Trackers:      []UnitTracker{},
	}
	snapshot.Dependencies, snapshot.UnknownRelationships = assignedDependencies(assigned)
	snapshot.ClaimState, err = c.collectMember(ctx, assigned, openPullRequests, pullRequestsComplete, startedAt)
	if err != nil {
		return UnitSnapshot{}, err
	}

	for _, number := range c.contractTrackers(openIssues)[config.Issue] {
		tracker := UnitTracker{Number: number, Title: open[number].Title}
		if open[number].Milestone != nil {
			tracker.Milestone = open[number].Milestone.Title
		}
		snapshot.Trackers = append(snapshot.Trackers, tracker)
	}

	snapshot.Unknowns = c.sortedAmbiguities()
	snapshot.Complete = len(snapshot.Unknowns) == 0
	snapshot.CompletedAt = clock().UTC()
	return snapshot, nil
}

func (c *collector) fetchClaimingPullRequests(ctx context.Context) ([]OpenPullRequest, bool) {
	before := len(c.ambiguities)
	openPullRequests, err := c.fetchOpenPullRequests(ctx)
	if err != nil {
		c.ambiguous(readFailureCode, "open pull requests", err.Error())
	}
	for i := range openPullRequests {
		linked, err := c.fetchPullRequestClosingIssues(ctx, openPullRequests[i].Number)
		if err != nil {
			c.ambiguous(readFailureCode, fmt.Sprintf("pull request #%d linked issues", openPullRequests[i].Number), err.Error())
			continue
		}
		openPullRequests[i].LinkedIssues = linked
	}
	// The shared fetchers flag duplicate Scope lines and sections for the
	// merged-PR report. This report reads no scope, so they are not its
	// ambiguities.
	c.dropAmbiguities("parse-collision")
	return openPullRequests, len(c.ambiguities) == before
}

func assignedDependencies(assigned graphIssue) ([]UnitDependency, []UnknownRelationship) {
	dependencies := []UnitDependency{}
	unknown := []UnknownRelationship{}
	sections := extractSections(assigned.Body, "Dependencies")
	if len(sections) != 1 {
		unknown = append(unknown, UnknownRelationship{
			Issue: assigned.Number, Reason: fmt.Sprintf("expected exactly one Dependencies section, found %d", len(sections)),
		})
	}
	for _, section := range sections {
		for _, entry := range parseDependencies(section) {
			switch entry.kind {
			case dependencyRetired:
			case dependencyUnknown:
				unknown = append(unknown, UnknownRelationship{Issue: assigned.Number, Line: entry.line, Reason: entry.reason})
			default:
				dependencies = append(dependencies, UnitDependency{
					Kind: entry.kind, Relationship: entry.relationship,
					Targets: append([]DependencyTarget{}, entry.targets...), Line: entry.line,
				})
			}
		}
	}
	return dependencies, unknown
}

func (c *collector) collectMember(ctx context.Context, issue graphIssue, openPullRequests []OpenPullRequest, pullRequestsComplete bool, now time.Time) (UnitMember, error) {
	before := len(c.ambiguities)
	comments, err := c.fetchIssueComments(ctx, issue.Number)
	if err != nil {
		c.ambiguous(readFailureCode, fmt.Sprintf("issue #%d comments", issue.Number), err.Error())
	}
	var markers []MarkerComment
	for _, comment := range comments {
		if marker, keep := c.parseMarkerComment(issue.Number, comment, openPullRequests); keep && c.countsMarker(marker) {
			markers = append(markers, marker)
		}
	}
	sort.SliceStable(markers, func(i, j int) bool {
		if markers[i].CreatedAt != markers[j].CreatedAt {
			return markers[i].CreatedAt < markers[j].CreatedAt
		}
		return markers[i].Stamp.DatabaseID < markers[j].Stamp.DatabaseID
	})
	unit, err := deriveContractState(issue, markers, openPullRequests, c.config.AppAccountID, now)
	if err != nil {
		return UnitMember{}, err
	}
	c.reportUntrustedPullRequests(unit)
	member := UnitMember{
		Number: unit.Number, Title: unit.Title, State: unit.State, Milestone: unit.Milestone, Deferral: unit.Deferral,
		OrderingClaim: unit.OrderingClaim, Claims: unit.Claims, LegacyPullRequests: unit.LegacyPullRequests,
		Reservations: unit.Reservations, Stamp: unit.Stamp,
	}
	if !pullRequestsComplete || len(c.ambiguities) > before {
		member.State = MemberUnknown
		member.OrderingClaim = nil
	}
	return member, nil
}
