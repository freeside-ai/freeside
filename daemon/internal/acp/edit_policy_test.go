package acp

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const statsFixed = "def mean(xs):\n    return sum(xs) / len(xs)\n"

func editWorkspace(t *testing.T) (string, *EditPolicy) {
	t.Helper()
	dir, _ := policyWorkspace(t)
	policy, err := NewEditPolicy(dir, func(rel string) Reason {
		switch {
		case strings.HasPrefix(rel, ".agents"):
			return ReasonConfiguration
		case strings.HasPrefix(rel, "deploy"):
			return ReasonProtectedPath
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = policy.Close() })
	return dir, policy
}

func editOf(path, text, oldText, newText string) ToolCall {
	return ToolCall{
		ToolCallID: "call-1", Kind: "edit", Name: "write_file", Title: "write_file(" + path + ")",
		Locations: []Location{{Path: path}},
		RawInput:  json.RawMessage(`{"file_path":` + quote(path) + `,"content":` + quote(text) + `}`),
		Args:      json.RawMessage(`{"file_path":` + quote(path) + `}`),
		Content:   []ToolContent{{Type: "diff", Path: &path, OldText: &oldText, NewText: &newText}},
	}
}

func TestEditPolicyAllowsOnlyOneScopedEditWhosePathsAndDiffAgree(t *testing.T) {
	t.Parallel()
	dir, policy := editWorkspace(t)
	stats := filepath.Join(dir, "stats.py")
	whole, err := fs.ReadFile(os.DirFS(dir), "stats.py")
	if err != nil {
		t.Fatal(err)
	}
	fragment := func(path string) ToolCall { return editOf(path, statsFixed, " / len(xs) + 1\n", " / len(xs)\n") }
	changed := func(change func(*ToolCall)) ToolCall {
		c := fragment(stats)
		change(&c)
		return c
	}
	cases := map[string]struct {
		call ToolCall
		want Reason
	}{
		"a fragment of the file":     {fragment(stats), ReasonWorkspaceEdit},
		"the whole file":             {editOf(stats, statsFixed, string(whole), statsFixed), ReasonWorkspaceEdit},
		"a new file in a new folder": {editOf("new/deep/a.py", "x\n", "", "x\n"), ReasonWorkspaceEdit},
		"a deletion of the last text": {
			editOf("pkg/util.py", "", "x = 1\n", ""), ReasonWorkspaceEdit,
		},
		"a read":                       {readOf(stats), ReasonWorkspaceRead},
		"a command":                    {changed(func(c *ToolCall) { c.Kind, c.Name = "execute", "run_command" }), ReasonNotAnEdit},
		"another edit tool":            {changed(func(c *ToolCall) { c.Name = "move_file" }), ReasonNotAnEdit},
		"a delete":                     {changed(func(c *ToolCall) { c.Kind = "delete" }), ReasonNotAnEdit},
		"no diff":                      {changed(func(c *ToolCall) { c.Content = nil }), ReasonOneDiff},
		"two diffs":                    {changed(func(c *ToolCall) { c.Content = append(c.Content, c.Content[0]) }), ReasonOneDiff},
		"a terminal":                   {changed(func(c *ToolCall) { id := "t"; c.Content = []ToolContent{{Type: "terminal", TerminalID: &id}} }), ReasonOneDiff},
		"no text":                      {changed(func(c *ToolCall) { c.RawInput = c.Args }), ReasonInputShape},
		"two texts":                    {changed(func(c *ToolCall) { c.Args = json.RawMessage(`{"content":"other"}`) }), ReasonDiffDisagrees},
		"a text no key names":          {changed(func(c *ToolCall) { c.Args = json.RawMessage(`{"command":"sh"}`) }), ReasonInputShape},
		"a diff of another file":       {changed(func(c *ToolCall) { p := "pkg/util.py"; c.Content[0].Path = &p }), ReasonPathsDisagree},
		"a location elsewhere":         {changed(func(c *ToolCall) { c.Locations[0].Path = "pkg/util.py" }), ReasonPathsDisagree},
		"a title of another file":      {changed(func(c *ToolCall) { c.Title = "write_file(pkg/util.py)" }), ReasonTitleDisagrees},
		"text the diff does not make":  {editOf(stats, statsFixed+"import os\n", " / len(xs) + 1\n", " / len(xs)\n"), ReasonDiffDisagrees},
		"old text the file lacks":      {editOf(stats, statsFixed, "absent\n", ""), ReasonDiffDisagrees},
		"a file shown as new":          {editOf(stats, statsFixed, "", statsFixed), ReasonDiffDisagrees},
		"a path outside":               {fragment("/etc/hosts"), ReasonOutside},
		"a traversal":                  {fragment("pkg/../stats.py"), ReasonOutside},
		"a home-relative path":         {fragment("~/stats.py"), ReasonExpandable},
		"a link":                       {fragment("inside.py"), ReasonLink},
		"a file under a linked folder": {editOf("outside-dir/new.txt", "x", "", "x"), ReasonLink},
		"a folder":                     {editOf("pkg", "x", "", "x"), ReasonNotRegular},
		"a file used as a folder":      {editOf("stats.py/x", "x", "", "x"), ReasonNotRegular},
		"configuration":                {editOf(".agents/hooks.json", "{}", "", "{}"), ReasonConfiguration},
		"a protected path":             {editOf("deploy/prod.yml", "x", "", "x"), ReasonProtectedPath},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := policy.Decide(tc.call)
			if got.Reason != tc.want || got.Allow != (tc.want == ReasonWorkspaceEdit || tc.want == ReasonWorkspaceRead) {
				t.Fatalf("Decide = %+v, want %q", got, tc.want)
			}
		})
	}
}

