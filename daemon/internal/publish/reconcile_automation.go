package publish

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type AutomationPull struct {
	NodeID                    string
	CreatedAt                 time.Time
	Labels                    []string
	Timeline                  []timelineChange
	Number                    int
	UpdatedAt                 time.Time
	Open, Draft, Approved     bool
	BaseRef, HeadRef, HeadSHA string
	HeadRepositoryID          int64
	MergedAt                  *time.Time
	MergeCommit               string
	History                   []AutomationChange
}

type AutomationChange struct {
	ID            string
	At            time.Time
	ActorID       int64
	Kind          domain.AutomationEventKind
	Before, After string
}

type AutomationWatch struct {
	Repo            string
	Scope           domain.AutomationScope
	OwnerID, Cutoff int64
	Known           map[int]bool
}

func (r *AutomationReader) Discover(ctx context.Context, w AutomationWatch) ([]AutomationPull, error) {
	repo, err := parseTransportRepo(w.Repo)
	if err != nil || w.Scope.Validate() != nil || w.OwnerID <= 0 || w.Cutoff <= 0 {
		return nil, errors.New("invalid automation watch")
	}
	s := automationScan{r.forge, repo, w.Scope.RepositoryID, w.OwnerID}
	if err := s.verifyRepository(ctx); err != nil {
		return nil, err
	}
	states := []string{"all"}
	if w.Scope.Role == domain.LandApprovedPRs {
		states = append(states, "open")
	}
	listed := map[int]automationPR{}
	numbers := map[string]int{}
	membership := map[string]map[int]bool{}
	var pages []automationPage
	for _, state := range states {
		batch, err := s.list(ctx, state, w.Cutoff)
		if err != nil {
			return nil, err
		}
		pages = append(pages, batch...)
		seen := map[int]bool{}
		membership[state] = seen
		for _, page := range batch {
			for _, p := range page.pulls {
				if seen[p.Number] || (numbers[p.NodeID] != 0 && numbers[p.NodeID] != p.Number) {
					return nil, errors.New("duplicate pull across automation pages")
				}
				numbers[p.NodeID] = p.Number
				seen[p.Number] = true
				if old, ok := listed[p.Number]; ok && !reflect.DeepEqual(old, p) {
					return nil, errors.New("automation pull changed between collections")
				}
				listed[p.Number] = p
			}
		}
	}
	for n := range w.Known {
		if _, ok := listed[n]; !ok {
			listed[n] = automationPR{Number: n}
		}
	}
	var pulls []AutomationPull
	var failures []error
	for _, n := range slices.Sorted(maps.Keys(listed)) {
		p := listed[n]
		if !w.Known[n] && p.Updated.Unix() < w.Cutoff && (w.Scope.Role == domain.MergeCleanup || p.State == "closed") {
			continue
		}
		pull, err := s.observe(ctx, w, p)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			failures = append(failures, fmt.Errorf("PR %d: %w", n, err))
			continue
		}
		if pull.Number != 0 {
			if (pull.UpdatedAt.Unix() >= w.Cutoff && !membership["all"][n]) ||
				(pull.Open && !membership["open"][n]) {
				failures = append(failures, fmt.Errorf("PR %d missing from automation collection", n))
			}
			pulls = append(pulls, pull)
		}
	}
	for _, page := range pages {
		check, err := s.page(ctx, page.collection, page.path, page.number, page)
		if err != nil {
			return nil, err
		}
		if check.next != page.next || check.last != page.last || !reflect.DeepEqual(check.pulls, page.pulls) {
			return nil, errors.New("automation collection shifted during scan")
		}
	}
	if err := s.verifyRepository(ctx); err != nil {
		return nil, err
	}
	return pulls, errors.Join(failures...)
}

var ErrAutomationActorMissing = errors.New("missing automation actor")

func (r *AutomationReader) ClosedLanding(ctx context.Context, w AutomationWatch, closed AutomationPull) (AutomationPull, error) {
	s, err := r.landingScan(w)
	if err != nil || closed.Open || closed.Number <= 0 || closed.UpdatedAt.IsZero() {
		return AutomationPull{}, errLandingRead
	}
	p, err := s.detail(ctx, closed.Number)
	if err != nil || p.State != "closed" || !p.Updated.Equal(closed.UpdatedAt) {
		return AutomationPull{}, errors.Join(err, errLandingRead)
	}
	if err := s.validateRefs(p); err != nil {
		return AutomationPull{}, err
	}
	closed.HeadRef, closed.HeadSHA, closed.HeadRepositoryID = "refs/heads/"+p.Head.Ref, p.Head.SHA, p.Head.Repo.ID
	closed.BaseRef = "refs/heads/" + p.Base.Ref
	closed.History, err = s.history(ctx, p, &closed.Timeline)
	return closed, err
}

