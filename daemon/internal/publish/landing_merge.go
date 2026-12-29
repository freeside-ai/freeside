package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type LandingMergeHold string

func (h LandingMergeHold) Error() string { return string(h) }

var (
	ErrLandingMergeRefused = errors.New("GitHub refused the merge request")
	ErrLandingMergeNotSent = errors.New("the merge request was not sent")
	errLandingMergeUnknown = errors.New("the merge outcome is unknown")
)

type LandingMerger struct{ reads, rules *AutomationReader }

func NewLandingMerger(reads, rules TokenSource, client *http.Client, baseURL string) *LandingMerger {
	return &LandingMerger{reads: NewAutomationReader(reads, client, baseURL), rules: NewAutomationReader(rules, client, baseURL)}
}

type LandingRequiredCheck struct {
	Name string
	App  int64
}

type LandingRules struct {
	Strict, Queue bool
	Checks        []LandingRequiredCheck
}

func (r *LandingRules) require(strict *bool, name string, app *int64) error {
	if strict == nil || strings.TrimSpace(name) == "" || app != nil && *app < -1 {
		return errors.New("malformed required status check")
	}
	check := LandingRequiredCheck{Name: name}
	if app != nil && *app > 0 {
		check.App = *app
	}
	r.Checks = append(r.Checks, check)
	r.Strict = r.Strict || *strict
	return nil
}

func (m *LandingMerger) Rules(ctx context.Context, w AutomationWatch, branch string) (LandingRules, error) {
	var out LandingRules
	s, err := m.rules.landingScan(w)
	if err != nil || !validBranchName(branch) {
		return out, errors.Join(err, errLandingRead)
	}
	if err = s.verifyRepository(ctx); err != nil {
		return out, err
	}
	prefix, ref := "/repos/"+s.repo.path(), url.PathEscape(branch)
	var classic requiredStatusChecksResponse
	_, _, err = s.read(ctx, prefix+"/branches/"+ref+"/protection/required_status_checks", "", nil, &classic)
	var refused *APIError
	switch {
	case errors.As(err, &refused) && refused.Status == http.StatusNotFound:
	case err != nil:
		return out, err
	default:
		named := map[string]bool{}
		for _, check := range classic.Checks {
			named[check.Context] = true
			if err = out.require(classic.Strict, check.Context, check.AppID); err != nil {
				return out, err
			}
		}
		for _, name := range classic.Contexts {
			if named[name] {
				continue
			}
			if err = out.require(classic.Strict, name, nil); err != nil {
				return out, err
			}
		}
	}
	var rules []branchRule
	if _, _, err = s.read(ctx, fmt.Sprintf("%s/rules/branches/%s?per_page=%d", prefix, ref, checkRulesPageSize), "", nil, &rules); err != nil {
		return out, err
	}
	if rules == nil || len(rules) >= checkRulesPageSize {
		return out, errors.New("incomplete branch rules")
	}
	for _, rule := range rules {
		switch rule.Type {
		case "":
			return out, errors.New("malformed branch rule")
		case "merge_queue":
			out.Queue = true
		case "required_status_checks":
			for _, check := range rule.Parameters.RequiredStatusChecks {
				if err = out.require(rule.Parameters.Strict, check.Context, check.IntegrationID); err != nil {
					return out, err
				}
			}
		}
	}
	return out, nil
}

type LandingPull struct {
	Open, Merged           bool
	Title                  string
	Head, HeadRef, BaseRef string
	MergedBy               int64
	MergedAt               time.Time
	Commit, Tree           string
	Parents                []string
}

func (m *LandingMerger) Pull(ctx context.Context, w AutomationWatch, number int) (LandingPull, error) {
	var out LandingPull
	s, err := m.reads.landingScan(w)
	if err != nil || number < 1 {
		return out, errors.Join(err, errLandingRead)
	}
	if err = s.verifyRepository(ctx); err != nil {
		return out, err
	}
	var p struct {
		automationPR
		Title    string
		MergedBy *struct{ ID int64 } `json:"merged_by"`
	}
	if _, _, err = s.read(ctx, fmt.Sprintf("/repos/%s/pulls/%d", s.repo.path(), number), "", nil, &p); err != nil {
		return out, err
	}
	if p.Number != number || p.Merged == nil {
		return out, errLandingRead
	}
	if err = errors.Join(s.validateState(p.automationPR), s.validateRefs(p.automationPR)); err != nil {
		return out, err
	}
	if !s.matches(p.Head.Repo) {
		return out, errLandingRead
	}
	out = LandingPull{Open: p.State == "open", Merged: *p.Merged, Title: p.Title, Head: p.Head.SHA, HeadRef: "refs/heads/" + p.Head.Ref, BaseRef: "refs/heads/" + p.Base.Ref}
	if !out.Merged {
		return out, nil
	}
	out.MergedAt, out.Commit = p.MergedAt.UTC(), p.MergeCommit
	if p.MergedBy != nil {
		out.MergedBy = p.MergedBy.ID
	}
	var commit struct {
		SHA     string
		Tree    struct{ SHA string }
		Parents []struct{ SHA string }
	}
	if _, _, err = s.read(ctx, "/repos/"+s.repo.path()+"/git/commits/"+out.Commit, "", nil, &commit); err != nil {
		return LandingPull{}, err
	}
	if commit.SHA != out.Commit || !validCommitSHA(commit.Tree.SHA) || len(commit.Parents) == 0 {
		return LandingPull{}, errLandingRead
	}
	out.Tree = commit.Tree.SHA
	for _, parent := range commit.Parents {
		if !validCommitSHA(parent.SHA) {
			return LandingPull{}, errLandingRead
		}
		out.Parents = append(out.Parents, parent.SHA)
	}
	return out, nil
}

