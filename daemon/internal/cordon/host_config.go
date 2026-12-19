package cordon

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	osexec "os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

type BackendConfig struct {
	AgentCLI, AgentCLISHA256              string
	CodexCLI, CodexCLISHA256              string
	Projects                              string
	ProtectedRoots                        []string
	StallLimit, EndGrace, EndProofTimeout time.Duration
	Database                              string
}

const (
	DefaultStallLimit      = 10 * time.Minute
	DefaultEndGrace        = 10 * time.Second
	DefaultEndProofTimeout = time.Minute
)

const runsDir = "cordon-runs"

type Account struct {
	Home, UserTemp, UserCache string
}

func LookupAccount() (Account, error) {
	account, err := user.Current()
	if err != nil {
		return Account{}, fmt.Errorf("cordon account: %w", err)
	}
	home, err := filepath.EvalSymlinks(account.HomeDir)
	if err != nil {
		return Account{}, fmt.Errorf("cordon account home: %w", err)
	}
	temp, err := darwinUserDir("DARWIN_USER_TEMP_DIR")
	if err != nil {
		return Account{}, err
	}
	cache, err := darwinUserDir("DARWIN_USER_CACHE_DIR")
	if err != nil {
		return Account{}, err
	}
	return Account{Home: home, UserTemp: temp, UserCache: cache}, nil
}

func darwinUserDir(name string) (string, error) {
	cmd := osexec.CommandContext(context.Background(), "/usr/bin/getconf", name) //nolint:gosec // G204: a fixed confstr name
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := procbound.Run(cmd, 0); err != nil {
		return "", fmt.Errorf("cordon account: getconf %s: %w", name, err)
	}
	dir := strings.TrimSpace(stdout.String())
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("cordon account: getconf %s gave %q", name, dir)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("cordon account: %s: %w", name, err)
	}
	return resolved, nil
}

