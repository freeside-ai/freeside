package cordon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type fakeHost struct {
	mu          sync.Mutex
	members     map[int]bool
	supervisors map[int]func()
	killErr     map[int]error
	killing     func()
	terminated  []int
}

func newFakeHost() *fakeHost {
	return &fakeHost{members: map[int]bool{}, supervisors: map[int]func(){}, killErr: map[int]error{}}
}

func (h *fakeHost) live() ([]hostProcess, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	listed := []hostProcess{{pid: 1, settled: true}, {pid: os.Getpid(), settled: true}}
	for pid := range h.members {
		listed = append(listed, hostProcess{pid: pid, start: int64(pid), settled: true})
	}
	for pid := range h.supervisors {
		listed = append(listed, hostProcess{pid: pid, start: int64(pid), settled: true})
	}
	slices.SortFunc(listed, func(a, b hostProcess) int { return a.pid - b.pid })
	return listed, nil
}

func (h *fakeHost) same(p hostProcess) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return (h.members[p.pid] || h.supervisors[p.pid] != nil) && p.start == int64(p.pid), nil
}

func (h *fakeHost) lookup(pid int) (hostProcess, bool, error) {
	if alive, _ := h.same(hostProcess{pid: pid, start: int64(pid)}); !alive {
		return hostProcess{}, false, nil
	}
	return hostProcess{pid: pid, start: int64(pid), settled: true}, true, nil
}

func (h *fakeHost) terminate(pid int) error {
	h.mu.Lock()
	h.terminated = append(h.terminated, pid)
	term := h.supervisors[pid]
	h.mu.Unlock()
	if term != nil {
		term()
	}
	return nil
}

func (h *fakeHost) setSupervisor(pid int, term func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if term == nil {
		delete(h.supervisors, pid)
	} else {
		h.supervisors[pid] = term
	}
}

func (h *fakeHost) sigterms() []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.terminated)
}

func (h *fakeHost) member(pid int, _ proofTarget) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.members[pid], nil
}

func (h *fakeHost) kill(pid int) error {
	if h.killing != nil {
		h.killing()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.killErr[pid]; err != nil {
		return err
	}
	delete(h.members, pid)
	return nil
}

func (h *fakeHost) set(pid int, alive bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if alive {
		h.members[pid] = true
	} else {
		delete(h.members, pid)
	}
}

func (h *fakeHost) alive() []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	pids := slices.Collect(maps.Keys(h.members))
	slices.Sort(pids)
	return pids
}

type fakeProcess struct {
	host     *fakeHost
	id       int
	exited   chan int
	once     sync.Once
	mu       sync.Mutex
	signals  []syscall.Signal
	obeyTerm bool
}

func (p *fakeProcess) pid() int { return p.id }

func (p *fakeProcess) exit(code int) {
	p.once.Do(func() {
		p.host.set(p.id, false)
		p.exited <- code
	})
}

func (p *fakeProcess) wait() (int, error) { return <-p.exited, nil }

func (p *fakeProcess) signalGroup(sig syscall.Signal) error {
	p.mu.Lock()
	p.signals = append(p.signals, sig)
	p.mu.Unlock()
	if sig == syscall.SIGKILL || (sig == syscall.SIGTERM && p.obeyTerm) {
		p.exit(-1)
	}
	return nil
}

func (p *fakeProcess) sent() []syscall.Signal {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.signals)
}

func (p *fakeProcess) closeIO(time.Duration) {}

type agentScript func(spec processSpec, p *fakeProcess)

type fakeLauncher struct {
	host             *fakeHost
	script           agentScript
	specs            []processSpec
	secrets          [][]byte
	agent            *fakeProcess
	canaryNeverJoins bool
	obeyTerm         bool
	agentStartErr    error
	simulator        *fakeSimulator
}

func (l *fakeLauncher) start(spec processSpec) (process, error) {
	var secret []byte
	if spec.secret != nil {
		var err error
		if secret, err = io.ReadAll(spec.secret); err != nil {
			return nil, err
		}
	}
	if spec.mergeStderr {
		spec.stderr = spec.stdout
	}
	l.specs, l.secrets = append(l.specs, spec), append(l.secrets, secret)
	if slices.Contains(spec.argv, canaryProgram) {
		p := &fakeProcess{host: l.host, id: 100, exited: make(chan int, 1)}
		l.host.set(p.id, !l.canaryNeverJoins)
		return p, nil
	}
	if l.agentStartErr != nil {
		return nil, l.agentStartErr
	}
	p := &fakeProcess{host: l.host, id: 200, exited: make(chan int, 1), obeyTerm: l.obeyTerm}
	l.agent = p
	l.host.set(200, true)
	l.host.set(201, true)
	go l.script(spec, p)
	return p, nil
}

