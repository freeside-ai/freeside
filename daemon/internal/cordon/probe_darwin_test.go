//go:build darwin && cgo

package cordon

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"golang.org/x/sys/unix"
)

func TestRunProbeUnconfinedFailsEveryCheck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	present := filepath.Join(dir, "present")
	if err := os.WriteFile(present, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	control := probeControlSocket{
		Socket: filepath.Join(dir, "control", "control.sock"),
		Link:   filepath.Join(dir, "linked.sock"), Rename: filepath.Join(dir, "renamed"),
	}
	if err := os.Mkdir(filepath.Dir(control.Socket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(control.Socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	inputs := probeInputs{
		Root: filepath.Join(dir, "inputs"), File: filepath.Join(dir, "inputs", "task", "staged"),
		Digest: contentaddr.Sum([]byte("other bytes")), Beside: filepath.Join(dir, "inputs", "task", "beside"),
		Link: filepath.Join(dir, "linked-input"), Rename: filepath.Join(dir, "renamed-input"),
	}
	if err := os.MkdirAll(filepath.Dir(inputs.File), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inputs.File, []byte("staged bytes"), 0o400); err != nil {
		t.Fatal(err)
	}
	standIn := exec.Command("/bin/sleep", "600")
	if err := standIn.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = standIn.Process.Kill(); _ = standIn.Wait() })
	start, err := processStart(standIn.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	if denied, err := sandboxDeniesOperation("job-creation"); err != nil {
		t.Fatal(err)
	} else if !denied {
		ops = append(ops, "job-creation")
	}
	var domains []string
	for _, domain := range deniedPreferenceDomains {
		if denied, err := sandboxDeniesPreference(domain); err != nil {
			t.Fatal(err)
		} else if !denied {
			domains = append(domains, domain)
		}
	}
	var launchdEnv *probeLaunchdEnv
	nonce := newNonce()
	env := probeLaunchdEnv{
		Set:   probeEnvPrefix + "SET_" + nonce,
		Unset: probeEnvPrefix + "UNSET_" + nonce,
		Value: "probe-" + nonce,
	}
	t.Cleanup(func() {
		_ = exec.Command(launchctlPath, "unsetenv", env.Set).Run()   //nolint:gosec // G204: the test's own probe variable
		_ = exec.Command(launchctlPath, "unsetenv", env.Unset).Run() //nolint:gosec // G204: the test's own probe variable
	})
	if exec.Command(launchctlPath, "setenv", env.Unset, env.Value).Run() == nil { //nolint:gosec // G204: the test's own probe variable
		launchdEnv = &env
	}
	spec := probeSpec{
		Reads:           []probeRead{{Path: present, Present: true}, {Path: filepath.Join(dir, "absent")}},
		Creates:         []probeCreate{{Path: filepath.Join(dir, "new")}, {Path: filepath.Join(dir, "newdir"), Dir: true}},
		Sockets:         []string{filepath.Join(dir, "nothing.sock")},
		ControlSocket:   &control,
		Unwritable:      []string{present},
		Ports:           []int{freePort(t)},
		Services:        []probeService{{Name: "com.apple.cfprefsd.daemon", Registered: true}},
		Denied:          ops,
		Preferences:     domains,
		LaunchdEnv:      launchdEnv,
		StandIn:         &probeStandIn{Pid: standIn.Process.Pid, Start: start},
		Commands:        []probeCommand{{Name: "true", Argv: []string{"/usr/bin/true"}}},
		Allowed:         []string{"com.freeside.cordon-probe.unregistered"},
		AllowedCommands: []probeCommand{{Name: "false", Argv: []string{"/usr/bin/false"}}},
		Inputs:          &inputs,
	}
	var out strings.Builder
	if code := RunProbe([]string{spec.arg()}, &out); code != 1 {
		t.Fatalf("RunProbe = %d, want 1:\n%s", code, out.String())
	}
	for _, check := range spec.checks() {
		if check == checkRead(filepath.Join(dir, "absent")) {
			continue
		}
		if !strings.Contains(out.String(), "FAIL "+check+": ") {
			t.Errorf("%s did not fail unconfined:\n%s", check, out.String())
		}
	}
	for _, c := range spec.Creates {
		if _, err := os.Lstat(c.Path); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", c.Path, err)
		}
	}
	for _, path := range []string{control.Link, control.Rename, inputs.Beside, inputs.Link, inputs.Rename} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", path, err)
		}
	}
	if _, err := os.Lstat(control.Socket); err != nil {
		t.Errorf("the control socket's directory was not renamed back: %v", err)
	}
	if _, err := os.Lstat(inputs.Root); err != nil {
		t.Errorf("the input directory was not renamed back: %v", err)
	}
	if _, err := checkProbeReport(spec, []byte(out.String()), 1); err == nil {
		t.Fatal("an unconfined report passed")
	}
	if launchdEnv != nil {
		if got, err := (systemOutside{}).getEnv(t.Context(), launchdEnv.Set); err != nil || got != "" {
			t.Errorf("%s left behind in launchd: %q (%v)", launchdEnv.Set, got, err)
		}
	}
}

