package cordon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// testConfig is a valid configuration under a fresh, resolved directory.
func testConfig(t *testing.T) Config {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	daemonRoot := filepath.Join(root, "daemon")
	home := filepath.Join(root, "home")
	for _, dir := range []string{daemonRoot, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return Config{
		RunsRoot:          filepath.Join(daemonRoot, "cordon"),
		Home:              home,
		OwnerClaudeConfig: filepath.Join(home, ".config", "claude"),
		Projects:          filepath.Join(home, "Code"),
		ProtectedRoots:    []string{daemonRoot, filepath.Join(root, "other-instance")},
		UserTemp:          filepath.Join(root, "user", "T"),
		UserCache:         filepath.Join(root, "user", "C"),
		ReservedPorts:     []int{47100, 47101},
		AgentCLI:          filepath.Join(root, "bin", "agent"),
		AgentCLISHA256:    strings.Repeat("ab", 32),
		Path:              []string{"/usr/bin", "/bin"},
		StallLimit:        time.Minute,
		EndGrace:          time.Second,
		EndProofTimeout:   10 * time.Second,
	}
}

// cordonedRules is the cordoned class's rule file.
func cordonedRules(t *testing.T, cfg Config) []byte {
	t.Helper()
	rules, err := RenderRules(cfg, domain.BackendCordonedHostProcess)
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

// TestSimulatorRulesLiftOneDenial: the Simulator class's rule file is the
// cordoned one less the Simulator's service denial and nothing else, and the
// container runtime's, which shares the rule, stays. A class with no rule
// file renders none.
func TestSimulatorRulesLiftOneDenial(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	simulator, err := RenderRules(cfg, domain.BackendUncordonedSimulatorHostProcess)
	if err != nil {
		t.Fatal(err)
	}
	cordoned := strings.Split(string(cordonedRules(t, cfg)), "\n")
	denial := slices.Index(cordoned, `  (global-name-prefix "com.apple.CoreSimulator.")`)
	if denial < 1 || cordoned[denial-1] != "(deny mach-lookup" {
		t.Fatalf("the Simulator denial is at line %d of the cordoned rules", denial)
	}
	if got := strings.Split(string(simulator), "\n"); !slices.Equal(got, slices.Delete(cordoned, denial, denial+1)) {
		t.Fatal("the Simulator rules differ from the cordoned ones by more than the Simulator denial")
	}
	if !strings.Contains(string(simulator), "(deny mach-lookup\n  (global-name-prefix \"com.apple.container.\"))") {
		t.Fatal("the Simulator rules lost the container runtime's denial")
	}
	// Desktop control has no rule of its own, so each desktop class runs
	// the rules of the class it would otherwise be.
	for class, want := range map[domain.RunnerBackendClass][]byte{
		domain.BackendUncordonedDesktopHostProcess:          cordonedRules(t, cfg),
		domain.BackendUncordonedSimulatorDesktopHostProcess: simulator,
	} {
		b, err := NewForClass(cfg, class, noSeeder{})
		if err != nil || !bytes.Equal(b.rules, want) {
			t.Errorf("NewForClass(%s): %v, or rules other than its base class's", class, err)
		}
	}
	if _, err := RenderRules(cfg, domain.BackendFreshVMReadOnlyVolumeHandoff); err == nil {
		t.Error("a warded class has a cordon rule file")
	}
}

type noSeeder struct{}

func (noSeeder) FetchBaseWorktree(context.Context, string, string, string, string) error {
	return errors.New("not seeded")
}

// TestCordonedConfigurationIsUnchanged pins the cordoned rule file's and
// configuration's digests for a fixed configuration, taken before any other
// class had a rule file (#3630): a cordoned proof still stands, and adding a
// class changes nothing about a cordoned launch. A change meant to alter
// the cordoned rules or configuration updates these values.
func TestCordonedConfigurationIsUnchanged(t *testing.T) {
	t.Parallel()
	cfg := Config{
		RunsRoot: "/var/freeside/state/cordon-runs", Home: "/Users/owner", OwnerClaudeConfig: "/Users/owner/.claude",
		Projects: "/Users/owner/proj", ProtectedRoots: []string{"/var/freeside/backups", "/var/freeside/state"},
		UserTemp: "/private/var/folders/xx/T", UserCache: "/private/var/folders/xx/C", ReservedPorts: []int{47100, 47101},
		AgentCLI: "/opt/agent/bin/claude", AgentCLISHA256: strings.Repeat("ab", 32),
		Path:       []string{"/opt/agent/bin", "/usr/bin", "/bin"},
		StallLimit: 10 * time.Minute, EndGrace: 10 * time.Second, EndProofTimeout: time.Minute,
	}
	digests := func(class domain.RunnerBackendClass) (string, domain.Digest) {
		rules, err := RenderRules(cfg, class)
		if err != nil {
			t.Fatal(err)
		}
		b := &Backend{
			cfg: cfg, class: class, rules: rules,
			daemonPath: "/opt/freeside/bin/freesided", daemonDigest: strings.Repeat("cd", 32),
		}
		return contentaddr.Sum(rules), b.ConfigurationDigest()
	}
	rules, configuration := digests(domain.BackendCordonedHostProcess)
	if want := "sha256:4097e9e7bd833e847347e6865df97f3a6eca7aaa4c4d14a7960539d34e6d5bee"; rules != want {
		t.Errorf("cordoned rules = %s, want %s", rules, want)
	}
	if want := domain.Digest("sha256:20d128b4a170a67de2af12db01088033674d7708a00b979b658afb39b62014fc"); configuration != want {
		t.Errorf("cordoned configuration = %s, want %s", configuration, want)
	}
	if simulatorRules, _ := digests(domain.BackendUncordonedSimulatorHostProcess); simulatorRules == rules {
		t.Errorf("the Simulator class shares the cordoned rules' digest %s", simulatorRules)
	}
	seen := map[domain.Digest]domain.RunnerBackendClass{configuration: domain.BackendCordonedHostProcess}
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendUncordonedSimulatorHostProcess, domain.BackendUncordonedDesktopHostProcess,
		domain.BackendUncordonedSimulatorDesktopHostProcess,
	} {
		_, digest := digests(class)
		if other, taken := seen[digest]; taken {
			t.Errorf("%s and %s share the configuration digest %s", class, other, digest)
		}
		seen[digest] = class
	}
}

func TestRenderRulesIsFixedPerConfiguration(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	if !bytes.Equal(cordonedRules(t, cfg), cordonedRules(t, cfg.clone())) {
		t.Fatal("two renders of one configuration differ")
	}
	for name, change := range map[string]func(*Config){
		"Home":           func(c *Config) { c.Home += "2" },
		"ProtectedRoots": func(c *Config) { c.ProtectedRoots = append(c.ProtectedRoots, "/zz") },
		"ReservedPorts":  func(c *Config) { c.ReservedPorts = append(c.ReservedPorts, 47102) },
	} {
		other := cfg.clone()
		change(&other)
		if bytes.Equal(cordonedRules(t, other), cordonedRules(t, cfg)) {
			t.Errorf("changing %s left the rule digest unchanged", name)
		}
	}
}

// TestRenderRulesOrdersTheReopeningRules pins the two ordering rules
// Seatbelt's last-match semantics need: the run root's allow follows every
// protected-root and control-socket denial, and the tag rule is the last
// rule of all.
func TestRenderRulesOrdersTheReopeningRules(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rules := string(cordonedRules(t, cfg))
	allow := strings.Index(rules, `(subpath (param "RUN_ROOT"))`)
	if allow < 0 {
		t.Fatal("no run-root allow")
	}
	for _, root := range cfg.ProtectedRoots {
		denial := strings.LastIndex(rules, sbString(root))
		if denial < 0 || denial > allow {
			t.Fatalf("protected root %s is denied at %d, not before the run-root allow at %d", root, denial, allow)
		}
	}
	pattern := sbString(controlSocketPattern)
	for _, rule := range []string{
		"(deny network-outbound\n  (remote unix-socket (regex " + pattern + ")))\n",
		"(deny file-write*\n  (regex " + pattern + "))\n",
	} {
		if denial := strings.Index(rules, rule); denial < 0 || denial > allow {
			t.Fatalf("control-socket rule %q is at %d, not before the run-root allow at %d", rule, denial, allow)
		}
	}
	var lastRule string
	for line := range strings.SplitSeq(rules, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, ";") {
			lastRule = trimmed
		}
	}
	if !strings.HasSuffix(rules, "(literal (param \"LAUNCH_TAG\")))\n") || lastRule != `(literal (param "LAUNCH_TAG")))` {
		t.Fatalf("the tag rule is not last; last rule line %q", lastRule)
	}
}

