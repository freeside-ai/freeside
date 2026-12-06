package verify

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type CaptureMode string

const CaptureNone CaptureMode = "none"

var AllCaptureModes = []CaptureMode{CaptureNone}

func (m CaptureMode) valid() bool {
	switch m {
	case CaptureNone:
		return true
	default:
		return false
	}
}

type ExecutionClass string

const (
	ClassProjectImage ExecutionClass = "project_image"
	ClassMacOSHost    ExecutionClass = "macos_host"
)

var AllExecutionClasses = []ExecutionClass{ClassProjectImage, ClassMacOSHost}

func (c ExecutionClass) valid() bool {
	switch c {
	case ClassProjectImage, ClassMacOSHost:
		return true
	default:
		return false
	}
}

type Command struct {
	Argv    []string
	Class   ExecutionClass
	History bool
	Paths   []string
}

type Recipe struct {
	Commands []Command
	Capture  CaptureMode
	RunAllOn []string
}

func (r Recipe) ProofCommands() [][]string {
	var out [][]string
	for _, cmd := range r.Commands {
		if cmd.Class == ClassProjectImage && !cmd.History {
			out = append(out, cmd.Argv)
		}
	}
	return out
}

func (r Recipe) CommandsIn(class ExecutionClass) [][]string {
	var out [][]string
	for _, cmd := range r.Commands {
		if cmd.Class == class {
			out = append(out, cmd.Argv)
		}
	}
	return out
}

type recipeWire struct {
	Commands []json.RawMessage `json:"commands"`
	Capture  string            `json:"capture"`
	RunAllOn json.RawMessage   `json:"run_all_on"`
}

type commandObjectWire struct {
	Argv    []*string       `json:"argv"`
	Room    *string         `json:"room"`
	History json.RawMessage `json:"history"`
	Paths   json.RawMessage `json:"paths"`
}

func ParseRecipe(raw []byte) (Recipe, error) {
	var w recipeWire
	if err := strictjson.Decode(raw, &w, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return Recipe{}, fmt.Errorf("recipe carries trailing data: %w", ErrRecipeInvalid)
		}
		return Recipe{}, fmt.Errorf("recipe does not parse: %w: %w", err, ErrRecipeInvalid)
	}
	if len(w.Commands) == 0 {
		return Recipe{}, fmt.Errorf("recipe declares no commands: %w", ErrRecipeInvalid)
	}
	r := Recipe{
		Commands: make([]Command, 0, len(w.Commands)),
		Capture:  CaptureMode(w.Capture),
	}
	for _, rawCmd := range w.Commands {
		cmd, err := parseCommand(rawCmd)
		if err != nil {
			return Recipe{}, err
		}
		r.Commands = append(r.Commands, cmd)
	}
	if !slices.ContainsFunc(r.Commands, func(c Command) bool { return c.Paths == nil }) {
		return Recipe{}, fmt.Errorf("every recipe command carries paths, so none always runs: %w", ErrRecipeInvalid)
	}
	if w.RunAllOn != nil {
		rules, err := parsePathRules("run_all_on", w.RunAllOn)
		if err != nil {
			return Recipe{}, err
		}
		r.RunAllOn = rules
	}
	if !r.Capture.valid() {
		return Recipe{}, fmt.Errorf("recipe capture mode %q: %w", w.Capture, ErrRecipeInvalid)
	}
	return r, nil
}

func parseCommand(raw json.RawMessage) (Command, error) {
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	if len(trimmed) == 0 {
		return Command{}, fmt.Errorf("recipe command is empty: %w", ErrRecipeInvalid)
	}
	var rawArgv []*string
	class := ClassProjectImage
	history := false
	var paths []string
	switch trimmed[0] {
	case '[':
		if err := strictjson.Decode(raw, &rawArgv, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
			return Command{}, fmt.Errorf("recipe command does not parse: %w: %w", err, ErrRecipeInvalid)
		}
	case '{':
		var obj commandObjectWire
		if err := strictjson.Decode(raw, &obj, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
			return Command{}, fmt.Errorf("recipe command object does not parse: %w: %w", err, ErrRecipeInvalid)
		}
		if obj.Argv == nil {
			return Command{}, fmt.Errorf("recipe command object carries no argv: %w", ErrRecipeInvalid)
		}
		if obj.Room == nil {
			return Command{}, fmt.Errorf("recipe command object names no room: %w", ErrRecipeInvalid)
		}
		class = ExecutionClass(*obj.Room)
		if !class.valid() {
			return Command{}, fmt.Errorf("recipe command room %q is not an execution class: %w", *obj.Room, ErrRecipeInvalid)
		}
		rawArgv = obj.Argv
		if obj.History != nil {
			var err error
			if history, err = parseHistory(obj.History, class); err != nil {
				return Command{}, err
			}
		}
		if obj.Paths != nil {
			var err error
			if paths, err = parsePathRules("paths", obj.Paths); err != nil {
				return Command{}, err
			}
		}
	default:
		return Command{}, fmt.Errorf("recipe command is neither an argv array nor a command object: %w", ErrRecipeInvalid)
	}
	argv := make([]string, 0, len(rawArgv))
	for _, tok := range rawArgv {
		if tok == nil {
			return Command{}, fmt.Errorf("recipe command carries a null token: %w", ErrRecipeInvalid)
		}
		argv = append(argv, *tok)
	}
	if err := validateCommand(argv); err != nil {
		return Command{}, err
	}
	return Command{Argv: argv, Class: class, History: history, Paths: paths}, nil
}

