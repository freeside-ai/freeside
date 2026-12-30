package cleanupprojection

import (
	"context"
	"strings"
)

type Facts interface {
	Issue(ctx context.Context, key string) (State, string, error)
	Stack(ctx context.Context, unit, base string) (Stack, error)
}

func ready() (evaluator, error) {
	e, err := reviewed()
	if err != nil {
		return e, err
	}
	return e, e.host()
}

func Supported() error {
	_, err := ready()
	return err
}

func Listed(ctx context.Context, repo, text string) ([]Unit, error) {
	e, err := ready()
	if err != nil {
		return nil, err
	}
	ev := evaluation{e, ctx, maxTotal}
	return ev.listed(repo, text)
}

func Gather(ctx context.Context, repo string, tracker int, text string, facts Facts) (Input, error) {
	in := Input{Repository: repo, Tracker: tracker, Text: text}
	e, err := ready()
	if err != nil {
		return in, err
	}
	ev := evaluation{e, ctx, maxTotal}
	if in.Units, err = ev.listed(repo, text); err != nil {
		return in, err
	}
	if err = ev.nodes(in); err != nil {
		return in, err
	}
	seen := map[string]State{}
	read := func(key string) (Issue, string, error) {
		if state, ok := seen[key]; ok {
			return Issue{key, state}, "", nil
		}
		state, body, err := facts.Issue(ctx, key)
		if err == nil {
			seen[key] = state
		}
		return Issue{key, state}, body, err
	}
	for i := range in.Units {
		u := &in.Units[i]
		if u.Issue, u.Body, err = read(u.Key); err != nil {
			return in, err
		}
		if u.State != Open {
			u.Body = ""
		}
	}
	prerequisite := func(key string) (Issue, error) {
		p, _, err := read(key)
		return p, err
	}
	for i := range in.Units {
		if in.Units[i].State != Open {
			continue
		}
		if err := ev.gatherUnit(&in.Units[i], prerequisite, facts); err != nil {
			return in, err
		}
	}
	return in, nil
}

func (in Input) Unblocked(a Advice) []string {
	_, before, known := stableLines(in.Text, "")
	_, after, ok := stableLines(a.Text, "")
	if !known || !ok {
		return nil
	}
	var refs []string
	for _, u := range in.Units {
		if after.startable[u.Node] && !before.startable[u.Node] {
			refs = append(refs, u.Key)
		}
	}
	return refs
}

func (ev *evaluation) listed(repo, text string) ([]Unit, error) {
	rows, err := ev.call("tracker-units", []record{{"repository", repo}, {"tracker-state", "open"}, {"tracker-text", text}})
	if err != nil {
		return nil, err
	}
	if len(rows) < 3 || len(rows)-2 > maxUnits || rows[0].value != "listed" || rows[1] != (record{"operation", "read-issue"}) {
		return nil, ErrHeld
	}
	seen := map[string]bool{}
	var units []Unit
	for _, r := range rows[2:] {
		id, ref, ok := strings.Cut(r.value, "\t")
		if r.name != "unit" || !ok || !matches(repo, ref, id) || seen[id] {
			return nil, ErrHeld
		}
		seen[id] = true
		units = append(units, Unit{Issue: Issue{Key: id}, Ref: ref})
	}
	return units, nil
}

func (ev *evaluation) nodes(in Input) error {
	marked, _, err := ev.assume(in, in.Text, Merged)
	if err != nil {
		return err
	}
	_, report, err := ev.assume(in, marked, Closed)
	if err != nil {
		return err
	}
	_, left, _ := strings.Cut(report, "; left ")
	items := leftItem.FindAllStringSubmatch(left, -1)
	if len(items) != 2*len(in.Units) {
		return ErrHeld
	}
	for i := range in.Units {
		tick, border := items[2*i], items[2*i+1]
		if tick[1] != in.Units[i].Ref || tick[2] != "ticked but not merged" || border[2] != "double-bordered but not merged" || !nodeID.MatchString(border[1]) {
			return ErrHeld
		}
		in.Units[i].Node = border[1]
	}
	return nil
}

func (ev *evaluation) assume(in Input, text string, state State) (string, string, error) {
	states := make([]string, len(in.Units))
	for i, u := range in.Units {
		states[i] = u.Key + "\t" + string(state)
	}
	rows, err := ev.call("tracker-refresh", []record{
		{"repository", in.Repository},
		{"tracker-state", "open"},
		{"tracker-text", text},
		{"issue-states", strings.Join(states, "\n")},
		{"dependency-records", ""},
		{"stack-rule", "hold"},
		{"stack-evidence", "none"},
	})
	if err != nil {
		return "", "", err
	}
	if rows[0].value == "changed" && len(rows) > 1 && rows[1] == (record{"operation", "write-tracker"}) {
		rows = rows[1:]
	} else if rows[0].value != "unchanged" {
		return "", "", ErrHeld
	}
	if len(rows) != 3 || rows[1].name != "text" || rows[2].name != "report" {
		return "", "", ErrHeld
	}
	return rows[1].value, rows[2].value, nil
}

func (ev *evaluation) gatherUnit(u *Unit, read func(string) (Issue, error), facts Facts) error {
	repo, _, _ := strings.Cut(u.Key, "#")
	fields := []record{{"repository", repo}, {"unit", u.Key}, {"unit-ref", u.Ref}, {"unit-body", u.Body}}
	if _, err := encode(fields); err != nil {
		return nil
	}
	rows, err := ev.call("unit-dependencies", fields)
	if err != nil {
		return err
	}
	var stacks []string
	for _, r := range rows[1:] {
		switch r.name {
		case "starts-after":
			if !key.MatchString(r.value) {
				return ErrHeld
			}
			p, err := read(r.value)
			if err != nil {
				return err
			}
			u.StartsAfter = append(u.StartsAfter, p)
		case "stacked":
			stacks = append(stacks, r.value)
		}
	}
	if rows[0].value != "stated" || len(stacks) != 1 {
		return nil
	}
	match := stackPR.FindStringSubmatch(stacks[0])
	if match == nil {
		return nil
	}
	owner, number, _ := strings.Cut(match[1], "#")
	if owner == "" {
		owner = repo
	}
	base := strings.ToLower(owner) + "#" + number
	parent, err := read(base)
	if err != nil {
		return err
	}
	stack, err := facts.Stack(ev.ctx, u.Key, base)
	if err != nil {
		return err
	}
	stack.Base = parent
	u.Stack = &stack
	return nil
}