func TestSandboxParamsQuoteRegexInputs(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Projects = "/Users/first.last/Code"
	params := sandboxParams(cfg, "/run", "/tag")
	if !slices.Contains(params, `PROJECTS_RE=/Users/first\.last/Code`) {
		t.Fatalf("PROJECTS_RE is not quoted: %q", params)
	}
}

func TestSandboxParamsQuoteEveryRegexInput(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Home, cfg.Projects, cfg.UserTemp, cfg.UserCache = "/h.a", "/p.b", "/t.c", "/c.d"
	params := sandboxParams(cfg, "/r.e", "/t.f")
	for _, want := range []string{`HOME=/h.a`, `HOME_RE=/h\.a`, `PROJECTS_RE=/p\.b`, `USER_TEMP_RE=/t\.c`, `USER_CACHE_RE=/c\.d`, `RUN_ROOT=/r.e`, `LAUNCH_TAG=/t.f`} {
		if !slices.Contains(params, want) {
			t.Errorf("params %q lack %s", params, want)
		}
	}
}

func TestConfigValidateRefusals(t *testing.T) {
	t.Parallel()
	base := testConfig(t)
	link := filepath.Join(filepath.Dir(base.Home), "home-link")
	if err := os.Symlink(base.Home, link); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*Config){
		"relative path":      func(c *Config) { c.Home = "home" },
		"unclean path":       func(c *Config) { c.Projects = c.Home + "/./Code" },
		"symlinked path":     func(c *Config) { c.Home = link },
		"symlinked ancestor": func(c *Config) { c.OwnerClaudeConfig = filepath.Join(link, "missing", "claude") },
		"no protected root":  func(c *Config) { c.ProtectedRoots = nil },
		"unsorted roots":     func(c *Config) { slices.Reverse(c.ProtectedRoots) },
		"root inside runs":   func(c *Config) { c.ProtectedRoots = append(c.ProtectedRoots[:1], c.RunsRoot+"/x") },
		"runs root unprotected": func(c *Config) {
			c.ProtectedRoots = []string{filepath.Join(filepath.Dir(c.Home), "unrelated")}
		},
		"relative PATH entry": func(c *Config) { c.Path = []string{"bin"} },
		"no stall limit":      func(c *Config) { c.StallLimit = 0 },
		"unsorted ports":      func(c *Config) { slices.Reverse(c.ReservedPorts) },
		"port out of range":   func(c *Config) { c.ReservedPorts = []int{0} },
		"no CLI pin":          func(c *Config) { c.AgentCLISHA256 = "" },
		"uppercase CLI pin":   func(c *Config) { c.AgentCLISHA256 = strings.Repeat("AB", 32) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := base.clone()
			mutate(&cfg)
			if err := cfg.validate(); !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("validate = %v, want ErrInvalidConfig", err)
			}
		})
	}
	if err := base.validate(); err != nil {
		t.Fatalf("base configuration: %v", err)
	}
}

