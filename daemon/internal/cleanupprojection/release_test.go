package cleanupprojection

import (
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type vector struct {
	name, program, facts, expected string
	status                         int
}

func vectors(t *testing.T) []vector {
	t.Helper()
	raw, err := os.ReadFile("testdata/upstream/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	if err = json.Unmarshal(raw, &files); err != nil {
		t.Fatal(err)
	}
	manifest, err := bundle.ReadFile("testdata/upstream/export/manifest.tsv")
	if err != nil {
		t.Fatal(err)
	}
	var result []vector
	invalid := 0
	for row := range strings.SplitSeq(string(manifest), "\n") {
		if !strings.HasPrefix(row, "vector\t") {
			continue
		}
		f := strings.Split(row, "\t")
		status, err := strconv.Atoi(f[3])
		facts, found := files[f[4]]
		if err != nil || !found || contentaddr.Sum([]byte(facts)) != f[5] || contentaddr.Sum([]byte(files[f[6]])) != f[7] {
			t.Fatal(f[1])
		}
		if status == 3 {
			invalid++
		}
		result = append(result, vector{f[1], f[2], facts, files[f[6]], status})
	}
	if len(result) != 136 || invalid != 21 {
		t.Fatal(len(result), invalid)
	}
	return result
}

func TestRelease(t *testing.T) {
	t.Parallel()
	out, err := exec.CommandContext(t.Context(), "python3", "-I", "../../../scripts/package-cleanup-projection.py").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != contentaddr.Hex(string(Release)) {
		t.Fatalf("package: %v %s", err, out)
	}
	e, err := reviewed()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors(t) {
		if e.programs[v.program] == "" {
			t.Fatal(v.name)
		}
	}
}

func TestRefuseForgedOutput(t *testing.T) {
	t.Parallel()
	for _, data := range []string{"decision\tchanged", "decision\tchanged\ndecision\tchanged\n", "decision\tchanged\ntext\t\\u0000\n", "decision\tchanged\ntext\tbad\x00\n", "decision\tchanged\n" + strings.Repeat("row\tx\n", 1000), "decision\t" + strings.Repeat("a", maxBytes) + "\n"} {
		if _, err := decode(data, 0); err == nil {
			t.Fatal("accepted malformed output")
		}
	}
	for _, data := range []string{"decision\tchanged\noperation\twrite-tracker\ntext\tnew\n", "decision\tchanged\noperation\tread-issue\ntext\tnew\nreport\tmessage\n", "decision\tunchanged\ntext\tnew\nreport\tmessage\n", "decision\tunchanged\ntext\told\nreport\tmessage\noperation\twrite-tracker\n"} {
		rows, err := decode(data, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = (reportGuard{Input: Input{Text: "old"}}).refreshAdvice("", rows); err == nil {
			t.Fatal("accepted forged advice")
		}
	}
}

func TestConflictingStackEvidence(t *testing.T) {
	t.Parallel()
	base := Issue{"acme/app#14", Open}
	in := Input{Repository: "acme/app", Tracker: 18, Units: []Unit{
		{Issue: Issue{"acme/app#11", Open}, Node: "i11", Ref: "#11", Stack: &Stack{Base: base, ChildChecked: true}},
		{Issue: Issue{"acme/app#12", Open}, Node: "i12", Ref: "#12", Stack: &Stack{Base: base, ChildChecked: true}},
	}}
	if _, err := in.Digest(); err != nil {
		t.Fatal(err)
	}
	guard := reportGuard{in, map[string]bool{}}
	if _, err := guard.dependencies(in.Units[0], []record{{"decision", "stated"}}); err == nil {
		t.Fatal("dropped stack")
	}
	in.Closed = true
	if in.MatchesMerge(14, nil) {
		t.Fatal("accepted stale merged PR")
	}
	in.Closed = false
	in.Units[0].Stack.Base.State = Closed
	if _, err := in.Digest(); err == nil {
		t.Fatal("accepted conflicting bases")
	}
	in.Units[1].Stack = nil
	in.Units[1].StartsAfter = []Issue{base}
	if _, err := in.Digest(); err == nil {
		t.Fatal("accepted conflicting prerequisite")
	}
	in.Units[1].StartsAfter = []Issue{{"acme/app#18", Merged}}
	if _, err := in.Digest(); err == nil {
		t.Fatal("open tracker credited as merged")
	}
}

func TestProposalBoundToTracker(t *testing.T) {
	t.Parallel()
	in := Input{Text: "Title\n## Status\n```mermaid\nflowchart LR\ni1[[\"#1 Work\"]]\n```\n- **Startable now:** #1.\n## Units\n- [ ] #1\n", Units: []Unit{{Issue: Issue{"acme/app#1", Merged}, Node: "i1", Ref: "#1"}}}
	updated := "Title\n## Status\n```mermaid\nflowchart LR\ni1[[\"#1 Work\"]]\n```\n- **Startable now:** all units merged.\n## Units\n- [x] #1\n"
	report := "changed; ticked #1; double-bordered none; startable now all units merged"
	guard := reportGuard{Input: in}
	if !guard.validReport("changed", updated, report) {
		t.Fatal("valid report rejected")
	}
	for _, bad := range []string{"changed; ticked ", strings.Replace(report, "#1", "#999", 1), strings.Replace(report, "all units merged", "#2", 1)} {
		if guard.validReport("changed", updated, bad) {
			t.Fatal("accepted", bad)
		}
	}
	if guard.validReport("changed", strings.Replace(updated, "[x]", "[ ]", 1), strings.Replace(report, "ticked #1", "ticked none", 1)) {
		t.Fatal("accepted incomplete refresh")
	}
	forged := guard
	forged.Text += "## Notes\n- [ ] #1\n"
	if forged.validReport("changed", strings.Replace(updated, "[x]", "[ ]", 1)+"## Notes\n- [x] #1\n", report) {
		t.Fatal("ticked Notes")
	}
	if guard.validReport("changed", "Other "+updated, report) {
		t.Fatal("unrelated edit")
	}
	guard.Units[0].State = Open
	guard.Text = strings.Replace(guard.Text, `i1[["#1 Work"]]`, `i1["#1 Work"]`, 1)
	in.Text = guard.Text
	if guard.validReport("changed", updated, report) {
		t.Fatal("open unit credited as merged")
	}
	if guard.validReport("changed", strings.Replace(in.Text, "#1.", "every open unit is fenced.", 1), "changed; ticked none; double-bordered none; startable now every open unit is fenced") {
		t.Fatal("invented a fence")
	}
	guard.held = map[string]bool{"#1": true}
	if guard.validReport("changed", strings.Replace(in.Text, "#1.", "every open unit is held.", 1), "changed; ticked none; double-bordered none; startable now every open unit is held") {
		t.Fatal("accepted missing hold reason")
	}
	if guard.validReport("changed", strings.Replace(in.Text, "## Status", "## Status\nclass i1 startable", 1), "changed; ticked none; double-bordered none; startable now #1") {
		t.Fatal("released held unit")
	}
}

func TestReviewedRefreshAdvice(t *testing.T) {
	t.Parallel()
	for _, v := range vectors(t) {
		if v.program != "tracker-refresh" || !strings.Contains(v.expected, "\nreport\t") {
			continue
		}
		fields := map[string]string{}
		for line := range strings.SplitSeq(strings.TrimSuffix(v.facts, "\n"), "\n") {
			k, value, _ := strings.Cut(line, "\t")
			fields[k] = unescape.Replace(value)
		}
		in := Input{Repository: fields["repository"], Text: fields["tracker-text"]}
		states := map[string]State{}
		for line := range strings.SplitSeq(fields["issue-states"], "\n") {
			key, state, _ := strings.Cut(line, "\t")
			states[key] = State(state)
		}
		for line := range strings.SplitSeq(in.Text, "\n") {
			if !strings.HasPrefix(line, "- [") || len(line) < 7 {
				continue
			}
			ref := strings.TrimSpace(line[6:])
			key := ref
			if strings.HasPrefix(ref, "#") {
				key = in.Repository + ref
			}
			if !states[key].valid() {
				continue
			}
			node := "i" + strings.TrimPrefix(ref, "#")
			if ref == "acme/tools#5" {
				node = "fs5"
			}
			u := Unit{Issue: Issue{key, states[key]}, Node: node, Ref: ref}
			for row := range strings.SplitSeq(fields["dependency-records"], "\n") {
				if p, ok := strings.CutPrefix(row, key+"\tstarts-after\t"); ok {
					u.StartsAfter = append(u.StartsAfter, Issue{p, states[p]})
				}
			}
			in.Units = append(in.Units, u)
		}
		rows, err := decode(v.expected, v.status)
		if err != nil {
			t.Fatal(v.name, err)
		}
		held := map[string]bool{}
		for _, u := range in.Units {
			held[u.Ref] = strings.Contains(v.expected, u.Ref+" held: ")
		}
		if _, err = (reportGuard{Input: in, held: held}).refreshAdvice("", rows); err != nil {
			t.Error(v.name, err)
		}
	}
}

func TestCrossRepositoryWait(t *testing.T) {
	t.Parallel()
	in := Input{Repository: "acme/app", Text: "## Status\n- **Startable now:** #1.", Units: []Unit{{Issue: Issue{"acme/app#1", Open}, Ref: "#1", Node: "i1", StartsAfter: []Issue{{"acme/app-tools#5", Open}, {"acme/app#6", Closed}}}}}
	guard := reportGuard{Input: in}
	check := func(refs string) bool {
		start := "every open unit waits on " + refs
		return guard.validReport("changed", "## Status\n- **Startable now:** "+start+".", "changed; ticked none; double-bordered none; startable now "+start)
	}
	if !check("acme/app-tools#5, #6") || check("-tools#5, #6") {
		t.Fatal("shortened a foreign repository name")
	}
}
