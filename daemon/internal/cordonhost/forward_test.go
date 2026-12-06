package cordonhost

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

// testForwardConfig is a forward to mini.lan:2222 whose files are under
// dir and whose local socket is in a directory short enough for one. Its
// paths hold a space, as an installed daemon's state directory under
// "Application Support" does.
func testForwardConfig(t *testing.T, dir, ssh string) ForwardConfig {
	state := filepath.Join(dir, "App Support")
	return ForwardConfig{
		SSH: ssh, Address: "mini.lan:2222", Account: "agent", HostKeyAlias: "h0123456789abcdef",
		KnownHosts:   filepath.Join(state, "execution-hosts", "h0123456789abcdef", "known_hosts"),
		Identity:     filepath.Join(state, "execution-hosts", "ssh", "id_ed25519"),
		LocalSocket:  filepath.Join(shortDir(t), "h.sock"),
		RemoteSocket: "/Users/agent/Library/Application Support/Freeside/launcher/launcher.sock",
		Home:         filepath.Join(state, "execution-hosts", "h0123456789abcdef"),
	}
}

// TestForwardArgvIsTheFixedSet runs the forward on a fake ssh that
// records its argv and environment, and compares both with the whole
// expected set: no configuration file, no agent, no remote command, and
// strict checking against the pinned key alone.
func TestForwardArgvIsTheFixedSet(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ssh, record := filepath.Join(dir, "ssh"), filepath.Join(dir, "record")
	execfixture.Write(t, ssh, []byte("#!/bin/sh\n{ for a in \"$@\"; do printf 'arg %s\\n' \"$a\"; done; env | sed 's/^/env /'; } > '"+
		record+"'\nexit 3\n"), 0o700)
	cfg := testForwardConfig(t, dir, ssh)
	ctx, cancel := context.WithCancel(context.Background())
	f, err := NewForward(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.start = func(ctx context.Context, program string, args, env []string, stderr io.Writer) (func() error, error) {
		wait, err := startProcess(ctx, program, args, env, stderr)
		if err != nil {
			return nil, err
		}
		// One run is enough; the restart loop is TestForwardBackoff's.
		return func() error { err := wait(); cancel(); return err }, nil
	}
	f.Run(ctx)
	body, err := os.ReadFile(record) //nolint:gosec // G304: the fake ssh's record in the test's directory
	if err != nil {
		t.Fatal(err)
	}
	var argv, env []string
	for line := range strings.Lines(string(body)) {
		line = strings.TrimSuffix(line, "\n")
		if arg, ok := strings.CutPrefix(line, "arg "); ok {
			argv = append(argv, arg)
		} else if v, ok := strings.CutPrefix(line, "env "); ok && !strings.HasPrefix(v, "PWD=") && !strings.HasPrefix(v, "SHLVL=") && !strings.HasPrefix(v, "_=") {
			env = append(env, v)
		}
	}
	want := []string{
		"-F", "none", "-N", "-T",
		"-o", "BatchMode=yes",
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
		"-o", "GSSAPIAuthentication=no",
		"-o", "HostbasedAuthentication=no",
		"-o", "PreferredAuthentications=publickey",
		"-o", "StrictHostKeyChecking=yes",
		"-o", `UserKnownHostsFile="` + cfg.KnownHosts + `"`,
		"-o", "GlobalKnownHostsFile=none",
		"-o", "HostKeyAlias=h0123456789abcdef",
		"-o", "HostKeyAlgorithms=ssh-ed25519",
		"-o", "CheckHostIP=no",
		"-o", "VerifyHostKeyDNS=no",
		"-o", "UpdateHostKeys=no",
		"-o", "IdentitiesOnly=yes",
		"-o", `IdentityFile="` + cfg.Identity + `"`,
		"-o", "IdentityAgent=none",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "PermitLocalCommand=no",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-o", "ProxyCommand=none",
		"-o", "ProxyJump=none",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "StreamLocalBindUnlink=yes",
		"-o", "StreamLocalBindMask=0177",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ConnectTimeout=10",
		"-l", "agent", "-p", "2222",
		"-L", cfg.LocalSocket + ":" + cfg.RemoteSocket,
		"--", "mini.lan",
	}
	if !slices.Equal(argv, want) {
		t.Fatalf("ssh argv =\n%q\nwant\n%q", argv, want)
	}
	// Nothing follows the host: no remote command.
	if i := slices.Index(argv, "--"); i != len(argv)-2 {
		t.Fatalf("ssh argv has %q after --, want the host alone", argv[i+1:])
	}
	slices.Sort(env)
	if wantEnv := []string{"HOME=" + cfg.Home, "PATH=/usr/bin:/bin"}; !slices.Equal(env, wantEnv) {
		t.Fatalf("ssh environment = %q, want %q", env, wantEnv)
	}
}

func TestForwardConfigRefusals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	good := testForwardConfig(t, dir, "/usr/bin/ssh")
	if _, err := ForwardArgs(good); err != nil {
		t.Fatalf("ForwardArgs(good) = %v", err)
	}
	for name, mutate := range map[string]func(*ForwardConfig){
		"a relative socket":         func(c *ForwardConfig) { c.LocalSocket = "h.sock" },
		"a colon in a socket":       func(c *ForwardConfig) { c.RemoteSocket = "/a:b/launcher.sock" },
		"a quote in a path":         func(c *ForwardConfig) { c.KnownHosts = `/a"b/known_hosts` },
		"a percent sign":            func(c *ForwardConfig) { c.Identity = "/a/%h/id" },
		"a dollar sign":             func(c *ForwardConfig) { c.Identity = "/a/${HOME}/id" },
		"a line break":              func(c *ForwardConfig) { c.Identity = "/a/\n/id" },
		"an unclean path":           func(c *ForwardConfig) { c.Identity = "/a/../id" },
		"a long local socket":       func(c *ForwardConfig) { c.LocalSocket = "/" + strings.Repeat("s", maxSocketPath) },
		"an account option":         func(c *ForwardConfig) { c.Account = "-oProxyCommand=x" },
		"an address option":         func(c *ForwardConfig) { c.Address = "-oProxyCommand=x" },
		"a user in the address":     func(c *ForwardConfig) { c.Address = "root@mini.lan" },
		"an alias with a space":     func(c *ForwardConfig) { c.HostKeyAlias = "h 1" },
		"a relative ssh":            func(c *ForwardConfig) { c.SSH = "ssh" },
		"an option in the identity": func(c *ForwardConfig) { c.Identity = `/a/id" -oProxyCommand="x` },
	} {
		cfg := good
		mutate(&cfg)
		if args, err := ForwardArgs(cfg); err == nil {
			t.Errorf("%s: ForwardArgs = %q, want a refusal", name, args)
		}
	}
}

