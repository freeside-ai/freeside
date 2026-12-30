package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/repocleanup"
)

var ErrCleanupFacts = errors.New("incomplete or inconsistent cleanup facts")

type CleanupScan struct {
	scan    automationScan
	Default string
}

func (r *AutomationReader) Cleanup(ctx context.Context, w AutomationWatch) (CleanupScan, error) {
	repo, err := parseTransportRepo(w.Repo)
	if err != nil || w.Scope.Validate() != nil || w.Scope.Role != domain.MergeCleanup || w.OwnerID < 1 {
		return CleanupScan{}, ErrCleanupFacts
	}
	c := CleanupScan{scan: automationScan{r.forge, repo, w.Scope.RepositoryID, w.OwnerID}}
	var current struct {
		automationRepo
		Branch string `json:"default_branch"`
	}
	if _, _, err := c.scan.read(ctx, "/repos/"+repo.path(), "", nil, &current); err != nil {
		return CleanupScan{}, err
	}
	if !c.scan.matches(current.automationRepo) || !validBranchName(current.Branch) {
		return CleanupScan{}, ErrCleanupFacts
	}
	c.Default = "refs/heads/" + current.Branch
	return c, nil
}

const cleanupClosingIssues = `query($owner:String!, $repo:String!, $number:Int!) {
 repository(owner:$owner,name:$repo) {
  databaseId
  pullRequest(number:$number) {
   id state headRefOid baseRefName mergeCommit { oid }
   closingIssuesReferences(first:100) { totalCount pageInfo { hasNextPage } nodes { number repository { databaseId } } }
  }
 }
}`

type cleanupIssueRef struct {
	Number     int
	Repository struct{ DatabaseID int64 }
}

func (c CleanupScan) Merge(ctx context.Context, m domain.PullMergeFact) (domain.CleanupArtifact, error) {
	var zero domain.CleanupArtifact
	p, err := c.scan.detail(ctx, m.PRNumber)
	if err != nil {
		return zero, err
	}
	if err := c.scan.validateRefs(p); err != nil {
		return zero, errors.Join(ErrCleanupFacts, err)
	}
	if p.MergedAt == nil || p.State != "closed" || p.MergeCommit != m.MergeCommitSHA || p.Head.SHA != m.HeadSHA || "refs/heads/"+p.Base.Ref != m.BaseRef {
		return zero, ErrCleanupFacts
	}
	var response struct {
		Errors []any
		Data   struct {
			Repository struct {
				DatabaseID  int64
				PullRequest struct {
					ID, State, HeadRefOID, BaseRefName string
					MergeCommit                        struct{ OID string }
					ClosingIssuesReferences            struct {
						TotalCount *int
						PageInfo   struct{ HasNextPage *bool }
						Nodes      []cleanupIssueRef
					}
				}
			}
		}
	}
	body := map[string]any{"query": cleanupClosingIssues, "variables": map[string]any{"owner": c.scan.repo.owner, "repo": c.scan.repo.name, "number": p.Number}}
	if _, _, err := c.scan.read(ctx, "/graphql", "", body, &response); err != nil {
		return zero, err
	}
	pr := response.Data.Repository.PullRequest
	refs := pr.ClosingIssuesReferences
	if len(response.Errors) > 0 || response.Data.Repository.DatabaseID != c.scan.repositoryID || pr.ID != p.NodeID || pr.State != "MERGED" ||
		pr.HeadRefOID != p.Head.SHA || pr.BaseRefName != p.Base.Ref || pr.MergeCommit.OID != p.MergeCommit ||
		refs.Nodes == nil || refs.TotalCount == nil || refs.PageInfo.HasNextPage == nil || *refs.PageInfo.HasNextPage || *refs.TotalCount != len(refs.Nodes) {
		return zero, ErrCleanupFacts
	}
	a := domain.CleanupArtifact{HeadRepositoryID: p.Head.Repo.ID, HeadRef: "refs/heads/" + p.Head.Ref, ClosingIssues: []int{}}
	for _, ref := range refs.Nodes {
		if ref.Number < 1 || ref.Repository.DatabaseID < 1 {
			return zero, ErrCleanupFacts
		}
		if ref.Repository.DatabaseID == c.scan.repositoryID {
			a.ClosingIssues = append(a.ClosingIssues, ref.Number)
		}
	}
	slices.Sort(a.ClosingIssues)
	a.Proof, err = domain.AutomationDigest(struct {
		Pull, MergeCommit, Head, HeadRef, BaseRef string
		HeadRepository                            int64
		Closing                                   []int
	}{p.NodeID, p.MergeCommit, p.Head.SHA, p.Head.Ref, p.Base.Ref, p.Head.Repo.ID, a.ClosingIssues})
	return a, err
}