func LandingMergeTitle(title string, number int) (string, error) {
	if strings.TrimSpace(title) == "" || !utf8.ValidString(title) || strings.ContainsFunc(title, unicode.IsControl) {
		return "", LandingMergeHold("Give the pull request a one-line title without control characters")
	}
	return fmt.Sprintf("%s (#%d)", title, number), nil
}

func (m *LandingMerger) writer(w AutomationWatch, token InstallationToken) (automationScan, error) {
	s, err := m.reads.landingScan(w)
	rights, rightsErr := AutomationPermissions(domain.MergePR)
	if err != nil || rightsErr != nil || token.Permissions != rights || token.Token.Reveal() == "" || token.Repo != w.Repo || token.RepositoryID != w.Scope.RepositoryID {
		return s, errors.Join(err, rightsErr, domain.ErrAutomationDenied)
	}
	s.forge = newForge(handBackToken{token}, m.reads.forge.client, m.reads.forge.baseURL)
	return s, nil
}

func (m *LandingMerger) Settings(ctx context.Context, w AutomationWatch, token InstallationToken) error {
	s, err := m.writer(w, token)
	if err != nil {
		return err
	}
	var repo struct {
		automationRepo
		Allowed *bool  `json:"allow_merge_commit"`
		Title   string `json:"merge_commit_title"`
		Message string `json:"merge_commit_message"`
	}
	if _, _, err = s.read(ctx, "/repos/"+s.repo.path(), "", nil, &repo); err != nil {
		return err
	}
	switch {
	case !s.matches(repo.automationRepo):
		return errors.New("automation repository or owner changed")
	case repo.Allowed == nil || repo.Title == "" || repo.Message == "":
		return LandingMergeHold("Make the repository merge settings readable to the designated App. Do not widen its token")
	case !*repo.Allowed:
		return LandingMergeHold("Allow merge commits in the repository settings")
	case repo.Title != "PR_TITLE" || repo.Message != "BLANK":
		return LandingMergeHold("Set the default merge commit message to the pull request title with a blank body")
	}
	return nil
}

func (m *LandingMerger) Merge(ctx context.Context, w AutomationWatch, token InstallationToken, number int, head, title string) error {
	s, err := m.writer(w, token)
	if err != nil || number < 1 || !validCommitSHA(head) || title == "" {
		return errors.Join(ErrLandingMergeNotSent, err)
	}
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	req, err := s.newRequest(ctx, http.MethodPut, s.repo, fmt.Sprintf("/repos/%s/pulls/%d/merge", s.repo.path(), number), "", struct {
		SHA     string `json:"sha"`
		Method  string `json:"merge_method"`
		Title   string `json:"commit_title"`
		Message string `json:"commit_message"`
	}{SHA: head, Method: "merge", Title: title})
	if err != nil {
		return errors.Join(ErrLandingMergeNotSent, err)
	}
	req.GetBody = nil
	resp, err := s.client.Do(req)
	if err != nil {
		if !connected.Load() {
			return errors.Join(ErrLandingMergeNotSent, err)
		}
		return errors.Join(errLandingMergeUnknown, err)
	}
	defer drainAndClose(resp.Body)
	switch resp.StatusCode {
	case http.StatusOK:
		var answer struct{ Merged bool }
		err = strictjson.DecodeReaderAllowingUnknownFields(resp.Body, &answer, strictjson.RejectInvalidUTF8, strictjson.Limit(maxForgeResponseBytes))
		if err != nil || !answer.Merged {
			return errors.Join(errLandingMergeUnknown, err)
		}
		return nil
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
		return fmt.Errorf("%w with status %d", ErrLandingMergeRefused, resp.StatusCode)
	}
	return fmt.Errorf("%w: status %d", errLandingMergeUnknown, resp.StatusCode)
}
