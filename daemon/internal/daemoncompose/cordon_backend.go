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

// CordonBackendConfig names the cordoned host launch backend. An empty
// AgentCLI configures none.
type CordonBackendConfig struct {
	// AgentCLI is the pinned agent CLI's absolute path, and AgentCLISHA256
	// its SHA-256 in lowercase hex.
	AgentCLI, AgentCLISHA256 string
	// Projects is the directory holding the owner's other projects.
	Projects string
	// ProtectedRoots are denied to a launch besides the daemon's state
	// directory and its other configured directories, which always are
	// (cordonDaemonDirs): every other instance root, and any other
	// directory the daemon or verification trusts.
	ProtectedRoots []string
	// StallLimit, EndGrace, and EndProofTimeout bound each launch; see
	// cordon.Config.
	StallLimit, EndGrace, EndProofTimeout time.Duration
	// Database is the daemon's -db path, which Start sets. It and the
	// files beside it (blobs, local backups, the control socket) must sit
	// inside a protected root, or no backend composes.
	Database string
}

// The cordon's default bounds on each launch: the -cordon-* duration flags'
// defaults, and the bounds a cordon composed from the cordon settings
// section runs with, since the section stores no durations (#3850).
// cordon.Config refuses a zero bound, so a configuration from settings
// must carry these.
const (
	DefaultCordonStallLimit      = 10 * time.Minute
	DefaultCordonEndGrace        = 10 * time.Second
	DefaultCordonEndProofTimeout = time.Minute
)

// CordonAccount is what the backend reads of the daemon's own account
// rather than from flags: its home, and its per-user temporary and cache
// directories.
type CordonAccount struct {
	Home, UserTemp, UserCache string
}

// LookupCordonAccount reads the account's home from the user database and
// its per-user directories from confstr, never from HOME or TMPDIR, which a
// test harness or the operator's shell may replace: the rules must name the
// directories cfprefsd and verification jobs actually use. Each is
// resolved.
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

// cordonRunsDir is the launches' directory under the daemon's state
// directory, which the backend protects, so no launch reaches another's
// control directory.
const cordonRunsDir = "cordon-runs"

// cordonRunsRoot is the cordon's runs root under the resolved state
// directory, as the cordon's configuration names it. The stage driver takes
// it whether or not a cordon is composed, so a cordoned intent's history
// stays readable after the cordon is unconfigured.
func cordonRunsRoot(stateDir string) (string, error) {
	state, err := resolveExisting("the daemon's state directory", stateDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(state, cordonRunsDir), nil
}

// cordonScanDir is where cordonGate scans a failed run's transcript, under
// the daemon's state directory, which the backend denies to every launch.
const cordonScanDir = "cordon-scan"

// DaemonDir is one of the daemon's configured directories, which the
// cordon denies to every launch, with the flag that names it.
type DaemonDir struct{ Flag, Path string }

// CordonConfig builds the backend's configuration from cfg, the account,
// the daemon's state directory and its other configured directories, and
// the macOS verification executor's reserved ports. Paths are resolved
// here, so the rules and the configuration digest name what a launch would
// really reach; a directory that doesn't exist is refused by its flag.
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
		Path:              cordon.LaunchPath(filepath.Dir(cli), account.Home),
		StallLimit:        cfg.StallLimit,
		EndGrace:          cfg.EndGrace,
		EndProofTimeout:   cfg.EndProofTimeout,
	}, nil
}

// inside reports whether path is root or lies under it; both are resolved.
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

// proveCordon runs the suite's full pass.
func proveCordon(ctx context.Context, suite *cordon.Suite) error { return suite.Full(ctx) }

// ComposedCordon is the daemon's host's cordoned launch backend.
type ComposedCordon struct {
	Backend *cordon.Backend
}

// ComposeCordonBackend builds the backend from config, attaches its suite
// with the runner's recorder for the daemon's host and opts, and adds it
// to proofs, which runs the full pass through prove (proveCordon outside
// tests). The runner is the composition's, which every named host's suite
// joins too. There is no restore: every start proves the class again, because
// the pass is cheap and a record from an earlier start says nothing about
// this host's state now. A failed pass leaves the backend declaring nothing
// and logs why; startup goes on, and unattended admission refuses the class.
// A record the store didn't take fails startup, since the durable state is
// then unknown.
//
// Tier A: it chooses which proof the backend declares from. The only
// declaration it allows is the one the suite's own recorded pass publishes,
// recorded against the daemon's host.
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

// provingSuite runs a suite's full pass through prove, the composition's
// test seam, and its probe directly.
type provingSuite struct {
	suite *cordon.Suite
	prove func(context.Context, *cordon.Suite) error
}

func (s provingSuite) Full(ctx context.Context) error           { return s.prove(ctx, s.suite) }
func (s provingSuite) ProbeBeforeJob(ctx context.Context) error { return s.suite.ProbeBeforeJob(ctx) }

// ConfigurationDigest is the composed backend's, or empty when no cordon
// is configured.
func (c *ComposedCordon) ConfigurationDigest() domain.Digest {
	if c == nil {
		return ""
	}
	return c.Backend.ConfigurationDigest()
}

// composeConfiguredCordon composes the cordon cfg.Cordon names on proofs,
// or none when it names no agent CLI. Its reserved ports are the macOS
// verification executor's, when one is configured, and its suite proves
// the daemon's SSH key and forward sockets out of a launch's reach.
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
		// The backend's own rules refuse what the section's shape allows,
		// such as a protected root inside the runs root.
		return nil, cordonCheckError(err)
	}
	return composed, err
}

// cordonCheckError names a cordon the host can't configure as the cordon
// check, so a daemon composed from stored settings serves driverless with a
// card naming the section to fix (namedCompositionFailure). The evidence
// names the path at fault, which may be a daemon directory the cordon
// protects rather than a cordon field. The suite's own failures are not
// named here: an unwritten conformance record is not a settings fault.
func cordonCheckError(err error) *HostCheckError {
	return &HostCheckError{
		Check: "cordon", Evidence: err.Error(),
		Fix: "correct the path the evidence names: a cordon field with freesided settings set -section cordon " +
			"(the -cordon-* flags on a daemon started by hand), or the daemon directory it names",
		Err: err,
	}
}

// cordonDaemonDirs are the daemon's configured directories besides its
// state directory, each denied to a launch whatever the operator passes as
// -cordon-protected-root: the exact-base checkouts, the GitHub App
// authority and its credentials, the reviewer's credential snapshots, and
// the macOS verification executor's root. The rule file allows by default,
// so a directory left off would be readable to the writer. An unset one is
// skipped.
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

// cordonWriters is the cordon admission places cordoned writer attempts on,
// nil when the composition configures none.
func (c *ClaudeComposition) cordonWriters() *cordon.Backend {
	if c.cordon == nil {
		return nil
	}
	return c.cordon.Backend
}

// cordonChecks are the ports check launches run through: the gate of every
// composed host, the daemon's among them when a cordon is configured.
func (c *ClaudeComposition) cordonChecks() engine.CordonedCheckPorts {
	ports := engine.CordonedCheckPorts{}
	for host, gate := range c.cordonGates {
		ports[host] = gate
	}
	return ports
}
