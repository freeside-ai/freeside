package publish

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	sourceAPI = "https://api.github.com/repos/" + sg.Repo
	rawSource = "https://raw.githubusercontent.com/" + sg.Repo + "/"
)

type GuidanceReader struct {
	transport http.RoundTripper
	slots     chan struct{}
}

func NewGuidanceReader() *GuidanceReader {
	return &GuidanceReader{transport: &http.Transport{MaxConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}, slots: make(chan struct{}, 2)}
}

type sourceScan struct {
	ctx       context.Context
	client    http.Client
	policy    sg.Policy
	remaining int64
	requests  int
}

func (s *sourceScan) get(url string, limit int64, consume func(io.Reader) error) error {
	if s.requests >= 576 || s.remaining <= 0 {
		return sg.ErrInvalid
	}
	s.requests++
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, url, nil)
	if err != nil {
		return sg.ErrInvalid
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return sg.ErrUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == 429 || resp.StatusCode >= 500 || (resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") == "0") {
		return sg.ErrUnavailable
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Link") != "" || resp.Header.Get("Content-Range") != "" {
		return sg.ErrInvalid
	}
	limit = min(limit, s.remaining)
	body := &io.LimitedReader{R: resp.Body, N: limit + 1}
	if err := consume(body); err != nil {
		var network net.Error
		if errors.As(err, &network) || errors.Is(err, context.Canceled) {
			return sg.ErrUnavailable
		}
		return sg.ErrInvalid
	}
	used := limit + 1 - body.N
	if used > limit || (resp.ContentLength >= 0 && used != resp.ContentLength) {
		return sg.ErrInvalid
	}
	s.remaining -= used
	return nil
}

func (s *sourceScan) read(endpoint string, dst any) error {
	return s.get(sourceAPI+endpoint, 4<<20, func(body io.Reader) error {
		var raw bytes.Buffer
		if err := strictjson.DecodeReaderAllowingUnknownFields(io.TeeReader(body, &raw), dst, strictjson.RejectInvalidUTF8, 4<<20); err != nil {
			return err
		}
		return strictjson.RejectDuplicateJSONKeys(raw.Bytes())
	})
}

type sourceRepo struct {
	ID       int64
	FullName string `json:"full_name"`
	Owner    struct{ ID int64 }
	Default  string `json:"default_branch"`
}

func (s *sourceScan) matches(r sourceRepo) bool {
	return r.ID == s.policy.RepositoryID && r.Owner.ID == s.policy.OwnerID && r.FullName == sg.Repo && r.Default == sg.Ref
}

type (
	sourceObject struct{ SHA, Type string }
	sourcePull   struct {
		Number   int64
		Merged   bool
		Merge    string    `json:"merge_commit_sha"`
		MergedAt time.Time `json:"merged_at"`
		Base     struct {
			Ref, SHA string
			Repo     sourceRepo
		}
		Head struct{ SHA string }
	}
)