func cleanupPull(p automationPR) (repocleanup.Pull, error) {
	if p.Number < 1 || !validBranchName(p.Base.Ref) || !validBranchName(p.Head.Ref) || !validCommitSHA(p.Head.SHA) {
		return repocleanup.Pull{}, ErrCleanupFacts
	}
	return repocleanup.Pull{
		Number: p.Number, Open: p.State == "open", HeadRepository: p.Head.Repo.ID,
		BaseRef: "refs/heads/" + p.Base.Ref, HeadRef: "refs/heads/" + p.Head.Ref, Head: p.Head.SHA,
	}, nil
}

func (c CleanupScan) Pull(ctx context.Context, number int) (repocleanup.Pull, error) {
	p, err := c.scan.detail(ctx, number)
	if err != nil {
		return repocleanup.Pull{}, err
	}
	return cleanupPull(p)
}

func (c CleanupScan) OpenPulls(ctx context.Context) ([]repocleanup.Pull, error) {
	pages, err := c.scan.list(ctx, "open", 0)
	if err != nil {
		return nil, err
	}
	seen := map[int]bool{}
	pulls := []repocleanup.Pull{}
	for _, page := range pages {
		for _, listed := range page.pulls {
			p, err := cleanupPull(listed)
			if err != nil {
				return nil, err
			}
			if seen[p.Number] {
				return nil, errors.New("duplicate pull across automation pages")
			}
			seen[p.Number] = true
			pulls = append(pulls, p)
		}
	}
	return pulls, c.scan.unshifted(ctx, pages)
}

func (c CleanupScan) Branch(ctx context.Context, ref string) (repocleanup.Branch, error) {
	name, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || !validBranchName(name) {
		return repocleanup.Branch{}, ErrCleanupFacts
	}
	var current struct {
		Name      string
		Protected *bool
		Commit    struct{ SHA string }
	}
	prefix := "/repos/" + c.scan.repo.path()
	_, _, err := c.scan.read(ctx, prefix+"/branches/"+url.PathEscape(name), "", nil, &current)
	if status, ok := errors.AsType[*APIError](err); ok && (status.Status == http.StatusNotFound || status.Status == http.StatusMovedPermanently) {
		return repocleanup.Branch{}, c.scan.verifyRepository(ctx)
	}
	if err != nil {
		return repocleanup.Branch{}, err
	}
	if current.Name != name || current.Protected == nil || !validCommitSHA(current.Commit.SHA) {
		return repocleanup.Branch{}, ErrCleanupFacts
	}
	b := repocleanup.Branch{Exists: true, Tip: current.Commit.SHA, Default: ref == c.Default, Protected: *current.Protected}
	var rules []struct{ Type string }
	headers, _, err := c.scan.read(ctx, prefix+"/rules/branches/"+url.PathEscape(name)+"?per_page=100", "", nil, &rules)
	if err != nil {
		return repocleanup.Branch{}, err
	}
	next, err := exactNextPageLink(headers.Values("Link"))
	if err != nil || rules == nil {
		return repocleanup.Branch{}, errors.Join(err, ErrCleanupFacts)
	}
	b.Protected = b.Protected || next != "" || slices.ContainsFunc(rules, func(r struct{ Type string }) bool { return r.Type == "" || r.Type == "deletion" })
	return b, nil
}

func (c CleanupScan) Contains(ctx context.Context, repository, branch, commit string) (bool, error) {
	repo, err := parseTransportRepo(repository)
	if err != nil || !validBranchName(branch) || !validCommitSHA(commit) {
		return false, ErrCleanupFacts
	}
	var compared struct {
		MergeBase struct{ SHA string } `json:"merge_base_commit"`
	}
	path := "/repos/" + repo.path() + "/compare/" + url.PathEscape(branch) + "..." + commit + "?per_page=1"
	if _, _, err = c.scan.read(ctx, path, "", nil, &compared); err != nil {
		return false, err
	}
	if !validCommitSHA(compared.MergeBase.SHA) {
		return false, ErrCleanupFacts
	}
	return compared.MergeBase.SHA == commit, nil
}

