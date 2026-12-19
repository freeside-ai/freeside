package cordonhost

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func TestVerifyClaudePinReadsOnlyMatchingInstalledEvidence(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	control, source := filepath.Join(root, "control"), filepath.Join(root, "vendor")
	if err := cordon.PrepareLauncherRoot(control); err != nil {
		t.Fatal(err)
	}
	body := []byte("#!/bin/sh\necho approved\n")
	execfixture.Write(t, source, body, 0o700)
	digest := contentaddr.Hex(contentaddr.Sum(body))
	args := []string{
		"-control-root", control, "-launch-agent-plist", goodInstall.Plist,
		"-cordon-projects", root, "-cordon-agent-cli", source, "-cordon-agent-cli-sha256", digest,
	}
	options, err := parseLauncherOptions("serve", append(slices.Clone(args), "-socket", "/unused"), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	install := func(Install) error { return nil }
	cfg, err := options.installedConfig(install)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.RetainLauncherClaude(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	account, err := launcherAccount()
	if err != nil {
		t.Fatal(err)
	}
	const class = domain.BackendUncordonedSimulatorHostProcess
	b, err := cordon.NewForClass(cfg, class, NoForgeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	hello := helloBody{
		LauncherBuild: "build", Launcher: "instance", Account: &account,
		Configurations: []configurationBody{
			{RunnerClass: domain.BackendCordonedHostProcess, Digest: domain.Digest(contentaddr.Sum([]byte("desktop approvals")))},
			{RunnerClass: class, Digest: b.ConfigurationDigest()},
		},
	}
	type file struct {
		mode     fs.FileMode
		modified time.Time
		bytes    string
	}
	snapshot := func() map[string]file {
		t.Helper()
		files := make(map[string]file)
		tree := os.DirFS(root)
		err := fs.WalkDir(tree, ".", func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			var data []byte
			if info.Mode().IsRegular() {
				data, err = fs.ReadFile(tree, path)
			}
			files[path] = file{info.Mode(), info.ModTime(), string(data)}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	run := func(name string, reply *helloBody, success bool, extra ...string) {
		t.Helper()
		socket := filepath.Join(root, "absent", "l.sock")
		if reply != nil {
			socket = framesSocket(t, []map[string]any{{"kind": "hello", "hello": reply}})
			if err := os.Chmod(socket, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		before := snapshot()
		var out, diagnostic bytes.Buffer
		input := append(slices.Clone(args), "-socket", socket)
		code := runVerifyClaudePin(t.Context(), append(input, extra...), "build", &out, &diagnostic, install)
		if !maps.Equal(before, snapshot()) {
			t.Fatalf("%s changed the installation", name)
		}
		if !success {
			if code == 0 || out.Len() != 0 || diagnostic.Len() == 0 {
				t.Fatalf("%s: got %d, %q, %q", name, code, out.String(), diagnostic.String())
			}
			return
		}
		var got claudePinEvidence
		want := claudePinEvidence{1, "build", source, digest, cfg.AgentCLI}
		if code != 0 || json.Unmarshal(out.Bytes(), &got) != nil || got != want {
			t.Fatalf("%s: got %d, %q, %q", name, code, out.String(), diagnostic.String())
		}
	}
	run("healthy without vendor", &hello, true)
	run("unavailable", nil, false)
	run("changed source", &hello, false, "-cordon-agent-cli", source+"-other")
	run("changed timeout", &hello, false, "-cordon-end-grace", "1s")
	run("remote Codex", &hello, false, "-cordon-codex-cli", source)
	stale := hello
	stale.LauncherBuild = "older"
	run("old build", &stale, false)
	stale = hello
	stale.Account = &Account{Name: account.Name, UID: account.UID + 1}
	run("wrong account", &stale, false)
	stale = hello
	stale.Configurations = hello.Configurations[:1]
	run("missing class", &stale, false)
	stale.Account = nil
	run("malformed", &stale, false)
	execfixture.Write(t, source, body, 0o700)
	if err := os.Chmod(cfg.AgentCLI, 0o400); err != nil {
		t.Fatal(err)
	}
	run("wrong mode", &hello, false)
	if err := os.Remove(cfg.AgentCLI); err != nil {
		t.Fatal(err)
	}
	run("repairable", &hello, false)
	install = func(Install) error { return errors.New("unsafe plist") }
	if err := cfg.RetainLauncherClaude(); err != nil {
		t.Fatal(err)
	}
	run("unsafe install", &hello, false)
}

func TestLauncherKeepsApprovedClaudeAcrossRestart(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(root, "control")
	pin := cordon.BackendFlags(flag.NewFlagSet("test", flag.ContinueOnError))()
	pin.Projects = filepath.Join(root, "projects")
	if err := os.Mkdir(pin.Projects, 0o700); err != nil {
		t.Fatal(err)
	}
	body := []byte("#!/bin/sh\necho approved\n")
	pin.AgentCLI = filepath.Join(root, "vendor")
	pin.AgentCLISHA256 = contentaddr.Hex(contentaddr.Sum(body))
	execfixture.Write(t, pin.AgentCLI, body, 0o700)
	start := func() (string, []domain.Digest) {
		t.Helper()
		if err := cordon.PrepareLauncherRoot(control); err != nil {
			t.Fatal(err)
		}
		opts := launcherOptions{controlRoot: control, backend: pin}
		cfg, err := opts.installedConfig(func(Install) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.RetainLauncherClaude(); err != nil {
			t.Fatal(err)
		}
		classes, err := servedClasses(cfg, cordon.Launcher{
			Socket: filepath.Join(control, "l.sock"), Binary: filepath.Join(root, "freesided"), Plist: filepath.Join(root, "agent.plist"),
		})
		if err != nil {
			t.Fatal(err)
		}
		var digests []domain.Digest
		for _, class := range classes {
			digests = append(digests, class.Backend.ConfigurationDigest())
		}
		return cfg.AgentCLI, digests
	}
	first, before := start()
	if err := os.Remove(pin.AgentCLI); err != nil {
		t.Fatal(err)
	}
	second, after := start()
	want := filepath.Join(control, "cordon-tools", pin.AgentCLISHA256, "claude")
	if first != want || second != want || !slices.Equal(before, after) {
		t.Fatalf("launcher changed pin across restart: %s %v -> %s %v, want %s", first, before, second, after, want)
	}
}