func (s automationScan) observe(ctx context.Context, w AutomationWatch, listed automationPR) (AutomationPull, error) {
	var pull AutomationPull
	landing := w.Scope.Role == domain.LandApprovedPRs
	if landing && listed.State == "closed" {
		return AutomationPull{Number: listed.Number, UpdatedAt: listed.Updated}, nil
	}
	if !landing && (listed.State == "open" || (listed.MergedAt != nil && listed.MergedAt.Unix() < w.Cutoff)) {
		return pull, nil
	}
	p := listed
	var err error
	if landing || !w.Known[p.Number] || listed.State == "" {
		p, err = s.detail(ctx, listed.Number)
		if err != nil {
			return pull, err
		}
		if listed.State != "" && (listed.NodeID != p.NodeID || listed.State != p.State ||
			!listed.Updated.Equal(p.Updated) || !reflect.DeepEqual(listed.MergedAt, p.MergedAt)) {
			return pull, errors.New("automation pull changed since listing")
		}
	}
	if landing && p.State == "closed" {
		return AutomationPull{Number: p.Number, UpdatedAt: p.Updated}, nil
	}
	if !landing && (p.MergedAt == nil || p.MergedAt.Unix() < w.Cutoff) {
		return pull, nil
	}
	if err := s.validateRefs(p); err != nil {
		return pull, err
	}
	if listed.State != "" && (listed.Draft == nil || *listed.Draft != *p.Draft || listed.Labels == nil ||
		listed.Head != p.Head || listed.Base != p.Base || listed.approved() != p.approved() ||
		(p.MergedAt != nil && listed.MergeCommit != p.MergeCommit)) {
		return pull, errors.New("automation pull target changed since listing")
	}
	pull = AutomationPull{
		Number: p.Number, UpdatedAt: p.Updated, Open: p.State == "open", Draft: *p.Draft, Approved: p.approved(),
		BaseRef: "refs/heads/" + p.Base.Ref, HeadRef: "refs/heads/" + p.Head.Ref, HeadSHA: p.Head.SHA,
		HeadRepositoryID: p.Head.Repo.ID, MergedAt: p.MergedAt, MergeCommit: p.MergeCommit,
	}
	if landing {
		pull.NodeID, pull.CreatedAt = p.NodeID, p.Created
		for _, label := range p.Labels {
			if label.Name == "" || slices.ContainsFunc(pull.Labels, func(name string) bool { return strings.EqualFold(name, label.Name) }) {
				return AutomationPull{}, errors.New("invalid pull labels")
			}
			pull.Labels = append(pull.Labels, label.Name)
		}
		pull.History, err = s.history(ctx, p, &pull.Timeline)
	}
	return pull, err
}

const automationTimeline = `query($owner:String!, $repo:String!, $number:Int!, $cursor:String) {
 repository(owner:$owner,name:$repo) {
  databaseId
  pullRequest(number:$number) {
   id updatedAt headRefOid baseRefName headRefName state
   timelineItems(first:100,after:$cursor,itemTypes:[LABELED_EVENT,UNLABELED_EVENT,HEAD_REF_FORCE_PUSHED_EVENT]) {
    totalCount pageInfo { hasNextPage endCursor }
    nodes {
     __typename
     ... on LabeledEvent { id createdAt actor { ...identity } label { name } labelable { ... on PullRequest { id } } }
     ... on UnlabeledEvent { id createdAt actor { ...identity } label { name } labelable { ... on PullRequest { id } } }
     ... on HeadRefForcePushedEvent { id createdAt actor { ...identity } pullRequest { id } beforeCommit { oid } afterCommit { oid } }
    }
   }
  }
 }
}
fragment identity on Actor { __typename login ... on User { databaseId } ... on Bot { databaseId } }`

type landingActor struct {
	Type       string `json:"__typename"`
	Login      string
	DatabaseID int64
}

type timelineChange struct {
	Type                      string `json:"__typename"`
	ID                        string
	CreatedAt                 time.Time
	Actor                     landingActor
	Label                     struct{ Name string }
	Labelable, PullRequest    struct{ ID string }
	BeforeCommit, AfterCommit struct{ OID string }
}

