package ward

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func TestRequiredObserverToolsCoversEveryExporterObserverScript(t *testing.T) {
	t.Parallel()
	registry := RequiredObserverTools()
	if sorted := slices.Sorted(slices.Values(registry)); len(slices.Compact(sorted)) != len(registry) {
		t.Errorf("RequiredObserverTools() = %v, want no repeated tool", registry)
	}
	unregistered, unused, err := observerToolGaps(exporterObserverCommands(t), registry)
	if err != nil {
		t.Fatal(err)
	}
	if len(unregistered) != 0 {
		t.Errorf("observer scripts run tools RequiredObserverTools() omits: %v", unregistered)
	}
	if len(unused) != 0 {
		t.Errorf("RequiredObserverTools() lists tools no observer script runs: %v", unused)
	}
}

func TestObserverToolGapsReportsAnUnregisteredToolWhereverTheScriptRunsIt(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, script, want string }{
		{"pipeline", "find . -print | frob", "frob"},
		{"command substitution", `n="$(find . -print | frob)"`, "frob"},
		{"find -exec", `find . -exec frob {} \;`, "frob"},
		{"xargs", "xargs -0 -n 100 frob < list", "frob"},
		{"env", "env -i A=1 frob", "frob"},
		{"nested sh -c", `sh -c 'a=1; frob "$a"'`, "frob"},
		{"every layer at once", `find . -exec sh -c 'printf "%s" "$(env B=2 xargs -r frob)"' sh {} +`, "frob"},
		{"compound commands", "if ! true; then { (umask 077; frob) > out; }; fi", "frob"},
		{"case arm", `case "$x" in a|'b c') frob;; *) ;; esac`, "frob"},
		{"loop body", "for p do frob \"$p\"; done", "frob"},
		{"builtin name run by find -exec", `find . -exec test -f {} \;`, "test"},
		{"builtin name run by xargs", "xargs printf x", "printf"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			unregistered, _, err := observerToolGaps(
				map[string][]string{c.name: {"sh", "-c", c.script}}, RequiredObserverTools(),
			)
			if err != nil {
				t.Fatal(err)
			}
			if got := unregistered[c.name]; !slices.Equal(got, []string{c.want}) {
				t.Errorf("unregistered tools = %v, want [%s]", got, c.want)
			}
		})
	}
}

func TestObserverCommandToolsSkipsBuiltinsAssignmentsRedirectionTargetsAndPatterns(t *testing.T) {
	t.Parallel()
	script := "LC_ALL=C; export LC_ALL; cat=1; printf x > wc 2>/dev/null; [ -f tr ]; " +
		"for head in a b; do :; done; case x in sort) ;; esac; y=$((1+2)); z=${q%% *}; " +
		"GIT_DIR=/g git status"
	got, err := observerCommandTools([]string{"sh", "-c", script})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"git", "sh"}; !slices.Equal(got, want) {
		t.Errorf("observerCommandTools() = %v, want %v", got, want)
	}
}

func TestObserverCommandToolsRefusesACommandItCannotFollow(t *testing.T) {
	t.Parallel()
	for _, script := range []string{
		"eval frob", "exec frob", "command frob", ". ./frob", "x=`frob`", `"$tool" -v`,
		"sh frob.sh", "xargs -0", "find . -exec frob", "cat <<EOF", "printf 'x", "(true",
		"true)", "case x in a) true;;", "env -z frob", "xargs --frob frob",
		"timeout 5 frob", "nice frob", "trap 'frob' EXIT", "x=$(( $(frob) + 1 ))",
	} {
		if tools, err := observerCommandTools([]string{"sh", "-c", script}); err == nil {
			t.Errorf("observerCommandTools(%q) = %v, want an error", script, tools)
		}
	}
}