func (s *sourceScan) merge(sha string) (sg.Merge, error) {
	var commit struct {
		SHA     string
		Parents []sourceObject
		Tree    sourceObject
	}
	var m sg.Merge
	if err := s.read("/git/commits/"+sha, &commit); err != nil {
		return m, err
	}
	if commit.SHA != sha || len(commit.Parents) != 2 || !pathfold.ValidSHA1Hex(commit.Parents[0].SHA) || !pathfold.ValidSHA1Hex(commit.Parents[1].SHA) || !pathfold.ValidSHA1Hex(commit.Tree.SHA) {
		return m, sg.ErrInvalid
	}
	m.Commit, m.Parent, m.Head, m.Tree = sha, commit.Parents[0].SHA, commit.Parents[1].SHA, commit.Tree.SHA
	var reviewed struct {
		SHA  string
		Tree sourceObject
	}
	if err := s.read("/git/commits/"+m.Head, &reviewed); err != nil {
		return m, err
	}
	if reviewed.SHA != m.Head || reviewed.Tree.SHA != m.Tree {
		return m, sg.ErrInvalid
	}
	var prs []struct {
		Number int64
		Merge  string `json:"merge_commit_sha"`
	}
	if err := s.read("/commits/"+sha+"/pulls?per_page=100", &prs); err != nil {
		return m, err
	}
	if len(prs) != 1 || prs[0].Number <= 0 || prs[0].Merge != sha {
		return m, sg.ErrInvalid
	}
	m.Number = prs[0].Number
	endpoint := fmt.Sprintf("/pulls/%d", m.Number)
	var pr sourcePull
	if err := s.read(endpoint, &pr); err != nil {
		return m, err
	}
	if !pr.Merged || pr.MergedAt.IsZero() || pr.Number != m.Number || pr.Merge != sha || pr.Base.Ref != sg.Ref || pr.Base.SHA != m.Parent || !s.matches(pr.Base.Repo) || pr.Head.SHA != m.Head {
		return m, sg.ErrInvalid
	}
	var reviews []struct {
		ID     int64
		User   struct{ ID int64 }
		State  string
		Commit string    `json:"commit_id"`
		At     time.Time `json:"submitted_at"`
	}
	if err := s.read(endpoint+"/reviews?per_page=100", &reviews); err != nil {
		return m, err
	}
	var latest time.Time
	for _, r := range reviews {
		if r.User.ID != s.policy.Reviewer || r.State == "COMMENTED" {
			continue
		}
		if r.ID <= 0 || !pathfold.ValidSHA1Hex(r.Commit) || r.At.IsZero() || r.At.After(pr.MergedAt) || r.At.Before(latest) {
			return m, sg.ErrInvalid
		}
		latest = r.At
		switch r.State {
		case "APPROVED":
			m.ReviewID, m.Reviewer = 0, 0
			if r.Commit == m.Head {
				m.ReviewID, m.Reviewer = r.ID, r.User.ID
			}
		case "CHANGES_REQUESTED", "DISMISSED":
			m.ReviewID, m.Reviewer = 0, 0
		default:
			return m, sg.ErrInvalid
		}
	}
	if m.ReviewID == 0 {
		return m, sg.ErrInvalid
	}
	var checks struct {
		Count int `json:"total_count"`
		Runs  []struct {
			ID                       int64
			Name, Status, Conclusion string
			Head                     string `json:"head_sha"`
			App                      struct{ ID int64 }
			At                       time.Time `json:"completed_at"`
		} `json:"check_runs"`
	}
	if err := s.read("/commits/"+m.Head+"/check-runs?per_page=100&filter=latest", &checks); err != nil {
		return m, err
	}
	if checks.Count != len(checks.Runs) {
		return m, sg.ErrInvalid
	}
	m.Checks = map[string]int64{}
	for _, run := range checks.Runs {
		app, ok := s.policy.Checks[run.Name]
		if !ok {
			continue
		}
		if m.Checks[run.Name] != 0 || run.ID <= 0 || run.Head != m.Head || run.App.ID != app || run.Status != "completed" || run.Conclusion != "success" || run.At.IsZero() || run.At.After(pr.MergedAt) {
			return m, sg.ErrInvalid
		}
		m.Checks[run.Name] = run.ID
	}
	if len(m.Checks) != len(s.policy.Checks) {
		return m, sg.ErrInvalid
	}
	return m, nil
}

type sourceEntry struct {
	Path, Mode, Type, SHA string
	Size                  *int64
}

func (s *sourceScan) tree(sha string) (map[string]sourceEntry, error) {
	var page struct {
		SHA       string
		Truncated *bool
		Tree      []sourceEntry
	}
	if err := s.read("/git/trees/"+sha, &page); err != nil {
		return nil, err
	}
	if page.SHA != sha || page.Truncated == nil || *page.Truncated || len(page.Tree) == 0 {
		return nil, sg.ErrInvalid
	}
	entries := map[string]sourceEntry{}
	var raw bytes.Buffer
	for _, e := range page.Tree {
		if e.Path == "" || strings.ContainsAny(e.Path, "/\x00") || !pathfold.ValidSHA1Hex(e.SHA) {
			return nil, sg.ErrInvalid
		}
		key := pathfold.FoldComponent(pathfold.NormalizeAliases(e.Path))
		if _, ok := entries[key]; ok {
			return nil, sg.ErrInvalid
		}
		entries[key] = e
		raw.WriteString(strings.TrimPrefix(e.Mode, "0") + " " + e.Path + "\x00")
		oid, err := hex.DecodeString(e.SHA)
		if err != nil {
			return nil, sg.ErrInvalid
		}
		raw.Write(oid)
	}
	id, err := gitObjectID("tree", int64(raw.Len()), &raw)
	if err != nil || id != sha {
		return nil, sg.ErrInvalid
	}
	return entries, nil
}

func subtree(entries map[string]sourceEntry, name string) (string, error) {
	e := entries[pathfold.FoldComponent(name)]
	if e.Path != name || e.Mode != "040000" || e.Type != "tree" {
		return "", sg.ErrInvalid
	}
	return e.SHA, nil
}