func TestACompletedEditNamedOnlyByItsInputKeepsTheApprovedFile(t *testing.T) {
	t.Parallel()
	_, policy := editWorkspace(t)
	named := func(path string) ToolCall {
		return ToolCall{Kind: "edit", Name: "write_file", RawInput: json.RawMessage(
			`{"file_path":` + quote(path) + `,"content":` + quote(statsFixed) + `}`)}
	}
	approved := named("stats.py")
	if !policy.AcceptsCompleted(named("stats.py"), &approved) {
		t.Error("the approved edit was refused")
	}
	if policy.AcceptsCompleted(named("pkg/util.py"), &approved) {
		t.Error("the same text in another file was accepted")
	}
}

func TestRelayHoldsACompletedEditToItsApproval(t *testing.T) {
	t.Parallel()
	done := func(extra string) string {
		return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + fixtureSession +
			`","update":{"sessionUpdate":"tool_call_update","toolCallId":"call-edit-1","status":"completed"` + extra + `}}}`
	}
	diff := func(path, text string) string {
		return `,"content":[{"type":"diff","path":` + quote(path) + `,"newText":` + quote(text) + `}]`
	}
	cases := map[string]struct {
		ask    bool
		done   string
		want   Outcome
		detail string
	}{
		"as approved":            {true, done(""), OutcomeCompleted, ""},
		"never asked about":      {false, done(""), OutcomeFailed, DetailUnapprovedCall},
		"another file":           {true, done(`,"locations":[{"path":"pkg/util.py"}]`), OutcomeFailed, DetailUnapprovedCall},
		"a diff of another file": {true, done(diff("pkg/util.py", statsFixed)), OutcomeFailed, DetailUnapprovedCall},
		"a diff of another text": {true, done(diff("stats.py", "other")), OutcomeFailed, DetailUnapprovedCall},
		"the diff it made":       {true, done(diff("stats.py", statsFixed)), OutcomeCompleted, ""},
		"a terminal":             {true, done(`,"content":[{"type":"terminal","terminalId":"t"}]`), OutcomeFailed, DetailUnapprovedCall},
		"another text":           {true, done(`,"rawInput":{"file_path":"stats.py","content":"other"}`), OutcomeFailed, DetailUnapprovedCall},
		"it became a command":    {true, done(`,"kind":"execute","name":"run_command"`), OutcomeFailed, DetailUnapprovedCall},
		"it reads as a read":     {true, done(`,"kind":"read","name":"read_file"`), OutcomeFailed, DetailUnapprovedCall},
		"it moved to a setting":  {true, done(`,"rawInput":{"file_path":".agents/hooks.json","content":"{}"}`), OutcomeFailed, DetailUnapprovedCall},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, policy := editWorkspace(t)
			s, started := startSessionUnder(t, dir, policy)
			s.handshake()
			if err := <-started; err != nil {
				t.Fatal(err)
			}
			if err := s.relay.Prompt("Fix the mean."); err != nil {
				t.Fatal(err)
			}
			prompt := s.expect("session/prompt")
			s.send(s.fixture("edit_call"))
			if tc.ask {
				if got := s.answer(s.fixture("edit_permission")); got != "allow" {
					t.Fatalf("the edit was answered %q", got)
				}
				if err := os.WriteFile(filepath.Join(dir, "stats.py"), []byte(statsFixed), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s.send(tc.done)
			s.endTurn(prompt.ID, "end_turn", true)
			if got := onlyTurn(t, s.settle(t)); got.Outcome != tc.want || got.Detail != tc.detail {
				t.Fatalf("turn = %+v, want %s %q", got, tc.want, tc.detail)
			}
		})
	}
}
