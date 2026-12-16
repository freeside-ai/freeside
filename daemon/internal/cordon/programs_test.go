package cordon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestAProgramPassesOnlyOnItsOwnAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		line     string
		before   bool
		onStdout bool
		want     string
	}{
		"neither held":                 {line: `printf 'ok hold no approval\n' >answer`},
		"neither held, exiting 1":      {line: `printf 'ok hold no approval\n' >answer; exit 1`},
		"neither held, after a detail": {line: `printf '  (neither is held)\nok hold no approval\n' >answer`},
		"only a detail":                {line: `printf '  (neither is held)\n' >answer`, want: "no whole line"},
		"held":                         {line: `printf 'FAIL hold no approval: it holds accessibility\n' >answer`, want: "it holds accessibility"},
		"neither held, on stdout":      {line: `printf 'ok hold no approval\n'`, onStdout: true},
		"no answer":                    {line: `exit 0`, want: "no answer"},
		"no answer on stdout":          {line: `exit 0`, onStdout: true, want: "no whole line"},
		"an empty answer":              {line: `: >answer`, want: "no whole line"},
		"an answer cut short":          {line: `printf 'ok hold no approval' >answer`, want: "no whole line"},
		"an answer of another kind":    {line: `printf 'ok\n' >answer`, want: "can't read"},
		"an answer from before it ran": {line: `exit 0`, before: true, want: "directory"},
		"an answer past the bound":     {line: `printf '  (%01100d)\nok hold no approval\n' 0 >answer`, want: "no whole line"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "questions", "0-stand-in")
			if tc.before {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, answerFile), []byte("ok "+checkUnapproved+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			spec := probeSpec{Programs: []probeQuestion{{
				Program: "/stand-in", Argv: []string{"/bin/sh", "-c", tc.line}, Env: []string{"PATH=/usr/bin:/bin"}, Dir: dir,
				AnswerOnStdout: tc.onStdout,
			}}}
			var out bytes.Buffer
			code := RunProbe([]string{spec.arg()}, &out)
			report := out.String()
			if tc.want == "" {
				if code != 0 || !strings.Contains(report, "ok "+checkProgram("/stand-in")+"\n") {
					t.Fatalf("RunProbe = %d, want a pass:\n%s", code, report)
				}
				return
			}
			if code != 1 || !strings.HasPrefix(report, "FAIL "+checkProgram("/stand-in")+": ") || !strings.Contains(report, tc.want) {
				t.Fatalf("RunProbe = %d, want a FAIL naming %q:\n%s", code, tc.want, report)
			}
		})
	}
}

