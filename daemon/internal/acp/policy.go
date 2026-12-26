package acp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type Reason string

const (
	ReasonWorkspaceRead  Reason = "allowed: a read of one regular file inside the workspace"
	ReasonNotARead       Reason = "rejected: the call is not a recognized read"
	ReasonNoPath         Reason = "rejected: the call names no path"
	ReasonInputShape     Reason = "rejected: the call's input is not a flat object"
	ReasonOutside        Reason = "rejected: a path leaves the workspace"
	ReasonLink           Reason = "rejected: a path crosses a link"
	ReasonNotRegular     Reason = "rejected: the target is not a regular file"
	ReasonPathsDisagree  Reason = "rejected: the call's paths disagree"
	ReasonTitleDisagrees Reason = "rejected: the call's title disagrees with its paths"
	ReasonExpandable     Reason = "rejected: a path could expand to another"
	ReasonContentOnRead  Reason = "rejected: a read carries edit or terminal content"
	ReasonRepeatedCall   Reason = "rejected: the tool call id was asked about before"
	ReasonMalformed      Reason = "cancelled: the request is malformed, so no answer is safe"
	ReasonNoAllowOption  Reason = "rejected: no once-only allow option was offered"
	ReasonNoSafeOption   Reason = "cancelled: no once-only option answers it"
	ReasonOtherSession   Reason = "cancelled: the request names another session"
	ReasonWorkspaceEdit  Reason = "allowed: an edit of one regular file inside the workspace"
	ReasonNotAnEdit      Reason = "rejected: the call is neither a recognized read nor a recognized edit"
	ReasonOneDiff        Reason = "rejected: an edit must carry exactly one diff and no other content"
	ReasonDiffDisagrees  Reason = "rejected: the edit's diff, its text, and the file on disk disagree"
	ReasonConfiguration  Reason = "rejected: the path could configure the agent"
	ReasonProtectedPath  Reason = "rejected: the path is protected"
)

const (
	optionAllowOnce    = "allow_once"
	optionAllowAlways  = "allow_always"
	optionRejectOnce   = "reject_once"
	optionRejectAlways = "reject_always"

	readKind     = "read"
	readToolName = "read_file"
	editKind     = "edit"
	editToolName = "write_file"
	editTextKey  = "content"

	maxIDBytes = 256
)

type PermissionOption struct {
	OptionID string          `json:"optionId"`
	Name     string          `json:"name"`
	Kind     string          `json:"kind"`
	Meta     json.RawMessage `json:"_meta,omitempty"`
}

type Location struct {
	Path string          `json:"path"`
	Line *int64          `json:"line,omitempty"`
	Meta json.RawMessage `json:"_meta,omitempty"`
}

type ToolContent struct {
	Type       string          `json:"type"`
	Content    json.RawMessage `json:"content,omitempty"`
	Path       *string         `json:"path,omitempty"`
	OldText    *string         `json:"oldText,omitempty"`
	NewText    *string         `json:"newText,omitempty"`
	TerminalID *string         `json:"terminalId,omitempty"`
	Meta       json.RawMessage `json:"_meta,omitempty"`
}

type ToolCall struct {
	ToolCallID string          `json:"toolCallId"`
	Kind       string          `json:"kind"`
	Name       string          `json:"name"`
	Title      string          `json:"title"`
	Status     string          `json:"status"`
	Locations  []Location      `json:"locations"`
	RawInput   json.RawMessage `json:"rawInput"`
	Args       json.RawMessage `json:"args"`
	Content    []ToolContent   `json:"content"`
	Meta       json.RawMessage `json:"_meta,omitempty"`
}

