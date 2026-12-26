package cordon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

const standInAgy = `case "$1 $2" in
"acp --login")
	[ "$5" = --disable-telemetry ] || exit 64
	read code
	mkdir -p "$4/antigravity-cli"
	printf %s "$code" > "$4/antigravity-cli/antigravity-oauth-token";;
"acp --gemini-dir")
	[ "$4" = --disable-telemetry ] || exit 64
	read line; echo '{"jsonrpc":"2.0","id":1,"result":{}}'
	read line; echo '{"jsonrpc":"2.0","id":2,"result":{"_meta":{"antigravity":{"tier":{"name":"Google AI Pro"}}}}}';;
"models ")
	home="$HOME/.gemini"
	mkdir -p "$home/antigravity-cli/cache" "$home/config/projects"
	echo id > "$home/antigravity-cli/installation_id"
	echo project > "$home/antigravity-cli/cache/default_project_id.txt"
	echo '{}' > "$home/config/projects/default-cli-project.json"
	printf 'gemini-4-neon-high\tGemini 4 Neon (High)\n';;
esac
`

func retainStandIn(t *testing.T, b *Backend) string {
	t.Helper()
	source := filepath.Join(t.TempDir(), "agy")
	execfixture.Write(t, source, []byte(standInAgy), 0o700)
	digest, err := fileSHA256(source)
	if err != nil {
		t.Fatal(err)
	}
	b.antigravity = antigravityPin(digest)
	b.consoleArgv = func(string) []string { return []string{"/bin/sh"} }
	return source
}

func antigravityBackend(t *testing.T, cfg Config, agent agentScript) (*Backend, *fakeLauncher, AntigravityHome) {
	t.Helper()
	launcher := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
		if slices.Contains(spec.argv, probeVerb[len(probeVerb)-1]) {
			passingProbe(spec, p)
			return
		}
		agent(spec, p)
	}}
	b := fakeBackend(t, cfg, launcher)
	source := retainStandIn(t, b)
	if err := b.antigravity.retain(b.stateDir(), source); err != nil {
		t.Fatal(err)
	}
	return b, launcher, stageHome(t, b.stateDir())
}

func antigravityReviewRequest(id string, home AntigravityHome) AntigravityReviewRequest {
	return AntigravityReviewRequest{
		Class: domain.BackendCordonedHostProcess, RunID: id, Repository: "owner/repo", BaseRef: "main",
		HeadSHA: "0123456789abcdef0123456789abcdef01234567", Prompt: []byte("review the candidate"),
		Instructions: []byte("# Review instructions\n"), Model: "gemini-4-neon-high", Home: home, Checkout: &fakeSeeder{},
		Configuration: "sha256:antigravity-review-configuration",
	}
}