// TestForwardBackoff runs the restart loop on a fake ssh in a synctest
// bubble: each exit restarts it after a backoff that starts at a second
// and doubles to a minute, and a forward that stayed up a minute restarts
// after a second again.
func TestForwardBackoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		f, err := NewForward(testForwardConfig(t, dir, "/usr/bin/ssh"), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		begin := time.Now()
		var starts []time.Duration
		// Runs 1-8 exit at once; run 9 stays up 61 seconds; run 10 exits
		// at once.
		f.start = func(context.Context, string, []string, []string, io.Writer) (func() error, error) {
			starts = append(starts, time.Since(begin))
			n := len(starts)
			if n == 11 {
				cancel()
			}
			return func() error {
				if n == 9 {
					time.Sleep(61 * time.Second)
				}
				return errors.New("exit status 255")
			}, nil
		}
		f.Run(ctx)
		var gaps []time.Duration
		ends := map[int]time.Duration{9: 61 * time.Second}
		for i := 1; i < len(starts); i++ {
			gaps = append(gaps, starts[i]-starts[i-1]-ends[i])
		}
		want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 1, 2}
		for i := range want {
			want[i] *= time.Second
		}
		if !slices.Equal(gaps, want) {
			t.Fatalf("restart waits = %v, want %v", gaps, want)
		}
	})
}