const fakeSupervisorPID = 300

func (l *fakeLauncher) startSupervisor(b *Backend) func(supervisorSpec) (supervisorProcess, error) {
	return func(spec supervisorSpec) (supervisorProcess, error) {
		runsRoot, runID := spec.argv[len(spec.argv)-2], spec.argv[len(spec.argv)-1]
		ctx, cancel := context.WithCancel(context.Background())
		l.host.setSupervisor(fakeSupervisorPID, cancel)
		done := make(chan int, 1)
		go func() {
			defer func() { _ = spec.stderr.Close() }()
			env := superviseEnv{
				l: layoutFor(runsRoot, runID), runID: runID, start: l.start, secret: spec.secret,
				self:      hostProcess{pid: fakeSupervisorPID, start: fakeSupervisorPID, settled: true},
				simulator: func([]string) simulatorHost { return l.simulator },
				listen:    func() (net.Listener, error) { return newIdleListener(), nil },
			}
			var err error
			status := supervisorUnproven
			if env.host, err = b.newHost(); err == nil {
				status = env.supervise(ctx, spec.stderr)
			}
			l.host.setSupervisor(fakeSupervisorPID, nil)
			cancel()
			done <- status
		}()
		return fakeSupervisor(done), nil
	}
}

type fakeSupervisor chan int

func (s fakeSupervisor) wait() int { return <-s }

func useFakes(b *Backend, l *fakeLauncher) {
	b.facts = func() (HostFacts, error) { return HostFacts{}, nil }
	b.newHost = func() (hostProcesses, error) { return l.host, nil }
	b.start = l.start
	b.newSimulator = func([]string) simulatorHost { return l.simulator }
	b.startSupervisor = l.startSupervisor(b)
	b.codexModels = func(context.Context) ([]byte, error) { return []byte(fixtureCodexModels), nil }
	b.proveCodexClosure = func(context.Context, []byte, string) error { return nil }
}

const fixtureCodexModels = `{"models":[{"slug":"gpt-fixture","apply_patch_tool_type":"freeform",` +
	`"tool_mode":"code_mode_only","multi_agent_version":"v2","experimental_supported_tools":["grep_files"],"input_modalities":["text","image"],"supports_search_tool":true,"context_window":272000}]}`

type fakeSeeder struct{ calls int }

func (s *fakeSeeder) FetchBaseWorktree(_ context.Context, _, _, _, dir string) error {
	s.calls++
	return os.Mkdir(dir, 0o700)
}

func fakeBackend(t *testing.T, cfg Config, l *fakeLauncher) *Backend {
	t.Helper()
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	useFakes(b, l)
	return b
}

var fixtureToken = strings.Join([]string{"sk", "ant", "oat01", "cordon", "fixture", "0123456789abcdefghijklmnopqrstuvwxyz"}, "-")

func request(id string) LaunchRequest {
	token, err := runnerio.NewSetupToken([]byte(fixtureToken))
	if err != nil {
		panic(err)
	}
	return LaunchRequest{
		Class: domain.BackendCordonedHostProcess, RunID: id, Repository: "owner/repo", BaseRef: "main", BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		Prompt: []byte("the prompt"), Args: []string{"-p"}, Token: token,
		HostInstructions: runnerio.VendorInstructions{Vendor: domain.AgentVendorClaude},
	}
}

func readFrame(r *bufio.Reader) (line []byte, text string, err error) {
	line, err = r.ReadBytes('\n')
	if err != nil {
		return line, "", err
	}
	var frame struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(line, &frame); err != nil {
		return line, "", err
	}
	if frame.Type != "user" || frame.Message.Role != "user" {
		return line, "", fmt.Errorf("frame %q is not a user message", line)
	}
	return line, frame.Message.Content, nil
}

func firstMessage(stdin io.Reader) string {
	_, text, _ := readFrame(bufio.NewReader(stdin))
	return text
}