func exporterObserverCommands(t *testing.T) map[string][]string {
	t.Helper()
	cfg := testConfig()
	cfg.BaseProofPath = "/proof/base.txt"
	cfg.CredProofPath = "/proof/cred.txt"
	hs := testHandoffSpec()
	hs.Agent.OutcomeMarkerPath = "/workspace/.freeside-evidence/.control/writer-outcome"
	hs.Agent.FailureTranscript = &export.EvidenceSource{
		Label: "agent-transcript", MediaType: "application/jsonl",
		Path: ".freeside-evidence/agent-transcript.jsonl", HeadBinding: export.EvidenceHeadIndependent,
		SensitivityClass: export.EvidenceSensitivitySensitive, ProducerInvocationID: "inv-failed",
	}
	names := namesFor(hs.RunID)
	label := testOwnershipLabel()
	review := CodexReviewConfig{WorkspaceTarget: "/workspace/project", ObserverImage: cfg.ExporterImage}
	removed, err := normalizeAntigravityRemovalSet(slices.Clone(antigravityConfigRoots))
	if err != nil {
		t.Fatal(err)
	}
	reviewSpec := func(spec ContainerSpec, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return spec.Command
	}
	stateSpec := func(kind stateManifestKind) []string {
		return buildStateObserverSpec(
			cfg, hs.RunID, hs.Size, names.ConfigRootObserver, names.ConfigRoot, kind, label,
		).Command
	}
	return map[string][]string{
		"base":                   buildObserverSpec(cfg, hs, names, label).Command,
		"base with removal args": {"sh", "-c", observerScriptWith(cfg, label.Value, true)},
		"instruction":            buildInstructionObserverSpec(cfg, hs, names, label).Command,
		"credential opaque": credObserverCommand(
			cfg, label.Value, "/credentials", CredentialManifestOpaque,
		),
		"credential setup token": credObserverCommand(
			cfg, label.Value, "/credentials", CredentialManifestSetupToken,
		),
		"credential integrity":  credIntegrityObserverCommand(cfg, label.Value, "/credentials"),
		"credential token read": credTokenReadObserverCommand(cfg, label.Value, "/credentials"),
		"writer outcome":        buildWriterOutcomeObserverSpec(cfg, hs, names, label).Command,
		"prompt":                buildPromptObserverSpec(cfg, hs, names, label).Command,
		"input":                 buildInputObserverSpec(handoffInputRoles(cfg, hs, names), label).Command,
		"state config root":     stateSpec(stateManifestConfigRoot),
		"state empty":           stateSpec(stateManifestEmpty),
		"codex review shadow": reviewSpec(
			BuildCodexReviewShadowObserverSpec(review, hs.RunID, "review-shadow", label),
		),
		"codex review snapshot": reviewSpec(
			BuildCodexReviewSnapshotObserverSpec(review, hs.RunID, "review-snapshot", label),
		),
		"instruction-only review snapshot": reviewSpec(buildReviewSnapshotObserverSpec(
			antigravityReviewProvider{}, review, hs.RunID, "review-snapshot", label,
		)),
		"codex review workspace": reviewSpec(
			BuildCodexReviewWorkspaceObserverSpec(review, hs.RunID, "review-workspace", label),
		),
		"antigravity review workspace": reviewSpec(buildReviewWorkspaceObserverSpec(
			antigravityReviewProvider{}, review, hs.RunID, "review-workspace", label, removed,
		)),
	}
}

func observerToolGaps(
	commands map[string][]string, registry []string,
) (map[string][]string, []string, error) {
	used := map[string]bool{}
	unregistered := map[string][]string{}
	for name, command := range commands {
		tools, err := observerCommandTools(command)
		if err != nil {
			return nil, nil, fmt.Errorf("%s observer: %w", name, err)
		}
		for _, tool := range tools {
			used[tool] = true
			if !slices.Contains(registry, tool) {
				unregistered[name] = append(unregistered[name], tool)
			}
		}
	}
	var unused []string
	for _, tool := range registry {
		if !used[tool] {
			unused = append(unused, tool)
		}
	}
	return unregistered, unused, nil
}

func observerCommandTools(command []string) ([]string, error) {
	argv := make([]shellWord, len(command))
	for i, arg := range command {
		argv[i] = shellWord{text: arg, literal: len(arg), quoted: true}
	}
	tools := map[string]bool{}
	if err := recordExecutedCommand(argv, tools); err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(tools)), nil
}

var observerShellBuiltins = []string{
	":", "[", "break", "cd", "continue", "echo", "exit", "export", "false", "printf", "pwd",
	"read", "return", "set", "shift", "test", "true", "umask", "unset", "wait",
}

