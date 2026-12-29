package publish

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
)

type sourceResponses map[string]string

func (responses sourceResponses) RoundTrip(req *http.Request) (*http.Response, error) {
	body, ok := responses[req.URL.String()]
	if !ok || req.Method != "GET" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
		return nil, fmt.Errorf("unexpected source request")
	}
	status := 200
	header := http.Header{}
	if body == "reset" {
		return &http.Response{StatusCode: status, Body: io.NopCloser(iotest.ErrReader(&net.OpError{Op: "read", Err: errors.New("reset")})), ContentLength: -1, Header: header, Request: req}, nil
	}
	if body == "redirect" {
		status = 302
		header.Set("Location", sourceAPI+"/substitute")
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Header: header, Request: req}, nil
}

func recordedExport(t *testing.T, policy sg.Policy, mode string) sourceResponses {
	t.Helper()
	role := policy.Holder.Scope.Role
	c := guidancetest.Export(role, "a", "Guidance")
	m := c.History[0]
	responses := sourceResponses{}
	dirs := map[string][]sourceEntry{}
	prefix := "skills/" + string(role)
	for name, data := range c.Files {
		file := prefix + "/" + name
		responses[rawSource+m.Commit+"/"+file] = string(data)
		size := int64(len(data))
		oid, err := gitObjectID("blob", size, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		entry := sourceEntry{Path: path.Base(file), Type: "blob", Mode: "100644", SHA: oid, Size: &size}
		if name == sg.Manifest {
			if mode == "alias" {
				alias := entry
				alias.Path = "Manifest.tsv"
				dirs[path.Dir(file)] = append(dirs[path.Dir(file)], alias)
			} else {
				entry.Mode = mode
			}
		}
		dirs[path.Dir(file)] = append(dirs[path.Dir(file)], entry)
	}
	for _, dir := range []string{prefix + "/export/vectors", prefix + "/export/guidance", prefix + "/export/evaluators", prefix + "/export", prefix, "skills", "."} {
		var buf bytes.Buffer
		entries := dirs[dir]
		slices.SortFunc(entries, func(a, b sourceEntry) int { return strings.Compare(a.Path, b.Path) })
		for _, e := range entries {
			oid, err := hex.DecodeString(e.SHA)
			if err != nil {
				t.Fatal(err)
			}
			buf.WriteString(strings.TrimPrefix(e.Mode, "0") + " " + e.Path + "\x00")
			buf.Write(oid)
		}
		id, err := gitObjectID("tree", int64(buf.Len()), &buf)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		responses[sourceAPI+"/git/trees/"+id] = fmt.Sprintf(`{"sha":"%s","truncated":false,"tree":%s}`, id, data)
		dirs[path.Dir(dir)] = append(dirs[path.Dir(dir)], sourceEntry{Path: path.Base(dir), Type: "tree", Mode: "040000", SHA: id})
		m.Tree = id
	}
	repo := `{"full_name":"freeasinbird/free-skills","owner":{"id":99},"id":900,"default_branch":"main"}`
	responses[sourceAPI] = repo
	responses[sourceAPI+"/git/commits/"+m.Head] = fmt.Sprintf(`{"sha":"%s","tree":{"sha":"%s"}}`, m.Head, m.Tree)
	responses[sourceAPI+"/git/ref/heads/main"] = fmt.Sprintf(`{"ref":"refs/heads/main","object":{"type":"commit","sha":"%s"}}`, m.Commit)
	responses[sourceAPI+"/git/commits/"+m.Commit] = fmt.Sprintf(`{"sha":"%s","tree":{"sha":"%s"},"parents":[{"sha":"%s"},{"sha":"%s"}]}`, m.Commit, m.Tree, m.Parent, m.Head)
	responses[sourceAPI+"/commits/"+m.Commit+"/pulls?per_page=100"] = fmt.Sprintf(`[{"number":1,"merge_commit_sha":"%s"}]`, m.Commit)
	responses[sourceAPI+"/pulls/1"] = fmt.Sprintf(`{"merged":true,"number":1,"merged_at":"2026-01-01T00:01:00Z","merge_commit_sha":"%s","base":{"ref":"main","sha":"%s","repo":%s},"head":{"sha":"%s"}}`, m.Commit, m.Parent, repo, m.Head)
	responses[sourceAPI+"/pulls/1/reviews?per_page=100"] = fmt.Sprintf(`[{"id":11,"user":{"id":13},"state":"APPROVED","commit_id":"%s","submitted_at":"2026-01-01T00:00:00Z"}]`, m.Head)
	responses[sourceAPI+"/commits/"+m.Head+"/check-runs?per_page=100&filter=latest"] = fmt.Sprintf(`{"total_count":1,"check_runs":[{"id":4,"name":"required","app":{"id":42},"head_sha":"%s","status":"completed","conclusion":"success","completed_at":"2026-01-01T00:00:00Z"}]}`, m.Head)
	return responses
}

func TestGuidanceReader(t *testing.T) {
	t.Parallel()
	h := domain.AutomationHolder{Scope: domain.AutomationScope{Project: "p", RepositoryID: 1, Role: domain.MergeCleanup}, OwnerID: 2, Operator: "op", Installation: "machine", Generation: 1, AppID: 4, BotID: 5, AppInstallationID: 6}
	p := guidancetest.Policy(t, domain.AutomationSnapshot{Holder: h}, nil)
	read := func(data sourceResponses) error {
		r := NewGuidanceReader()
		r.transport = data
		c, err := r.Fetch(t.Context(), p, p.Anchor, "")
		if err != nil {
			return err
		}
		_, err = p.Verify(c, p.Anchor)
		return err
	}
	if err := read(recordedExport(t, p, "100644")); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"100755", "120000", "160000", "alias"} {
		if read(recordedExport(t, p, mode)) == nil {
			t.Fatal(mode)
		}
	}
	for _, change := range [][2]string{
		{"900", "901"},
		{`"id":99`, `"id":1`},
		{`"id":900`, `"ID":901,"id":900`},
		{"APPROVED", "DISMISSED"},
		{"success", "failure"},
		{`"truncated":false`, `"truncated":true`},
		{"Guidance\n", "Tampered\n"},
		{"Guidance\n", "Guidance"},
		{"refs/heads/main", "refs/heads/next"},
		{`"merged":true`, `"merged":false`},
		{`"commit_id":"d`, `"commit_id":"a`},
		{`"id":42`, `"id":43`},
	} {
		data := recordedExport(t, p, "100644")
		for k, v := range data {
			data[k] = strings.ReplaceAll(v, change[0], change[1])
		}
		if read(data) == nil {
			t.Fatal("accepted", change)
		}
	}
	data := recordedExport(t, p, "100644")
	reviews := sourceAPI + "/pulls/1/reviews?per_page=100"
	request := fmt.Sprintf(`{"id":7,"user":{"id":13},"state":"CHANGES_REQUESTED","commit_id":"%s","submitted_at":"2025-12-31T23:59:00Z"}`, guidancetest.Revision("c"))
	data[reviews] = "[" + request + "," + data[reviews][1:]
	if err := read(data); err != nil {
		t.Fatal("superseded review blocked approved head", err)
	}
	withdraw := strings.Replace(request, "2025-12-31T23:59:00Z", "2026-01-01T00:00:01Z", 1)
	data[reviews] = strings.TrimSuffix(data[reviews], "]") + "," + withdraw + "]"
	if read(data) == nil {
		t.Fatal("used withdrawn approval")
	}
	data[sourceAPI] = "reset"
	if !errors.Is(read(data), sg.ErrUnavailable) {
		t.Fatal("network reset treated as refusal")
	}
	data[sourceAPI] = "redirect"
	if !errors.Is(read(data), sg.ErrInvalid) {
		t.Fatal("followed redirect")
	}
}
