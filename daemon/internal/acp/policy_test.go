package acp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func policyWorkspace(t *testing.T) (string, *ReadOnlyPolicy) {
	t.Helper()
	dir := workspace(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("no"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "pkg"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "util.py"), []byte("x = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"escape.txt":  filepath.Join(outside, "secret.txt"),
		"inside.py":   filepath.Join(dir, "stats.py"),
		"linked-pkg":  filepath.Join(dir, "pkg"),
		"outside-dir": outside,
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	policy, err := NewReadOnlyPolicy(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = policy.Close() })
	return dir, policy
}

func readOf(path string) ToolCall {
	input := json.RawMessage(`{"file_path":` + quote(path) + `}`)
	return ToolCall{
		ToolCallID: "call-1",
		Kind:       "read",
		Name:       "read_file",
		Title:      "read_file(" + path + ")",
		Locations:  []Location{{Path: path}},
		RawInput:   input,
		Args:       input,
	}
}

func quote(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestReadOnlyPolicyAllowsOnlyAnUnambiguousReadOfOneWorkspaceFile(t *testing.T) {
	t.Parallel()
	dir, policy := policyWorkspace(t)
	stats := filepath.Join(dir, "stats.py")
	cases := map[string]struct {
		call ToolCall
		want Reason
	}{
		"an absolute path inside": {readOf(stats), ReasonWorkspaceRead},
		"a relative path inside":  {readOf("stats.py"), ReasonWorkspaceRead},
		"a nested file":           {readOf(filepath.Join(dir, "pkg", "util.py")), ReasonWorkspaceRead},
		"a bare title and a line": {func() ToolCall {
			c := readOf(stats)
			c.Title = "read_file"
			c.RawInput = json.RawMessage(`{"file_path":` + quote(stats) + `,"offset":10,"limit":20}`)
			return c
		}(), ReasonWorkspaceRead},
		"mixed relative and absolute claims": {func() ToolCall {
			c := readOf(stats)
			c.Args = json.RawMessage(`{"file_path":"stats.py"}`)
			c.Title = "read_file(stats.py)"
			return c
		}(), ReasonWorkspaceRead},
		"an edit": {func() ToolCall {
			c := readOf(stats)
			c.Kind, c.Name = "edit", "write_file"
			return c
		}(), ReasonNotARead},
		"an execute": {func() ToolCall {
			c := readOf(stats)
			c.Kind, c.Name = "execute", "run_command"
			return c
		}(), ReasonNotARead},
		"a read kind with another tool": {func() ToolCall {
			c := readOf(stats)
			c.Name = "read_url"
			return c
		}(), ReasonNotARead},
		"a fetch": {func() ToolCall {
			c := readOf(stats)
			c.Kind = "fetch"
			return c
		}(), ReasonNotARead},
		"no path anywhere":                {ToolCall{ToolCallID: "call-1", Kind: "read", Name: "read_file"}, ReasonNoPath},
		"an absolute path outside":        {readOf(filepath.Join(filepath.Dir(dir), "other", "x.py")), ReasonOutside},
		"a traversal":                     {readOf("../stats.py"), ReasonOutside},
		"a home-relative path":            {readOf("~/.gemini/token"), ReasonExpandable},
		"a variable in the path":          {readOf("$HOME/stats.py"), ReasonExpandable},
		"a traversal that returns":        {readOf("pkg/../stats.py"), ReasonOutside},
		"the workspace itself":            {readOf(dir), ReasonNotRegular},
		"a link that escapes":             {readOf("escape.txt"), ReasonLink},
		"a link that stays inside":        {readOf("inside.py"), ReasonLink},
		"a file under a linked directory": {readOf("linked-pkg/util.py"), ReasonLink},
		"a file under a link outside":     {readOf("outside-dir/secret.txt"), ReasonLink},
		"a directory":                     {readOf("pkg"), ReasonNotRegular},
		"a missing file":                  {readOf("missing.py"), ReasonNotRegular},
		"a file used as a directory":      {readOf("stats.py/x"), ReasonNotRegular},
		"a location that disagrees": {func() ToolCall {
			c := readOf(stats)
			c.Locations = append(c.Locations, Location{Path: filepath.Join(dir, "pkg", "util.py")})
			return c
		}(), ReasonPathsDisagree},
		"an input that disagrees": {func() ToolCall {
			c := readOf(stats)
			c.RawInput = json.RawMessage(`{"file_path":"pkg/util.py"}`)
			return c
		}(), ReasonPathsDisagree},
		"a second path key": {func() ToolCall {
			c := readOf(stats)
			c.Args = json.RawMessage(`{"file_path":"stats.py","dir":"/etc"}`)
			return c
		}(), ReasonOutside},
		"a title that names another file": {func() ToolCall {
			c := readOf(stats)
			c.Title = "read_file(pkg/util.py)"
			return c
		}(), ReasonTitleDisagrees},
		"a title that names another tool": {func() ToolCall {
			c := readOf(stats)
			c.Title = "Reading stats.py"
			return c
		}(), ReasonTitleDisagrees},
		"a nested input": {func() ToolCall {
			c := readOf(stats)
			c.RawInput = json.RawMessage(`{"file_path":` + quote(stats) + `,"options":{"path":"/etc/passwd"}}`)
			return c
		}(), ReasonInputShape},
		"a path in an array": {func() ToolCall {
			c := readOf(stats)
			c.Args = json.RawMessage(`{"file_path":["stats.py","/etc/passwd"]}`)
			return c
		}(), ReasonInputShape},
		"text under a key that names no path": {func() ToolCall {
			c := readOf(stats)
			c.RawInput = json.RawMessage(`{"file_path":` + quote(stats) + `,"target":"/etc/passwd"}`)
			return c
		}(), ReasonInputShape},
		"an input that is not an object": {func() ToolCall {
			c := readOf(stats)
			c.RawInput = json.RawMessage(`"stats.py"`)
			return c
		}(), ReasonInputShape},
		"an empty path value": {func() ToolCall {
			c := readOf(stats)
			c.Args = json.RawMessage(`{"file_path":""}`)
			return c
		}(), ReasonInputShape},
		"a diff on a read": {func() ToolCall {
			c := readOf(stats)
			path, text := stats, "x"
			c.Content = []ToolContent{{Type: "diff", Path: &path, NewText: &text}}
			return c
		}(), ReasonContentOnRead},
		"a terminal on a read": {func() ToolCall {
			c := readOf(stats)
			id := "term-1"
			c.Content = []ToolContent{{Type: "terminal", TerminalID: &id}}
			return c
		}(), ReasonContentOnRead},
		"a NUL in the path": {readOf("stats.py\x00.txt"), ReasonOutside},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := policy.Decide(tc.call)
			if got.Reason != tc.want || got.Allow != (tc.want == ReasonWorkspaceRead) {
				t.Fatalf("Decide = %+v, want %q", got, tc.want)
			}
		})
	}
}