var unfollowedCommandRunners = []string{
	"eval", "exec", "command", ".", "source", "trap", "timeout", "nice", "nohup", "time",
	"stdbuf", "busybox", "chroot", "su", "setsid", "ionice", "taskset",
}

func recordShellCommand(argv []shellWord, tools map[string]bool) error {
	if !argv[0].dynamic && slices.Contains(observerShellBuiltins, argv[0].text) {
		return nil
	}
	return recordExecutedCommand(argv, tools)
}

func recordExecutedCommand(argv []shellWord, tools map[string]bool) error {
	name := argv[0]
	if name.dynamic {
		return fmt.Errorf("command name %q is not literal", name.text)
	}
	if slices.Contains(unfollowedCommandRunners, name.text) {
		return fmt.Errorf("%q runs a command the scan cannot follow", name.text)
	}
	tools[name.text] = true
	args := argv[1:]
	switch name.text {
	case "sh":
		if len(args) < 2 || args[0].text != "-c" || args[1].dynamic {
			return fmt.Errorf("sh runs no literal -c script: %v", args)
		}
		return scanShellScript(args[1].text, tools)
	case "env":
		for len(args) > 0 && (strings.HasPrefix(args[0].text, "-") || args[0].assignment()) {
			switch {
			case args[0].text == "-u" && len(args) > 1:
				args = args[2:]
			case args[0].assignment() || slices.Contains([]string{"-", "-i", "-0"}, args[0].text):
				args = args[1:]
			default:
				return fmt.Errorf("env option %q is unknown", args[0].text)
			}
		}
		if len(args) == 0 {
			return nil
		}
		return recordExecutedCommand(args, tools)
	case "xargs":
		for len(args) > 0 && strings.HasPrefix(args[0].text, "-") {
			option := args[0].text
			switch {
			case slices.Contains([]string{"-0", "-r", "-t", "-p", "-x", "-o"}, option):
				args = args[1:]
			case slices.Contains([]string{"-n", "-s", "-L", "-P", "-I", "-E", "-a", "-d"}, option) && len(args) > 1:
				args = args[2:]
			case len(option) > 2 && strings.ContainsAny(option[1:2], "nsLPIEad"):
				args = args[1:]
			default:
				return fmt.Errorf("xargs option %q is unknown", option)
			}
		}
		if len(args) == 0 {
			return errors.New("xargs runs no named command")
		}
		return recordExecutedCommand(args, tools)
	case "find":
		for i := 0; i < len(args); i++ {
			if !slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir"}, args[i].text) {
				continue
			}
			end := slices.IndexFunc(args[i+1:], func(w shellWord) bool {
				return !w.dynamic && (w.text == ";" || w.text == "+")
			})
			if end <= 0 {
				return fmt.Errorf("find %s has no command or terminator", args[i].text)
			}
			if err := recordExecutedCommand(args[i+1:i+1+end], tools); err != nil {
				return err
			}
			i += end + 1
		}
	}
	return nil
}

type shellWord struct {
	text    string
	literal int
	quoted  bool
	dynamic bool
}

func (w shellWord) assignment() bool {
	eq := strings.IndexByte(w.text, '=')
	if eq <= 0 || eq >= w.literal {
		return false
	}
	const nameStart = "_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	name := w.text[:eq]
	return strings.IndexByte(nameStart, name[0]) >= 0 && strings.Trim(name, nameStart+"0123456789") == ""
}

func (w shellWord) keyword(words ...string) bool {
	return !w.quoted && !w.dynamic && slices.Contains(words, w.text)
}

type shellToken struct {
	op   string
	word shellWord
	eof  bool
}

type shellScanner struct {
	src   string
	pos   int
	tools map[string]bool
}

func scanShellScript(src string, tools map[string]bool) error {
	s := &shellScanner{src: src, tools: tools}
	return s.list(false)
}

var (
	shellRedirections = []string{">>", ">&", "<&", ">|", "<>", "<", ">"}
	shellOperators    = []string{
		">>", ">&", "<&", ">|", "<>", "&&", "||", ";;", "\n", ";", "&", "|", "(", ")", "<", ">",
	}
)

