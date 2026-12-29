package publish

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
)

type LandingTarget struct {
	Branch, Tip, Reviewer, Permission, HandBack string
	CompletionMarker                            string
	Policy                                      domain.Digest
}

func (t LandingTarget) HandedBack(labels []string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return strings.EqualFold(label, t.HandBack) })
}

func (t LandingTarget) label(name string) string {
	switch {
	case strings.EqualFold(name, "approved"):
		return "approved"
	case strings.EqualFold(name, t.HandBack):
		return t.HandBack
	}
	return name
}

type LandingRun struct {
	ID, Workflow, Number int64
	Attempt              int
	Head, BaseBranch     string
	Jobs                 []CheckJob
}

type LandingFacts struct {
	Facts        landreadiness.Facts
	ActorID      int64
	Permission   string
	ReviewerIDs  []int64
	Runs         []LandingRun
	LastHandBack time.Time
}

var errLandingRead = errors.New("incomplete or inconsistent landing facts")

func (r *AutomationReader) landingScan(w AutomationWatch) (automationScan, error) {
	repo, err := parseTransportRepo(w.Repo)
	if err != nil || w.Scope.Validate() != nil || w.Scope.Role != domain.LandApprovedPRs || w.OwnerID < 1 {
		return automationScan{}, errLandingRead
	}
	return automationScan{r.forge, repo, w.Scope.RepositoryID, w.OwnerID}, nil
}

func (r *AutomationReader) LandingTarget(ctx context.Context, w AutomationWatch) (LandingTarget, error) {
	s, err := r.landingScan(w)
	if err != nil {
		return LandingTarget{}, err
	}
	var repo struct {
		automationRepo
		Branch string `json:"default_branch"`
	}
	prefix := "/repos/" + w.Repo
	if _, _, err = s.read(ctx, prefix, "", nil, &repo); err != nil {
		return LandingTarget{}, err
	}
	if !s.matches(repo.automationRepo) || !validBranchName(repo.Branch) {
		return LandingTarget{}, errLandingRead
	}
	tip, err := s.branch(ctx, repo.Branch)
	if err != nil {
		return LandingTarget{}, err
	}
	var file struct {
		Path, Type, Encoding, Content string
		Size                          *int
	}
	if _, _, err = s.read(ctx, prefix+"/contents/AGENTS.md?ref="+tip, "", nil, &file); err != nil {
		return LandingTarget{}, err
	}
	data, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil || file.Path != "AGENTS.md" || file.Type != "file" || file.Encoding != "base64" || file.Size == nil || *file.Size != len(data) || !utf8.Valid(data) {
		return LandingTarget{}, errLandingRead
	}
	return landingRecord(repo.Branch, tip, string(data))
}

var completionMarker = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func landingRecord(branch, tip, body string) (LandingTarget, error) {
	fields := map[string]string{}
	found, inside := false, false
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "## ") {
			inside = line == "## Landing Record"
			if inside && found {
				return LandingTarget{}, errLandingRead
			}
			found = found || inside
		}
		if !inside || !strings.HasPrefix(line, "- **") {
			continue
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "- **"), ":** ")
		if !ok {
			continue
		}
		if _, duplicate := fields[key]; duplicate {
			return LandingTarget{}, errLandingRead
		}
		if key == "Approval" && value == "`approved`, added by a collaborator with the Approver" {
			fields[key] = "approved"
		} else if strings.HasPrefix(value, "`") && strings.HasSuffix(value, "`.") && strings.Count(value, "`") == 2 {
			fields[key] = value[1 : len(value)-2]
		} else {
			fields[key] = ""
		}
	}
	t := LandingTarget{Branch: branch, Tip: tip, Policy: domain.Digest(contentaddr.Sum([]byte(body))), Reviewer: fields["Reviewer"], Permission: fields["Approver permission"], HandBack: fields["Hand-back"]}
	if t.Reviewer != "none" {
		t.CompletionMarker = fields["Reviewer completion marker"]
		if validateOwnerLogin(t.Reviewer) != nil || !completionMarker.MatchString(t.CompletionMarker) {
			return LandingTarget{}, errLandingRead
		}
	}
	if fields["Mechanism"] != "label" || fields["Approval"] != "approved" || t.HandBack == "" || strings.EqualFold(t.HandBack, "approved") || t.Reviewer == "" || !slices.Contains([]string{"write", "maintain", "admin"}, t.Permission) {
		return LandingTarget{}, errLandingRead
	}
	return t, nil
}