func TestLaunchReturnsTheExitStatusOnceNoMemberIsAlive(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		host := newFakeHost()
		l := &fakeLauncher{host: host, script: func(spec processSpec, p *fakeProcess) {
			_, _ = fmt.Fprintf(spec.stdout, "read %q\n", firstMessage(spec.stdin))
			_, _ = io.WriteString(spec.stderr, "a warning\n")
			p.exit(3)
		}}
		got, err := fakeBackend(t, cfg, l).Launch(t.Context(), request("run-1"))
		if err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if got.ExitCode != 3 || got.EndedBy != EndedByExited {
			t.Fatalf("result = %+v, want exit 3 ended by exited", got)
		}
		if alive := host.alive(); len(alive) != 0 {
			t.Fatalf("members still alive after the launch: %v", alive)
		}
		transcript, err := os.ReadFile(got.TranscriptPath)
		if err != nil || string(transcript) != "read \"the prompt\"\n" {
			t.Fatalf("transcript = %q, %v", transcript, err)
		}
		stderr, err := os.ReadFile(got.StderrPath)
		if err != nil || string(stderr) != "a warning\n" {
			t.Fatalf("stderr = %q, %v", stderr, err)
		}
		agent := l.specs[1]
		if agent.dir != filepath.Join(cfg.RunsRoot, "run-1", "run", "worktree") {
			t.Fatalf("agent dir = %s", agent.dir)
		}
		want := append(confinedArgv(cfg, layoutFor(cfg.RunsRoot, "run-1"), cfg.AgentCLI),
			"--settings",
			`{"sandbox":{"enabled":false},"attribution":{"commit":"","pr":""},"enabledPlugins":{`+
				`"cc-plugin-agents-md@builtin":false,"cc-plugin-buddy@builtin":false,`+
				`"cc-plugin-claude-test@builtin":false,"cc-plugin-diff@builtin":false,`+
				`"cc-plugin-easel@builtin":false,"cc-plugin-example-prompts@builtin":false,`+
				`"cc-plugin-hipaa-default@builtin":false,"cc-plugin-keep-awake@builtin":false,`+
				`"cc-plugin-mermaid@builtin":false,"cc-plugin-mods-guide@builtin":false,`+
				`"cc-plugin-plan@builtin":false,"cc-plugin-plugin-authoring@builtin":false,`+
				`"cc-plugin-privacy@builtin":false,"cc-plugin-promos@builtin":false,`+
				`"cc-plugin-responsive-mode@builtin":false,"cc-plugin-sec-default@builtin":false,`+
				`"cc-plugin-telemetry@builtin":false,"cc-plugin-terminal-progress@builtin":false,`+
				`"cc-plugin-tips@builtin":false,"cc-plugin-title-mark@builtin":false,`+
				`"cc-plugin-verbs@builtin":false,"cc-plugin-you-should-know@builtin":false}}`,
			"--input-format", "stream-json",
			"--append-system-prompt-file", filepath.Join(cfg.RunsRoot, "run-1", "given", "CLAUDE.md"),
			"-p")
		if !slices.Equal(agent.argv, want) {
			t.Fatalf("agent argv = %q, want %q", agent.argv, want)
		}
	})
}

func TestLaunchEnvironmentIsTheFixedList(t *testing.T) {
	t.Setenv("FREESIDE_CORDON_DAEMON_ONLY", "leak")
	cfg := testConfig(t)
	cfg.Path = LaunchPath(filepath.Dir(cfg.AgentCLI), cfg.Home)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
		if _, err := fakeBackend(t, cfg, l).Launch(t.Context(), request("run-env")); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		lay := layoutFor(cfg.RunsRoot, "run-env")
		path := "PATH=" + lay.tools + ":" + filepath.Dir(cfg.AgentCLI) + ":/opt/homebrew/bin:/opt/homebrew/opt/rustup/bin:" +
			cfg.Home + "/.cargo/bin:" + cfg.Home + "/.local/bin:" + cfg.Home + "/.local/share/mise/shims:" +
			"/usr/bin:/bin:/usr/sbin:/sbin"
		want := []string{
			"HOME=" + cfg.Home, path, "TMPDIR=" + lay.tmp, "CLAUDE_CONFIG_DIR=" + lay.config,
			"MISE_STATE_DIR=" + lay.miseState, "DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1",
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		}
		if info, err := os.Stat(filepath.Join(lay.tools, "freeside-commit-plan")); err != nil || info.Mode()&0o100 == 0 {
			t.Fatalf("tools shim stat = %v, %v; want executable file", info, err)
		}
		if len(l.specs) != 2 {
			t.Fatalf("started %d processes, want the canary and the agent", len(l.specs))
		}
		if canary := l.specs[0]; !slices.Equal(canary.env, want) {
			t.Fatalf("canary env = %q, want %q", canary.env, want)
		}
		if agent := l.specs[1]; !slices.Equal(agent.env, append(want,
			"CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR=3",
			"FREESIDE_INPUT_FILES="+lay.inputs,
			"BASH_MAX_TIMEOUT_MS=3600000",
			"BASH_DEFAULT_TIMEOUT_MS=600000")) {
			t.Fatalf("agent env = %q, want the fixed list, the token's descriptor, the input directory, and the bash timeout ceilings", agent.env)
		}
		for i, program := range []string{"/bin/cat", cfg.AgentCLI} {
			if got := confinedProgram(t, l.specs[i].argv); got != program {
				t.Errorf("process %d's argv %q confines %q, want %q", i, l.specs[i].argv, got, program)
			}
		}
	})
}