func (s *shellScanner) list(inSubstitution bool) error {
	var argv []shellWord
	closed, patterns := false, false
	cases, subshells := 0, 0
	finish := func() error {
		defer func() { argv = nil }()
		if len(argv) == 0 {
			return nil
		}
		return recordShellCommand(argv, s.tools)
	}
	for {
		tok, err := s.next()
		if err != nil {
			return err
		}
		if patterns {
			switch {
			case tok.eof:
				return errors.New("case has no esac")
			case tok.op == ")":
				patterns = false
			case tok.word.keyword("esac"):
				cases--
				patterns, closed = false, true
			}
			continue
		}
		switch {
		case tok.eof:
			if inSubstitution || cases > 0 || subshells > 0 {
				return errors.New("script ends inside a construct")
			}
			return finish()
		case slices.Contains(shellRedirections, tok.op):
			target, err := s.next()
			if err != nil {
				return err
			}
			if target.eof || target.op != "" {
				return fmt.Errorf("redirection %q has no target", tok.op)
			}
		case tok.op == ")":
			if err := finish(); err != nil {
				return err
			}
			switch {
			case cases > 0:
				return errors.New("unexpected ) inside case")
			case subshells > 0:
				subshells--
				closed = true
			case inSubstitution:
				return nil
			default:
				return errors.New("unexpected )")
			}
		case tok.op == "(":
			if len(argv) > 0 || closed {
				return errors.New("unexpected (")
			}
			subshells++
		case tok.op != "":
			if err := finish(); err != nil {
				return err
			}
			closed = false
			if tok.op == ";;" {
				if cases == 0 {
					return errors.New(";; outside case")
				}
				patterns = true
			}
		case closed:
			return fmt.Errorf("word %q follows a closed compound command", tok.word.text)
		case len(argv) > 0:
			argv = append(argv, tok.word)
		case tok.word.keyword("if", "then", "else", "elif", "do", "while", "until", "{", "!"):
		case tok.word.keyword("fi", "done", "}"):
			closed = true
		case tok.word.keyword("esac"):
			cases--
			closed = true
		case tok.word.keyword("for"):
			if err := s.forHeader(); err != nil {
				return err
			}
		case tok.word.keyword("case"):
			if err := s.caseHeader(); err != nil {
				return err
			}
			cases++
			patterns = true
		case tok.word.assignment():
		default:
			argv = append(argv, tok.word)
		}
	}
}

func (s *shellScanner) forHeader() error {
	name, err := s.next()
	if err != nil {
		return err
	}
	if name.eof || name.op != "" {
		return errors.New("for has no name")
	}
	tok, err := s.next()
	if err != nil {
		return err
	}
	if tok.word.keyword("do") || tok.op == ";" || tok.op == "\n" {
		return nil
	}
	if !tok.word.keyword("in") {
		return errors.New("for has neither in nor do")
	}
	for {
		tok, err := s.next()
		if err != nil {
			return err
		}
		if tok.op == ";" || tok.op == "\n" {
			return nil
		}
		if tok.eof || tok.op != "" {
			return errors.New("for list does not end")
		}
	}
}

func (s *shellScanner) caseHeader() error {
	subject, err := s.next()
	if err != nil {
		return err
	}
	in, err := s.next()
	if err != nil {
		return err
	}
	if subject.eof || subject.op != "" || !in.word.keyword("in") {
		return errors.New("case has no subject and in")
	}
	return nil
}

func (s *shellScanner) next() (shellToken, error) {
	for s.pos < len(s.src) && (s.src[s.pos] == ' ' || s.src[s.pos] == '\t') {
		s.pos++
	}
	if s.pos < len(s.src) && s.src[s.pos] == '#' {
		for s.pos < len(s.src) && s.src[s.pos] != '\n' {
			s.pos++
		}
	}
	if s.pos == len(s.src) {
		return shellToken{eof: true}, nil
	}
	if strings.HasPrefix(s.src[s.pos:], "<<") {
		return shellToken{}, errors.New("here-documents are not supported")
	}
	for _, op := range shellOperators {
		if strings.HasPrefix(s.src[s.pos:], op) {
			s.pos += len(op)
			return shellToken{op: op}, nil
		}
	}
	word, err := s.word()
	if err != nil {
		return shellToken{}, err
	}
	if !word.quoted && !word.dynamic && strings.Trim(word.text, "0123456789") == "" &&
		s.pos < len(s.src) && strings.IndexByte("<>", s.src[s.pos]) >= 0 {
		return s.next()
	}
	return shellToken{word: word}, nil
}

