package acp

import (
	"errors"
	"io"
	"slices"
	"strings"
)

const maxDiffPlaces = 1000

type EditPolicy struct {
	reads  *ReadOnlyPolicy
	refuse func(rel string) Reason
}

func NewEditPolicy(workspace string, refuse func(rel string) Reason) (*EditPolicy, error) {
	if refuse == nil {
		return nil, errors.New("acp: an edit policy needs the paths it refuses")
	}
	reads, err := NewReadOnlyPolicy(workspace)
	if err != nil {
		return nil, err
	}
	return &EditPolicy{reads: reads, refuse: refuse}, nil
}

func (p *EditPolicy) Close() error { return p.reads.Close() }

func (p *EditPolicy) Decide(call ToolCall) Decision {
	switch {
	case call.Kind == readKind && call.Name == readToolName:
		return p.reads.Decide(call)
	case !isEdit(call):
		return Decision{Reason: ReasonNotAnEdit}
	case len(call.Content) != 1 || call.Content[0].Type != "diff":
		return Decision{Reason: ReasonOneDiff}
	}
	diff := call.Content[0]
	target, text, found, reason := p.edit(call, *diff.Path)
	if reason != "" {
		return Decision{Reason: reason}
	}
	current := ""
	if found {
		body, err := p.read(target)
		if err != nil {
			return Decision{Reason: ReasonDiffDisagrees}
		}
		current = body
	}
	old := ""
	if diff.OldText != nil {
		old = *diff.OldText
	}
	if !replacesOnce(current, old, *diff.NewText, text) {
		return Decision{Reason: ReasonDiffDisagrees}
	}
	return Decision{Allow: true, Reason: ReasonWorkspaceEdit}
}

func (p *EditPolicy) AcceptsCompleted(call ToolCall, approved *ToolCall) bool {
	if !isEdit(call) {
		return p.reads.AcceptsCompleted(call, approved)
	}
	if approved == nil || !isEdit(*approved) {
		return false
	}
	askedTarget, askedText, _, refused := p.edit(*approved, diffPaths(*approved)...)
	target, text, found, reason := p.edit(call, diffPaths(call)...)
	return refused == "" && reason == "" && found && target == askedTarget && text == askedText &&
		!slices.ContainsFunc(call.Content, func(c ToolContent) bool { return !showsApproved(c, *approved, text) })
}

func showsApproved(shown ToolContent, approved ToolCall, text string) bool {
	switch shown.Type {
	case "content":
		return true
	case "diff":
		return shown.Path != nil && shown.NewText != nil && (*shown.NewText == text ||
			slices.ContainsFunc(approved.Content, func(c ToolContent) bool {
				return c.NewText != nil && *c.NewText == *shown.NewText
			}))
	default:
		return false
	}
}

func diffPaths(call ToolCall) []string {
	var paths []string
	for _, c := range call.Content {
		if c.Path != nil {
			paths = append(paths, *c.Path)
		}
	}
	return paths
}

func isEdit(call ToolCall) bool { return call.Kind == editKind && call.Name == editToolName }

func (p *EditPolicy) edit(call ToolCall, claims ...string) (target, text string, found bool, _ Reason) {
	input, ok := readCallInput(call, editTextKey)
	if !ok || len(input.texts) == 0 {
		return "", "", false, ReasonInputShape
	}
	text = input.texts[0]
	if slices.ContainsFunc(input.texts, func(other string) bool { return other != text }) {
		return "", "", false, ReasonDiffDisagrees
	}
	target, reason := p.reads.oneTarget(call, append(input.paths, claims...))
	if reason != "" {
		return "", "", false, reason
	}
	if reason := p.refuse(target); reason != "" {
		return "", "", false, reason
	}
	found, reason = p.reads.inspect(target)
	return target, text, found, reason
}

func (p *EditPolicy) read(rel string) (_ string, err error) {
	f, err := p.reads.root.Open(rel)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	body, err := io.ReadAll(io.LimitReader(f, MaxFrameBytes+1))
	if err == nil && len(body) > MaxFrameBytes {
		err = errors.New("acp: the file is larger than a frame can replace")
	}
	return string(body), err
}

func replacesOnce(current, old, replacement, want string) bool {
	if old == "" {
		return current == "" && replacement == want
	}
	if len(want)-len(current) != len(replacement)-len(old) {
		return false
	}
	from := 0
	for range maxDiffPlaces {
		found := strings.Index(current[from:], old)
		if found < 0 {
			return false
		}
		at := from + found
		if want[from:at] != current[from:at] {
			return false
		}
		if want[at:at+len(replacement)] == replacement && want[at+len(replacement):] == current[at+len(old):] {
			return true
		}
		if want[at] != current[at] {
			return false
		}
		from = at + 1
	}
	return false
}
