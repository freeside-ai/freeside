package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type AutomationReader struct{ forge *forge }

func NewAutomationReader(tokens TokenSource, client *http.Client, baseURL string) *AutomationReader {
	return &AutomationReader{forge: newForge(tokens, client, baseURL)}
}

type automationScan struct {
	*forge
	repo                  repoRef
	repositoryID, ownerID int64
}

const automationPageLimit = 1000

func (s automationScan) read(ctx context.Context, path, etag string, query, result any) (http.Header, bool, error) {
	method := http.MethodGet
	if query != nil {
		method = http.MethodPost
	}
	resp, err := s.do(ctx, method, s.repo, path, etag, query)
	if err != nil {
		return nil, false, err
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode == http.StatusNotModified && etag != "" {
		return resp.Header, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, &APIError{Status: resp.StatusCode, RequestPath: path}
	}
	err = strictjson.DecodeReaderAllowingUnknownFields(resp.Body, result, strictjson.RejectInvalidUTF8, strictjson.Limit(maxForgeResponseBytes))
	return resp.Header, false, err
}

type automationRepo struct {
	ID       int64
	FullName string `json:"full_name"`
	Owner    struct{ ID int64 }
}

func (s automationScan) matches(r automationRepo) bool {
	return r.ID == s.repositoryID && r.Owner.ID == s.ownerID && strings.EqualFold(r.FullName, s.repo.path())
}

func (s automationScan) verifyRepository(ctx context.Context) error {
	var r automationRepo
	if _, _, err := s.read(ctx, "/repos/"+s.repo.path(), "", nil, &r); err != nil {
		return err
	}
	if !s.matches(r) {
		return errors.New("automation repository or owner changed")
	}
	return nil
}

type automationRef struct {
	Repo     automationRepo
	Ref, SHA string
}

type automationPR struct {
	Created       time.Time `json:"created_at"`
	Number        int
	NodeID        string `json:"node_id"`
	State         string
	Draft, Merged *bool
	Updated       time.Time  `json:"updated_at"`
	MergedAt      *time.Time `json:"merged_at"`
	ClosedAt      *time.Time `json:"closed_at"`
	MergeCommit   string     `json:"merge_commit_sha"`
	Base, Head    automationRef
	Labels        []struct{ Name string }
}

func (p automationPR) approved() bool {
	return slices.ContainsFunc(p.Labels, func(l struct{ Name string }) bool { return strings.EqualFold(l.Name, "approved") })
}

func (s automationScan) validateState(p automationPR) error {
	if p.Number <= 0 || p.NodeID == "" || !s.matches(p.Base.Repo) || p.Updated.IsZero() ||
		(p.State != "open" && p.State != "closed") || (p.State == "closed") != (p.ClosedAt != nil) ||
		(p.ClosedAt != nil && (p.ClosedAt.IsZero() || p.ClosedAt.After(p.Updated))) ||
		(p.Merged != nil && *p.Merged != (p.MergedAt != nil)) ||
		(p.MergedAt != nil && (p.ClosedAt == nil || !p.ClosedAt.Equal(*p.MergedAt))) {
		return errors.New("invalid automation pull state or chronology")
	}
	return nil
}

func (s automationScan) validateRefs(p automationPR) error {
	h := p.Head.Repo
	owner, _, _ := strings.Cut(h.FullName, "/")
	if p.Draft == nil || p.Labels == nil || h.ID <= 0 || h.Owner.ID <= 0 || ValidateRepository(h.FullName) != nil ||
		(h.ID == s.repositoryID) != strings.EqualFold(h.FullName, s.repo.path()) ||
		(h.Owner.ID == s.ownerID) != strings.EqualFold(owner, s.repo.owner) ||
		!validBranchName(p.Base.Ref) || !validBranchName(p.Head.Ref) || !validCommitSHA(p.Head.SHA) ||
		(h.ID == s.repositoryID && p.Base.Ref == p.Head.Ref) {
		return errors.New("invalid automation pull identity or state")
	}
	if p.MergedAt != nil && (!validCommitSHA(p.MergeCommit) || *p.Draft) {
		return errors.New("inconsistent automation merge")
	}
	return nil
}

func (s automationScan) detail(ctx context.Context, number int) (automationPR, error) {
	var p automationPR
	path := fmt.Sprintf("/repos/%s/pulls/%d", s.repo.path(), number)
	if _, _, err := s.read(ctx, path, "", nil, &p); err != nil {
		return p, err
	}
	if p.Number != number || p.Merged == nil {
		return p, errors.New("mismatched automation pull detail")
	}
	return p, s.validateState(p)
}

type automationPage struct {
	collection       *url.URL
	number, last     int
	path, etag, next string
	pulls            []automationPR
}

func (s automationScan) page(ctx context.Context, collection *url.URL, path string, number int, prior automationPage) (automationPage, error) {
	page := automationPage{path: path, collection: collection, number: number}
	headers, unchanged, err := s.read(ctx, path, prior.etag, nil, &page.pulls)
	if err != nil {
		return page, err
	}
	links := headers.Values("Link")
	if unchanged {
		if len(links) == 0 {
			return prior, nil
		}
		page.pulls = prior.pulls
	}
	if page.pulls == nil || len(page.pulls) > 100 || (number > 1 && len(page.pulls) == 0) {
		return page, errors.New("invalid automation pull page")
	}
	page.etag = headers.Get("ETag")
	next, err := exactNextPageLink(links)
	if err != nil {
		return page, err
	}
	for _, header := range links {
		for entry := range strings.SplitSeq(header, ",") {
			raw, params, _ := strings.Cut(strings.TrimSpace(entry), ">")
			if !strings.Contains(params, `rel="last"`) {
				continue
			}
			last, err := url.Parse(strings.TrimPrefix(raw, "<"))
			if err != nil {
				return page, err
			}
			n, err := strconv.Atoi(last.Query().Get("page"))
			if err != nil || page.last != 0 || n < number || (n > number) != (next != "") || !nextCollectionPage(collection, last, n) {
				return page, errors.New("inconsistent automation last page")
			}
			page.last = n
		}
	}
	if next == "" {
		return page, nil
	}
	target, err := url.Parse(next)
	alternate := fmt.Sprintf("/repositories/%d/pulls", s.repositoryID)
	if len(page.pulls) == 0 || err != nil || target.Scheme != collection.Scheme || target.Host != collection.Host ||
		target.User != nil || target.Fragment != "" || (target.EscapedPath() != collection.EscapedPath() && target.EscapedPath() != alternate) ||
		!nextCollectionPage(collection, target, number+1) {
		return page, errors.New("invalid automation pull pagination")
	}
	page.next = collection.Path + "?" + target.RawQuery
	return page, nil
}

func (s automationScan) list(ctx context.Context, state string, cutoff int64) ([]automationPage, error) {
	path := "/repos/" + s.repo.path() + "/pulls?state=" + state + "&sort=updated&direction=desc&per_page=100"
	collection, err := url.Parse(s.baseURL + path)
	if err != nil {
		return nil, err
	}
	var pages []automationPage
	var previous time.Time
	last := 0
	for n := 1; n <= automationPageLimit; n++ {
		page, err := s.page(ctx, collection, path, n, automationPage{})
		if err != nil {
			return nil, err
		}
		if last != 0 && ((page.last != 0 && page.last != last) || (n < last) != (page.next != "")) {
			return nil, errors.New("automation pagination changed during scan")
		}
		if page.last != 0 {
			last = page.last
		}
		pages = append(pages, page)
		for _, p := range page.pulls {
			if s.validateState(p) != nil || (state == "open" && p.State != "open") ||
				(!previous.IsZero() && p.Updated.After(previous)) {
				return nil, errors.New("invalid or shifting automation list")
			}
			previous = p.Updated
		}
		if page.next == "" || (state == "all" && previous.Unix() < cutoff) {
			return pages, nil
		}
		path = page.next
	}
	return nil, errors.New("automation pull page limit")
}

func (s automationScan) unshifted(ctx context.Context, pages []automationPage) error {
	for _, page := range pages {
		check, err := s.page(ctx, page.collection, page.path, page.number, page)
		if err != nil {
			return err
		}
		if check.next != page.next || check.last != page.last || !reflect.DeepEqual(check.pulls, page.pulls) {
			return errors.New("automation collection shifted during scan")
		}
	}
	return nil
}