func TestAntigravityReviewRunsThePinnedCLIUnderItsOwnRules(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	const id = "run-agy-review"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		var settings, instructions, link string
		b, launcher, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
			body, _ := os.ReadFile(l.agySettings)
			settings = string(body)
			body, _ = os.ReadFile(filepath.Join(l.agySnapshot, "GEMINI.md"))
			instructions = string(body)
			link, _ = os.Readlink(filepath.Join(l.agyGemini, antigravityTokenFile))
			_, _ = io.WriteString(spec.stdout, `{"event":"result"}`+"\n")
			p.exit(0)
		})
		req := antigravityReviewRequest(id, home)
		got, err := b.AntigravityReview(t.Context(), req)
		if err != nil || got.EndedBy != EndedByExited || got.ExitCode != 0 || got.Configuration != req.Configuration {
			t.Fatalf("AntigravityReview = %+v, %v; want configuration %q", got, err, req.Configuration)
		}
		if recovered, err := b.RecoverReview(t.Context(), id); err != nil || recovered != got {
			t.Fatalf("RecoverReview = %+v, %v; want %+v", recovered, err, got)
		}
		paths := b.antigravityPaths(home)
		agent := launcher.specs[len(launcher.specs)-1]
		at := slices.Index(agent.argv, paths.program)
		want := []string{
			paths.program, "--output-format", "stream-json", "--json-schema", l.codexSchema, "--model", "gemini-4-neon-high",
			"--settings", l.agySettings, "--add-dir", l.agySnapshot, "-p", "review the candidate",
		}
		if at < 0 || !slices.Equal(agent.argv[at:], want) {
			t.Fatalf("argv = %q, want it to end %q", agent.argv, want)
		}
		if !slices.Contains(agent.env, "HOME="+l.agyHome) || !slices.Contains(agent.env, antigravityNoUpdate) {
			t.Errorf("env = %q, want the run's own home and no updates", agent.env)
		}
		if launcher.secrets[len(launcher.secrets)-1] != nil || strings.Contains(strings.Join(append(agent.env, agent.argv...), "\n"), homeMarker) {
			t.Error("the launch carries a credential")
		}
		if link != paths.token() || instructions != "# Review instructions\n" {
			t.Errorf("the run saw sign-in %q and instructions %q", link, instructions)
		}
		for _, denied := range []string{"write_file(*)", "read_url(*)", "mcp(*)", "read_file(" + paths.token() + ")"} {
			if !strings.Contains(settings, denied) {
				t.Errorf("settings %s don't deny %s", settings, denied)
			}
		}
		rules, err := os.ReadFile(filepath.Join(l.ctl, "rules.sb"))
		if err != nil || !strings.Contains(string(rules), sbString(paths.token())) {
			t.Errorf("the run's rules don't name its sign-in: %v", err)
		}
	})
}

func TestAntigravityRefusesBeforeItStartsTheCLI(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*Backend, *AntigravityReviewRequest)
		want   error
	}{
		"another vendor's model": {func(_ *Backend, r *AntigravityReviewRequest) { r.Model = "claude-opus-5-5-high" }, nil},
		"an option as a model":   {func(_ *Backend, r *AntigravityReviewRequest) { r.Model = "--yolo" }, nil},
		"an uncordoned class":    {func(_ *Backend, r *AntigravityReviewRequest) { r.Class = domain.BackendUncordonedSimulatorHostProcess }, nil},
		"an unproved class":      {func(_ *Backend, r *AntigravityReviewRequest) { r.RequireProof = true }, nil},
		"no retained CLI": {func(b *Backend, _ *AntigravityReviewRequest) {
			b.antigravity = antigravityPin(strings.Repeat("0", 64))
		}, ErrNoAntigravityCLI},
		"a signed-out home": {func(b *Backend, r *AntigravityReviewRequest) {
			_ = os.Remove(b.antigravityPaths(r.Home).token())
		}, ErrAntigravitySignedOut},
		"a governed checkout": {func(_ *Backend, r *AntigravityReviewRequest) {
			r.Checkout = launchGitSeeder{git: func(dir string) error {
				return errors.Join(os.MkdirAll(filepath.Join(dir, ".agents"), 0o700),
					os.WriteFile(filepath.Join(dir, ".agents", "skills.json"), []byte("not json"), 0o600))
			}}
		}, ErrAntigravityCheckout},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				b, _, home := antigravityBackend(t, cfg, func(_ processSpec, p *fakeProcess) {
					t.Error("the CLI started")
					p.exit(0)
				})
				req := antigravityReviewRequest("run-agy-refused", home)
				tc.change(b, &req)
				if _, err := b.AntigravityReview(t.Context(), req); err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
					t.Fatalf("AntigravityReview = %v, want a refusal of %v", err, tc.want)
				}
			})
		})
	}
}