type CleanupTracker struct {
	Number int
	Open   bool
	Body   string
}

type cleanupTrackerRow struct {
	Number      int
	State       string
	Body        *string
	Labels      []struct{ Name string }
	Repository  string    `json:"repository_url"`
	PullRequest *struct{} `json:"pull_request"`
}

func (c CleanupScan) tracker(row cleanupTrackerRow) (CleanupTracker, error) {
	t := CleanupTracker{Number: row.Number, Open: row.State == "open"}
	if row.Number < 1 || (row.State != "open" && row.State != "closed") || !strings.EqualFold(row.Repository, c.scan.baseURL+"/repos/"+c.scan.repo.path()) {
		return t, ErrCleanupFacts
	}
	if row.Body != nil {
		t.Body = *row.Body
	}
	return t, nil
}

func (c CleanupScan) Tracker(ctx context.Context, number int) (CleanupTracker, error) {
	var row cleanupTrackerRow
	path := fmt.Sprintf("/repos/%s/issues/%d", c.scan.repo.path(), number)
	if _, _, err := c.scan.read(ctx, path, "", nil, &row); err != nil {
		return CleanupTracker{}, err
	}
	if row.Number != number || row.PullRequest != nil {
		return CleanupTracker{}, ErrCleanupFacts
	}
	return c.tracker(row)
}

func (c CleanupScan) OpenTrackers(ctx context.Context, label string) ([]CleanupTracker, error) {
	trackers, pages, err := c.listTrackers(ctx, label)
	if err != nil || pages == 1 {
		return trackers, err
	}
	again, _, err := c.listTrackers(ctx, label)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(trackers, again) {
		return nil, errors.New("tracker list shifted during scan")
	}
	return trackers, nil
}

func (c CleanupScan) listTrackers(ctx context.Context, label string) ([]CleanupTracker, int, error) {
	const pageLimit = 10
	path := "/repos/" + c.scan.repo.path() + "/issues?state=open&sort=created&direction=asc&per_page=100&labels=" + url.QueryEscape(label)
	collection, err := url.Parse(c.scan.baseURL + path)
	if err != nil {
		return nil, 0, err
	}
	trackers := []CleanupTracker{}
	seen := map[int]bool{}
	for page := 1; page <= pageLimit; page++ {
		var rows []cleanupTrackerRow
		headers, _, err := c.scan.read(ctx, path, "", nil, &rows)
		if err != nil {
			return nil, 0, err
		}
		if rows == nil || len(rows) > 100 {
			return nil, 0, ErrCleanupFacts
		}
		for _, row := range rows {
			labelled := slices.ContainsFunc(row.Labels, func(l struct{ Name string }) bool { return strings.EqualFold(l.Name, label) })
			if row.State != "open" || !labelled || row.Number < 1 || seen[row.Number] {
				return nil, 0, ErrCleanupFacts
			}
			seen[row.Number] = true
			if row.PullRequest != nil {
				continue
			}
			t, err := c.tracker(row)
			if err != nil {
				return nil, 0, err
			}
			trackers = append(trackers, t)
		}
		next, err := exactNextPageLink(headers.Values("Link"))
		if err != nil || next == "" {
			return trackers, page, err
		}
		target, err := url.Parse(next)
		alternate := fmt.Sprintf("/repositories/%d/issues", c.scan.repositoryID)
		if err != nil || target.Scheme != collection.Scheme || target.Host != collection.Host || target.User != nil || target.Fragment != "" ||
			(target.EscapedPath() != collection.EscapedPath() && target.EscapedPath() != alternate) || !nextCollectionPage(collection, target, page+1) {
			return nil, 0, errors.Join(err, ErrCleanupFacts)
		}
		path = collection.Path + "?" + target.RawQuery
	}
	return nil, 0, errors.New("tracker page limit")
}