func (s *sourceScan) files(m sg.Merge) (map[string][]byte, error) {
	role := string(s.policy.Holder.Scope.Role)
	tree := m.Tree
	for _, dir := range []string{"skills", role} {
		entries, err := s.tree(tree)
		if err != nil {
			return nil, err
		}
		tree, err = subtree(entries, dir)
		if err != nil {
			return nil, err
		}
	}
	root, err := s.tree(tree)
	if err != nil {
		return nil, err
	}
	export, err := subtree(root, "export")
	if err != nil {
		return nil, err
	}
	entries, err := s.tree(export)
	if err != nil {
		return nil, err
	}
	dirs := map[string]map[string]sourceEntry{"export": entries}
	files := map[string][]byte{}
	read := func(name string, e sourceEntry) error {
		if e.Path != path.Base(name) || e.Mode != "100644" || e.Type != "blob" || e.Size == nil || *e.Size < 0 || *e.Size > sg.MaxFile {
			return sg.ErrInvalid
		}
		data := make([]byte, *e.Size)
		err := s.get(rawSource+m.Commit+"/skills/"+role+"/"+name, *e.Size, func(body io.Reader) error {
			if _, err := io.ReadFull(body, data); err != nil {
				return err
			}
			_, err := io.Copy(io.Discard, body)
			return err
		})
		if err != nil {
			return err
		}
		id, err := gitObjectID("blob", int64(len(data)), bytes.NewReader(data))
		if err != nil || id != e.SHA {
			return sg.ErrInvalid
		}
		files[name] = data
		return nil
	}
	if err := read(sg.Manifest, entries["manifest.tsv"]); err != nil {
		return nil, err
	}
	paths, err := s.policy.Paths(files[sg.Manifest])
	if err != nil {
		return nil, err
	}
	for _, name := range paths {
		dir := path.Dir(name)
		if dir == "." {
			if err := read(name, root[pathfold.FoldComponent(name)]); err != nil {
				return nil, err
			}
			continue
		}
		parts := strings.Split(dir, "/")
		for i := 1; i < len(parts); i++ {
			parent := strings.Join(parts[:i], "/")
			child := parent + "/" + parts[i]
			if dirs[child] != nil {
				continue
			}
			sha, err := subtree(dirs[parent], parts[i])
			if err != nil {
				return nil, err
			}
			dirs[child], err = s.tree(sha)
			if err != nil {
				return nil, err
			}
			delete(dirs[parent], pathfold.FoldComponent(parts[i]))
		}
		key := pathfold.FoldComponent(path.Base(name))
		if name != sg.Manifest {
			if err := read(name, dirs[dir][key]); err != nil {
				return nil, err
			}
		}
		delete(dirs[dir], key)
	}
	for _, dir := range dirs {
		if len(dir) > 0 {
			return nil, sg.ErrInvalid
		}
	}
	return files, nil
}

func (r *GuidanceReader) Fetch(ctx context.Context, p sg.Policy, boundary, exact string) (sg.Candidate, error) {
	var c sg.Candidate
	if _, err := p.Source(); err != nil || !pathfold.ValidSHA1Hex(boundary) || (exact != "" && !pathfold.ValidSHA1Hex(exact)) {
		return c, sg.ErrInvalid
	}
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	default:
		return c, sg.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	s := sourceScan{ctx: ctx, policy: p, remaining: 24 << 20, client: http.Client{Transport: r.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	var repo sourceRepo
	if err := s.read("", &repo); err != nil {
		return c, err
	}
	if !s.matches(repo) {
		return c, sg.ErrInvalid
	}
	sha := exact
	if sha == "" {
		var ref struct {
			Ref    string
			Object sourceObject
		}
		if err := s.read("/git/ref/heads/"+sg.Ref, &ref); err != nil {
			return c, err
		}
		if ref.Ref != "refs/heads/"+sg.Ref || ref.Object.Type != "commit" || !pathfold.ValidSHA1Hex(ref.Object.SHA) {
			return c, sg.ErrInvalid
		}
		sha = ref.Object.SHA
	}
	for {
		if len(c.History) >= sg.MaxMerges {
			return c, sg.ErrInvalid
		}
		m, err := s.merge(sha)
		if err != nil {
			return c, err
		}
		c.History = append(c.History, m)
		if sha == boundary || (m.Parent == boundary && boundary != p.Anchor) {
			break
		}
		sha = m.Parent
	}
	files, err := s.files(c.History[0])
	c.Files = files
	return c, err
}