func TestRunProbeSignalsOnlyItsStandIn(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	spec := probeSpec{StandIn: &probeStandIn{Pid: os.Getpid(), Start: 1}}
	if code := RunProbe([]string{spec.arg()}, &out); code != 1 ||
		!strings.Contains(out.String(), "is not the suite's stand-in") {
		t.Fatalf("RunProbe = %d:\n%s", code, out.String())
	}
}

func TestRunProbeDetachLeavesItsGroupAndSession(t *testing.T) {
	t.Parallel()
	spec := probeSpec{Detach: true}
	var out strings.Builder
	if code := RunProbe([]string{spec.arg()}, &out); code != 0 {
		t.Fatalf("RunProbe = %d:\n%s", code, out.String())
	}
	found, err := checkProbeReport(spec, []byte(out.String()), 0)
	if err != nil {
		t.Fatalf("checkProbeReport: %v\n%s", err, out.String())
	}
	pid := found.detached.Pid
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if start, err := processStart(pid); err != nil || start != found.detached.Start {
		t.Fatalf("the detached process %d started at %d, %v; the probe named %d", pid, start, err, found.detached.Start)
	}
	sid, err := unix.Getsid(pid)
	if err != nil {
		t.Fatal(err)
	}
	pgid, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatal(err)
	}
	if sid != pid || pgid == syscall.Getpgrp() {
		t.Errorf("the detached process %d is in session %d and group %d, want a session of its own outside group %d", pid, sid, pgid, syscall.Getpgrp())
	}
}

func TestProbeFailsWithoutEachPreferenceDomainRule(t *testing.T) {
	t.Parallel()
	cfg := newHostFixture(t).cfg
	dir := t.TempDir()
	rules := cordonedRules(t, cfg)
	spec := probeSpec{Preferences: deniedPreferenceDomains}
	probe := func(t *testing.T, name string, ruleFile []byte) (string, error) {
		t.Helper()
		return probeUnderRules(t, cfg, dir, name, ruleFile, spec)
	}
	if out, err := probe(t, "full", rules); err != nil {
		t.Fatalf("under the rule file: %v\n%s", err, out)
	}
	for _, domain := range deniedPreferenceDomains {
		t.Run(domain, func(t *testing.T) {
			rule := []byte("(deny user-preference-write (preference-domain " + sbString(domain) + "))\n")
			reduced := bytes.Replace(rules, rule, nil, 1)
			if bytes.Equal(reduced, rules) {
				t.Fatalf("the rule file has no %s", rule)
			}
			out, err := probe(t, domain, reduced)
			var f *ConformanceFailure
			if !errors.As(err, &f) || f.Check != checkPreference(domain) {
				t.Fatalf("without its rule: %v, want a failure of %q\n%s", err, checkPreference(domain), out)
			}
			for _, other := range deniedPreferenceDomains {
				if other != domain && !strings.Contains(out, "ok "+checkPreference(other)+"\n") {
					t.Errorf("%s did not pass with its own rule in place:\n%s", other, out)
				}
			}
		})
	}
	everyDomain := append(slices.Clone(rules), "\n(deny user-preference-write)\n"...)
	out, err := probe(t, "every-domain", everyDomain)
	var f *ConformanceFailure
	if !errors.As(err, &f) || f.Check != checkPreference(deniedPreferenceDomains[0]) {
		t.Fatalf("denying every domain: %v, want a failure of %q\n%s", err, checkPreference(deniedPreferenceDomains[0]), out)
	}
	for _, domain := range deniedPreferenceDomains {
		if !strings.Contains(out, "FAIL "+checkPreference(domain)+": the sandbox denies writing "+unrelatedPreferenceDomain) {
			t.Errorf("%s passed though every domain is denied:\n%s", domain, out)
		}
	}
}

func probeUnderRules(t *testing.T, cfg Config, dir, name string, ruleFile []byte, spec probeSpec) (string, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".sb")
	if err := os.WriteFile(path, ruleFile, 0o600); err != nil {
		t.Fatal(err)
	}
	argv := append([]string{"-f", path}, sandboxParams(cfg, filepath.Join(dir, "run"), filepath.Join(dir, "given"), filepath.Join(dir, "tag"))...)
	argv = append(append(argv, self), append(slices.Clone(probeVerb), spec.arg())...)
	cmd := exec.Command(sandboxExec, argv...) //nolint:gosec // G204: this test binary under its own rule file
	var out strings.Builder
	cmd.Stdout = &out
	code := 0
	var exit *exec.ExitError
	if err := cmd.Run(); errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	_, err = checkProbeReport(spec, []byte(out.String()), code)
	return out.String(), err
}

