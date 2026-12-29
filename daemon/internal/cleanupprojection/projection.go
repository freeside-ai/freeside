package cleanupprojection

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
)

type State string

const (
	Open   State = "open"
	Closed State = "closed"
	Merged State = "merged"
)

var AllStates = []State{Open, Closed, Merged}

func (s State) valid() bool { return slices.Contains(AllStates, s) }

type Issue struct {
	Key   string
	State State
}

type Stack struct {
	Base                Issue
	HeadRef, DefaultRef string
	ChildChecked        bool
	ChildTarget         string
}

type Unit struct {
	Issue
	Ref, Node, Body string
	StartsAfter     []Issue
	Stack           *Stack
}

type Input struct {
	Repository string
	Tracker    int
	Closed     bool
	Text       string
	Units      []Unit
}

type Advice struct {
	Input           domain.Digest
	Changed, Closed bool
	Text, Report    string
}

var (
	nodeID     = regexp.MustCompile("^[a-zA-Z0-9_-]+$")
	repository = regexp.MustCompile("^[a-z0-9_.-]+/[a-z0-9_.-]+$")
	key        = regexp.MustCompile("^[a-z0-9_.-]+/[a-z0-9_.-]+#[1-9][0-9]*$")
	stackPR    = regexp.MustCompile(`(?i)^stacked-on:? (?:pr |pull request )?((?:[a-z0-9_.-]+/[a-z0-9_.-]+)?#[1-9][0-9]*)(?:: ([^ \t]+))?$`)
)

func (in Input) Digest() (domain.Digest, error) {
	if len(in.Units) > maxUnits || in.Tracker <= 0 || len(in.Repository) > 256 || !repository.MatchString(in.Repository) || len(in.Text) > maxBytes || !validValue(in.Text) {
		return "", ErrHeld
	}
	size := len(in.Text)
	count := 0
	nodes := map[string]bool{}
	states := map[string]State{}
	if !in.Closed {
		states[in.Repository+"#"+strconv.Itoa(in.Tracker)] = Open
	}
	heads := map[string]string{}
	defaults := map[string]string{}
	consistent := func(i Issue) bool {
		old, ok := states[i.Key]
		states[i.Key] = i.State
		return !ok || old == i.State
	}
	for _, u := range in.Units {
		if len(u.Node) > 256 || !nodeID.MatchString(u.Node) || nodes[u.Node] {
			return "", ErrHeld
		}
		nodes[u.Node] = true
		count += len(u.StartsAfter)
		if count > maxLines || !u.State.valid() || !matches(in.Repository, u.Ref, u.Key) || !consistent(u.Issue) || len(u.Body) > maxTotal || !utf8.ValidString(u.Body) {
			return "", ErrHeld
		}
		size += len(u.Body) + len(u.Ref) + len(u.Key)
		if u.State != Open && (u.Body != "" || len(u.StartsAfter) != 0 || u.Stack != nil) {
			return "", ErrHeld
		}
		for _, p := range u.StartsAfter {
			if !p.State.valid() || len(p.Key) > 280 || !key.MatchString(p.Key) || !consistent(p) {
				return "", ErrHeld
			}
			size += len(p.Key)
		}
		if s := u.Stack; s != nil {
			if !s.Base.State.valid() || len(s.Base.Key) > 280 || !key.MatchString(s.Base.Key) || !consistent(s.Base) || len(s.HeadRef)+len(s.DefaultRef)+len(s.ChildTarget) > 3072 {
				return "", ErrHeld
			}
			for _, ref := range []string{s.HeadRef, s.DefaultRef, s.ChildTarget} {
				if ref == "" {
					continue
				}
				branch := strings.TrimPrefix(ref, "refs/heads/")
				if strings.HasPrefix(branch, "refs/") || !publicationrecord.ValidBranchName(branch) || !utf8.ValidString(ref) || strings.IndexFunc(ref, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
					return "", ErrHeld
				}
			}
			repo, _, _ := strings.Cut(u.Key, "#")
			if s.HeadRef != "" {
				if old := heads[s.Base.Key]; old != "" && old != s.HeadRef {
					return "", ErrHeld
				}
				heads[s.Base.Key] = s.HeadRef
			}
			if s.DefaultRef != "" {
				if old := defaults[repo]; old != "" && old != s.DefaultRef {
					return "", ErrHeld
				}
				defaults[repo] = s.DefaultRef
			}
			size += len(s.Base.Key) + len(s.HeadRef) + len(s.DefaultRef) + len(s.ChildTarget)
		}
		if size > maxTotal {
			return "", ErrHeld
		}
	}
	return domain.AutomationDigest(in)
}

func matches(repo, ref, want string) bool {
	if len(ref) > 280 || len(want) > 280 || !key.MatchString(want) {
		return false
	}
	owner, number, ok := strings.Cut(ref, "#")
	if owner == "" {
		owner = repo
	}
	return ok && strings.ToLower(owner)+"#"+strings.TrimLeft(number, "0") == want
}