func parsePathRules(field string, raw json.RawMessage) ([]string, error) {
	var tokens []*string
	if err := strictjson.Decode(raw, &tokens, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		return nil, fmt.Errorf("recipe %s is not a list of strings: %w: %w", field, err, ErrRecipeInvalid)
	}
	if len(tokens) == 0 {
		return nil, fmt.Errorf("recipe %s is null or empty: %w", field, ErrRecipeInvalid)
	}
	rules := make([]string, 0, len(tokens))
	seen := map[string]bool{}
	for _, tok := range tokens {
		if tok == nil {
			return nil, fmt.Errorf("recipe %s carries a null entry: %w", field, ErrRecipeInvalid)
		}
		if err := validPathRule(*tok); err != nil {
			return nil, fmt.Errorf("recipe %s entry %q %w: %w", field, *tok, err, ErrRecipeInvalid)
		}
		if seen[*tok] {
			return nil, fmt.Errorf("recipe %s repeats entry %q: %w", field, *tok, ErrRecipeInvalid)
		}
		seen[*tok] = true
		rules = append(rules, *tok)
	}
	return rules, nil
}

func validPathRule(rule string) error {
	if rule == "" {
		return errors.New("is empty")
	}
	if strings.HasPrefix(rule, "/") {
		return errors.New("is absolute")
	}
	if strings.ContainsAny(rule, "*?[]\\\x00") {
		return errors.New("carries a glob character, a backslash, or a NUL byte")
	}
	if strings.ContainsFunc(rule, func(r rune) bool { return r == utf8.RuneError || unicode.IsControl(r) }) {
		return errors.New("carries a byte that isn't UTF-8 or a control character")
	}
	for _, seg := range strings.Split(strings.TrimSuffix(rule, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("carries a %q segment", seg)
		}
	}
	return nil
}

func parseHistory(raw json.RawMessage, class ExecutionClass) (bool, error) {
	var history *bool
	if err := strictjson.Decode(raw, &history, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		return false, fmt.Errorf("recipe command history is not a boolean: %w: %w", err, ErrRecipeInvalid)
	}
	if history == nil {
		return false, fmt.Errorf("recipe command history is null: %w", ErrRecipeInvalid)
	}
	if *history && class != ClassProjectImage {
		return false, fmt.Errorf("recipe command room %q cannot give a command history: %w", class, ErrRecipeInvalid)
	}
	return *history, nil
}

func validateCommand(argv []string) error {
	if len(argv) == 0 || argv[0] == "" {
		return fmt.Errorf("recipe declares an empty command: %w", ErrRecipeInvalid)
	}
	for _, tok := range argv {
		if strings.ContainsRune(tok, 0) {
			return fmt.Errorf("command token %q carries a NUL byte: %w", tok, ErrRecipeInvalid)
		}
		for _, seg := range strings.Split(tok, "/") {
			if seg == ".." {
				return fmt.Errorf("command token %q carries a %q path segment: %w", tok, "..", ErrRecipeInvalid)
			}
		}
	}
	if shellCommandString(argv) {
		return fmt.Errorf("shell runner %q carries a command-string option; use explicit argv: %w", argv[0], ErrRecipeInvalid)
	}
	return nil
}

func shellCommandString(argv []string) bool {
	shell := path.Base(argv[0])
	switch shell {
	case "sh", "ash", "bash", "csh", "dash", "fish", "ksh", "mksh", "rbash", "tcsh", "yash", "zsh":
	default:
		return false
	}
	for _, tok := range argv[1:] {
		if len(tok) > 1 && tok[0] == '-' && tok[1] != '-' && strings.ContainsRune(tok[1:], 'c') {
			return true
		}
		if shell == "fish" {
			if len(tok) > 1 && tok[0] == '-' && tok[1] != '-' && strings.ContainsRune(tok[1:], 'C') {
				return true
			}
			if tok == "--command" || strings.HasPrefix(tok, "--command=") ||
				tok == "--init-command" || strings.HasPrefix(tok, "--init-command=") {
				return true
			}
		}
	}
	return false
}

func (r Recipe) CommandPaths() []string {
	seen := map[string]bool{}
	var paths []string
	for _, cmd := range r.Commands {
		for _, tok := range cmd.Argv {
			p, ok := repoRelPath(tok)
			if ok && !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	return paths
}

func repoRelPath(tok string) (string, bool) {
	if !strings.Contains(tok, "/") || strings.HasPrefix(tok, "/") ||
		strings.ContainsFunc(tok, unicode.IsSpace) {
		return "", false
	}
	p := path.Clean(tok)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return "", false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "..." {
			return "", false
		}
	}
	return p, true
}

func RecipeDigest(raw []byte) domain.Digest {
	sum := sha256.Sum256(raw)
	return domain.Digest(contentaddr.Format(sum[:]))
}

type RecipeSource struct {
	raw      []byte
	fromBase bool
}

func ConfigRecipe(raw []byte) RecipeSource { return RecipeSource{raw: raw} }

func BaseCommitRecipe() RecipeSource { return RecipeSource{fromBase: true} }

func (s RecipeSource) valid() bool { return s.fromBase != (s.raw != nil) }