const cleanupIssue = `query($owner:String!, $repo:String!, $number:Int!) {
 repository(owner:$owner,name:$repo) {
  databaseId nameWithOwner defaultBranchRef { name }
  issueOrPullRequest(number:$number) {
   __typename
   ... on Issue {
    number state stateReason body
    timelineItems(last:1,itemTypes:[CLOSED_EVENT]) { nodes { ... on ClosedEvent {
     actor { __typename login ... on User { databaseId } }
     closer { __typename ... on PullRequest { merged repository { nameWithOwner } } }
    } } }
    closedByPullRequestsReferences(first:100,includeClosedPrs:false) { totalCount nodes { state baseRefName repository { nameWithOwner } } }
    mentions: timelineItems(last:100,itemTypes:[CROSS_REFERENCED_EVENT]) { pageInfo { hasPreviousPage } nodes { ... on CrossReferencedEvent {
     source { __typename ... on PullRequest { state baseRefName isCrossRepository repository { nameWithOwner } } }
    } } }
   }
   ... on PullRequest { number state headRefName baseRefName mergeCommit { oid } }
  }
 }
}`

type cleanupNameRef struct{ NameWithOwner string }

type cleanupIssueNode struct {
	Type          string `json:"__typename"`
	Number        int
	State, Body   string
	StateReason   string
	HeadRefName   string
	BaseRefName   string
	MergeCommit   *struct{ OID string }
	TimelineItems struct {
		Nodes []struct {
			Actor  *landingActor
			Closer *struct {
				Type       string `json:"__typename"`
				Merged     bool
				Repository cleanupNameRef
			}
		}
	}
	Mentions *struct {
		PageInfo struct{ HasPreviousPage bool }
		Nodes    []struct {
			Source struct {
				Type               string `json:"__typename"`
				State, BaseRefName string
				CrossRepository    bool `json:"isCrossRepository"`
				Repository         cleanupNameRef
			}
		}
	}
	ClosedByPullRequestsReferences struct {
		TotalCount *int
		Nodes      []struct {
			State, BaseRefName string
			Repository         cleanupNameRef
		}
	}
}

type CleanupIssue struct {
	Closure       repocleanup.Closure
	Pull          bool
	Body          string
	HeadRef       string
	BaseRef       string
	MergeCommit   string
	DefaultRef    string
	ChildBases    []string
	Mentions      []string
	ChildrenKnown bool
}

func (c CleanupScan) Issue(ctx context.Context, repository string, number int) (CleanupIssue, error) {
	var out CleanupIssue
	repo, err := parseTransportRepo(repository)
	if err != nil || number < 1 {
		return out, ErrCleanupFacts
	}
	var response struct {
		Errors []any
		Data   struct {
			Repository *struct {
				DatabaseID         int64
				NameWithOwner      string
				DefaultBranchRef   *struct{ Name string }
				IssueOrPullRequest *cleanupIssueNode
			}
		}
	}
	body := map[string]any{"query": cleanupIssue, "variables": map[string]any{"owner": repo.owner, "repo": repo.name, "number": number}}
	if _, _, err := c.scan.read(ctx, "/graphql", "", body, &response); err != nil {
		return out, err
	}
	home := strings.EqualFold(repository, c.scan.repo.path())
	r := response.Data.Repository
	if len(response.Errors) > 0 || r == nil || r.IssueOrPullRequest == nil || r.IssueOrPullRequest.Number != number || !strings.EqualFold(r.NameWithOwner, repository) ||
		home != (r.DatabaseID == c.scan.repositoryID) || r.DefaultBranchRef == nil || !validBranchName(r.DefaultBranchRef.Name) {
		return out, ErrCleanupFacts
	}
	node := *r.IssueOrPullRequest
	out.DefaultRef = r.DefaultBranchRef.Name
	switch node.Type {
	case "PullRequest":
		out.Pull, out.HeadRef, out.BaseRef = true, node.HeadRefName, node.BaseRefName
		closure, ok := map[string]repocleanup.Closure{"OPEN": repocleanup.StillOpen, "CLOSED": repocleanup.Dropped, "MERGED": repocleanup.Completed}[node.State]
		if !ok || !validBranchName(node.HeadRefName) || !validBranchName(node.BaseRefName) {
			return out, ErrCleanupFacts
		}
		if closure == repocleanup.Completed {
			if node.MergeCommit == nil || !validCommitSHA(node.MergeCommit.OID) {
				return out, ErrCleanupFacts
			}
			out.MergeCommit = node.MergeCommit.OID
		}
		out.Closure = closure
		return out, nil
	case "Issue":
	default:
		return out, ErrCleanupFacts
	}
	out.Body = node.Body
	children := node.ClosedByPullRequestsReferences
	if children.TotalCount == nil || children.Nodes == nil || node.Mentions == nil {
		return out, ErrCleanupFacts
	}
	out.ChildrenKnown = *children.TotalCount == len(children.Nodes) && !node.Mentions.PageInfo.HasPreviousPage
	for _, child := range children.Nodes {
		if child.State == "OPEN" && strings.EqualFold(child.Repository.NameWithOwner, repository) {
			out.ChildBases = append(out.ChildBases, child.BaseRefName)
		}
	}
	for _, mention := range node.Mentions.Nodes {
		pull := mention.Source
		if pull.Type == "PullRequest" && pull.State == "OPEN" && !pull.CrossRepository && pull.BaseRefName != out.DefaultRef && strings.EqualFold(pull.Repository.NameWithOwner, repository) {
			out.Mentions = append(out.Mentions, pull.BaseRefName)
		}
	}
	slices.Sort(out.ChildBases)
	out.ChildBases = slices.Compact(out.ChildBases)
	out.Closure, err = c.closure(ctx, node, repository, home)
	return out, err
}