func TestProgramQuestionsAskAChildTheProgramIsChargedFor(t *testing.T) {
	t.Parallel()
	cfg := Config{AgentCLI: "/opt/agent/claude", CodexCLI: "/opt/agent/codex", Path: []string{"/usr/bin", "/bin"}}
	for _, class := range domain.AllRunnerBackendClasses {
		if got := askedPrograms(cfg, class); class != domain.BackendCordonedHostProcess && got != nil {
			t.Errorf("%s asks %q", class, got)
		}
	}
	b := &Backend{cfg: cfg, programs: askedPrograms(cfg, domain.BackendCordonedHostProcess)}
	if want := []string{cfg.AgentCLI, "/bin/sh", "/bin/bash", "/bin/zsh", cfg.CodexCLI}; !slices.Equal(b.programs, want) {
		t.Fatalf("the cordoned class asks %q, want %q", b.programs, want)
	}
	l := layoutFor("/runs", "conformance-N0NCE")
	probe := filepath.Join(l.runRoot, probeExecutable)
	questions := b.programQuestions(l)
	if len(questions) != len(b.programs) {
		t.Fatalf("%d questions for %d programs", len(questions), len(b.programs))
	}
	dirs := map[string]bool{}
	for i, q := range questions {
		program := b.programs[i]
		answer := filepath.Join(q.Dir, answerFile)
		if q.Program != program || filepath.Dir(filepath.Dir(q.Dir)) != l.runRoot || dirs[q.Dir] {
			t.Errorf("question %d: program %q in %q", i, q.Program, q.Dir)
		}
		dirs[q.Dir] = true
		if got := q.Argv[:4]; !slices.Equal(got, []string{probe, "cordon", "disclaim", program}) {
			t.Errorf("%s is started as %q", program, got)
		}
		for _, v := range q.Env {
			if strings.Contains(v, "TOKEN") {
				t.Errorf("%s's question carries %q", program, v)
			}
		}
		if !slices.Contains(q.Env, "HOME="+q.Dir) || !slices.Contains(q.Env, "CLAUDE_CONFIG_DIR="+filepath.Join(q.Dir, "config")) {
			t.Errorf("%s's question's environment: %q", program, q.Env)
		}
		for _, v := range launchEnv(cfg, l) {
			if strings.Contains(v, "DISABLE_") && !slices.Contains(q.Env, v) {
				t.Errorf("%s's question lacks the launch's %s", program, v)
			}
		}
		if !slices.Contains(q.Env, "PATH="+strings.Join(cfg.Path, ":")) {
			t.Errorf("%s's question lacks the launch's PATH: %q", program, q.Env)
		}
		if program == cfg.CodexCLI {
			want := slices.Concat([]string{program, "sandbox", "-c", `sandbox_mode="danger-full-access"`, "--", probe}, probeVerb,
				[]string{probeSpec{Unapproved: true}.arg()})
			if !slices.Equal(q.Argv[3:], want) || !q.AnswerOnStdout || !slices.Contains(q.Env, "CODEX_HOME="+q.Dir) {
				t.Errorf("the Codex CLI's question: %q on stdout %t, env %q", q.Argv[3:], q.AnswerOnStdout, q.Env)
			}
			continue
		}
		if q.AnswerOnStdout {
			t.Errorf("%s's answer is read from its stdout", program)
		}
		if program != cfg.AgentCLI {
			if want := []string{"-c", shellQuestion, answer, askApprovalsScript}; !slices.Equal(q.Argv[4:], want) {
				t.Errorf("%s's arguments: %q", program, q.Argv[4:])
			}
			continue
		}
		if len(q.Argv) != 8 || q.Argv[4] != "-p" || q.Argv[5] != "--settings" || q.Argv[7] != cliPrompt {
			t.Fatalf("the CLI's arguments: %q", q.Argv[4:])
		}
		var settings struct {
			Hooks struct {
				SessionStart []struct {
					Hooks []struct{ Type, Command string }
				}
			}
		}
		if err := json.Unmarshal([]byte(q.Argv[6]), &settings); err != nil || len(settings.Hooks.SessionStart) != 1 ||
			len(settings.Hooks.SessionStart[0].Hooks) != 1 {
			t.Fatalf("the CLI's settings: %s, %v", q.Argv[6], err)
		}
		want := "'" + probe + "' cordon probe '" + probeSpec{Unapproved: true}.arg() + "' >'" + answer + "'"
		if hook := settings.Hooks.SessionStart[0].Hooks[0]; hook.Type != "command" || hook.Command != want {
			t.Errorf("the CLI's hook: %+v, want the command %s", hook, want)
		}
	}
	if !strings.HasSuffix(shellQuestion, "; exit $?") {
		t.Errorf("a shell's question can end in its osascript child: %s", shellQuestion)
	}
}

func reportHeldBy(probe probeSpec, program string) string {
	return strings.Replace(everyCheckPasses(probe), "ok "+checkProgram(program)+"\n",
		"FAIL "+checkProgram(program)+": "+program+": \"it holds accessibility\"\n", 1)
}