func (s *shellScanner) word() (shellWord, error) {
	var b strings.Builder
	w := shellWord{literal: -1}
	special := func() {
		if w.literal < 0 {
			w.literal = b.Len()
		}
	}
	for s.pos < len(s.src) && strings.IndexByte(" \t\n;&|()<>", s.src[s.pos]) < 0 {
		switch c := s.src[s.pos]; c {
		case '\'':
			special()
			end := strings.IndexByte(s.src[s.pos+1:], '\'')
			if end < 0 {
				return w, errors.New("unterminated single quote")
			}
			b.WriteString(s.src[s.pos+1 : s.pos+1+end])
			s.pos += end + 2
			w.quoted = true
		case '"':
			special()
			s.pos++
			w.quoted = true
			for {
				if s.pos >= len(s.src) {
					return w, errors.New("unterminated double quote")
				}
				c := s.src[s.pos]
				if c == '"' {
					s.pos++
					break
				}
				switch {
				case c == '\\' && s.pos+1 < len(s.src) && strings.IndexByte("$`\"\\\n", s.src[s.pos+1]) >= 0:
					b.WriteByte(s.src[s.pos+1])
					s.pos += 2
				case c == '$':
					if err := s.expansion(&b, &w); err != nil {
						return w, err
					}
				case c == '`':
					return w, errors.New("backquote substitution is not supported")
				default:
					b.WriteByte(c)
					s.pos++
				}
			}
		case '\\':
			special()
			if s.pos+1 >= len(s.src) {
				return w, errors.New("trailing backslash")
			}
			if s.src[s.pos+1] != '\n' {
				b.WriteByte(s.src[s.pos+1])
			}
			s.pos += 2
			w.quoted = true
		case '$':
			special()
			if err := s.expansion(&b, &w); err != nil {
				return w, err
			}
		case '`':
			return w, errors.New("backquote substitution is not supported")
		default:
			b.WriteByte(c)
			s.pos++
		}
	}
	w.text = b.String()
	if w.literal < 0 {
		w.literal = len(w.text)
	}
	return w, nil
}

func (s *shellScanner) expansion(b *strings.Builder, w *shellWord) error {
	rest := s.src[s.pos:]
	b.WriteByte('$')
	switch {
	case strings.HasPrefix(rest, "$(("):
		w.dynamic = true
		depth := 0
		for i, c := range rest[1:] {
			switch c {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 {
				if body := rest[3 : i+1]; strings.Contains(body, "$(") || strings.Contains(body, "`") {
					return errors.New("substitution inside arithmetic expansion is not supported")
				}
				s.pos += i + 2
				return nil
			}
		}
		return errors.New("unterminated arithmetic expansion")
	case strings.HasPrefix(rest, "$("):
		w.dynamic = true
		s.pos += 2
		return s.list(true)
	case strings.HasPrefix(rest, "${"):
		w.dynamic = true
		for i := 2; i < len(rest); i++ {
			switch rest[i] {
			case '}':
				s.pos += i + 1
				return nil
			case '\'', '"':
				end := strings.IndexByte(rest[i+1:], rest[i])
				if end < 0 {
					return errors.New("unterminated quote in parameter expansion")
				}
				i += end + 1
			case '$', '`':
				if strings.HasPrefix(rest[i:], "$(") || rest[i] == '`' {
					return errors.New("substitution inside parameter expansion is not supported")
				}
			}
		}
		return errors.New("unterminated parameter expansion")
	case len(rest) > 1 && strings.IndexByte("@*#?$!-0123456789", rest[1]) >= 0:
		w.dynamic = true
		s.pos += 2
	default:
		n := 1
		for n < len(rest) && (rest[n] == '_' || 'a' <= rest[n] && rest[n] <= 'z' ||
			'A' <= rest[n] && rest[n] <= 'Z' || n > 1 && '0' <= rest[n] && rest[n] <= '9') {
			n++
		}
		w.dynamic = w.dynamic || n > 1
		s.pos += n
	}
	return nil
}