func TestReadOnlyPolicyAcceptsTheWorkspaceUnderEitherName(t *testing.T) {
	t.Parallel()
	real := workspace(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	policy, err := NewReadOnlyPolicy(alias)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = policy.Close() })
	for _, path := range []string{filepath.Join(alias, "stats.py"), filepath.Join(real, "stats.py")} {
		if got := policy.Decide(readOf(path)); !got.Allow {
			t.Fatalf("Decide(%s) = %+v, want allowed", path, got)
		}
	}
	if _, err := NewReadOnlyPolicy("relative/dir"); err == nil {
		t.Fatal("a relative workspace was accepted")
	}
}

func TestAnswerPicksOnlyAOnceOnlyOptionOrCancels(t *testing.T) {
	t.Parallel()
	allow := Decision{Allow: true, Reason: ReasonWorkspaceRead}
	reject := Decision{Reason: ReasonNotARead}
	opt := func(id, kind string) PermissionOption { return PermissionOption{OptionID: id, Name: id, Kind: kind} }
	standard := []PermissionOption{opt("always", "allow_always"), opt("once", "allow_once"), opt("no", "reject_once"), opt("never", "reject_always")}
	cases := map[string]struct {
		options  []PermissionOption
		decision Decision
		want     Answer
	}{
		"an allowed read": {standard, allow, Answer{OptionID: "once", Allowed: true, Reason: ReasonWorkspaceRead}},
		"a rejected call": {standard, reject, Answer{OptionID: "no", Reason: ReasonNotARead}},
		"no allow once":   {[]PermissionOption{opt("always", "allow_always"), opt("no", "reject_once")}, allow, Answer{OptionID: "no", Reason: ReasonNoAllowOption}},
		"no reject once":  {[]PermissionOption{opt("once", "allow_once"), opt("never", "reject_always")}, reject, Answer{Reason: ReasonNoSafeOption}},
		"only always":     {[]PermissionOption{opt("always", "allow_always"), opt("never", "reject_always")}, allow, Answer{Reason: ReasonNoSafeOption}},
		"two allow once":  {[]PermissionOption{opt("a", "allow_once"), opt("b", "allow_once"), opt("no", "reject_once")}, allow, Answer{OptionID: "no", Reason: ReasonNoAllowOption}},
		"a repeated id":   {[]PermissionOption{opt("x", "allow_once"), opt("x", "reject_once")}, reject, Answer{Reason: ReasonNoSafeOption}},
		"an unknown kind": {[]PermissionOption{opt("once", "allow_once"), opt("no", "reject_once"), opt("maybe", "allow_session")}, allow, Answer{Reason: ReasonNoSafeOption}},
		"an empty id":     {[]PermissionOption{opt("", "allow_once"), opt("no", "reject_once")}, allow, Answer{Reason: ReasonNoSafeOption}},
		"a long id":       {[]PermissionOption{opt(strings.Repeat("a", maxIDBytes+1), "allow_once"), opt("no", "reject_once")}, allow, Answer{Reason: ReasonNoSafeOption}},
		"no options":      {nil, reject, Answer{Reason: ReasonNoSafeOption}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := answerFor(PermissionRequest{Options: tc.options}, tc.decision)
			if got != tc.want {
				t.Fatalf("answer = %+v, want %+v", got, tc.want)
			}
		})
	}
}