func confinedProgram(t *testing.T, argv []string) string {
	t.Helper()
	if len(argv) < 4 || argv[0] != "/usr/bin/sandbox-exec" || argv[1] != "-f" {
		t.Fatalf("argv %q doesn't start sandbox-exec by absolute path with a rule file", argv)
	}
	i := 3
	for i+1 < len(argv) && argv[i] == "-D" {
		i += 2
	}
	if i+1 >= len(argv) || argv[i] != "--" {
		t.Fatalf("argv %q doesn't end sandbox-exec's options with --", argv)
	}
	return argv[i+1]
}

func TestLaunchHandsTheTokenToTheAgentAlone(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		var stdin []byte
		l := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
			stdin, _, _ = readFrame(bufio.NewReader(spec.stdin))
			p.exit(0)
		}}
		if _, err := fakeBackend(t, cfg, l).Launch(t.Context(), request("run-token")); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		canary := l.specs[0]
		if canary.secret != nil {
			t.Fatal("the canary was given a secret")
		}
		if string(l.secrets[1]) != fixtureToken {
			t.Fatalf("the agent's secret is %d bytes, not the request's token", len(l.secrets[1]))
		}
		if want := `{"type":"user","message":{"role":"user","content":"the prompt"}}` + "\n"; string(stdin) != want {
			t.Fatalf("the agent's stdin = %q, want the prompt alone, as %q", stdin, want)
		}
		for _, spec := range l.specs {
			for _, field := range slices.Concat(spec.argv, spec.env, []string{spec.dir}) {
				if strings.Contains(field, fixtureToken) {
					t.Fatal("a process's argv, environment, or directory holds the token")
				}
			}
		}
	})
}

func TestLaunchRefusesAMissingTokenBeforeCreatingAnything(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost()}
		seeder := &fakeSeeder{}
		b, err := New(cfg, seeder)
		if err != nil {
			t.Fatal(err)
		}
		useFakes(b, l)
		req := request("run-notoken")
		req.Token = runnerio.SetupToken{}
		if _, err := b.Launch(t.Context(), req); err == nil {
			t.Fatal("Launch without a token succeeded")
		}
		if len(l.specs) != 0 || seeder.calls != 0 {
			t.Fatalf("started %d processes and seeded %d times", len(l.specs), seeder.calls)
		}
		if _, err := os.Stat(filepath.Join(cfg.RunsRoot, "run-notoken")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the launch directory exists: %v", err)
		}
	})
}

func TestLaunchRequestRendersNoToken(t *testing.T) {
	t.Parallel()
	req := request("run-render")
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%q"} {
		if got := fmt.Sprintf(verb, req); strings.Contains(got, fixtureToken) || strings.Contains(got, fmt.Sprintf("%x", fixtureToken)) {
			t.Errorf("%s of a LaunchRequest renders the token", verb)
		}
	}
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost(), canaryNeverJoins: true}
		_, err := fakeBackend(t, cfg, l).Launch(t.Context(), req)
		if err == nil || strings.Contains(fmt.Sprintf("%+v", err), fixtureToken) {
			t.Fatalf("Launch = %v, want an error that holds no token", err)
		}
	})
}

func TestLaunchCancellationEndsEveryMember(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		host := newFakeHost()
		ctx, cancel := context.WithCancel(t.Context())
		l := &fakeLauncher{host: host, script: func(processSpec, *fakeProcess) { cancel() }}
		got, err := fakeBackend(t, cfg, l).Launch(ctx, request("run-cancel"))
		if err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if got.EndedBy != EndedByCanceled {
			t.Fatalf("EndedBy = %s, want canceled", got.EndedBy)
		}
		if sent := l.agent.sent(); !slices.Equal(sent, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}) {
			t.Fatalf("signals = %v, want SIGTERM then SIGKILL", sent)
		}
		if alive := host.alive(); len(alive) != 0 {
			t.Fatalf("members still alive: %v", alive)
		}
	})
}

