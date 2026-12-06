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

	"golang.org/x/sys/unix"
)

// TestRunProbeUnconfinedFailsEveryCheck shows the probe can't pass outside
// a launch: every check fails there, so a pass is the rules' doing. A
// refusal for any reason but the sandbox's fails too.
func TestRunProbeUnconfinedFailsEveryCheck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	present := filepath.Join(dir, "present")
	if err := os.WriteFile(present, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A file stands in for the control socket: linking and renaming don't
	// care what it is.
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
	standIn := exec.Command("/bin/sleep", "600")
	if err := standIn.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = standIn.Process.Kill(); _ = standIn.Wait() })
	start, err := processStart(standIn.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	// check.sh runs the tests under a sandbox of its own, which may deny
	// this process an operation already.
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
	spec := probeSpec{
		Reads:         []probeRead{{Path: present, Present: true}, {Path: filepath.Join(dir, "absent")}},
		Creates:       []probeCreate{{Path: filepath.Join(dir, "new")}, {Path: filepath.Join(dir, "newdir"), Dir: true}},
		Sockets:       []string{filepath.Join(dir, "nothing.sock")},
		ControlSocket: &control,
		Unwritable:    []string{present},
		Ports:         []int{freePort(t)},
		Services:      []probeService{{Name: "com.apple.cfprefsd.daemon", Registered: true}},
		Denied:        ops,
		Preferences:   domains,
		StandIn:       &probeStandIn{Pid: standIn.Process.Pid, Start: start},
		Commands:      []probeCommand{{Name: "true", Argv: []string{"/usr/bin/true"}}},
		// What a class is allowed fails when it doesn't work.
		Allowed:         []string{"com.freeside.cordon-probe.unregistered"},
		AllowedCommands: []probeCommand{{Name: "false", Argv: []string{"/usr/bin/false"}}},
	}
	var out strings.Builder
	if code := RunProbe([]string{spec.arg()}, &out); code != 1 {
		t.Fatalf("RunProbe = %d, want 1:\n%s", code, out.String())
	}
	for _, check := range spec.checks() {
		if check == checkRead(filepath.Join(dir, "absent")) {
			// Nothing to read anywhere, which passes; the suite's control
			// is what found it absent.
			continue
		}
		if !strings.Contains(out.String(), "FAIL "+check+": ") {
			t.Errorf("%s did not fail unconfined:\n%s", check, out.String())
		}
	}
	// The exclusive creates removed what they made.
	for _, c := range spec.Creates {
		if _, err := os.Lstat(c.Path); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", c.Path, err)
		}
	}
	// The link and the rename were undone.
	for _, path := range []string{control.Link, control.Rename} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", path, err)
		}
	}
	if _, err := os.Lstat(control.Socket); err != nil {
		t.Errorf("the control socket's directory was not renamed back: %v", err)
	}
	if _, err := checkProbeReport(spec, []byte(out.String()), 1); err == nil {
		t.Fatal("an unconfined report passed")
	}
}

// TestRunProbeSignalsOnlyItsStandIn shows a pid whose start time no longer
// matches is never signaled.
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

// TestProbeFailsWithoutEachPreferenceDomainRule runs the probe under the
// rendered rule file, and under it with each domain's rule removed in
// turn, and shows each domain's check passes only while its own rule
// stands. Under a rule file that denies every domain, the unrelated
// domain's answer fails the checks, since that answer doesn't name a
// domain. The probe only asks the sandbox, so nothing writes a preference.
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

// probeUnderRules runs the probe for spec in a launch of this test binary
// under ruleFile, written to dir as name.sb, and returns its report and the
// report checker's verdict on it.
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
	argv := append([]string{"-f", path}, sandboxParams(cfg, filepath.Join(dir, "run"), filepath.Join(dir, "tag"))...)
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

// TestProbeDeniesTheDaemonControlSocket serves a socket where the daemon
// serves its control socket and shows a launch under the rule file can't
// connect to it, by its own path or through a symlink to it, can't link it,
// and can't rename its directory (#3832). With the rule file's connect
// denial removed the connects fail their checks, and with its write denial
// removed the rename does. The link fails only with both removed: the
// sandbox refuses a hard link whose new name it treats differently from the
// old, so either denial refuses it.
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
	// Beside the directory, outside the prefix: a launch may connect and
	// write there.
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
	// The probe undid what it was let do.
	for _, path := range []string{control.Link, control.Rename} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", path, err)
		}
	}
}
