//go:build darwin && arm64 && cgo

package cleanupprojection

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type issueText struct {
	state State
	body  string
}

type fakeFacts struct {
	issues map[string]issueText
	stack  Stack
	asked  []string
}

func (f *fakeFacts) Issue(_ context.Context, key string) (State, string, error) {
	f.asked = append(f.asked, key)
	i, ok := f.issues[key]
	if !ok {
		return "", "", errors.New("no fact for " + key)
	}
	return i.state, i.body, nil
}

func (f *fakeFacts) Stack(_ context.Context, unit, base string) (Stack, error) {
	f.asked = append(f.asked, unit+" on "+base)
	return f.stack, nil
}

func TestGatherInputs(t *testing.T) {
	t.Parallel()
	pilot(t)
	var text string
	for _, v := range vectors(t) {
		if v.name == "refresh-partial-update" {
			text = unescape.Replace(strings.TrimPrefix(strings.Split(v.facts, "\n")[2], "tracker-text\t"))
		}
	}
	facts := &fakeFacts{
		issues: map[string]issueText{
			"acme/app#10":  {Merged, "ignored once merged"},
			"acme/app#11":  {Open, "### Dependencies\n\n- starts-after #10\n- merges-after #13\n"},
			"acme/app#12":  {Open, "### Dependencies\n\n- starts-after nothing sensible\n"},
			"acme/app#13":  {Open, "### Dependencies\n\n- starts-after #20\n- stacked-on PR #14: feat/x\n"},
			"acme/tools#5": {Open, "### Dependencies\n\nNone\n"},
			"acme/app#14":  {Open, ""},
			"acme/app#20":  {Closed, ""},
		},
		stack: Stack{HeadRef: "feat/x", DefaultRef: "main", ChildChecked: true, ChildTarget: "feat/x"},
	}
	in, err := Gather(t.Context(), "acme/app", 99, text, facts)
	if err != nil {
		t.Fatal(err)
	}
	stack := facts.stack
	stack.Base = Issue{"acme/app#14", Open}
	want := []Unit{
		{Issue: Issue{"acme/app#10", Merged}, Node: "i10", Ref: "#10"},
		{Issue: Issue{"acme/app#11", Open}, Node: "i11", Ref: "#11", Body: facts.issues["acme/app#11"].body, StartsAfter: []Issue{{"acme/app#10", Merged}}},
		{Issue: Issue{"acme/app#12", Open}, Node: "i12", Ref: "#12", Body: facts.issues["acme/app#12"].body},
		{Issue: Issue{"acme/app#13", Open}, Node: "i13", Ref: "#13", Body: facts.issues["acme/app#13"].body, StartsAfter: []Issue{{"acme/app#20", Closed}}, Stack: &stack},
		{Issue: Issue{"acme/tools#5", Open}, Node: "fs5", Ref: "acme/tools#5", Body: "### Dependencies\n\nNone\n"},
	}
	if in.Repository != "acme/app" || in.Tracker != 99 || in.Text != text || !reflect.DeepEqual(in.Units, want) {
		t.Fatalf("%+v", in.Units)
	}
	counts := map[string]int{}
	for _, key := range facts.asked {
		counts[key]++
	}
	if len(counts) != 8 || len(facts.asked) != 8 {
		t.Fatal("facts were read more than once", facts.asked)
	}
	advice, err := Project(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := in.Unblocked(advice); !slices.Equal(got, []string{"acme/app#11"}) {
		t.Fatal(got, advice.Report)
	}
	in.Text = advice.Text
	if advice, err = Project(t.Context(), in); err != nil || len(in.Unblocked(advice)) != 0 {
		t.Fatal(advice.Report, err)
	}
	listed, err := Listed(t.Context(), "acme/app", text)
	if err != nil || len(listed) != 5 || listed[4].Key != "acme/tools#5" {
		t.Fatal(listed, err)
	}
	for name, bad := range map[string]string{
		"no format":     "a plain issue",
		"listed twice":  strings.Replace(text, "## Exit", "- [ ] #10\n## Exit", 1),
		"no chart node": strings.Replace(text, "    i12[\"#12 Fenced switch\"]\n", "", 1),
	} {
		if _, err := Gather(t.Context(), "acme/app", 99, bad, facts); !errors.Is(err, ErrHeld) {
			t.Error(name, err)
		}
	}
	delete(facts.issues, "acme/app#20")
	if _, err := Gather(t.Context(), "acme/app", 99, text, facts); err == nil || errors.Is(err, ErrHeld) {
		t.Fatal("a failed read looks like a held tracker", err)
	}
}
