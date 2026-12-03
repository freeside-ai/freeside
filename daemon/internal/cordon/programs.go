package cordon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

// A run can start the agent CLI and a shell, and macOS charges what one of
// them does to its own approvals once it is started with responsibility
// disclaimed (#3912). The launcher starts every run so where it holds an
// approval (programArgv), and any run can start one so itself, so an approval
// the owner gave one of these programs would reach every cordoned run on the
// host. A rule file can't keep it from a run, because the run needs the
// programs. So the cordoned class asks each of them, before a launch, whether
// it holds one, and refuses the launch unless every one answers that it holds
// neither.
//
// The question is asked from a child macOS charges to the program: a shell's
// Apple child, osascript, since macOS charges a disclaimed shell's children
// to the shell only when they are Apple's; and the probe under the agent CLI,
// which passes its identity to every child. That macOS charges them so was
// read from which process it charges, not measured by an approval reaching a
// run: the decision note (devlog/2026-12-03-1055-program-approvals.md) says
// what that leaves.

// askedShells are the shells #3912 asks about: the system's default shell and
// the two a run most often starts. Other shells macOS ships (ksh, tcsh, csh,
// dash), osascript, interpreters, and apps aren't asked (daemon/README.md,
// Approve A Host For Desktop Control).
var askedShells = []string{"/bin/sh", "/bin/bash", "/bin/zsh"}

// askedPrograms are the programs a backend of class asks about before its
// launches: the agent CLI and the shells for the cordoned class, and none for
// an uncordoned class, whose runs are meant to have the desktop or are
// refused where an approval is held (HostFacts.Refusal).
func askedPrograms(cfg Config, class domain.RunnerBackendClass) []string {
	if class != domain.BackendCordonedHostProcess {
		return nil
	}
	return append([]string{cfg.AgentCLI}, askedShells...)
}

// programsFor is askedPrograms. Only this package's TestMain replaces it,
// before any backend is built, so a test asks only the programs it names.
var programsFor = askedPrograms

// probeQuestion is one program's question: the probe makes Dir, runs Argv
// there under Env, and reads the answer a child of the program wrote to
// Dir's answerFile.
type probeQuestion struct {
	Program string   `json:"program"`
	Argv    []string `json:"argv"`
	Env     []string `json:"env"`
	Dir     string   `json:"dir"`
}

// answerFile is the file a question's answer is written to, in its Dir.
const answerFile = "answer"

// answerHeldPrefix starts an answer that names an approval the program holds;
// checkUnapproved's own report line is the only answer that passes.
const answerHeldPrefix = "FAIL " + checkUnapproved + ": "

// questionTimeout bounds one question: the agent CLI starts, runs its hook,
// and exits.
const questionTimeout = 2 * time.Minute

// maxAnswer bounds what the probe reads of an answer.
const maxAnswer = 1024

// askApprovalsScript is what a shell's osascript child runs: macOS's two
// preflight answers for the process it charges, which put no prompt up. It
// prints checkUnapproved's report line, as the probe would.
const askApprovalsScript = `ObjC.import('CoreGraphics');
ObjC.import('ApplicationServices');
ObjC.bindFunction('CGPreflightScreenCaptureAccess', ['bool', []]);
ObjC.bindFunction('AXIsProcessTrusted', ['bool', []]);
var held = [];
if ($.CGPreflightScreenCaptureAccess()) held.push('screen recording');
if ($.AXIsProcessTrusted()) held.push('accessibility');
held.length ? 'FAIL hold no approval: it holds ' + held.join(' and ') : 'ok hold no approval';`

// shellQuestion is a shell's -c line: $0 is the answer's path and $1 the
// script. The trailing exit keeps the shell alive while osascript runs, so
// the shell doesn't become osascript, which would then be charged to itself.
const shellQuestion = `/usr/bin/osascript -l JavaScript -e "$1" >"$0"; exit $?`

// cliPrompt is the prompt the agent CLI is given. It is never sent: the CLI
// has no credential, so it ends at "Not logged in" after its SessionStart
// hook has run.
const cliPrompt = "none"

// programQuestions are the backend's questions for a probe launch in l, each
// in a new directory under its run root. Each program is started from the
// staged probe with responsibility disclaimed, as a run could start it.
func (b *Backend) programQuestions(l layout) []probeQuestion {
	probe := filepath.Join(l.runRoot, probeExecutable)
	disclaimed := slices.Concat([]string{probe}, disclaimVerb)
	questions := make([]probeQuestion, 0, len(b.programs))
	for i, program := range b.programs {
		dir := filepath.Join(l.runRoot, "questions", fmt.Sprintf("%d-%s", i, filepath.Base(program)))
		answer := filepath.Join(dir, answerFile)
		var argv []string
		if program == b.cfg.AgentCLI {
			argv = slices.Concat(disclaimed, []string{program, "-p", "--settings", cliQuestionSettings(probe, answer), cliPrompt})
		} else {
			argv = slices.Concat(disclaimed, []string{program, "-c", shellQuestion, answer, askApprovalsScript})
		}
		questions = append(questions, probeQuestion{Program: program, Argv: argv, Env: questionEnv(b.cfg, dir), Dir: dir})
	}
	return questions
}