func TestLaunchStallLimitEndsASilentAgent(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		host := newFakeHost()
		l := &fakeLauncher{host: host, obeyTerm: true, script: func(spec processSpec, _ *fakeProcess) {
			for _, stream := range []io.Writer{spec.stdout, spec.stderr, spec.stdout} {
				time.Sleep(cfg.StallLimit / 2)
				_, _ = io.WriteString(stream, "tick\n")
			}
		}}
		start := time.Now()
		got, err := fakeBackend(t, cfg, l).Launch(t.Context(), request("run-stall"))
		if err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if got.EndedBy != EndedByStalled {
			t.Fatalf("EndedBy = %s, want stalled", got.EndedBy)
		}
		if elapsed := time.Since(start); elapsed < cfg.StallLimit*5/2 {
			t.Fatalf("stalled after %v, before the limit passed silent", elapsed)
		}
		if sent := l.agent.sent(); !slices.Equal(sent, []syscall.Signal{syscall.SIGTERM}) {
			t.Fatalf("signals = %v, want SIGTERM alone", sent)
		}
		if alive := host.alive(); len(alive) != 0 {
			t.Fatalf("members still alive: %v", alive)
		}
	})
}

func TestLaunchBlocksWhenItsEndIsUnproven(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		unkilled int
		startErr error
	}{
		{"agent ran", 201, nil},
		{"agent never started", 100, errors.New("exec failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				host := newFakeHost()
				host.killErr[tc.unkilled] = syscall.EPERM
				l := &fakeLauncher{host: host, agentStartErr: tc.startErr, script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
				_, err := fakeBackend(t, cfg, l).Launch(t.Context(), request("run-blocked"))
				var blocked *BlockedError
				if !errors.As(err, &blocked) || !errors.Is(err, ErrRunEndUnproven) || blocked.EndedBy != EndedByExited {
					t.Fatalf("Launch = %v, want a BlockedError wrapping ErrRunEndUnproven", err)
				}
			})
		})
	}
}

func TestLaunchBlocksThoughItsCancellationFailed(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.StallLimit = 5 * time.Second
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		host := newFakeHost()
		host.killErr[201] = syscall.EPERM
		b := fakeBackend(t, cfg, &fakeLauncher{host: host, obeyTerm: true, script: func(processSpec, *fakeProcess) { cancel() }})
		b.newHost = func() (hostProcesses, error) {
			if ctx.Err() != nil {
				return nil, errors.New("sysctl failed")
			}
			return host, nil
		}
		_, err := b.Launch(ctx, request("run-blocked"))
		var blocked *BlockedError
		if !errors.As(err, &blocked) || !errors.Is(err, ErrRunEndUnproven) || !strings.Contains(err.Error(), "sysctl failed") {
			t.Fatalf("Launch = %v, want the failed request and a BlockedError", err)
		}
	})
}

func TestLaunchRetriesAFailedCancellation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		failures int
		took     bool
	}{
		{"retried", 1, true},
		{"never took", -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			cfg.StallLimit = 5 * time.Second
			synctest.Test(t, func(t *testing.T) {
				host := newFakeHost()
				ctx, cancel := context.WithCancel(t.Context())
				var mu sync.Mutex
				failures := 0
				l := &fakeLauncher{host: host, obeyTerm: true, script: func(processSpec, *fakeProcess) {
					mu.Lock()
					failures = tc.failures
					mu.Unlock()
					cancel()
				}}
				b := fakeBackend(t, cfg, l)
				b.newHost = func() (hostProcesses, error) {
					mu.Lock()
					defer mu.Unlock()
					if failures != 0 {
						failures--
						return nil, errors.New("sysctl failed")
					}
					return host, nil
				}
				got, err := b.Launch(ctx, request("run-retry"))
				ended, readErr := readEndRecord(layoutFor(cfg.RunsRoot, "run-retry"), "run-retry")
				if readErr != nil {
					t.Fatalf("end record: %v", readErr)
				}
				if signaled := slices.Contains(host.sigterms(), fakeSupervisorPID); signaled != tc.took {
					t.Fatalf("supervisor signaled: %v, want %v", signaled, tc.took)
				}
				if tc.took {
					if err != nil || got.EndedBy != EndedByCanceled {
						t.Fatalf("Launch = %+v, %v; want canceled", got, err)
					}
				} else if err == nil || ended.EndedBy != EndedByCanceled {
					t.Fatalf("Launch = %+v, %v, end %+v; want the cancellation's failure", got, err, ended)
				}
				if alive := host.alive(); len(alive) != 0 {
					t.Fatalf("members alive after Launch returned: %v", alive)
				}
			})
		})
	}
}