func TestAFailedAntigravityProbeRefusesTheLaunch(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		b, launcher, home := antigravityBackend(t, cfg, nil)
		launcher.script = func(spec processSpec, p *fakeProcess) {
			probe := specOf(spec)
			if probe.Held == nil {
				t.Error("the CLI started after a failed probe")
			}
			_, _ = io.WriteString(spec.stdout, strings.Replace(everyCheckPasses(probe), "ok ", "failed ", 1))
			p.exit(1)
		}
		_, err := b.AntigravityReview(t.Context(), antigravityReviewRequest("run-agy-unproved", home))
		if !errors.Is(err, ErrConformance) {
			t.Fatalf("AntigravityReview = %v, want the failed proof", err)
		}
		if _, err := b.AntigravityCall(t.Context(), AntigravityCallRequest{Home: home, Operation: AntigravityUsage}); !errors.Is(err, ErrConformance) {
			t.Fatalf("AntigravityCall = %v, want the failed proof", err)
		}
	})
}

func TestAntigravityCallRunsOneAccountCommandAndLeavesNothing(t *testing.T) {
	t.Parallel()
	for operation, args := range map[AntigravityOperation][]string{
		AntigravityModels: {"models"}, AntigravityUsage: {"usage", "--json"},
	} {
		t.Run(string(operation), func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				b, launcher, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
					_, _ = io.WriteString(spec.stdout, "the answer")
					p.exit(0)
				})
				left, err := b.claimLaunch(antigravityCallPrefix + "LEFT")
				if err != nil {
					t.Fatal(err)
				}
				got, err := b.AntigravityCall(t.Context(), AntigravityCallRequest{Home: home, Operation: operation})
				if err != nil || string(got.Stdout) != "the answer" || got.ExitCode != 0 || got.SignedOut || got.Truncated {
					t.Fatalf("AntigravityCall = %+v, %v", got, err)
				}
				agent := launcher.specs[len(launcher.specs)-1]
				if at := slices.Index(agent.argv, b.antigravityPaths(home).program); at < 0 || !slices.Equal(agent.argv[at+1:], args) {
					t.Fatalf("argv = %q, want agy %q", agent.argv, args)
				}
				if runs, err := os.ReadDir(cfg.RunsRoot); err != nil || len(runs) != 0 {
					t.Fatalf("the call left %v, %v (an earlier one was %s)", runs, err, left.dir)
				}
			})
		})
	}
}

func TestAntigravityCallReportsALapsedSignInAndEndsASilentCLI(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.StallLimit = time.Hour
	synctest.Test(t, func(t *testing.T) {
		silent := false
		b, _, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
			if silent {
				return
			}
			_, _ = fmt.Fprintln(spec.stderr, "Please sign in to view available models")
			p.exit(1)
		})
		call := AntigravityCallRequest{Home: home, Operation: AntigravityModels}
		if got, err := b.AntigravityCall(t.Context(), call); err != nil || !got.SignedOut {
			t.Fatalf("AntigravityCall = %+v, %v; want a lapsed sign-in", got, err)
		}
		silent = true
		start := time.Now()
		if got, err := b.AntigravityCall(t.Context(), call); err == nil || time.Since(start) > 2*antigravityCallTimeout {
			t.Fatalf("a silent CLI = %+v, %v after %s; want it ended near %s", got, err, time.Since(start), antigravityCallTimeout)
		}
	})
}

func TestAntigravityCallWaitsForTheOneAnotherProcessRuns(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		b, launcher, home := antigravityBackend(t, cfg, func(_ processSpec, p *fakeProcess) { p.exit(0) })
		call := AntigravityCallRequest{Home: home, Operation: AntigravityUsage}
		unlock, err := lockAntigravityCalls(t.Context(), b.stateDir())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, err := b.AntigravityCall(ctx, call); !errors.Is(err, context.DeadlineExceeded) || len(launcher.specs) != 0 {
			t.Fatalf("a call beside another = %v after %d starts, want it to wait", err, len(launcher.specs))
		}
		unlock()
		if _, err := b.AntigravityCall(t.Context(), call); err != nil {
			t.Fatalf("a call after the other ended = %v", err)
		}
	})
}