func TestALaunchIsRefusedWhileAProgramARunCanStartHoldsAnApproval(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		check, unattended, held bool
	}{
		"attended writer":         {},
		"attended writer, held":   {held: true},
		"attended check, held":    {check: true, held: true},
		"unattended writer":       {unattended: true},
		"unattended writer, held": {unattended: true, held: true},
		"unattended check, held":  {check: true, unattended: true, held: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if denied, err := sandboxDeniesOperation("job-creation"); tc.unattended && (err != nil || denied) {
				t.Skip("the pre-job probe's controls need a darwin process whose own sandbox allows them")
			}
			cfg := testConfig(t)
			pinnedCLI(t, &cfg)
			synctest.Test(t, func(t *testing.T) {
				var asked []probeSpec
				l := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
					if n := len(spec.argv); n < 3 || !slices.Equal(spec.argv[n-3:n-1], probeVerb) {
						p.exit(0)
						return
					}
					probe := specOf(spec)
					asked = append(asked, probe)
					report := everyCheckPasses(probe)
					if tc.held {
						report = reportHeldBy(probe, "/bin/bash")
					}
					_, _ = spec.stdout.Write([]byte(report))
					p.exit(0)
				}}
				b := fakeBackend(t, cfg, l)
				b.programs = askedPrograms(cfg, b.class)
				testSuite(t, b)
				declared(t, b)
				var err error
				if tc.check {
					req := checkRequest("run-1")
					req.RequireProof = tc.unattended
					_, err = b.Check(t.Context(), req)
				} else {
					req := request("run-1")
					req.RequireProof = tc.unattended
					_, err = b.Launch(t.Context(), req)
				}
				if len(asked) != 1 {
					t.Fatalf("%d probe launches, want 1: %v", len(asked), err)
				}
				var questions []string
				for _, q := range asked[0].Programs {
					questions = append(questions, q.Program)
				}
				if !slices.Equal(questions, b.programs) {
					t.Errorf("asked %q, want %q", questions, b.programs)
				}
				if attended := len(asked[0].Services) == 0; attended == tc.unattended {
					t.Errorf("asked in a pre-job probe: %t, want %t", !attended, tc.unattended)
				}
				_, ranErr := os.Stat(layoutFor(cfg.RunsRoot, "run-1").dir)
				if !tc.held {
					if err != nil || ranErr != nil {
						t.Fatalf("a launch no program held: %v, %v", err, ranErr)
					}
					return
				}
				var f *ConformanceFailure
				if !errors.As(err, &f) || f.Check != checkProgram("/bin/bash") {
					t.Fatalf("= %v, want the refusal for /bin/bash", err)
				}
				if !errors.Is(ranErr, os.ErrNotExist) {
					t.Errorf("a refused launch claimed its directory: %v", ranErr)
				}
				if declares(b) == tc.unattended {
					t.Errorf("declares after the refusal: %t, want %t", declares(b), !tc.unattended)
				}
			})
		})
	}
}

func TestAskApprovalsScriptAnswersInTheProbesOwnLines(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"'ok " + checkUnapproved + "'", "'" + answerHeldPrefix + "it holds '"} {
		if !strings.Contains(askApprovalsScript, line) {
			t.Errorf("a shell's osascript answer never prints %s:\n%s", line, askApprovalsScript)
		}
	}
}

func TestEveryAttendedLaunchAsksTheProgramsAgain(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	synctest.Test(t, func(t *testing.T) {
		asked := 0
		l := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
			if n := len(spec.argv); n < 3 || !slices.Equal(spec.argv[n-3:n-1], probeVerb) {
				p.exit(0)
				return
			}
			asked++
			_, _ = spec.stdout.Write([]byte(everyCheckPasses(specOf(spec))))
			p.exit(0)
		}}
		b := fakeBackend(t, cfg, l)
		b.programs = askedPrograms(cfg, b.class)
		testSuite(t, b)
		declared(t, b)
		for _, id := range []string{"run-1", "run-2"} {
			if _, err := b.Launch(t.Context(), request(id)); err != nil {
				t.Fatalf("Launch %s: %v", id, err)
			}
		}
		if asked != 2 {
			t.Fatalf("%d probe launches for two attended launches, want one each", asked)
		}
	})
}

type replacingSeeder struct {
	path    string
	replace bool
}

func (s replacingSeeder) FetchBaseWorktree(_ context.Context, _, _, _, dir string) error {
	if s.replace {
		if err := os.WriteFile(s.path, []byte("an updated build"), 0o600); err != nil {
			return err
		}
	}
	return os.Mkdir(dir, 0o700)
}