// cliQuestionSettings is the agent CLI's settings for its question: a
// SessionStart hook that runs the probe, which asks macOS about the process it
// charges, the CLI, and writes its report as the answer.
func cliQuestionSettings(probe, answer string) string {
	command := shellSingleQuote(probe) + " " + strings.Join(probeVerb, " ") + " " +
		shellSingleQuote(probeSpec{Unapproved: true}.arg()) + " >" + shellSingleQuote(answer)
	body, err := json.Marshal(map[string]any{"hooks": map[string]any{"SessionStart": []any{map[string]any{
		"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": 60}},
	}}}})
	if err != nil {
		panic(fmt.Sprintf("marshal the CLI question's settings: %v", err)) // strings and a number
	}
	return string(body)
}

// questionEnv is a question's whole environment. Its home and the CLI's
// configuration directory are the question's new directory, so the CLI finds
// no credential there, and the rule file denies it the login keychain. It
// gets the launch's PATH and the CLI's four DISABLE variables (launchEnv).
func questionEnv(cfg Config, dir string) []string {
	return []string{
		"HOME=" + dir,
		"PATH=" + strings.Join(cfg.Path, ":"),
		"TMPDIR=" + dir,
		"CLAUDE_CONFIG_DIR=" + filepath.Join(dir, "config"),
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	}
}

func checkProgram(path string) string { return "no approval of " + path }

// programRefusal asks the backend's programs, in a probe launch of their own,
// before an attended launch, which no pre-job probe precedes. A launch that
// requires proof asks in its pre-job probe instead (addApprovalChecks).
//
// Tier A gate: it runs before every cordoned launch that doesn't require
// proof, and refuses the launch unless every program answered that it holds
// neither approval. It re-checks nothing stored: it asks each time.
func (b *Backend) programRefusal(ctx context.Context) error {
	if len(b.programs) == 0 {
		return nil
	}
	return b.probeLaunch(ctx, newNonce(), func(l layout) (probeSpec, error) {
		return probeSpec{Programs: b.programQuestions(l)}, nil
	}, nil)
}

// programUnapproved passes when the program's child answered that it holds
// neither approval. Only checkUnapproved's own report line passes; a held
// approval, no answer, and anything else fail, so a question that couldn't be
// asked never reads as one that was answered. The directory must be new, so
// no answer predates the question.
func (p *probe) programUnapproved(q probeQuestion) error {
	if err := os.MkdirAll(filepath.Dir(q.Dir), 0o700); err != nil {
		return fmt.Errorf("make the questions' directory: %w", err)
	}
	if err := os.Mkdir(q.Dir, 0o700); err != nil {
		return fmt.Errorf("make the question's directory: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), questionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, q.Argv[0], q.Argv[1:]...) //nolint:gosec // G204: a question the suite builds
	cmd.Env, cmd.Dir = q.Env, q.Dir
	// The agent CLI exits non-zero once its hook has run, so the answer, not
	// the exit, says what it found.
	runErr := procbound.Run(cmd, 0)
	f, err := os.Open(filepath.Join(q.Dir, answerFile))
	if errors.Is(err, fs.ErrNotExist) {
		if runErr != nil {
			return fmt.Errorf("no answer: %w", runErr)
		}
		return errors.New("no answer")
	}
	if err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}
	defer func() { _ = f.Close() }()
	line, err := answerLine(bufio.NewReader(io.LimitReader(f, maxAnswer)))
	if err != nil {
		return err
	}
	if line == "ok "+checkUnapproved {
		p.detail("%s holds neither", q.Program)
		return nil
	}
	if held, ok := strings.CutPrefix(line, answerHeldPrefix); ok {
		return fmt.Errorf("%s: %q", q.Program, held)
	}
	return fmt.Errorf("an answer it can't read: %q", line)
}

// answerLine is an answer's first whole line that isn't a probe's detail,
// which the probe prints before its check's line.
func answerLine(r *bufio.Reader) (string, error) {
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return "", fmt.Errorf("an answer with no whole line: %q", line)
		}
		if line = strings.TrimSuffix(line, "\n"); !strings.HasPrefix(line, "  (") {
			return line, nil
		}
	}
}
