//go:build darwin && arm64 && cgo

package cleanupprojection

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func pilot(t *testing.T) evaluator {
	t.Helper()
	e, err := reviewed()
	if err != nil {
		t.Fatal(err)
	}
	build, err := unix.Sysctl("kern.osversion")
	if err != nil {
		t.Fatal(err)
	}
	if "darwin/arm64/"+build != e.Host || errors.Is(e.host(), ErrUnsupported) {
		if _, err := Project(t.Context(), Input{}); !errors.Is(err, ErrUnsupported) {
			t.Fatal("accepted unsupported host")
		}
		if "darwin/arm64/"+build == e.Host && (os.Getenv("CI") != "" || os.Getenv("DAEMON_TEST_SANDBOX") == "0") {
			t.Fatal("dedicated pilot verification requires an unconfined test process")
		}
		t.Skipf("verified hold on %s under unsupported build or confinement", build)
	}
	if err = e.host(); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestReviewedVectors(t *testing.T) {
	t.Parallel()
	e := pilot(t)
	for _, v := range vectors(t) {
		out, status, err := e.run(t.Context(), e.programs[v.program], v.facts)
		if err != nil || status != v.status || out != v.expected {
			t.Fatalf("%s: status %d, %v, got %q", v.name, status, err, out)
		}
	}
}

func TestProjectionReplay(t *testing.T) {
	t.Parallel()
	pilot(t)
	var in Input
	for _, v := range vectors(t) {
		if v.name == "refresh-partial-update" {
			in = Input{Repository: "acme/app", Tracker: 99, Text: unescape.Replace(strings.TrimPrefix(strings.Split(v.facts, "\n")[2], "tracker-text\t"))}
		}
	}
	merged := Issue{"acme/app#10", Merged}
	other := Issue{"acme/tools#5", Open}
	in.Units = []Unit{
		{Issue: merged, Node: "i10", Ref: "#10"},
		{Issue: Issue{"acme/app#11", Open}, Node: "i11", Ref: "#11", Body: "### Dependencies\n\n- starts-after #10\n- merges-after #13\n", StartsAfter: []Issue{merged}},
		{Issue: Issue{"acme/app#12", Open}, Node: "i12", Ref: "#12", Body: "### Dependencies\n\n- starts-after #10\n", StartsAfter: []Issue{merged}},
		{Issue: Issue{"acme/app#13", Open}, Node: "i13", Ref: "#13", Body: "### Dependencies\n\n- starts-after acme/tools#5\n", StartsAfter: []Issue{other}},
		{Issue: other, Node: "fs5", Ref: other.Key, Body: "### Dependencies\n\nNone\n"},
	}
	project := func() Advice {
		t.Helper()
		a, err := Project(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := project()
	if !a.Changed || !strings.Contains(a.Text, "**Startable now:** #11 (spine), acme/tools#5.") {
		t.Fatal(a.Report)
	}
	in.Text = a.Text
	if b := project(); b.Changed || b.Text != a.Text || b.Input == a.Input {
		t.Fatal(b.Report)
	}
	in.Text = strings.Replace(in.Text, "class i12 fenced", "class i12 fenced\n    class i11 owner", 1)
	if b := project(); !strings.Contains(b.Text, "**Startable now:** acme/tools#5.") {
		t.Fatal(b.Report)
	}
	in.Text = strings.Replace(in.Text, "class i11 owner", "class i11,i12,i13,fs5 owner", 1)
	if b := project(); !strings.Contains(b.Report, "every open unit is fenced or owner-run") {
		t.Fatal(b.Report)
	}
	in.Text = a.Text
	in.Units[3].StartsAfter = nil
	if _, err := Project(t.Context(), in); err == nil {
		t.Fatal("missing prerequisite")
	}
	in.Units[3].Body = "### Dependencies\n\n- stacked-on PR #14: feat/x\n"
	stack := &Stack{Base: Issue{"acme/app#14", Open}, HeadRef: "feat/x", DefaultRef: "main", ChildTarget: "feat/x"}
	in.Units[3].Stack = stack
	check := func(startable bool) {
		t.Helper()
		a := project()
		if strings.Contains(a.Report, "#13 (docs)") != startable {
			t.Fatal(a.Report)
		}
	}
	check(false)
	stack.ChildChecked = true
	stack.HeadRef, stack.ChildTarget = "feat/y", "feat/y"
	check(false)
	stack.HeadRef, stack.ChildTarget = "feat/x", "feat/x"
	check(true)
	stack.Base.State = Merged
	check(false)
	stack.ChildTarget, stack.DefaultRef = "?", "?"
	if _, err := Project(t.Context(), in); err == nil {
		t.Fatal("invalid branch proof")
	}
	stack.ChildTarget, stack.DefaultRef = "main", "main"
	check(true)
	stack.Base.State = Closed
	check(false)
	in.Units[3].Stack = nil
	in.Units[3].Body = "### Dependencies\n\n- starts-after ???\n"
	check(false)
	in.Units[3].Body = "invalid\x00"
	check(false)
	in.Units[4].State = Closed
	in.Units[4].Body = ""
	if b := project(); strings.Contains(b.Text, "[x] acme/tools#5") {
		t.Fatal(b.Report)
	}
	in.Text = strings.Replace(in.Text, "## Exit", "- [ ] #10\n## Exit", 1)
	if _, err := Project(t.Context(), in); err == nil {
		t.Fatal("ambiguous tracker")
	}
	in.Closed = true
	if b := project(); !b.Closed || b.Text != "" {
		t.Fatal(b)
	}
}

func TestIsolation(t *testing.T) {
	t.Parallel()
	e := pilot(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "private")
	if err := os.WriteFile(file, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := os.Open("testdata/probe.c")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	build := exec.CommandContext(t.Context(), "/usr/bin/clang", "-x", "c", "-", "-o", "probe")
	build.Dir, build.Stdin = dir, src
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v %s", err, out)
	}
	probe := exec.CommandContext(t.Context(), "./probe", "private")
	probe.Stdin = strings.NewReader(e.profile)
	probe.Dir = dir
	if out, err := probe.CombinedOutput(); err != nil || string(out) != "denied\n" {
		t.Fatalf("isolation: %v %s", err, out)
	}
	out, status, err := e.run(t.Context(), "BEGIN { for (k in ENVIRON) print k, ENVIRON[k] }\n", "")
	if err != nil || status != 0 || out != "LC_ALL C\n" {
		t.Fatal(status, err)
	}
	for _, program := range []string{
		"BEGIN { print \"partial\"; for(;;) {} }",
		"BEGIN { for(i=0;i<2000000;i++) a[i]=i; print 1 }",
		"BEGIN { for(i=0;i<1001;i++) print i }",
		"BEGIN { for(;;) printf \"0123456789\" }",
		"BEGIN { print \"partial\"; print \"x\" > \"" + file + "\" }",
	} {
		if data, _, err := e.run(t.Context(), program+"\n", ""); err == nil || data != "" {
			t.Fatalf("accepted %s", program)
		}
	}
}