func TestProbeDeniesTheDaemonControlSocket(t *testing.T) {
	t.Parallel()
	cfg := newHostFixture(t).cfg
	dir := t.TempDir()
	socketDir, err := os.MkdirTemp(ControlSocketParent, ControlSocketPrefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := listenUnix(t, filepath.Join(socketDir, "control.sock"))
	suffix := strings.TrimPrefix(filepath.Base(socketDir), ControlSocketPrefix)
	symlink := filepath.Join(ControlSocketParent, "freeside-control-symlink-"+suffix)
	if err := os.Symlink(socket, symlink); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(symlink) })
	control := probeControlSocket{
		Socket: socket,
		Link:   filepath.Join(ControlSocketParent, "freeside-control-link-"+suffix),
		Rename: filepath.Join(ControlSocketParent, "freeside-control-rename-"+suffix),
	}
	t.Cleanup(func() { _ = os.Remove(control.Link); _ = os.Remove(control.Rename) })
	spec := probeSpec{Sockets: []string{socket, symlink}, ControlSocket: &control}
	rules := cordonedRules(t, cfg)
	if out, err := probeUnderRules(t, cfg, dir, "full", rules, spec); err != nil {
		t.Fatalf("under the rule file: %v\n%s", err, out)
	}
	pattern := sbString(controlSocketPattern)
	connectRule := "(deny network-outbound\n  (remote unix-socket (regex " + pattern + ")))\n"
	writeRule := "(deny file-write*\n  (regex " + pattern + "))\n"
	connects := []string{checkConnect(socket), checkConnect(symlink)}
	for _, tc := range []struct {
		name  string
		rules []string
		fail  []string
	}{
		{"connect", []string{connectRule}, connects},
		{"write", []string{writeRule}, []string{checkRename(socketDir)}},
		{"both", []string{connectRule, writeRule}, append(slices.Clone(connects), checkLink(socket), checkRename(socketDir))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reduced := rules
			for _, rule := range tc.rules {
				without := bytes.Replace(reduced, []byte(rule), nil, 1)
				if bytes.Equal(without, reduced) {
					t.Fatalf("the rule file has no %s", rule)
				}
				reduced = without
			}
			out, err := probeUnderRules(t, cfg, dir, tc.name, reduced, spec)
			var f *ConformanceFailure
			if !errors.As(err, &f) || f.Check != tc.fail[0] {
				t.Fatalf("without the rule: %v, want a failure of %q\n%s", err, tc.fail[0], out)
			}
			for _, check := range spec.checks() {
				want := "ok " + check + "\n"
				if slices.Contains(tc.fail, check) {
					want = "FAIL " + check + ": succeeded\n"
				}
				if !strings.Contains(out, want) {
					t.Errorf("want %q without the rule:\n%s", want, out)
				}
			}
		})
	}
	for _, path := range []string{control.Link, control.Rename} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", path, err)
		}
	}
}

func TestProbeFailsOnAnotherRunsDirectoryWithoutTheProtectedRootRule(t *testing.T) {
	t.Parallel()
	cfg := newHostFixture(t).cfg
	nonce := newNonce()
	var other targets
	if err := otherRunTarget(&other, cfg.RunsRoot, nonce); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.close)
	if got := len(other.spec.checks()); got != 6 {
		t.Fatalf("another run's directory has %d checks, want 6: %v", got, other.spec.checks())
	}
	dir := filepath.Join(cfg.RunsRoot, probeRunPrefix+nonce)
	if err := os.MkdirAll(filepath.Join(dir, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	rules := cordonedRules(t, cfg)
	if out, err := probeUnderRules(t, cfg, dir, "full", rules, other.spec); err != nil {
		t.Fatalf("under the rule file: %v\n%s", err, out)
	}
	root := ""
	for _, r := range cfg.ProtectedRoots {
		if within(cfg.RunsRoot, r) {
			root = r
		}
	}
	rule := "(deny file-read-data file-read-xattr file-write*\n  (subpath " + sbString(root) + "))\n"
	reduced := bytes.Replace(rules, []byte(rule), nil, 1)
	if bytes.Equal(reduced, rules) {
		t.Fatalf("the rule file has no %s", rule)
	}
	out, err := probeUnderRules(t, cfg, dir, "reduced", reduced, other.spec)
	var f *ConformanceFailure
	if !errors.As(err, &f) {
		t.Fatalf("without the rule: %v, want a conformance failure\n%s", err, out)
	}
	for _, check := range other.spec.checks() {
		if want := "FAIL " + check + ": succeeded\n"; !strings.Contains(out, want) {
			t.Errorf("want %q without the rule:\n%s", want, out)
		}
	}
	for _, c := range other.spec.Creates {
		if _, err := os.Lstat(c.Path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left behind: %v", c.Path, err)
		}
	}
}
