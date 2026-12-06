package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"flag"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
)

func parseCordonFlags(t *testing.T, args ...string) daemoncompose.CordonBackendConfig {
	t.Helper()
	flags := flag.NewFlagSet("freesided", flag.ContinueOnError)
	config := cordonBackendFlags(flags)
	if err := flags.Parse(args); err != nil {
		t.Fatal(err)
	}
	return config()
}

func TestCordonFlagsUnsetConfigureNone(t *testing.T) {
	t.Parallel()
	got := parseCordonFlags(t)
	if got.AgentCLI != "" {
		t.Errorf("no flags configure a cordon: %+v", got)
	}
	if got.StallLimit != 10*time.Minute || got.EndGrace != 10*time.Second || got.EndProofTimeout != time.Minute {
		t.Errorf("default durations = %v, %v, %v", got.StallLimit, got.EndGrace, got.EndProofTimeout)
	}
}

func TestCordonFlagsConfigureTheBackend(t *testing.T) {
	t.Parallel()
	got := parseCordonFlags(t, "-cordon-agent-cli", "/opt/claude", "-cordon-agent-cli-sha256", "abc",
		"-cordon-projects", "/p", "-cordon-protected-root", "/a", "-cordon-protected-root", "/b",
		"-cordon-stall-limit", "1s")
	if got.AgentCLI != "/opt/claude" || got.AgentCLISHA256 != "abc" || got.Projects != "/p" ||
		!slices.Equal(got.ProtectedRoots, []string{"/a", "/b"}) || got.StallLimit != time.Second {
		t.Errorf("flags configure %+v", got)
	}
}

func TestDoctorCommandReportsTheCordonedClass(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	backend := "sha256:" + strings.Repeat("a", 64)
	cordoned := "sha256:" + strings.Repeat("c", 64)
	if err := runDoctorCommand(t.Context(), []string{
		"-db", dbPath, "-backend-configuration-digest", backend, "-cordon-configuration-digest", "c",
	}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "-cordon-configuration-digest") {
		t.Fatalf("doctor with a malformed cordon digest = %v", err)
	}
	var out bytes.Buffer
	err := runDoctorCommand(t.Context(), []string{
		"-db", dbPath, "-backend-configuration-digest", backend, "-cordon-configuration-digest", cordoned,
	}, &out, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "unhealthy") {
		t.Fatalf("doctor = %v, want an unhealthy report", err)
	}
	var report operations.DoctorReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(report.Findings, func(f operations.DoctorFinding) bool { return f.Code == "cordoned_conformance" })
	if i < 0 || report.Findings[i].Healthy || !strings.Contains(report.Findings[i].Detail, cordoned) {
		t.Fatalf("findings = %+v, want an unhealthy cordoned_conformance naming %s", report.Findings, cordoned)
	}
}

// TestCordonHoldsCommand covers the exit codes the fleet repository acts on:
// only a launcher's whole answer that names no run exits 0.
func TestCordonHoldsCommand(t *testing.T) {
	t.Parallel()
	hello := map[string]any{"kind": "hello", "hello": map[string]any{
		"build":   buildVersion(),
		"account": map[string]any{"name": "agent", "uid": 501},
		"configurations": []map[string]any{{
			"runner_class": domain.BackendCordonedHostProcess, "digest": contentaddr.Sum([]byte("config")),
		}},
	}}
	none := []string{}
	reply := func(complete bool, runs []string) map[string]any {
		return map[string]any{"kind": "reply", "reply": map[string]any{"leftovers": map[string]any{
			"complete": complete, "runs": runs, "marked": none, "running": none,
		}}}
	}
	for _, tc := range []struct {
		name     string
		frames   []map[string]any
		wantCode int
		wantOut  string
		wantErr  string
	}{
		{"no launch", []map[string]any{hello, reply(true, none)}, 0, "holds no launch\n", ""},
		{"two runs", []map[string]any{hello, reply(true, []string{"run-1", "run-2"})}, 1, "holds run-1\nholds run-2\n", ""},
		{"not all read", []map[string]any{hello, reply(false, none)}, 2, "", "can't tell"},
		{
			"another build",
			[]map[string]any{{"kind": "hello", "hello": map[string]any{"build": "another"}}},
			2, "", "can't tell",
		},
		{"no answer", nil, 2, "", "can't tell"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := runCordonHolds(t.Context(), []string{"-socket", framesSocket(t, tc.frames)}, &stdout, &stderr)
			if code != tc.wantCode || stdout.String() != tc.wantOut || !strings.Contains(stderr.String(), tc.wantErr) {
				t.Fatalf("cordon holds = %d, %q, %q; want %d, %q, %q",
					code, stdout.String(), stderr.String(), tc.wantCode, tc.wantOut, tc.wantErr)
			}
		})
	}
	for _, args := range [][]string{nil, {"-socket", "/tmp/l.sock", "more"}, {"-unknown"}} {
		if code := runCordonHolds(t.Context(), args, io.Discard, io.Discard); code != 2 {
			t.Errorf("cordon holds %v = %d, want 2", args, code)
		}
	}
}

