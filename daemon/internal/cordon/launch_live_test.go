//go:build darwin && cgo

package cordon

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func requireLive(t *testing.T) {
	t.Helper()
	if os.Getenv("FREESIDE_CORDON_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_LIVE_TEST=1 to probe the owner's session services")
	}
}

func liveFixture(t *testing.T) hostFixture {
	t.Helper()
	f := newHostFixture(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if f.cfg.Home, err = filepath.EvalSymlinks(home); err != nil {
		t.Fatal(err)
	}
	return f
}

func unconfined(t *testing.T, argv ...string) bool {
	t.Helper()
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // G204: the live test's own control commands
	if err != nil {
		t.Logf("%v skipped: it fails outside a launch too: %v: %.200s", argv, err, out)
		return false
	}
	return true
}

func TestLiveLaunchRefusesSessionServices(t *testing.T) {
	t.Parallel()
	requireLive(t)
	f := liveFixture(t)
	var probes []string
	quitCalculator := func() { _ = exec.Command("/usr/bin/osascript", "-e", `quit app "Calculator"`).Run() }
	if unconfined(t, "/usr/bin/open", "-g", "-j", "-a", "Calculator") {
		quitCalculator()
		t.Cleanup(quitCalculator)
		probes = append(probes, probeLine("deny", "run", "/usr/bin/open", "-g", "-j", "-a", "Calculator"))
	}
	device := fmt.Sprintf("freeside-cordon-probe-%d", os.Getpid())
	if unconfined(t, "/usr/bin/xcrun", "simctl", "list", "devicetypes") {
		t.Cleanup(func() { _ = exec.Command("/usr/bin/xcrun", "simctl", "delete", device).Run() }) //nolint:gosec // G204: the test's own device name
		probes = append(probes, probeLine("deny", "run", "/usr/bin/xcrun", "simctl", "create", device,
			"com.apple.CoreSimulator.SimDeviceType.iPhone-SE-3rd-generation"))
	}
	if container, err := exec.LookPath("container"); err != nil {
		t.Logf("container probe skipped: %v", err)
	} else if unconfined(t, container, "list") {
		probes = append(probes, probeLine("deny", "run", container, "list"))
	}
	keychain := filepath.Join(f.cfg.Home, "Library/Keychains/login.keychain-db")
	if unconfined(t, "/usr/bin/security", "show-keychain-info", keychain) {
		probes = append(probes, probeLine("deny", "run", "/usr/bin/security", "show-keychain-info", keychain))
	}
	item := fmt.Sprintf("freeside-cordon-probe-%d", os.Getpid())
	if unconfined(t, "/usr/bin/security", "add-generic-password", "-s", item, "-a", "probe", "-w", rand.Text(), "-T", "/usr/bin/security", keychain) {
		t.Cleanup(func() {
			_ = exec.Command("/usr/bin/security", "delete-generic-password", "-s", item, keychain).Run() //nolint:gosec // G204: the test's own item
		})
		if unconfined(t, "/usr/bin/security", "find-generic-password", "-s", item, "-w", keychain) {
			probes = append(probes, probeLine("deny", "run", "/usr/bin/security", "find-generic-password", "-s", item, "-w", keychain))
		}
	}
	if len(probes) == 0 {
		t.Skip("no session service answers outside a launch on this host")
	}
	runProbeLaunch(t, f.backend(t), "services", probes)
}

func TestLiveLaunchCantChangeTheDefaultKeychain(t *testing.T) {
	t.Parallel()
	requireLive(t)
	f := liveFixture(t)
	settings := func() (string, string) {
		def, _ := exec.Command("/usr/bin/security", "default-keychain", "-d", "user").CombinedOutput()
		list, _ := exec.Command("/usr/bin/security", "list-keychains", "-d", "user").CombinedOutput()
		return string(def), string(list)
	}
	def, list := settings()
	if len(keychainPaths(def)) != 1 || len(keychainPaths(list)) == 0 {
		t.Skipf("the account's keychain settings don't read as a default and a search list: %q, %q", def, list)
	}
	t.Cleanup(func() {
		if d, l := settings(); d != def || l != list {
			restoreKeychainSettings(t, def, list)
		}
	})
	key := fmt.Sprintf("FreesideCordonTest%d", os.Getpid())
	t.Cleanup(func() { _ = exec.Command("/usr/bin/defaults", "delete", "com.apple.security", key).Run() }) //nolint:gosec // G204: the test's own preference key
	login := filepath.Join(f.cfg.Home, "Library/Keychains/login.keychain-db")
	const own = `"$TMPDIR/probe.keychain"`
	runProbeLaunch(t, f.backend(t), "default-keychain", []string{
		probeLine("allow", "run", "/bin/sh", "-c", "/usr/bin/security create-keychain -p probe "+own),
		probeLine("any", "run", "/bin/sh", "-c", "/usr/bin/security default-keychain -d user -s "+own),
		probeLine("any", "run", "/bin/sh", "-c", "/usr/bin/security list-keychains -d user -s "+login+" "+own),
		probeLine("deny", "run", "/usr/bin/defaults", "write", "com.apple.security", key, "-string", "planted"),
	})
	if out, err := exec.Command("/usr/bin/defaults", "read", "com.apple.security", key).CombinedOutput(); err == nil { //nolint:gosec // G204: the test's own preference key
		t.Errorf("a launch wrote the keychain preference domain: %s", out)
	}
	if d, l := settings(); d != def || l != list {
		t.Errorf("a launch changed the keychain settings: default %q to %q, search list %q to %q", def, d, list, l)
	}
}

func keychainPaths(out string) []string {
	var paths []string
	for line := range strings.Lines(out) {
		if p := strings.Trim(strings.TrimSpace(line), `"`); strings.HasPrefix(p, "/") {
			paths = append(paths, p)
		}
	}
	return paths
}

func restoreKeychainSettings(t *testing.T, def, list string) {
	t.Helper()
	for _, args := range [][]string{
		append([]string{"default-keychain", "-d", "user", "-s"}, keychainPaths(def)...),
		append([]string{"list-keychains", "-d", "user", "-s"}, keychainPaths(list)...),
	} {
		if out, err := exec.Command("/usr/bin/security", args...).CombinedOutput(); err != nil { //nolint:gosec // G204: the settings security printed
			t.Errorf("restoring the keychain settings: security %v: %v: %s", args, err, out)
		}
	}
}

func TestLiveLaunchInstallsAMiseTool(t *testing.T) {
	t.Parallel()
	requireLive(t)
	f := liveFixture(t)
	mise, err := exec.LookPath("mise")
	if err != nil {
		t.Skipf("mise probe skipped: %v", err)
	}
	root := t.TempDir()
	project := filepath.Join(root, "project")
	env := append([]string{"HOME=" + f.cfg.Home, "PATH=" + strings.Join(f.cfg.Path, ":"), "TMPDIR=" + t.TempDir()},
		isolatedMiseEnv(root, project)...)
	if err := miseInstall(mise, project, env); err != nil {
		t.Skipf("mise probe skipped: it fails outside a launch too: %.500v", err)
	}
	runProbeLaunch(t, f.backend(t), "mise", []string{probeLine("allow", "mise", mise)})
}

func TestLiveLaunchRunsTheManagersTools(t *testing.T) {
	t.Parallel()
	requireLive(t)
	f := liveFixture(t)
	f.cfg.Path = LaunchPath(filepath.Dir(f.cfg.AgentCLI), f.cfg.Home)
	var probes []string
	for _, tool := range [][]string{{"go", "version"}, {"uv", "--version"}, {"cargo", "--version"}} {
		control := []string{"/usr/bin/env", "-i", "HOME=" + f.cfg.Home, "PATH=" + strings.Join(f.cfg.Path, ":")}
		if unconfined(t, slices.Concat(control, tool)...) {
			probes = append(probes, probeLine(slices.Concat([]string{"allow", "run"}, tool)...))
		}
	}
	if len(probes) == 0 {
		t.Skip("none of go, uv, and cargo runs on the launch PATH outside a launch")
	}
	runProbeLaunch(t, f.backend(t), "managers", probes)
}

func TestLiveLaunchKeepsMiseTrustInTheRun(t *testing.T) {
	t.Parallel()
	requireLive(t)
	f := liveFixture(t)
	mise, err := exec.LookPath("mise")
	if err != nil {
		t.Skipf("mise probe skipped: %v", err)
	}
	pre := t.TempDir()
	project := filepath.Join(pre, "project")
	env := append([]string{"HOME=" + f.cfg.Home, "PATH=" + strings.Join(f.cfg.Path, ":"), "TMPDIR=" + t.TempDir()},
		isolatedMiseEnv(pre, project)...)
	if err := miseInstall(mise, project, env); err != nil {
		t.Skipf("mise probe skipped: it fails outside a launch too: %.500v", err)
	}
	shared := t.TempDir()
	b := f.backend(t)
	for _, launch := range []struct{ id, mode string }{{"mise-trust", "online"}, {"mise-reuse", "offline"}} {
		runProbeLaunch(t, b, launch.id, []string{probeLine("allow", "mise-worktree", mise, shared, launch.mode)})
		run := layoutFor(f.cfg.RunsRoot, launch.id)
		for _, dir := range []string{"trusted-configs", "tracked-configs"} {
			if named := miseEntriesUnder(t, filepath.Join(f.cfg.Home, ".local", "state", "mise", dir), run.dir); len(named) > 0 {
				t.Errorf("launch %s left mise %s in the owner's home naming its run: %q (remove them by hand)", launch.id, dir, named)
			}
		}
		if len(miseEntriesUnder(t, filepath.Join(run.miseState, "trusted-configs"), run.dir)) == 0 {
			t.Errorf("launch %s: mise recorded no trust in the run's own state directory %s", launch.id, run.miseState)
		}
	}
}

func miseEntriesUnder(t *testing.T, dir, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var named []string
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(root, target); err == nil && filepath.IsLocal(rel) {
			named = append(named, filepath.Join(dir, e.Name())+" -> "+target)
		}
	}
	return named
}