func (v timelineChange) change(p automationPR) (AutomationChange, error) {
	c := AutomationChange{ID: v.ID, At: v.CreatedAt.UTC(), ActorID: v.Actor.DatabaseID}
	if strings.TrimSpace(c.ID) == "" || c.At.IsZero() || c.At.After(p.Updated) {
		return c, errors.New("invalid timeline event")
	}
	switch v.Type {
	case "LabeledEvent", "UnlabeledEvent":
		if v.Labelable.ID != p.NodeID || v.Label.Name == "" {
			return c, errors.New("mismatched label provenance")
		}
		if !strings.EqualFold(v.Label.Name, "approved") {
			return AutomationChange{}, nil
		}
		c.Kind = domain.ApprovalObserved
		if v.Type == "UnlabeledEvent" {
			c.Kind = domain.WithdrawalObserved
		}
	case "HeadRefForcePushedEvent":
		if v.PullRequest.ID != p.NodeID || !validCommitSHA(v.BeforeCommit.OID) || !validCommitSHA(v.AfterCommit.OID) || v.BeforeCommit.OID == v.AfterCommit.OID {
			return c, errors.New("unproven push transition")
		}
		c.Kind, c.Before, c.After = domain.HeadChangeObserved, v.BeforeCommit.OID, v.AfterCommit.OID
	default:
		return c, errors.New("unexpected automation timeline event")
	}
	if c.ActorID <= 0 {
		return c, ErrAutomationActorMissing
	}
	return c, nil
}

func (s automationScan) timeline(ctx context.Context, p automationPR, all *[]timelineChange) ([]AutomationChange, error) {
	changes, err := s.history(ctx, p, all)
	if err != nil {
		return nil, err
	}
	if !slices.IsSortedFunc(*all, func(a, b timelineChange) int { return a.CreatedAt.Compare(b.CreatedAt) }) {
		return nil, domain.ErrAutomationDenied
	}
	return changes, nil
}

func (s automationScan) history(ctx context.Context, p automationPR, timeline *[]timelineChange) ([]AutomationChange, error) {
	var cursor *string
	var changes []AutomationChange
	seen := map[string]timelineChange{}
	cursors := map[string]bool{}
	total := -1
	for page := 0; page < automationPageLimit; page++ {
		var response struct {
			Errors []any
			Data   struct {
				Repository struct {
					DatabaseID  int64
					PullRequest struct {
						ID, HeadRefOID, BaseRefName, HeadRefName, State string
						UpdatedAt                                       time.Time
						TimelineItems                                   struct {
							TotalCount *int
							PageInfo   struct {
								HasNextPage *bool
								EndCursor   string
							}
							Nodes []timelineChange
						}
					}
				}
			}
		}
		body := map[string]any{"query": automationTimeline, "variables": map[string]any{"owner": s.repo.owner, "repo": s.repo.name, "number": p.Number, "cursor": cursor}}
		if _, _, err := s.read(ctx, "/graphql", "", body, &response); err != nil {
			return nil, err
		}
		pr := response.Data.Repository.PullRequest
		state := strings.ToUpper(p.State)
		if p.MergedAt != nil {
			state = "MERGED"
		}
		t := pr.TimelineItems
		if len(response.Errors) > 0 || response.Data.Repository.DatabaseID != s.repositoryID || pr.ID != p.NodeID || pr.HeadRefOID != p.Head.SHA || pr.BaseRefName != p.Base.Ref || pr.HeadRefName != p.Head.Ref ||
			pr.State != state || !pr.UpdatedAt.Equal(p.Updated) || t.Nodes == nil || t.TotalCount == nil || t.PageInfo.HasNextPage == nil ||
			(page > 0 && total != *t.TotalCount) {
			return nil, errors.New("incomplete or mismatched pull history")
		}
		total = *t.TotalCount
		for _, node := range t.Nodes {
			if prior, ok := seen[node.ID]; ok {
				if prior != node {
					return nil, errors.New("conflicting timeline event")
				}
				continue
			}
			change, err := node.change(p)
			if err != nil {
				return nil, err
			}
			seen[node.ID] = node
			*timeline = append(*timeline, node)
			if change.ID != "" {
				changes = append(changes, change)
			}
		}
		if !*t.PageInfo.HasNextPage {
			if len(seen) != total {
				return nil, errors.New("incomplete timeline")
			}
			return changes, nil
		}
		next := t.PageInfo.EndCursor
		if next == "" || cursors[next] || len(t.Nodes) == 0 {
			return nil, errors.New("invalid timeline cursor")
		}
		cursors[next] = true
		cursor = &next
	}
	return nil, errors.New("automation history page limit")
}