func TestRenameGuardsCoverEveryDirectoryAboveADenial(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	launcher := "/opt/approved/bin/launcher"
	guards := renameGuards(cfg, launcher)
	if !slices.IsSorted(guards) || slices.Contains(guards, "/") || slices.Contains(guards, launcher) {
		t.Fatalf("renameGuards = %q, want a sorted list without / or the launcher itself", guards)
	}
	var want []string
	above := func(path string) {
		for dir := filepath.Dir(path); dir != "/"; dir = filepath.Dir(dir) {
			want = append(want, dir)
		}
	}
	matches := homePath.FindAllStringSubmatch(ruleTemplate, -1)
	if len(matches) == 0 {
		t.Fatal("rules.sb names no HOME-relative path")
	}
	for _, m := range matches {
		above(cfg.Home + m[1])
	}
	for _, path := range append([]string{cfg.Home, cfg.OwnerClaudeConfig, cfg.Projects, cfg.UserTemp, cfg.UserCache}, cfg.ProtectedRoots...) {
		want = append(want, path)
		above(path)
	}
	above(launcher)
	for _, dir := range want {
		if !slices.Contains(guards, dir) {
			t.Errorf("renameGuards leaves %s unguarded", dir)
		}
	}
	if slices.Contains(renameGuards(cfg, ""), filepath.Dir(launcher)) {
		t.Error("a backend with no launcher guards the launcher's directory")
	}
}

func TestSbStringEscapesWhatSeatbeltsReaderUnescapes(t *testing.T) {
	t.Parallel()
	if got, want := sbString(`/a"b\c`), `"/a\"b\\c"`; got != want {
		t.Fatalf("sbString = %s, want %s", got, want)
	}
}