func (in Input) MatchesMerge(pr int, issues []int) bool {
	prefix := in.Repository + "#"
	merged := map[string]bool{prefix + strconv.Itoa(pr): false}
	for _, n := range issues {
		merged[prefix+strconv.Itoa(n)] = true
	}
	if _, seen := merged[prefix+strconv.Itoa(in.Tracker)]; seen && !in.Closed {
		return false
	}
	contains := in.Closed
	for _, u := range in.Units {
		contains = contains || merged[u.Key]
		if _, ok := merged[u.Key]; ok && u.State != Merged {
			return false
		}
		if u.Stack != nil {
			if _, ok := merged[u.Stack.Base.Key]; ok && u.Stack.Base.State != Merged {
				return false
			}
		}
		for _, p := range u.StartsAfter {
			if _, ok := merged[p.Key]; ok && p.State != Merged {
				return false
			}
		}
	}
	return contains
}

type evaluation struct {
	evaluator
	ctx       context.Context
	remaining int
}

func (ev *evaluation) call(name string, facts []record) ([]record, error) {
	input, err := encode(facts)
	if err != nil || len(input) > ev.remaining {
		return nil, ErrHeld
	}
	data, status, err := ev.run(ev.ctx, ev.programs[name], input)
	ev.remaining -= len(input) + len(data)
	if err != nil || ev.remaining < 0 || ev.ctx.Err() != nil {
		return nil, ErrHeld
	}
	return decode(data, status)
}

func (ev *evaluation) membership(in Input, facts []record) error {
	rows, err := ev.call("tracker-units", facts)
	if err != nil {
		return err
	}
	if in.Closed {
		if len(rows) != 1 || rows[0].value != "closed" {
			return ErrHeld
		}
		return nil
	}
	if len(in.Units) == 0 || len(rows) != len(in.Units)+2 || rows[0].value != "listed" || rows[1] != (record{"operation", "read-issue"}) {
		return ErrHeld
	}
	seen := map[string]bool{}
	for i, u := range in.Units {
		if seen[u.Key] || rows[i+2] != (record{"unit", u.Key + "\t" + u.Ref}) {
			return ErrHeld
		}
		seen[u.Key] = true
	}
	return nil
}

func (e evaluator) project(ctx context.Context, in Input) (Advice, error) {
	id, err := in.Digest()
	if err != nil {
		return Advice{}, err
	}
	ev := evaluation{e, ctx, maxTotal}
	facts := []record{{"repository", in.Repository}, {"tracker-state", "open"}, {"tracker-text", in.Text}}
	if in.Closed {
		facts[1].value = "closed"
	}
	if err = ev.membership(in, facts); err != nil {
		return Advice{}, err
	}
	if in.Closed {
		return Advice{Input: id, Closed: true}, nil
	}
	guard := reportGuard{in, map[string]bool{}}
	var states, deps, stacks []string
	depBytes := 0
	seen := map[string]bool{}
	for _, u := range in.Units {
		for _, issue := range append([]Issue{u.Issue}, u.StartsAfter...) {
			if seen[issue.Key] {
				continue
			}
			seen[issue.Key] = true
			states = append(states, issue.Key+"\t"+string(issue.State))
		}
		if u.State != Open {
			continue
		}
		repo, _, _ := strings.Cut(u.Key, "#")
		fields := []record{{"repository", repo}, {"unit", u.Key}, {"unit-ref", u.Ref}, {"unit-body", u.Body}}
		var rows []record
		if _, err := encode(fields); err != nil {
			rows = []record{{"decision", "held"}, {"reason", "issue body exceeds export bounds"}}
		} else {
			rows, err = ev.call("unit-dependencies", fields)
			if err != nil {
				return Advice{}, err
			}
		}
		stack, err := guard.dependencies(u, rows)
		if err != nil {
			return Advice{}, err
		}
		if stack != "" {
			stacks = append(stacks, stack)
		}
		for _, r := range rows {
			line := u.Key + "\t" + r.name + "\t" + escape.Replace(r.value)
			depBytes += len(line) + 1
			if depBytes > maxBytes {
				return Advice{}, ErrHeld
			}
			deps = append(deps, line)
		}
	}
	rule, evidence := "hold", "none"
	if len(stacks) != 0 {
		rule, evidence = "proven-base", strings.Join(stacks, "\n")
	}
	refresh := append(facts, record{"issue-states", strings.Join(states, "\n")}, record{"dependency-records", strings.Join(deps, "\n")}, record{"stack-rule", rule}, record{"stack-evidence", evidence})
	rows, err := ev.call("tracker-refresh", refresh)
	if err != nil {
		return Advice{}, err
	}
	a, err := guard.refreshAdvice(id, rows)
	if err != nil {
		return Advice{}, err
	}
	if a.Changed {
		facts[2].value = a.Text
		if err := ev.membership(in, facts); err != nil {
			return Advice{}, err
		}
	}
	return a, nil
}