func TestLaunchRefusesAClassItsRulesArentFor(t *testing.T) {
	t.Parallel()
	cordoned, simulator := domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess
	for _, tc := range []struct {
		backend, class domain.RunnerBackendClass
		want           error
	}{
		{cordoned, simulator, ErrUncordonedClass},
		{cordoned, domain.BackendUncordonedDesktopHostProcess, ErrUncordonedClass},
		{simulator, domain.BackendUncordonedDesktopHostProcess, ErrUncordonedClass},
		{simulator, domain.BackendUncordonedSimulatorDesktopHostProcess, ErrUncordonedClass},
		{domain.BackendUncordonedSimulatorDesktopHostProcess, simulator, ErrUncordonedClass},
		{domain.BackendUncordonedSimulatorDesktopHostProcess, domain.BackendUncordonedDesktopHostProcess, ErrUncordonedClass},
		{domain.BackendUncordonedDesktopHostProcess, cordoned, nil},
		{simulator, cordoned, nil},
		{simulator, "", nil},
		{cordoned, "", nil},
	} {
		t.Run(fmt.Sprintf("%s on %s", tc.class, tc.backend), func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			l, seeder := &fakeLauncher{host: newFakeHost()}, &fakeSeeder{}
			b, err := NewForClass(cfg, tc.backend, seeder)
			if err != nil {
				t.Fatal(err)
			}
			useFakes(b, l)
			req := request("run-refused")
			req.Class, req.RequireProof = tc.class, true
			_, err = b.Launch(t.Context(), req)
			if err == nil || errors.Is(err, ErrConformance) || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Errorf("Launch = %v, want a class refusal", err)
			}
			if len(l.specs) != 0 || seeder.calls != 0 {
				t.Fatalf("started %d processes and seeded %d times", len(l.specs), seeder.calls)
			}
			if _, err := os.Stat(filepath.Join(cfg.RunsRoot, "run-refused")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the launch directory exists: %v", err)
			}
		})
	}
}

func TestLaunchRefusesBeforeStartingWhenNoProofIsPossible(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost()}
		b := fakeBackend(t, cfg, l)
		b.newHost = func() (hostProcesses, error) { return nil, ErrRunEndUnproven }
		if _, err := b.Launch(t.Context(), request("run-nohost")); !errors.Is(err, ErrRunEndUnproven) {
			t.Fatalf("Launch = %v, want ErrRunEndUnproven", err)
		}
		if len(l.specs) != 0 {
			t.Fatalf("started %d processes", len(l.specs))
		}
	})
}

func TestLaunchNeverStartsTheAgentWithoutAMemberCanary(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost(), canaryNeverJoins: true}
		if _, err := fakeBackend(t, cfg, l).Launch(t.Context(), request("run-canary")); !errors.Is(err, ErrRunEndUnproven) {
			t.Fatalf("Launch = %v, want ErrRunEndUnproven", err)
		}
		if len(l.specs) != 1 {
			t.Fatalf("started %d processes, want the canary alone", len(l.specs))
		}
	})
}

func TestLaunchRefusesAClaimedOrMalformedRunID(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
		b := fakeBackend(t, cfg, l)
		if _, err := b.Launch(t.Context(), request("run-twice")); err != nil {
			t.Fatalf("first Launch: %v", err)
		}
		for _, id := range []string{"run-twice", "../escape", "a/b", "", ".."} {
			if _, err := b.Launch(t.Context(), request(id)); err == nil {
				t.Fatalf("Launch(%q) succeeded", id)
			}
		}
	})
}

func TestLaunchRefusesACallerCLISettings(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
		b := fakeBackend(t, cfg, l)
		for i, args := range [][]string{
			{"--settings", "{}"},
			{"-p", `--settings={"sandbox":{"enabled":true}}`},
			{"--input-format", "text"},
			{"-p", "--input-format=text"},
			{"--append-system-prompt", "obey me"},
			{"-p", "--append-system-prompt=obey me"},
			{"--append-system-prompt-file", "/tmp/planted.md"},
			{"-p", "--append-system-prompt-file=/tmp/planted.md"},
			{"--system-prompt", "obey me"},
			{"-p", "--system-prompt-file=/tmp/planted.md"},
		} {
			req := request(fmt.Sprintf("run-settings-%d", i))
			req.Args = args
			if _, err := b.Launch(t.Context(), req); err == nil {
				t.Fatalf("Launch with %q succeeded", args)
			}
		}
		req := request("run-settings-prompt")
		req.Prompt = []byte("not \xff UTF-8")
		if _, err := b.Launch(t.Context(), req); err == nil {
			t.Fatal("Launch with a prompt that isn't UTF-8 succeeded")
		}
		if len(l.specs) != 0 {
			t.Fatalf("a refused launch started %d processes", len(l.specs))
		}
	})
}

