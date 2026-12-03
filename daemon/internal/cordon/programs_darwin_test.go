//go:build darwin && cgo

package cordon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCLIVerb makes the test binary an agent CLI that runs its SessionStart
// hooks, as the CLI does before it finds it has no credential.
const fakeCLIVerb = "-p"

func init() {
	RegisterTestVerb(fakeCLIVerb, func(args []string) int {
		var settings struct {
			Hooks struct {
				SessionStart []struct{ Hooks []struct{ Command string } }
			}
		}
		if len(args) != 3 || args[0] != "--settings" || json.Unmarshal([]byte(args[1]), &settings) != nil {
			return 2
		}
		for _, matcher := range settings.Hooks.SessionStart {
			for _, hook := range matcher.Hooks {
				cmd := exec.Command("/bin/sh", "-c", hook.Command) //nolint:gosec,noctx // G204: the hook the question set
				cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
				_ = cmd.Run()
			}
		}
		fmt.Println("Not logged in")
		return 1
	})
}

// askedFrom stages the test binary as a probe in a new run root and returns
// the questions a cordoned backend asks there about programs.
func askedFrom(t *testing.T, cfg Config, programs ...string) []probeQuestion {
	t.Helper()
	runsRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := layoutFor(runsRoot, "conformance-N0NCE")
	if err := os.MkdirAll(l.runRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	digest, err := fileSHA256(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := stageProbe(self, digest, filepath.Join(l.runRoot, probeExecutable)); err != nil {
		t.Fatal(err)
	}
	b := &Backend{cfg: cfg, programs: programs}
	return b.programQuestions(l)
}

// TestTheAgentCLIAnswersThroughItsHook: the CLI's question is answered by the
// probe its SessionStart hook runs, started disclaimed as a run could start
// it, and a CLI that doesn't run the hook gives no answer, which fails.
func TestTheAgentCLIAnswersThroughItsHook(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		cli  string
		want string
	}{
		"runs its hook":    {cli: self, want: "ok " + checkProgram(self)},
		"ignores its hook": {cli: "/usr/bin/true", want: "FAIL " + checkProgram("/usr/bin/true") + ": no answer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := Config{AgentCLI: tc.cli, Path: []string{"/usr/bin", "/bin"}}
			spec := probeSpec{Programs: askedFrom(t, cfg, tc.cli)}
			var out bytes.Buffer
			RunProbe([]string{spec.arg()}, &out)
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("the report, want %q:\n%s", tc.want, out.String())
			}
		})
	}
}

// TestProgramsAreAskedInsideALaunch: an attended launch's question runs in a
// probe launch of its own, under the rule file, and the hook's probe answers
// from there. Only the CLI's stand-in is asked: the real shells' answers are
// the host's (TestLiveProgramQuestions).
func TestProgramsAreAskedInsideALaunch(t *testing.T) {
	t.Parallel()
	f := newHostFixture(t)
	b, err := New(f.cfg, moduleSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	b.programs = []string{f.cfg.AgentCLI}
	if err := b.programRefusal(t.Context()); err != nil {
		t.Fatalf("programRefusal = %v", err)
	}
	b.programs = []string{"/usr/bin/true"}
	var failed *ConformanceFailure
	if err := b.programRefusal(t.Context()); !errors.As(err, &failed) || failed.Check != checkProgram("/usr/bin/true") {
		t.Fatalf("programRefusal = %v, want the refusal for a program that gave no answer", err)
	}
}