func RunsRoot(stateDir string) (string, error) {
	state, err := resolveExisting("the daemon's state directory", stateDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(state, runsDir), nil
}

type DaemonDir struct{ Flag, Path string }

func NewConfig(
	cfg BackendConfig, account Account, stateDir string, daemonDirs []DaemonDir, reservedPorts []int,
) (Config, error) {
	return newConfig(cfg, account, stateDir, daemonDirs, reservedPorts, false)
}

func NewDaemonConfig(
	cfg BackendConfig, account Account, stateDir string, daemonDirs []DaemonDir, reservedPorts []int,
) (Config, error) {
	return newConfig(cfg, account, stateDir, daemonDirs, reservedPorts, true)
}

func NewLauncherConfig(cfg BackendConfig, account Account, controlRoot string) (Config, error) {
	if cfg.CodexCLI != "" || cfg.CodexCLISHA256 != "" {
		return Config{}, errors.New("-cordon-codex-cli pins the Codex CLI on the daemon's host only; a host launcher takes none")
	}
	if err := checkLauncherRoot(controlRoot); err != nil {
		return Config{}, err
	}
	c, err := newConfig(cfg, account, controlRoot, nil, nil, true)
	if err != nil {
		return Config{}, err
	}
	c.launcherPin = true
	return c, nil
}

func newConfig(
	cfg BackendConfig, account Account, stateDir string, daemonDirs []DaemonDir, reservedPorts []int,
	retainAgentCLI bool,
) (Config, error) {
	state, err := resolveExisting("the daemon's state directory", stateDir)
	if err != nil {
		return Config{}, err
	}
	projects, err := resolveExisting("-cordon-projects (cordon.projects)", cfg.Projects)
	if err != nil {
		return Config{}, err
	}
	var cli, agentSource string
	var agentSigned func(string) error
	var agentBundled bool
	if retainAgentCLI {
		if !filepath.IsAbs(cfg.AgentCLI) || filepath.Clean(cfg.AgentCLI) != cfg.AgentCLI || !sha256Hex.MatchString(cfg.AgentCLISHA256) {
			return Config{}, fmt.Errorf("configure the cordon: agent_cli requires a clean absolute path and a SHA-256 pin")
		}
		agentBundled = retainedClaudeBundled(state, cfg.AgentCLISHA256, cfg.AgentCLI)
		cli, agentSource = retainedClaudePath(state, cfg.AgentCLISHA256, agentBundled), cfg.AgentCLI
		agentSigned = ClaudePinSource(account.Home).Signed
	} else {
		cli, err = resolveExisting("-cordon-agent-cli (cordon.agent_cli)", cfg.AgentCLI)
		if err != nil {
			return Config{}, err
		}
	}
	if strings.Contains(filepath.Dir(cli), ":") {
		return Config{}, fmt.Errorf("configure the cordon: agent CLI directory cannot be a PATH entry: %q", cli)
	}
	var codexCLI string
	if cfg.CodexCLI != "" {
		if !filepath.IsAbs(cfg.CodexCLI) || !sha256Hex.MatchString(cfg.CodexCLISHA256) {
			return Config{}, fmt.Errorf("configure the cordon: codex_cli requires an absolute path and a SHA-256 pin")
		}
		codexCLI = retainedCodexPath(state, cfg.CodexCLISHA256)
	}
	roots := []string{state}
	for _, dir := range daemonDirs {
		resolved, err := resolveExisting(dir.Flag, dir.Path)
		if err != nil {
			return Config{}, err
		}
		roots = append(roots, resolved)
	}
	for _, root := range cfg.ProtectedRoots {
		resolved, err := resolveExisting("-cordon-protected-root (cordon.protected_roots)", root)
		if err != nil {
			return Config{}, err
		}
		roots = append(roots, resolved)
	}
	slices.Sort(roots)
	if cfg.Database != "" {
		dbDir, err := resolveExisting("-db's directory", filepath.Dir(cfg.Database))
		if err != nil {
			return Config{}, err
		}
		if !slices.ContainsFunc(roots, func(root string) bool { return inside(dbDir, root) }) {
			return Config{}, fmt.Errorf(
				"configure the cordon: -db %s must sit inside -state-dir or a -cordon-protected-root, "+
					"or a launch could read the database", cfg.Database)
		}
	}
	ports := slices.Clone(reservedPorts)
	slices.Sort(ports)
	path := LaunchPath(filepath.Dir(cli), account.Home)
	return Config{
		RunsRoot:          filepath.Join(state, runsDir),
		Home:              account.Home,
		OwnerClaudeConfig: filepath.Join(account.Home, ".claude"),
		Projects:          projects,
		ProtectedRoots:    slices.Compact(roots),
		UserTemp:          account.UserTemp,
		UserCache:         account.UserCache,
		ReservedPorts:     slices.Compact(ports),
		AgentCLI:          cli,
		agentSource:       agentSource,
		agentBundled:      agentBundled,
		agentSigned:       agentSigned,
		AgentCLISHA256:    cfg.AgentCLISHA256,
		CodexCLI:          codexCLI,
		CodexCLISHA256:    cfg.CodexCLISHA256,
		codexSource:       cfg.CodexCLI,
		Path:              path,
		StallLimit:        cfg.StallLimit,
		EndGrace:          cfg.EndGrace,
		EndProofTimeout:   cfg.EndProofTimeout,
	}, nil
}

func inside(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func resolveExisting(name, path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("configure the cordon: %s is required", name)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("configure the cordon: %s: %w", name, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("configure the cordon: %s: %w", name, err)
	}
	return resolved, nil
}

type repeatedStringFlag []string

func (f *repeatedStringFlag) String() string { return strings.Join(*f, ",") }

func (f *repeatedStringFlag) Set(value string) error {
	if value == "" {
		return errors.New("value is empty")
	}
	*f = append(*f, value)
	return nil
}

func BackendFlags(flags *flag.FlagSet) func() BackendConfig {
	agentCLI := flags.String("cordon-agent-cli", "",
		"with -driver claude: absolute path of the pinned agent CLI a cordoned launch runs; empty (default) configures no cordon")
	agentCLISHA256 := flags.String("cordon-agent-cli-sha256", "",
		"SHA-256 of -cordon-agent-cli in lowercase hex; required with it")
	codexCLI := flags.String("cordon-codex-cli", "",
		"with -cordon-agent-cli: absolute path of the pinned Codex CLI a cordoned Codex review runs on this host; empty (default) configures no cordoned Codex review")
	codexCLISHA256 := flags.String("cordon-codex-cli-sha256", "",
		"SHA-256 of -cordon-codex-cli in lowercase hex; required with it")
	projects := flags.String("cordon-projects", "",
		"directory holding the owner's other projects, whose .env files a launch can't read; required with -cordon-agent-cli")
	var protectedRoots repeatedStringFlag
	flags.Var(&protectedRoots, "cordon-protected-root",
		"directory a cordoned launch can't list, read, write, or reach a socket under, besides -state-dir; repeatable")
	stallLimit := flags.Duration("cordon-stall-limit", DefaultStallLimit,
		"end a cordoned launch whose output has been silent this long")
	endGrace := flags.Duration("cordon-end-grace", DefaultEndGrace,
		"time a cordoned launch being ended has between SIGTERM and SIGKILL")
	endProofTimeout := flags.Duration("cordon-end-proof-timeout", DefaultEndProofTimeout,
		"bound on the proof that no process of a cordoned launch is alive; a launch it can't prove ended is blocked")
	return func() BackendConfig {
		return BackendConfig{
			AgentCLI: *agentCLI, AgentCLISHA256: *agentCLISHA256, Projects: *projects,
			CodexCLI: *codexCLI, CodexCLISHA256: *codexCLISHA256,
			ProtectedRoots: protectedRoots,
			StallLimit:     *stallLimit, EndGrace: *endGrace, EndProofTimeout: *endProofTimeout,
		}
	}
}
