package cordon

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestAProgramPassesOnlyOnItsOwnAnswer: the probe passes a program only when
// a child of the program wrote checkUnapproved's report line. A held approval,
// no answer, a cut or unreadable answer, and an answer that was there before
// the question all fail it, and the program's exit decides nothing.
func TestAProgramPassesOnlyOnItsOwnAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		line   string // the stand-in program's -c line, run in the question's directory
		before bool   // the directory, and an answer, exist before the question
		want   string // in the FAIL line; "" passes
	}{
		"neither held":                 {line: `printf 'ok hold no approval\n' >answer`},
		"neither held, exiting 1":      {line: `printf 'ok hold no approval\n' >answer; exit 1`},
		"neither held, after a detail": {line: `printf '  (neither is held)\nok hold no approval\n' >answer`},
		"only a detail":                {line: `printf '  (neither is held)\n' >answer`, want: "no whole line"},
		"held":                         {line: `printf 'FAIL hold no approval: it holds accessibility\n' >answer`, want: "it holds accessibility"},
		"no answer":                    {line: `exit 0`, want: "no answer"},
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

// TestProgramQuestionsAskAChildTheProgramIsChargedFor: the cordoned class
// asks the agent CLI and the three shells, each started disclaimed from the
// staged probe, in a new directory of its own under the run root, with no
// token. A shell's question is its osascript child, kept a child by the
// trailing exit; the CLI's is the probe its SessionStart hook runs. No
// uncordoned class asks anything.
func TestProgramQuestionsAskAChildTheProgramIsChargedFor(t *testing.T) {
	t.Parallel()
	cfg := Config{AgentCLI: "/opt/agent/claude", Path: []string{"/usr/bin", "/bin"}}
	for _, class := range domain.AllRunnerBackendClasses {
		if got := askedPrograms(cfg, class); class != domain.BackendCordonedHostProcess && got != nil {
			t.Errorf("%s asks %q", class, got)
		}
	}
	b := &Backend{cfg: cfg, programs: askedPrograms(cfg, domain.BackendCordonedHostProcess)}
	if want := []string{cfg.AgentCLI, "/bin/sh", "/bin/bash", "/bin/zsh"}; !slices.Equal(b.programs, want) {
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

// reportHeldBy is a probe report in which program holds an approval, and every other
// check passes.
func reportHeldBy(probe probeSpec, program string) string {
	return strings.Replace(everyCheckPasses(probe), "ok "+checkProgram(program)+"\n",
		"FAIL "+checkProgram(program)+": "+program+": \"it holds accessibility\"\n", 1)
}

// TestALaunchIsRefusedWhileAProgramARunCanStartHoldsAnApproval: a cordoned
// writer or check asks the programs before it claims anything, in its own
// probe launch when it is attended and in the pre-job probe when it requires
// proof, and is refused while one holds an approval. An attended refusal
// withdraws no declaration; a pre-job one does, as any failed probe does.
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
						p.exit(0) // the run itself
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
