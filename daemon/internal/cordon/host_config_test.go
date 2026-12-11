package cordon

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func parseCordonFlags(t *testing.T, args ...string) BackendConfig {
	t.Helper()
	flags := flag.NewFlagSet("freesided", flag.ContinueOnError)
	config := BackendFlags(flags)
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

func TestCordonRunsRootIsTheConfigurationsRunsRoot(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := func(name string) string {
		p := filepath.Join(base, name)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cli := filepath.Join(dir("bin"), "claude")
	if err := os.WriteFile(cli, []byte("cli"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := BackendConfig{
		AgentCLI: cli, AgentCLISHA256: strings.Repeat("a", 64), Projects: dir("projects"),
		ProtectedRoots: []string{dir("other-root")},
		StallLimit:     time.Minute, EndGrace: time.Second, EndProofTimeout: time.Minute,
	}
	account := Account{Home: dir("home"), UserTemp: dir("temp"), UserCache: dir("cache")}
	state := dir("state")
	link := filepath.Join(filepath.Dir(state), "state-link")
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	configured, err := NewConfig(cfg, account, link, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := RunsRoot(link)
	if err != nil {
		t.Fatal(err)
	}
	if got != configured.RunsRoot {
		t.Fatalf("RunsRoot = %q, want the configuration's runs root %q", got, configured.RunsRoot)
	}
	if want := filepath.Join(state, runsDir); got != want {
		t.Fatalf("RunsRoot = %q, want %q under the resolved state directory", got, want)
	}
}