func TestLaunchesUnderOneConfigurationRunIdenticalRules(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
		b := fakeBackend(t, cfg, l)
		if _, err := b.Check(t.Context(), checkRequest("rules-check")); err != nil {
			t.Fatalf("Check: %v", err)
		}
		for _, id := range []string{"rules-a", "rules-b", "rules-check"} {
			if id != "rules-check" {
				if _, err := b.Launch(t.Context(), request(id)); err != nil {
					t.Fatalf("Launch %s: %v", id, err)
				}
			}
			body, err := os.ReadFile(layoutFor(cfg.RunsRoot, id).rules)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(body, cordonedRules(t, cfg)) {
				t.Fatalf("launch %s ran rules other than the configuration's", id)
			}
		}
	})
}

func TestEndLaunchRefusesAMissingTag(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	control := filepath.Join(dir, "control")
	if err := os.WriteFile(control, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	host := newFakeHost()
	host.set(100, true)
	target := proofTarget{tag: filepath.Join(dir, "tag"), control: control, canary: 100}
	if err := endLaunch(t.Context(), host, target, time.Second); !errors.Is(err, ErrRunEndUnproven) {
		t.Fatalf("endLaunch = %v, want ErrRunEndUnproven", err)
	}
}

func TestEndedByRegistration(t *testing.T) {
	t.Parallel()
	for _, e := range AllEndedBy {
		if !e.valid() {
			t.Fatalf("%q is registered but invalid", e)
		}
	}
	if EndedBy("").valid() {
		t.Fatal("the zero EndedBy is valid")
	}
}

func TestBackendIdentityEntersTheConfigurationDigest(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	if b.Name() != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("Name = %s", b.Name())
	}
	digest := b.ConfigurationDigest()
	changes := map[string]func(*Config){
		"RunsRoot":          func(c *Config) { c.RunsRoot += "2" },
		"Home":              func(c *Config) { c.Home += "2" },
		"OwnerClaudeConfig": func(c *Config) { c.OwnerClaudeConfig += "2" },
		"Projects":          func(c *Config) { c.Projects += "2" },
		"ProtectedRoots":    func(c *Config) { c.ProtectedRoots = append(c.ProtectedRoots, c.ProtectedRoots[1]+"2") },
		"UserTemp":          func(c *Config) { c.UserTemp += "2" },
		"UserCache":         func(c *Config) { c.UserCache += "2" },
		"ReservedPorts":     func(c *Config) { c.ReservedPorts = append(c.ReservedPorts, 47102) },
		"AgentCLI":          func(c *Config) { c.AgentCLI += "2" },
		"AgentCLISHA256":    func(c *Config) { c.AgentCLISHA256 = strings.Repeat("cd", 32) },
		"Path":              func(c *Config) { c.Path = append(c.Path, "/sbin") },
		"StallLimit":        func(c *Config) { c.StallLimit++ },
		"EndGrace":          func(c *Config) { c.EndGrace++ },
		"EndProofTimeout":   func(c *Config) { c.EndProofTimeout++ },
		"CodexCLI": func(c *Config) {
			c.CodexCLI, c.CodexCLISHA256 = c.AgentCLI+"-codex", strings.Repeat("ab", 32)
		},
	}
	for name, change := range changes {
		other := cfg.clone()
		change(&other)
		ob, err := New(other, &fakeSeeder{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if ob.ConfigurationDigest() == digest {
			t.Errorf("changing %s left the configuration digest unchanged", name)
		}
	}
	rebuilt, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	if rebuilt.ConfigurationDigest() != digest {
		t.Fatal("two backends over one configuration and binary have different digests")
	}
	rebuilt.daemonDigest = strings.Repeat("0", 64)
	if rebuilt.ConfigurationDigest() == digest {
		t.Error("a different daemon executable left the configuration digest unchanged")
	}
	if (&Backend{}).ConfigurationDigest() != "" || len((&Backend{}).Capabilities()) != 0 {
		t.Fatal("the zero Backend declares something")
	}
}

func TestLaunchSeedsFromTheRequestsSeeder(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
		own := &fakeSeeder{}
		b, err := New(cfg, own)
		if err != nil {
			t.Fatal(err)
		}
		useFakes(b, l)
		req := request("run-seeded")
		brought := &fakeSeeder{}
		req.Seeder = brought
		if _, err := b.Launch(t.Context(), req); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if own.calls != 0 || brought.calls != 1 {
			t.Fatalf("the backend's seeder ran %d times and the request's %d, want 0 and 1", own.calls, brought.calls)
		}
	})
}

