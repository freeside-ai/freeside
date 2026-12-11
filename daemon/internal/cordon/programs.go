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

var askedShells = []string{"/bin/sh", "/bin/bash", "/bin/zsh"}

func askedPrograms(cfg Config, class domain.RunnerBackendClass) []string {
	if class != domain.BackendCordonedHostProcess {
		return nil
	}
	programs := append([]string{cfg.AgentCLI}, askedShells...)
	if cfg.CodexCLI != "" {
		programs = append(programs, cfg.CodexCLI)
	}
	return programs
}

var programsFor = askedPrograms

type probeQuestion struct {
	Program string   `json:"program"`
	Argv    []string `json:"argv"`
	Env     []string `json:"env"`
	Dir     string   `json:"dir"`

	AnswerOnStdout bool `json:"answer_on_stdout,omitempty"`
}

const answerFile = "answer"

const answerHeldPrefix = "FAIL " + checkUnapproved + ": "

const questionTimeout = 2 * time.Minute

const maxAnswer = 1024

const askApprovalsScript = `ObjC.import('CoreGraphics');
ObjC.import('ApplicationServices');
ObjC.bindFunction('CGPreflightScreenCaptureAccess', ['bool', []]);
ObjC.bindFunction('AXIsProcessTrusted', ['bool', []]);
var held = [];
if ($.CGPreflightScreenCaptureAccess()) held.push('screen recording');
if ($.AXIsProcessTrusted()) held.push('accessibility');
held.length ? 'FAIL hold no approval: it holds ' + held.join(' and ') : 'ok hold no approval';`

const shellQuestion = `/usr/bin/osascript -l JavaScript -e "$1" >"$0"; exit $?`

const cliPrompt = "none"

const codexSandboxOff = `sandbox_mode="danger-full-access"`

func (b *Backend) programQuestions(l layout) []probeQuestion {
	probe := filepath.Join(l.runRoot, probeExecutable)
	disclaimed := slices.Concat([]string{probe}, disclaimVerb)
	questions := make([]probeQuestion, 0, len(b.programs))
	for i, program := range b.programs {
		dir := filepath.Join(l.runRoot, "questions", fmt.Sprintf("%d-%s", i, filepath.Base(program)))
		answer := filepath.Join(dir, answerFile)
		q := probeQuestion{Program: program, Env: questionEnv(b.cfg, dir), Dir: dir}
		switch program {
		case b.cfg.AgentCLI:
			q.Argv = slices.Concat(disclaimed, []string{program, "-p", "--settings", cliQuestionSettings(probe, answer), cliPrompt})
		case b.cfg.CodexCLI:
			q.Argv = slices.Concat(disclaimed, []string{program, "sandbox", "-c", codexSandboxOff, "--", probe}, probeVerb,
				[]string{probeSpec{Unapproved: true}.arg()})
			q.Env = append(q.Env, CodexHomeVariable+"="+dir)
			q.AnswerOnStdout = true
		default:
			q.Argv = slices.Concat(disclaimed, []string{program, "-c", shellQuestion, answer, askApprovalsScript})
		}
		questions = append(questions, q)
	}
	return questions
}

func cliQuestionSettings(probe, answer string) string {
	command := shellSingleQuote(probe) + " " + strings.Join(probeVerb, " ") + " " +
		shellSingleQuote(probeSpec{Unapproved: true}.arg()) + " >" + shellSingleQuote(answer)
	body, err := json.Marshal(map[string]any{"hooks": map[string]any{"SessionStart": []any{map[string]any{
		"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": 60}},
	}}}})
	if err != nil {
		panic(fmt.Sprintf("marshal the CLI question's settings: %v", err))
	}
	return string(body)
}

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

func (b *Backend) programRefusal(ctx context.Context) error {
	if len(b.programs) == 0 {
		return nil
	}
	return b.probeLaunch(ctx, newNonce(), func(l layout) (probeSpec, error) {
		return probeSpec{Programs: b.programQuestions(l)}, nil
	}, nil)
}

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
	if q.AnswerOnStdout {
		out, err := os.OpenFile(filepath.Join(q.Dir, answerFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("make the answer: %w", err)
		}
		defer func() { _ = out.Close() }()
		cmd.Stdout = out
	}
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