// TestForwardReportsUpOnceItsSocketIsBound shows the forward is up only
// once ssh has bound the local socket, and down again once ssh exits.
func TestForwardReportsUpOnceItsSocketIsBound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := testForwardConfig(t, dir, "/usr/bin/ssh")
	// A socket an earlier forward left must not read as this one's.
	stale, err := net.Listen("unix", cfg.LocalSocket)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = stale.Close()
	var (
		mu     sync.Mutex
		states []bool
	)
	ctx, cancel := context.WithCancel(context.Background())
	f, err := NewForward(cfg, func(up bool) {
		mu.Lock()
		states = append(states, up)
		mu.Unlock()
		if !up {
			cancel()
		}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	f.start = func(context.Context, string, []string, []string, io.Writer) (func() error, error) {
		if bound(cfg.LocalSocket) {
			t.Error("the stale socket was still there when ssh started")
		}
		ln, err := net.Listen("unix", cfg.LocalSocket)
		if err != nil {
			return nil, err
		}
		go func() {
			for !f.Up() {
				time.Sleep(10 * time.Millisecond)
			}
			close(release)
		}()
		return func() error { <-release; return ln.Close() }, nil
	}
	f.Run(ctx)
	if !slices.Equal(states, []bool{true, false}) {
		t.Fatalf("states = %v, want up then down", states)
	}
	if _, err := os.Lstat(cfg.LocalSocket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the local socket outlived Run: %v", err)
	}
}

// relay stands in for a forward: it carries each connection on its own
// socket to target until drop, which closes every carried connection as
// an ssh forward that exits does.
type relay struct {
	ln    net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func newRelay(t *testing.T, target string) (*relay, string) {
	t.Helper()
	socket := filepath.Join(shortDir(t), "f.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	r := &relay{ln: ln}
	t.Cleanup(r.drop)
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("unix", target)
			if err != nil {
				_ = in.Close()
				continue
			}
			r.mu.Lock()
			r.conns = append(r.conns, in, out)
			r.mu.Unlock()
			go func() { _, _ = io.Copy(out, in); _ = out.Close() }()
			go func() { _, _ = io.Copy(in, out); _ = in.Close() }()
		}
	}()
	return r, socket
}

func (r *relay) drop() {
	_ = r.ln.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.conns {
		_ = conn.Close()
	}
}

// TestADroppedForwardLeavesTheLaunchRunning runs a launch through a
// stand-in forward and drops the forward mid-launch: the client's Launch
// returns ErrDetached, so the daemon records no outcome, and the
// launcher's run is not canceled. Once a forward is back, the client asks
// the launcher whether the run started.
func TestADroppedForwardLeavesTheLaunchRunning(t *testing.T) {
	t.Parallel()
	started := make(chan *connection, 1)
	release := make(chan struct{})
	canceled := make(chan bool, 1)
	backend := &fakeServed{digest: digestOf("config")}
	backend.launch = func(ctx context.Context, _ cordon.LaunchRequest) (cordon.LaunchResult, error) {
		conn, _ := ctx.Value(connKey{}).(*connection)
		started <- conn
		select {
		case <-release:
			canceled <- false
			return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
		case <-ctx.Done():
			canceled <- true
			return cordon.LaunchResult{EndedBy: cordon.EndedByCanceled, ExitCode: -1}, nil
		}
	}
	s := serve(t, "build", backend)
	forward, socket := newRelay(t, s.socket)
	c := newTestClient(t, socket, "build", &countingSeeder{}, &collectingRecorder{})
	done := make(chan error, 1)
	go func() {
		_, err := c.Launch(t.Context(), launchRequest(t, "run-dropped"))
		done <- err
	}()
	conn := <-started
	forward.drop()
	if err := <-done; !errors.Is(err, cordon.ErrDetached) {
		t.Fatalf("a Launch whose forward dropped = %v, want ErrDetached", err)
	}
	<-conn.gone
	close(release)
	if <-canceled {
		t.Fatal("a dropped forward canceled the launcher's run")
	}
	// The forward comes back.
	_, socket = newRelay(t, s.socket)
	c2 := newTestClient(t, socket, "build", &countingSeeder{}, &collectingRecorder{})
	if ok, err := c2.Started(t.Context(), "run-dropped"); err != nil || !ok {
		t.Fatalf("Started after the forward came back = %t, %v; want true", ok, err)
	}
}

func TestStartProcessKillsItsWholeGroupWhenCanceled(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "child")
	ctx, cancel := context.WithCancel(t.Context())
	wait, err := startProcess(ctx, "/bin/sh", []string{"-c", `sleep 60 & echo $! > "$1"; wait`, "sh", pidFile},
		[]string{"PATH=/usr/bin:/bin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var child int
	eventually(t, 30*time.Second, "the child's pid", func() bool {
		body, err := os.ReadFile(pidFile) //nolint:gosec // G304: the test's own pid file
		child, _ = strconv.Atoi(strings.TrimSpace(string(body)))
		return err == nil && child > 0
	})
	cancel()
	_ = wait()
	eventually(t, 30*time.Second, "the child's end", func() bool {
		return errors.Is(syscall.Kill(child, 0), syscall.ESRCH)
	})
}