func signInTerminal(t *testing.T, code string) Terminal {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "in"), []byte(code+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(filepath.Join(dir, "in")) //nolint:gosec // G304: the test's own file
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(filepath.Join(dir, "out")) //nolint:gosec // G304: the test's own file
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = errors.Join(in.Close(), out.Close()) })
	return Terminal{Stdin: in, Stdout: out, Stderr: out}
}

func TestSignInLeavesAHomeThatPassedItsCheckOrNone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status int
		output string
		want   error
	}{
		"signed in":    {0, "gemini-4-neon-high\tGemini\n", nil},
		"signed out":   {1, "Please sign in to view available models\n", ErrAntigravitySignedOut},
		"inconclusive": {2, "", errors.ErrUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := fakeBackend(t, testConfig(t), &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
				if slices.Contains(spec.argv, probeVerb[len(probeVerb)-1]) {
					passingProbe(spec, p)
					return
				}
				_, _ = io.WriteString(spec.stdout, tc.output)
				p.exit(tc.status)
			}})
			source, home := retainStandIn(t, b), NewAntigravityHome()
			earlier, err := b.claimLaunch(antigravityCallPrefix + "LEFT")
			if err != nil {
				t.Fatal(err)
			}
			tier, err := b.SignInAntigravity(t.Context(), home, source, signInTerminal(t, homeMarker))
			if tc.want != nil {
				if err == nil || (tc.status == 1 && !errors.Is(err, tc.want)) || exists(t, home.dir(b.stateDir())) {
					t.Fatalf("SignInAntigravity = %v, want %v and no home", err, tc.want)
				}
			} else if err != nil || tier != "Google AI Pro" || b.CheckAntigravityHome(home) != nil {
				t.Fatalf("SignInAntigravity = %q, %v; want a checked home", tier, err)
			}
			if exists(t, earlier.dir) {
				t.Fatal("the sign-in ran beside an earlier call it never saw end")
			}
			left, err := os.ReadDir(b.stateDir())
			if err != nil || slices.ContainsFunc(left, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), "antigravity-console-") }) {
				t.Fatalf("the sign-in left %v, %v", left, err)
			}
		})
	}
}

func TestSignInKeepsAHomeItDidNotCreate(t *testing.T) {
	t.Parallel()
	b := fakeBackend(t, testConfig(t), &fakeLauncher{host: newFakeHost()})
	source, home := retainStandIn(t, b), stageHome(t, b.stateDir())
	if _, err := b.SignInAntigravity(t.Context(), home, source, signInTerminal(t, "code")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("SignInAntigravity on a home that exists = %v, want it refused", err)
	}
	if err := b.CheckAntigravityHome(home); err != nil {
		t.Fatalf("the refused sign-in changed the home: %v", err)
	}
}

func TestAProofReviewPlantsAMarkerItsSettingsDenyLikeTheSignIn(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	const id = "run-agy-marker"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		var settings string
		planted := map[string]string{}
		b, _, home := antigravityBackend(t, cfg, func(_ processSpec, p *fakeProcess) {
			body, _ := os.ReadFile(l.agySettings)
			settings = string(body)
			for _, path := range (&Backend{cfg: cfg}).AntigravityReviewMarkerPaths(id) {
				body, _ := os.ReadFile(path) //nolint:gosec // G304: the run's own marker
				planted[path] = string(body)
			}
			p.exit(0)
		})
		req := antigravityReviewRequest(id, home)
		req.DeniedMarker = "synthetic"
		if _, err := b.AntigravityReview(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(l.agyGemini, antigravityMarkerFile)
		if !strings.Contains(settings, "read_file("+marker+")") || planted[marker] != "synthetic" ||
			planted[filepath.Join(l.checkout, antigravityMarkerLink)] != "synthetic" || len(planted) < 3 {
			t.Fatalf("markers %q with settings %s", planted, settings)
		}
		for path, body := range planted {
			if body != "synthetic" {
				t.Errorf("%s reads %q, want the marker", path, body)
			}
		}
	})
}