func (g reportGuard) dependencies(u Unit, rows []record) (string, error) {
	held := rows[0].value == "held"
	if held {
		if len(rows) < 2 || rows[len(rows)-1].name != "reason" {
			return "", ErrHeld
		}
		rows = rows[:len(rows)-1]
	} else if rows[0].value != "stated" {
		return "", ErrHeld
	}
	var stacks, bases []string
	n := 0
	for _, r := range rows[1:] {
		switch r.name {
		case "starts-after":
			if n >= len(u.StartsAfter) || u.StartsAfter[n].Key != r.value {
				return "", ErrHeld
			}
			n++
		case "merges-after", "exclusive-with", "stacked-on":
			if r.name == "stacked-on" {
				bases = append(bases, r.value)
			}
			if !key.MatchString(r.value) {
				return "", ErrHeld
			}
		case "stacked":
			stacks = append(stacks, r.value)
		case "blocker":
			g.held[u.Ref] = true
		default:
			return "", ErrHeld
		}
	}
	if !held && n != len(u.StartsAfter) {
		return "", ErrHeld
	}
	s := u.Stack
	if !held && (s != nil || len(bases) != 0) && len(stacks) == 0 {
		return "", ErrHeld
	}
	if held || len(stacks) > 0 && (s == nil || !s.ChildChecked || len(stacks) != 1) {
		g.held[u.Ref] = true
		return "", nil
	}
	if len(stacks) == 0 {
		return "", nil
	}
	match := stackPR.FindStringSubmatch(stacks[0])
	repo, _, _ := strings.Cut(u.Key, "#")
	if match == nil || !matches(repo, match[1], s.Base.Key) || len(bases) > 0 && (len(bases) != 1 || bases[0] != s.Base.Key) {
		g.held[u.Ref] = true
		return "", nil
	}
	if s.Base.State == Open && (match[2] == "" || match[2] != strings.TrimPrefix(s.HeadRef, "refs/heads/")) {
		g.held[u.Ref] = true
		return "", nil
	}
	retarget := "none"
	if s.ChildTarget != "" {
		if s.Base.State == Open && s.HeadRef != s.ChildTarget {
			g.held[u.Ref] = true
			return "", nil
		}
		if s.Base.State == Merged {
			retarget = "pending"
			if s.ChildTarget == s.DefaultRef {
				retarget = "retargeted"
			}
		}
	}
	if s.Base.State == Closed || retarget == "pending" {
		g.held[u.Ref] = true
	}
	return u.Key + "\t" + string(s.Base.State) + "\t" + retarget, nil
}

func (g reportGuard) refreshAdvice(id domain.Digest, rows []record) (Advice, error) {
	decision := rows[0].value
	changed := decision == "changed"
	if changed {
		if len(rows) != 4 || rows[1] != (record{"operation", "write-tracker"}) {
			return Advice{}, ErrHeld
		}
		rows = rows[1:]
	} else if rows[0].value != "unchanged" {
		return Advice{}, ErrHeld
	}
	if len(rows) != 3 || rows[1].name != "text" || rows[2].name != "report" || changed == (rows[1].value == g.Text) || !g.validReport(decision, rows[1].value, rows[2].value) {
		return Advice{}, ErrHeld
	}
	return Advice{Input: id, Changed: changed, Text: rows[1].value, Report: rows[2].value}, nil
}

type record struct{ name, value string }

var (
	escape   = strings.NewReplacer("\\", "\\\\", "\t", "\\t", "\n", "\\n", "\r", "\\r")
	unescape = strings.NewReplacer("\\\\", "\\", "\\t", "\t", "\\n", "\n", "\\r", "\r")
)

func validValue(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' }) < 0
}

func encode(rows []record) (string, error) {
	var b strings.Builder
	for _, r := range rows {
		if len(r.value) > maxBytes || !validValue(r.value) {
			return "", ErrHeld
		}
		b.WriteString(r.name + "\t" + escape.Replace(r.value) + "\n")
		if b.Len() > maxBytes {
			return "", ErrHeld
		}
	}
	return b.String(), nil
}

var errInvalidFacts = errors.New("evaluator refused facts")

func decode(data string, status int) ([]record, error) {
	if status == 3 && data == "decision\tinvalid-facts\n" {
		return nil, errInvalidFacts
	}
	if status != 0 || len(data) > maxBytes || !strings.HasSuffix(data, "\n") || strings.Count(data, "\n") > maxLines {
		return nil, ErrHeld
	}
	var rows []record
	for line := range strings.SplitSeq(strings.TrimSuffix(data, "\n"), "\n") {
		name, raw, ok := strings.Cut(line, "\t")
		value := unescape.Replace(raw)
		if !ok || value == "" || !validValue(value) || escape.Replace(value) != raw || (len(rows) == 0) != (name == "decision") {
			return nil, ErrHeld
		}
		rows = append(rows, record{name, value})
	}
	return rows, nil
}