func (c CleanupScan) closure(ctx context.Context, node cleanupIssueNode, repository string, home bool) (repocleanup.Closure, error) {
	if node.State == "OPEN" {
		return repocleanup.StillOpen, nil
	}
	if node.State != "CLOSED" {
		return "", ErrCleanupFacts
	}
	if node.StateReason != "COMPLETED" {
		return repocleanup.Dropped, nil
	}
	if len(node.TimelineItems.Nodes) != 1 {
		return repocleanup.Unproven, nil
	}
	closed := node.TimelineItems.Nodes[0]
	if by := closed.Closer; by != nil && by.Type == "PullRequest" && by.Merged && strings.EqualFold(by.Repository.NameWithOwner, repository) {
		return repocleanup.Completed, nil
	}
	if actor := closed.Actor; home && actor != nil && actor.Type == "User" && actor.DatabaseID > 0 {
		err := c.scan.checkApprover(ctx, actor.Login, actor.DatabaseID)
		if err == nil {
			return repocleanup.Completed, nil
		}
		status, ok := errors.AsType[*APIError](err)
		if !errors.Is(err, domain.ErrAutomationDenied) && (!ok || status.Status != http.StatusNotFound) {
			return "", err
		}
	}
	return repocleanup.Unproven, nil
}

type CleanupWriter struct {
	client       *http.Client
	baseURL      string
	repo         string
	repositoryID int64
}

func NewCleanupWriter(client *http.Client, baseURL, repo string, repositoryID int64) CleanupWriter {
	return CleanupWriter{client, baseURL, repo, repositoryID}
}

func (c CleanupWriter) write(ctx context.Context, token InstallationToken, action domain.AutomationAction, path string, change map[string]string) error {
	repo, err := parseTransportRepo(c.repo)
	if err != nil {
		return err
	}
	rights, err := AutomationPermissions(action)
	if err != nil || token.Permissions != rights || token.Repo != c.repo || token.RepositoryID != c.repositoryID || c.repositoryID < 1 || token.Token.Reveal() == "" {
		return domain.ErrAutomationDenied
	}
	f := newForge(handBackToken{token}, c.client, c.baseURL)
	resp, err := f.do(ctx, http.MethodPatch, repo, "/repos/"+repo.path()+path, "", change)
	if err != nil {
		return err
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return &APIError{Status: resp.StatusCode, RequestPath: path}
	}
	return nil
}

func (c CleanupWriter) RetargetPull(ctx context.Context, token InstallationToken, number int, base string) error {
	name, ok := strings.CutPrefix(base, "refs/heads/")
	if !ok || !validBranchName(name) || number < 1 {
		return domain.ErrAutomationDenied
	}
	return c.write(ctx, token, domain.RetargetPR, "/pulls/"+strconv.Itoa(number), map[string]string{"base": name})
}

func (c CleanupWriter) EditTracker(ctx context.Context, token InstallationToken, number int, body string) error {
	if number < 1 || body == "" {
		return domain.ErrAutomationDenied
	}
	return c.write(ctx, token, domain.EditTracker, "/issues/"+strconv.Itoa(number), map[string]string{"body": body})
}