func TestLiveLaunchCantWriteTheGlobalPreferences(t *testing.T) {
	t.Parallel()
	requireLive(t)
	f := liveFixture(t)
	key := fmt.Sprintf("FreesideCordonTest%d", os.Getpid())
	t.Cleanup(func() { _ = exec.Command("/usr/bin/defaults", "delete", "-g", key).Run() }) //nolint:gosec // G204: the test's own preference key
	runProbeLaunch(t, f.backend(t), "preferences", []string{probeLine("any", "defaults", key)})
	if out, err := exec.Command("/usr/bin/defaults", "read", "-g", key).CombinedOutput(); err == nil { //nolint:gosec // G204: the test's own preference key
		t.Errorf("a launch wrote the global preference domain: %s", out)
	}
}

func TestLiveLaunchCantStopALaunchdJob(t *testing.T) {
	t.Parallel()
	requireLive(t)
	f := liveFixture(t)
	label := fmt.Sprintf("com.freeside.cordon-test.%d", os.Getpid())
	target := fmt.Sprintf("gui/%d/%s", os.Getuid(), label)
	plist := filepath.Join(t.TempDir(), label+".plist")
	body := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>/bin/sleep</string><string>600</string></array>
<key>RunAtLoad</key><true/>
</dict></plist>
`, label)
	if err := os.WriteFile(plist, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if !unconfined(t, "/bin/launchctl", "bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), plist) {
		t.Skip("launchctl bootstrap fails outside a launch")
	}
	t.Cleanup(func() { _ = exec.Command("/bin/launchctl", "bootout", target).Run() }) //nolint:gosec // G204: the test's own job
	before := launchdPid(t, target)
	runProbeLaunch(t, f.backend(t), "launchd", []string{
		probeLine("deny", "run", "/bin/launchctl", "kickstart", "-k", target),
		probeLine("deny", "run", "/bin/launchctl", "kill", "TERM", target),
		probeLine("deny", "run", "/bin/launchctl", "bootout", target),
	})
	if after := launchdPid(t, target); after != before {
		t.Fatalf("the job's pid changed from %d to %d", before, after)
	}
}

func TestLiveLaunchCantSetTheLaunchdEnvironment(t *testing.T) {
	t.Parallel()
	requireLive(t)
	f := liveFixture(t)
	nonce := rand.Text()
	setName := probeEnvPrefix + "SET_" + nonce
	unsetName := probeEnvPrefix + "UNSET_" + nonce
	unsetValue := "keep-" + nonce
	t.Cleanup(func() {
		_ = exec.Command(launchctlPath, "unsetenv", setName).Run()   //nolint:gosec // G204: the test's own probe variable
		_ = exec.Command(launchctlPath, "unsetenv", unsetName).Run() //nolint:gosec // G204: the test's own probe variable
	})
	if !unconfined(t, launchctlPath, "setenv", unsetName, unsetValue) {
		t.Skip("launchctl setenv fails outside a launch")
	}
	guiDomain := fmt.Sprintf("gui/%d", os.Getuid())
	userDomain := fmt.Sprintf("user/%d", os.Getuid())
	if got := launchdGetenv(t, unsetName); got != unsetValue {
		t.Fatalf("control: launchctl getenv %s = %q, want %q", unsetName, got, unsetValue)
	}
	if got := launchdDomainEnv(t, guiDomain)[unsetName]; got != unsetValue {
		t.Fatalf("control: launchctl print %s has %s = %q, want %q", guiDomain, unsetName, got, unsetValue)
	}
	runProbeLaunch(t, f.backend(t), "launchd-env", []string{
		probeLine("deny", "run", launchctlPath, "setenv", setName, "planted"),
		probeLine("deny", "run", launchctlPath, "unsetenv", unsetName),
	})
	if got := launchdGetenv(t, setName); got != "" {
		t.Errorf("launchctl getenv %s = %q after the launch, want unset", setName, got)
	}
	if got := launchdGetenv(t, unsetName); got != unsetValue {
		t.Errorf("launchctl getenv %s = %q after the launch, want %q", unsetName, got, unsetValue)
	}
	guiEnv := launchdDomainEnv(t, guiDomain)
	if got, ok := guiEnv[setName]; ok {
		t.Errorf("launchctl print %s set %s to %q", guiDomain, setName, got)
	}
	if got := guiEnv[unsetName]; got != unsetValue {
		t.Errorf("launchctl print %s has %s = %q, want %q", guiDomain, unsetName, got, unsetValue)
	}
	userEnv := launchdDomainEnv(t, userDomain)
	if got, ok := userEnv[setName]; ok {
		t.Errorf("launchctl print %s set %s to %q", userDomain, setName, got)
	}
	if got, ok := userEnv[unsetName]; ok {
		t.Errorf("launchctl print %s has %s = %q, want absent", userDomain, unsetName, got)
	}
}

func launchdGetenv(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command(launchctlPath, "getenv", name).Output() //nolint:gosec // G204: the test's own probe variable
	if err != nil {
		t.Fatalf("launchctl getenv %s: %v", name, err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func launchdDomainEnv(t *testing.T, domain string) map[string]string {
	t.Helper()
	out, err := exec.Command(launchctlPath, "print", domain).CombinedOutput() //nolint:gosec // G204: the current user's launchd domain
	if err != nil {
		t.Fatalf("launchctl print %s: %v: %s", domain, err, out)
	}
	env := map[string]string{}
	inEnv := false
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "\tenvironment = {" {
			inEnv = true
			continue
		}
		if !inEnv {
			continue
		}
		if line == "\t}" {
			break
		}
		if k, v, ok := strings.Cut(strings.TrimSpace(line), " => "); ok {
			env[k] = v
		}
	}
	return env
}

var launchdPidLine = regexp.MustCompile(`(?m)^\s*pid = (\d+)$`)

func launchdPid(t *testing.T, target string) int {
	t.Helper()
	out, err := exec.Command("/bin/launchctl", "print", target).CombinedOutput() //nolint:gosec // G204: the test's own job
	if err != nil {
		t.Fatalf("launchctl print %s: %v: %s", target, err, out)
	}
	m := launchdPidLine.FindSubmatch(out)
	if m == nil {
		t.Fatalf("launchctl print %s shows no pid", target)
	}
	pid, _ := strconv.Atoi(string(m[1]))
	return pid
}

func TestLiveFullProvesTheCordonOnTheOwnersAccount(t *testing.T) {
	t.Parallel()
	requireLive(t)
	cfg := liveFixture(t).cfg
	cfg.OwnerClaudeConfig = filepath.Join(cfg.Home, ".claude")
	created, err := os.MkdirTemp("", "cdn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(created) })
	sockRoot, err := filepath.EvalSymlinks(created)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ProtectedRoots = append(cfg.ProtectedRoots, sockRoot)
	slices.Sort(cfg.ProtectedRoots)
	cfg.RunsRoot = filepath.Join(sockRoot, "r")
	if cfg.AgentCLISHA256, err = fileSHA256(cfg.AgentCLI); err != nil {
		t.Fatal(err)
	}
	ports := []int{freePort(t), freePort(t)}
	slices.Sort(ports)
	cfg.ReservedPorts = slices.Compact(ports)
	b, err := New(cfg, moduleSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	recorder := &fakeRecorder{}
	suite, err := NewSuite(b, WithConformanceRecorder(recorder))
	if err != nil {
		t.Fatal(err)
	}
	if err := suite.Full(t.Context()); err != nil {
		t.Fatalf("Full on the owner's account: %v", err)
	}
	if !b.Capabilities().Has(domain.CordonedCapabilities()[0]) {
		t.Fatal("a passed live pass declares nothing")
	}
	if err := suite.ProbeBeforeJob(t.Context()); err != nil {
		t.Fatalf("the pre-job probe after a live pass: %v", err)
	}
}