func (s automationScan) branch(ctx context.Context, name string) (string, error) {
	var ref struct {
		Ref    string
		Object struct{ Type, SHA string }
	}
	if _, _, err := s.read(ctx, "/repos/"+s.repo.path()+"/git/ref/heads/"+url.PathEscape(name), "", nil, &ref); err != nil {
		return "", err
	}
	if ref.Ref != "refs/heads/"+name || ref.Object.Type != "commit" || !validCommitSHA(ref.Object.SHA) {
		return "", errLandingRead
	}
	return ref.Object.SHA, nil
}

func (r *AutomationReader) LandingFacts(ctx context.Context, w AutomationWatch, p AutomationPull, event string, t LandingTarget) (LandingFacts, error) {
	var out LandingFacts
	s, err := r.landingScan(w)
	if err != nil {
		return out, err
	}
	current, err := r.LandingTarget(ctx, w)
	if err != nil || current != t {
		return out, errLandingRead
	}
	detail, err := s.detail(ctx, p.Number)
	if err != nil {
		return out, err
	}
	fresh, err := s.observe(ctx, w, detail)
	if err != nil || !reflect.DeepEqual(fresh, p) || !p.Open || p.HeadRepositoryID != w.Scope.RepositoryID || p.BaseRef != "refs/heads/"+t.Branch || detail.Base.SHA != t.Tip || p.CreatedAt.IsZero() || p.CreatedAt.After(p.UpdatedAt) {
		return out, errLandingRead
	}
	head, err := s.branch(ctx, detail.Head.Ref)
	if err != nil || head != p.HeadSHA {
		return out, errLandingRead
	}
	f := &out.Facts
	*f = landreadiness.Facts{Draft: p.Draft, BaseBranch: t.Branch, DefaultBranch: t.Branch, Head: head, CreatedAt: p.CreatedAt.UTC().Format(time.RFC3339), ApprovalLabel: "approved", HandBackLabel: t.HandBack, ApproverPermission: t.Permission, Reviewer: t.Reviewer, OpenThreads: new(uint64), CompletedReviews: []string{}, CIRuns: []landreadiness.Run{}}
	for _, label := range p.Labels {
		f.Labels = append(f.Labels, t.label(label))
	}
	var approver landingActor
	for _, node := range p.Timeline {
		actor := node.Actor
		if actor.Login == "" || actor.DatabaseID <= 0 || node.CreatedAt.Before(p.CreatedAt) {
			return out, errLandingRead
		}
		v := landreadiness.Event{At: node.CreatedAt.UTC().Format(time.RFC3339), Label: t.label(node.Label.Name), Actor: actor.Login, Commit: "-"}
		switch node.Type {
		case "HeadRefForcePushedEvent":
			v.Kind, v.Label, v.Commit = "head_ref_force_pushed", "-", node.AfterCommit.OID
		case "UnlabeledEvent":
			v.Kind = "unlabeled"
		case "LabeledEvent":
			v.Kind = "labeled"
			if v.Label == t.HandBack && node.CreatedAt.After(out.LastHandBack) {
				out.LastHandBack = node.CreatedAt
			}
			if node.ID == event && v.Label == "approved" {
				if actor.Type != "User" || strings.ContainsAny(actor.Login, "/\\?#%") || actor.Login == "." || actor.Login == ".." {
					return out, errLandingRead
				}
				approver = actor
			}
		default:
			return out, errLandingRead
		}
		f.Timeline = append(f.Timeline, v)
	}
	if approver.DatabaseID <= 0 {
		return out, errLandingRead
	}
	if err = s.reviewFacts(ctx, p, t, &out); err != nil {
		return out, err
	}
	if err = s.runFacts(ctx, p, &out); err != nil {
		return out, err
	}
	var role struct {
		Permission string
		User       struct {
			ID          int64
			Login, Type string
		}
	}
	if _, _, err = s.read(ctx, "/repos/"+w.Repo+"/collaborators/"+url.PathEscape(approver.Login)+"/permission", "", nil, &role); err != nil {
		return out, err
	}
	if role.User.ID != approver.DatabaseID || role.User.Type != "User" || role.User.Login != approver.Login {
		return out, errLandingRead
	}
	out.ActorID, out.Permission = approver.DatabaseID, role.Permission
	f.Roles = []landreadiness.Role{{Login: approver.Login, Permission: role.Permission}}
	return out, nil
}