type PermissionRequest struct {
	SessionID string             `json:"sessionId"`
	ToolCall  ToolCall           `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
	Meta      json.RawMessage    `json:"_meta,omitempty"`
}

func decodePermissionRequest(params json.RawMessage) (PermissionRequest, bool) {
	var req PermissionRequest
	if err := strictjson.Decode(params, &req, strictjson.RejectInvalidUTF8, strictjson.Limit(MaxFrameBytes)); err != nil {
		return PermissionRequest{}, false
	}
	call := req.ToolCall
	if !plainID(call.ToolCallID) || call.Kind == "" || call.Name == "" || req.SessionID == "" {
		return PermissionRequest{}, false
	}
	for _, l := range call.Locations {
		if l.Path == "" {
			return PermissionRequest{}, false
		}
	}
	for _, c := range call.Content {
		if !validContent(c) {
			return PermissionRequest{}, false
		}
	}
	return req, true
}

func validContent(c ToolContent) bool {
	switch c.Type {
	case "content":
		return len(c.Content) > 0 && c.Path == nil && c.OldText == nil && c.NewText == nil && c.TerminalID == nil
	case "diff":
		return c.Path != nil && *c.Path != "" && c.NewText != nil && len(c.Content) == 0 && c.TerminalID == nil
	case "terminal":
		return c.TerminalID != nil && *c.TerminalID != "" && len(c.Content) == 0 && c.Path == nil
	default:
		return false
	}
}

func plainID(id string) bool { return id != "" && len(id) <= maxIDBytes }

type Answer struct {
	OptionID string
	Allowed  bool
	Reason   Reason
}

func (a Answer) Cancelled() bool { return a.OptionID == "" }

type Decision struct {
	Allow  bool
	Reason Reason
}

type Policy interface {
	Decide(call ToolCall) Decision
	AcceptsCompleted(call ToolCall, approved *ToolCall) bool
	Close() error
}

type workspaceTree struct {
	root  *os.Root
	names []string
}

func openWorkspaceTree(workspace string) (workspaceTree, error) {
	if !filepath.IsAbs(workspace) {
		return workspaceTree{}, fmt.Errorf("acp: the workspace %q is not absolute", workspace)
	}
	workspace = filepath.Clean(workspace)
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return workspaceTree{}, fmt.Errorf("acp: open the workspace: %w", err)
	}
	names := []string{workspace}
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil && resolved != workspace {
		names = append(names, resolved)
	}
	return workspaceTree{root: root, names: names}, nil
}

func (w workspaceTree) Close() error { return w.root.Close() }

type ReadOnlyPolicy struct{ workspaceTree }

func NewReadOnlyPolicy(workspace string) (*ReadOnlyPolicy, error) {
	tree, err := openWorkspaceTree(workspace)
	if err != nil {
		return nil, err
	}
	return &ReadOnlyPolicy{tree}, nil
}

func (p *ReadOnlyPolicy) AcceptsCompleted(call ToolCall, _ *ToolCall) bool {
	return p.Decide(call).Allow
}

func (p *ReadOnlyPolicy) Decide(call ToolCall) Decision {
	if call.Kind != readKind || call.Name != readToolName {
		return Decision{Reason: ReasonNotARead}
	}
	if slices.ContainsFunc(call.Content, func(c ToolContent) bool { return c.Type != "content" }) {
		return Decision{Reason: ReasonContentOnRead}
	}
	input, ok := readCallInput(call, "")
	if !ok {
		return Decision{Reason: ReasonInputShape}
	}
	target, reason := p.oneTarget(call, input.paths)
	if reason != "" {
		return Decision{Reason: reason}
	}
	found, reason := p.inspect(target)
	switch {
	case reason != "":
		return Decision{Reason: reason}
	case !found:
		return Decision{Reason: ReasonNotRegular}
	}
	return Decision{Allow: true, Reason: ReasonWorkspaceRead}
}

type callInput struct {
	paths []string
	texts []string
}

func readCallInput(call ToolCall, textKey string) (callInput, bool) {
	var in callInput
	for _, l := range call.Locations {
		in.paths = append(in.paths, l.Path)
	}
	for _, raw := range []json.RawMessage{call.RawInput, call.Args} {
		if !in.add(raw, textKey) {
			return callInput{}, false
		}
	}
	return in, true
}

func (in *callInput) add(raw json.RawMessage, textKey string) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return true
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return false
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		value := fields[key]
		switch {
		case textKey != "" && key == textKey:
			var text *string
			if err := json.Unmarshal(value, &text); err != nil || text == nil {
				return false
			}
			in.texts = append(in.texts, *text)
		case namesPath(key):
			var path string
			if err := json.Unmarshal(value, &path); err != nil || path == "" {
				return false
			}
			in.paths = append(in.paths, path)
		case !scalarNonText(value):
			return false
		}
	}
	return true
}

func (w workspaceTree) oneTarget(call ToolCall, claims []string) (string, Reason) {
	if len(claims) == 0 {
		return "", ReasonNoPath
	}
	target := ""
	for _, claim := range claims {
		rel, reason := w.relative(claim)
		if reason != "" {
			return "", reason
		}
		if target != "" && rel != target {
			return "", ReasonPathsDisagree
		}
		target = rel
	}
	if !w.titleNames(call, target) {
		return "", ReasonTitleDisagrees
	}
	return target, ""
}

func scalarNonText(value json.RawMessage) bool {
	switch value[0] {
	case 't', 'f', 'n', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return true
	default:
		return false
	}
}

func namesPath(key string) bool {
	key = strings.ToLower(key)
	return strings.Contains(key, "path") || strings.Contains(key, "file") || strings.Contains(key, "dir")
}

func (w workspaceTree) relative(claim string) (string, Reason) {
	if strings.ContainsRune(claim, 0) || slices.Contains(strings.Split(filepath.ToSlash(claim), "/"), "..") {
		return "", ReasonOutside
	}
	if strings.HasPrefix(claim, "~") || strings.Contains(claim, "$") {
		return "", ReasonExpandable
	}
	if !filepath.IsAbs(claim) {
		rel := filepath.Clean(claim)
		if rel == "." {
			return "", ReasonNotRegular
		}
		return rel, ""
	}
	claim = filepath.Clean(claim)
	for _, name := range w.names {
		rel, err := filepath.Rel(name, claim)
		if err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return rel, ""
		}
		if err == nil && rel == "." {
			return "", ReasonNotRegular
		}
	}
	return "", ReasonOutside
}

func (w workspaceTree) titleNames(call ToolCall, target string) bool {
	if call.Title == "" || call.Title == call.Name {
		return true
	}
	inner, ok := strings.CutPrefix(call.Title, call.Name+"(")
	if !ok {
		return false
	}
	inner, ok = strings.CutSuffix(inner, ")")
	if !ok || inner == "" {
		return false
	}
	rel, reason := w.relative(inner)
	return reason == "" && rel == target
}

func (w workspaceTree) inspect(rel string) (found bool, _ Reason) {
	parts := strings.Split(rel, string(filepath.Separator))
	for i := range parts {
		info, err := w.root.Lstat(filepath.Join(parts[:i+1]...))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return false, ""
		case err != nil:
			return false, ReasonOutside
		case info.Mode()&fs.ModeSymlink != 0:
			return false, ReasonLink
		case i == len(parts)-1 && !info.Mode().IsRegular():
			return false, ReasonNotRegular
		case i < len(parts)-1 && !info.IsDir():
			return false, ReasonNotRegular
		}
	}
	return true, ""
}

func chooseOption(options []PermissionOption, want string) (string, bool) {
	seen := map[string]bool{}
	found := ""
	count := 0
	for _, o := range options {
		switch o.Kind {
		case optionAllowOnce, optionAllowAlways, optionRejectOnce, optionRejectAlways:
		default:
			return "", false
		}
		if !plainID(o.OptionID) || seen[o.OptionID] {
			return "", false
		}
		seen[o.OptionID] = true
		if o.Kind == want {
			found, count = o.OptionID, count+1
		}
	}
	return found, count == 1
}

func answerFor(req PermissionRequest, d Decision) Answer {
	want := optionRejectOnce
	if d.Allow {
		want = optionAllowOnce
	}
	if id, ok := chooseOption(req.Options, want); ok {
		return Answer{OptionID: id, Allowed: d.Allow, Reason: d.Reason}
	}
	if d.Allow {
		if id, ok := chooseOption(req.Options, optionRejectOnce); ok {
			return Answer{OptionID: id, Reason: ReasonNoAllowOption}
		}
	}
	return Answer{Reason: ReasonNoSafeOption}
}
