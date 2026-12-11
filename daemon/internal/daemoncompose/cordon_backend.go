package daemoncompose

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	osexec "os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

type CordonBackendConfig struct {
	AgentCLI, AgentCLISHA256              string
	CodexCLI, CodexCLISHA256              string
	Projects                              string
	ProtectedRoots                        []string
	StallLimit, EndGrace, EndProofTimeout time.Duration
	Database                              string
}

const (
	DefaultCordonStallLimit      = 10 * time.Minute
	DefaultCordonEndGrace        = 10 * time.Second
	DefaultCordonEndProofTimeout = time.Minute
)

type CordonAccount struct {
	Home, UserTemp, UserCache string
}

func LookupCordonAccount() (CordonAccount, error) {
	account, err := user.Current()
	if err != nil {
		return CordonAccount{}, fmt.Errorf("cordon account: %w", err)
	}
	home, err := filepath.EvalSymlinks(account.HomeDir)
	if err != nil {
		return CordonAccount{}, fmt.Errorf("cordon account home: %w", err)
	}
	temp, err := darwinUserDir("DARWIN_USER_TEMP_DIR")
	if err != nil {
		return CordonAccount{}, err
	}
	cache, err := darwinUserDir("DARWIN_USER_CACHE_DIR")
	if err != nil {
		return CordonAccount{}, err
	}
	return CordonAccount{Home: home, UserTemp: temp, UserCache: cache}, nil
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

const cordonRunsDir = "cordon-runs"

func cordonRunsRoot(stateDir string) (string, error) {
	state, err := resolveExisting("the daemon's state directory", stateDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(state, cordonRunsDir), nil
}

const cordonScanDir = "cordon-scan"

type DaemonDir struct{ Flag, Path string }

func CordonConfig(
	cfg CordonBackendConfig, account CordonAccount, stateDir string, daemonDirs []DaemonDir, reservedPorts []int,
) (cordon.Config, error) {
	state, err := resolveExisting("the daemon's state directory", stateDir)
	if err != nil {
		return cordon.Config{}, err
	}
	projects, err := resolveExisting("-cordon-projects (cordon.projects)", cfg.Projects)
	if err != nil {
		return cordon.Config{}, err
	}
	cli, err := resolveExisting("-cordon-agent-cli (cordon.agent_cli)", cfg.AgentCLI)
	if err != nil {
		return cordon.Config{}, err
	}
	var codexCLI string
	if cfg.CodexCLI != "" {
		codexCLI, err = resolveExisting("-cordon-codex-cli (cordon.codex_cli)", cfg.CodexCLI)
		if err != nil {
			return cordon.Config{}, err
		}
	}
	roots := []string{state}
	for _, dir := range daemonDirs {
		resolved, err := resolveExisting(dir.Flag, dir.Path)
		if err != nil {
			return cordon.Config{}, err
		}
		roots = append(roots, resolved)
	}
	for _, root := range cfg.ProtectedRoots {
		resolved, err := resolveExisting("-cordon-protected-root (cordon.protected_roots)", root)
		if err != nil {
			return cordon.Config{}, err
		}
		roots = append(roots, resolved)
	}
	slices.Sort(roots)
	if cfg.Database != "" {
		dbDir, err := resolveExisting("-db's directory", filepath.Dir(cfg.Database))
		if err != nil {
			return cordon.Config{}, err
		}
		if !slices.ContainsFunc(roots, func(root string) bool { return inside(dbDir, root) }) {
			return cordon.Config{}, fmt.Errorf(
				"configure the cordon: -db %s must sit inside -state-dir or a -cordon-protected-root, "+
					"or a launch could read the database", cfg.Database)
		}
	}
	ports := slices.Clone(reservedPorts)
	slices.Sort(ports)
	return cordon.Config{
		RunsRoot:          filepath.Join(state, cordonRunsDir),
		Home:              account.Home,
		OwnerClaudeConfig: filepath.Join(account.Home, ".claude"),
		Projects:          projects,
		ProtectedRoots:    slices.Compact(roots),
		UserTemp:          account.UserTemp,
		UserCache:         account.UserCache,
		ReservedPorts:     slices.Compact(ports),
		AgentCLI:          cli,
		AgentCLISHA256:    cfg.AgentCLISHA256,
		CodexCLI:          codexCLI,
		CodexCLISHA256:    cfg.CodexCLISHA256,
		Path:              cordon.LaunchPath(filepath.Dir(cli), account.Home),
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

func proveCordon(ctx context.Context, suite *cordon.Suite) error { return suite.Full(ctx) }

type ComposedCordon struct {
	Backend *cordon.Backend
}

func ComposeCordonBackend(
	ctx context.Context, proofs *cordonProofs, config cordon.Config, seeder cordon.Seeder,
	prove func(context.Context, *cordon.Suite) error, opts ...cordon.SuiteOption,
) (*ComposedCordon, error) {
	backend, err := cordon.New(config, seeder)
	if err != nil {
		return nil, fmt.Errorf("configure the cordon: %w", err)
	}
	suite, err := cordon.NewSuite(backend,
		append([]cordon.SuiteOption{cordon.WithConformanceRecorder(proofs.Recorder(domain.DaemonHostID))}, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("configure the cordon: %w", err)
	}
	if err := proofs.Add(ctx, domain.DaemonHostID, domain.BackendCordonedHostProcess,
		provingSuite{suite: suite, prove: prove}, backend.ConfigurationDigest); err != nil {
		return nil, fmt.Errorf("run the cordon's conformance pass: %w", err)
	}
	return &ComposedCordon{Backend: backend}, nil
}

type provingSuite struct {
	suite *cordon.Suite
	prove func(context.Context, *cordon.Suite) error
}

func (s provingSuite) Full(ctx context.Context) error           { return s.prove(ctx, s.suite) }
func (s provingSuite) ProbeBeforeJob(ctx context.Context) error { return s.suite.ProbeBeforeJob(ctx) }

func (c *ComposedCordon) ConfigurationDigest() domain.Digest {
	if c == nil {
		return ""
	}
	return c.Backend.ConfigurationDigest()
}

func composeConfiguredCordon(
	ctx context.Context, proofs *cordonProofs, cfg ClaudeDriverConfig, seeder cordon.Seeder,
) (*ComposedCordon, error) {
	if cfg.Cordon.AgentCLI == "" {
		return nil, nil
	}
	account, err := LookupCordonAccount()
	if err != nil {
		return nil, cordonCheckError(fmt.Errorf("configure the cordon: %w", err))
	}
	return composeCordonForAccount(ctx, proofs, cfg, account, seeder)
}

func composeCordonForAccount(
	ctx context.Context, proofs *cordonProofs, cfg ClaudeDriverConfig, account CordonAccount, seeder cordon.Seeder,
) (*ComposedCordon, error) {
	var ports []int
	if cfg.HostVerification.Root != "" {
		ports = macverify.Config{Slots: cfg.HostVerification.Slots, PortBase: cfg.HostVerification.PortBase}.ReservedPortList()
	}
	config, err := CordonConfig(cfg.Cordon, account, cfg.StateDir, cordonDaemonDirs(cfg), ports)
	if err != nil {
		return nil, cordonCheckError(err)
	}
	secrets, err := daemonSecrets(cfg.StateDir)
	if err != nil {
		return nil, fmt.Errorf("configure the cordon: %w", err)
	}
	composed, err := ComposeCordonBackend(ctx, proofs, config, seeder, proveCordon, cordon.WithDaemonSecrets(secrets))
	if errors.Is(err, cordon.ErrInvalidConfig) {
		return nil, cordonCheckError(err)
	}
	return composed, err
}

func cordonCheckError(err error) *HostCheckError {
	return &HostCheckError{
		Check: "cordon", Evidence: err.Error(),
		Fix: "correct the path the evidence names: a cordon field with freesided settings set -section cordon " +
			"(the -cordon-* flags on a daemon started by hand), or the daemon directory it names",
		Err: err,
	}
}

func cordonDaemonDirs(cfg ClaudeDriverConfig) []DaemonDir {
	var dirs []DaemonDir
	for _, dir := range []DaemonDir{
		{Flag: "-seed-root", Path: cfg.SeedRoot},
		{Flag: "-publication-state-dir", Path: cfg.StateRoot},
		{Flag: "-publication-credentials-dir", Path: cfg.CredentialsDir},
		{Flag: "-review-input-root", Path: cfg.ReviewInputRoot},
		{Flag: "-macverify-root", Path: cfg.HostVerification.Root},
	} {
		if dir.Path != "" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func (c *ClaudeComposition) cordonWriters() *cordon.Backend {
	if c.cordon == nil {
		return nil
	}
	return c.cordon.Backend
}

func (c *ClaudeComposition) cordonChecks() engine.CordonedCheckPorts {
	ports := engine.CordonedCheckPorts{}
	for host, gate := range c.cordonGates {
		ports[host] = gate
	}
	return ports
}