type landingReviewNode struct {
	ID, Body   string
	IsResolved *bool
	Author     landingActor
}

func (n landingReviewNode) completed(t LandingTarget, head string) bool {
	if n.Author.Type != "Bot" || n.Author.DatabaseID <= 0 || !strings.EqualFold(strings.TrimSuffix(n.Author.Login, "[bot]"), t.Reviewer) {
		return false
	}
	marker := "<!-- " + t.CompletionMarker + " -->"
	seen, completed := false, false
	for line := range strings.SplitSeq(n.Body, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == marker {
			seen = true
		}
		if strings.HasPrefix(line, "**Completed**") {
			if completed || strings.Count(line, "`") != 2 || !strings.Contains(line, "`"+head+"`") {
				return false
			}
			completed = true
		}
	}
	return seen && completed
}

func (s automationScan) reviewFacts(ctx context.Context, p AutomationPull, t LandingTarget, out *LandingFacts) error {
	for _, threads := range []bool{true, false} {
		selection := "comments(first:100,after:$cursor){totalCount pageInfo{hasNextPage endCursor} nodes{id body author{__typename login ... on Bot{databaseId}}}}"
		if threads {
			selection = "reviewThreads(first:100,after:$cursor){totalCount pageInfo{hasNextPage endCursor} nodes{id isResolved}}"
		} else if t.Reviewer == "none" {
			continue
		}
		query := `query($owner:String!,$repo:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$repo){databaseId pullRequest(number:$number){id headRefOid updatedAt items:` + selection + "}}}"
		var cursor *string
		seen := map[string]bool{}
		total := -1
		for page := 1; ; page++ {
			var response struct {
				Errors []any
				Data   struct {
					Repository struct {
						DatabaseID  int64
						PullRequest struct {
							ID, HeadRefOID string
							UpdatedAt      time.Time
							Items          struct {
								TotalCount *int
								PageInfo   struct {
									HasNextPage *bool
									EndCursor   string
								}
								Nodes []landingReviewNode
							}
						}
					}
				}
			}
			body := map[string]any{"query": query, "variables": map[string]any{"owner": s.repo.owner, "repo": s.repo.name, "number": p.Number, "cursor": cursor}}
			if _, _, err := s.read(ctx, "/graphql", "", body, &response); err != nil {
				return err
			}
			pr := response.Data.Repository.PullRequest
			items := pr.Items
			if len(response.Errors) > 0 || response.Data.Repository.DatabaseID != s.repositoryID || pr.ID != p.NodeID || pr.HeadRefOID != p.HeadSHA || !pr.UpdatedAt.Equal(p.UpdatedAt) || items.TotalCount == nil || items.Nodes == nil || items.PageInfo.HasNextPage == nil || (page > 1 && total != *items.TotalCount) {
				return errLandingRead
			}
			total = *items.TotalCount
			for _, n := range items.Nodes {
				if n.ID == "" || seen[n.ID] {
					return errLandingRead
				}
				seen[n.ID] = true
				if threads {
					if n.IsResolved == nil {
						return errLandingRead
					}
					if !*n.IsResolved {
						*out.Facts.OpenThreads++
					}
				} else if n.completed(t, p.HeadSHA) {
					out.Facts.CompletedReviews = append(out.Facts.CompletedReviews, p.HeadSHA)
					out.ReviewerIDs = append(out.ReviewerIDs, n.Author.DatabaseID)
				}
			}
			if !*items.PageInfo.HasNextPage {
				if len(seen) != total {
					return errLandingRead
				}
				break
			}
			if page >= automationPageLimit || len(items.Nodes) == 0 || items.PageInfo.EndCursor == "" || len(seen) >= total {
				return errLandingRead
			}
			cursor = &items.PageInfo.EndCursor
		}
	}
	return nil
}