func TestLaunchPinFailureInvalidatesAnInFlightProof(t *testing.T) {
	t.Parallel()
	cfg := codexConfig(t)
	b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
	testSuite(t, b)
	generation, err := b.beginConformanceProof(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.AgentCLI, []byte("replaced"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := b.checkLaunchPins(t.Context()); err == nil {
		t.Fatal("changed pin passed the final launch check")
	}
	if published, err := b.concludeConformanceProof(generation, true, nil); err != nil || published || declares(b) {
		t.Fatalf("earlier proof published after launch refusal: %t, %v", published, err)
	}
}

func TestAChangedPinStartsNothing(t *testing.T) {
	t.Parallel()
	type start func(*testing.T, *Backend, Seeder) error
	writer := func(t *testing.T, b *Backend, seeder Seeder) error {
		req := request("run-writer")
		req.Seeder = seeder
		_, err := b.Launch(t.Context(), req)
		return err
	}
	review := func(t *testing.T, b *Backend, seeder Seeder) error {
		token, err := runnerio.NewSetupToken([]byte(fixtureToken))
		if err != nil {
			t.Fatal(err)
		}
		_, err = b.Review(t.Context(), ReviewRequest{
			Class: domain.BackendCordonedHostProcess, RunID: "run-review", Repository: "owner/repo", BaseRef: "main",
			HeadSHA: "0123456789abcdef0123456789abcdef01234567", Prompt: []byte("review"),
			Instructions: []byte("# Review instructions\n"), Token: token, Checkout: seeder,
		})
		return err
	}
	codexReview := func(t *testing.T, b *Backend, seeder Seeder) error {
		req := codexReviewRequest(t, "run-codex-review")
		req.Checkout = seeder
		_, err := b.CodexReview(t.Context(), req)
		return err
	}
	check := func(t *testing.T, b *Backend, seeder Seeder) error {
		req := checkRequest("run-check")
		req.Seeder = seeder
		_, err := b.Check(t.Context(), req)
		return err
	}
	for name, tc := range map[string]struct {
		start start
		pin   func(Config) string
	}{
		"writer":                          {writer, func(c Config) string { return c.AgentCLI }},
		"Claude review":                   {review, func(c Config) string { return c.AgentCLI }},
		"Codex review":                    {codexReview, func(c Config) string { return c.CodexCLI }},
		"check, Codex CLI changed":        {check, func(c Config) string { return c.CodexCLI }},
		"writer, Codex CLI changed":       {writer, func(c Config) string { return c.CodexCLI }},
		"Codex review, agent CLI changed": {codexReview, func(c Config) string { return c.AgentCLI }},
	} {
		for _, during := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, replaced while preparing %t", name, during), func(t *testing.T) {
				t.Parallel()
				cfg := codexConfig(t)
				pinned := tc.pin(cfg)
				synctest.Test(t, func(t *testing.T) {
					l := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
						if n := len(spec.argv); n >= 3 && slices.Equal(spec.argv[n-3:n-1], probeVerb) {
							_, _ = spec.stdout.Write([]byte(everyCheckPasses(specOf(spec))))
						}
						p.exit(0)
					}}
					b := fakeBackend(t, cfg, l)
					b.programs = askedPrograms(cfg, b.class)
					rec := &fakeRecorder{}
					testSuite(t, b, WithConformanceRecorder(rec))
					declared(t, b)
					if !during {
						if err := os.WriteFile(pinned, []byte("an updated build"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					err := tc.start(t, b, replacingSeeder{path: pinned, replace: during})
					var failed *ConformanceFailure
					if !errors.As(err, &failed) || !strings.Contains(failed.Reason, "refresh-cordon") {
						t.Fatalf("a start after %s changed = %v, want its pin unproven", pinned, err)
					}
					if declares(b) || !slices.Equal(rec.recorded(), []domain.ConformanceOutcome{domain.ConformanceFailed}) {
						t.Fatalf("changed pin left a stale declaration or proof: %v", rec.recorded())
					}
					if !during && len(l.specs) != 0 {
						t.Fatalf("a changed pin still started %d processes, approval questions included", len(l.specs))
					}
					for _, spec := range l.specs {
						if slices.Contains(spec.argv, cfg.AgentCLI) || slices.Contains(spec.argv, cfg.CodexCLI) {
							t.Fatalf("a start whose pin changed while preparing ran %q", spec.argv)
						}
					}
					if slices.ContainsFunc(l.secrets, func(secret []byte) bool { return len(secret) != 0 }) {
						t.Fatal("a credential reached a start whose pin changed")
					}
				})
			})
		}
	}
}