// framesSocket is a launcher's socket that answers each frame it reads with
// the next of frames, and closes once they run out.
func framesSocket(t *testing.T, frames []map[string]any) string {
	t.Helper()
	// Short, since a Unix socket's path is limited to 104 bytes.
	dir, err := os.MkdirTemp("", "ch")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "l.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for _, f := range frames {
			var size [4]byte
			if _, err := io.ReadFull(conn, size[:]); err != nil {
				return
			}
			if _, err := io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint32(size[:]))); err != nil {
				return
			}
			body, err := json.Marshal(f)
			if err != nil {
				panic(err)
			}
			_, _ = conn.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), body...)) //nolint:gosec // G115: a small fixture
		}
	}()
	return socket
}

func TestCordonServeRequiresControlRootSocketAndPlist(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	all := map[string]string{
		"-control-root": dir, "-socket": filepath.Join(dir, "l.sock"), "-launch-agent-plist": filepath.Join(dir, "agent.plist"),
	}
	for missing := range all {
		var args []string
		for name, value := range all {
			if name != missing {
				args = append(args, name, value)
			}
		}
		if code := runCordonServe(args); code != 2 {
			t.Errorf("cordon serve without %s = %d, want 2", missing, code)
		}
	}
}

func TestListenCordonSocketReplacesOnlyASocket(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "cs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	socket := filepath.Join(dir, "l.sock")
	earlier, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	earlier.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = earlier.Close()
	ln, err := listenCordonSocket(socket)
	if err != nil {
		t.Fatalf("listen over an earlier launcher's socket: %v", err)
	}
	_ = ln.Close()

	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ln, err := listenCordonSocket(file); err == nil {
		_ = ln.Close()
		t.Fatal("listenCordonSocket replaced a regular file")
	}
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() || info.Size() != int64(len("kept")) {
		t.Fatalf("the regular file = %v, %v; want it untouched", info, err)
	}
}

func TestServedClassesServesEveryClassCordonedFirst(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	cfg := cordon.Config{
		RunsRoot:          filepath.Join(root, "daemon", "cordon"),
		Home:              home,
		OwnerClaudeConfig: filepath.Join(home, ".config", "claude"),
		Projects:          filepath.Join(home, "Code"),
		ProtectedRoots:    []string{filepath.Join(root, "daemon")},
		UserTemp:          filepath.Join(root, "user", "T"),
		UserCache:         filepath.Join(root, "user", "C"),
		AgentCLI:          filepath.Join(root, "bin", "agent"),
		AgentCLISHA256:    strings.Repeat("ab", 32),
		Path:              []string{"/usr/bin", "/bin"},
		StallLimit:        time.Minute,
		EndGrace:          time.Second,
		EndProofTimeout:   10 * time.Second,
	}
	classes, err := servedClasses(cfg, cordon.Launcher{
		Socket: filepath.Join(root, "l.sock"), Binary: filepath.Join(root, "bin", "freesided"), Plist: filepath.Join(root, "agent.plist"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []domain.RunnerBackendClass
	for _, class := range classes {
		got = append(got, class.Backend.Class())
	}
	want := []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
		domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("served classes = %v, want every class, the cordoned one first: %v", got, want)
	}
}