func (s automationScan) runFacts(ctx context.Context, p AutomationPull, out *LandingFacts) error {
	branch := strings.TrimPrefix(p.HeadRef, "refs/heads/")
	reader := &Reconciler{forge: s.forge, checkReads: map[string]checkReadCacheEntry{}}
	seen := map[int64]bool{}
	total := -1
	for page := 1; page <= 10; page++ {
		var runs struct {
			Total *int `json:"total_count"`
			Runs  []struct {
				ID         int64
				Workflow   int64 `json:"workflow_id"`
				Number     int64 `json:"run_number"`
				Attempt    int   `json:"run_attempt"`
				Event      string
				Head       string    `json:"head_sha"`
				Branch     string    `json:"head_branch"`
				Created    time.Time `json:"created_at"`
				Repository automationRepo
				HeadRepo   automationRepo `json:"head_repository"`
				Pulls      []struct {
					Number int
					Base   struct {
						Ref  string
						Repo struct{ ID int64 }
					}
				} `json:"pull_requests"`
			} `json:"workflow_runs"`
		}
		path := fmt.Sprintf("/repos/%s/actions/runs?event=pull_request&branch=%s&per_page=100&page=%d", s.repo.path(), url.QueryEscape(branch), page)
		if _, _, err := s.read(ctx, path, "", nil, &runs); err != nil {
			return err
		}
		if runs.Total == nil || runs.Runs == nil || *runs.Total > 1000 || (page > 1 && total != *runs.Total) {
			return errLandingRead
		}
		total = *runs.Total
		for _, v := range runs.Runs {
			if v.ID <= 0 || seen[v.ID] || v.Workflow <= 0 || v.Number <= 0 || v.Attempt <= 0 || v.Created.IsZero() || !s.matches(v.Repository) || v.Event != "pull_request" || v.Branch != branch || !validCommitSHA(v.Head) {
				return errLandingRead
			}
			seen[v.ID] = true
			if v.Created.Before(p.CreatedAt) {
				continue
			}
			if !s.matches(v.HeadRepo) || len(v.Pulls) != 1 || v.Pulls[0].Number != p.Number {
				return errLandingRead
			}
			out.Facts.CIRuns = append(out.Facts.CIRuns, landreadiness.Run{Head: v.Head, CreatedAt: v.Created.UTC().Format(time.RFC3339)})
			if v.Head == p.HeadSHA {
				base := v.Pulls[0].Base
				if base.Repo.ID != s.repositoryID || !validBranchName(base.Ref) {
					return errLandingRead
				}
				jobs, err := reader.runJobs(ctx, s.repo, v.ID, v.Head)
				if err != nil {
					return err
				}
				out.Runs = append(out.Runs, LandingRun{ID: v.ID, Workflow: v.Workflow, Number: v.Number, Attempt: v.Attempt, Head: v.Head, BaseBranch: base.Ref, Jobs: jobs})
			}
		}
		if len(seen) == total {
			return nil
		}
		if len(runs.Runs) != 100 || len(seen) > total {
			return errLandingRead
		}
	}
	return errLandingRead
}