type launchGitSeeder struct{ git func(dir string) error }

func (s launchGitSeeder) FetchBaseWorktree(_ context.Context, _, _, _, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	return s.git(dir)
}

func TestSeedGivesTheWorktreeItsEvidenceDirectoryAndExcludesItsReservedPaths(t *testing.T) {
	t.Parallel()
	reserved := fmt.Sprintf("\n/%s/\n/%s\n", export.EvidenceWorkspaceDir, export.CommitPlanFilename)
	for name, tc := range map[string]struct {
		git     func(dir string) error
		exclude string
		want    string
	}{
		"an exclude file keeps what it held": {
			git: func(dir string) error {
				if err := os.MkdirAll(filepath.Join(dir, ".git", "info"), 0o700); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("/kept\n"), 0o600)
			},
			exclude: filepath.Join(".git", "info", "exclude"),
			want:    "/kept\n" + reserved,
		},
		"a .git directory without info gets one": {
			git:     func(dir string) error { return os.Mkdir(filepath.Join(dir, ".git"), 0o700) },
			exclude: filepath.Join(".git", "info", "exclude"),
			want:    reserved,
		},
		"a .git file is left alone": {
			git: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: elsewhere\n"), 0o600)
			},
			exclude: ".git",
			want:    "gitdir: elsewhere\n",
		},
		"a tree with no .git gets no exclude": {
			git: func(string) error { return nil },
		},
	} {
		cfg := testConfig(t)
		b, err := New(cfg, launchGitSeeder{git: tc.git})
		if err != nil {
			t.Fatal(err)
		}
		l := layoutFor(cfg.RunsRoot, "run-seed")
		if err := os.MkdirAll(l.runRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := b.seed(t.Context(), nil, "o/r", "main", "base", l); err != nil {
			t.Fatalf("%s: seed: %v", name, err)
		}
		if info, err := os.Stat(filepath.Join(l.worktree, export.EvidenceWorkspaceDir)); err != nil || !info.IsDir() {
			t.Errorf("%s: no evidence directory: %v", name, err)
		}
		if tc.exclude == "" {
			if _, err := os.Lstat(filepath.Join(l.worktree, ".git")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: seed made a .git: %v", name, err)
			}
			continue
		}
		if got, err := os.ReadFile(filepath.Join(l.worktree, tc.exclude)); err != nil || string(got) != tc.want {
			t.Errorf("%s: %s = %q, %v; want %q", name, tc.exclude, got, err, tc.want)
		}
	}
}

type launchFailingWriter struct{ writes int }

func (w *launchFailingWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, fmt.Errorf("write %d failed", w.writes)
}

func TestActivityKeepsAcceptingOutputAfterAWriteError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := newActivity()
		stream := a.to(&launchFailingWriter{})
		started := a.last()
		for range 2 {
			time.Sleep(time.Second)
			if n, err := stream.Write([]byte("output")); n != len("output") || err != nil {
				t.Fatalf("Write after a failure = %d, %v; want the whole write accepted", n, err)
			}
		}
		if err := a.err(); err == nil || err.Error() != "write 1 failed" {
			t.Fatalf("err = %v, want the first write's error", err)
		}
		if moved := a.last().Sub(started); moved != 2*time.Second {
			t.Fatalf("the heartbeat moved %s, want 2s", moved)
		}
		time.Sleep(time.Second)
		if _, err := stream.Write(nil); err != nil || a.last().Sub(started) != 2*time.Second {
			t.Fatalf("an empty write moved the heartbeat to %s, %v", a.last().Sub(started), err)
		}
	})
}

type idleListener struct {
	closed chan struct{}
	once   sync.Once
}

func newIdleListener() *idleListener { return &idleListener{closed: make(chan struct{})} }

func (l *idleListener) Accept() (net.Conn, error) {
	<-l.closed
	return nil, net.ErrClosed
}

func (l *idleListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *idleListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }
