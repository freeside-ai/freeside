package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
)

const (
	cordonScanDir   = "cordon-scan"
	cordonHostCheck = "cordon"
)

func proveCordon(ctx context.Context, suite *cordon.Suite) error { return suite.Full(ctx) }

type ComposedCordon struct {
	Backend *cordon.Backend

	mu       sync.Mutex
	versions map[domain.AgentVendor]domain.CLIVersion
}

func (c *ComposedCordon) reportVersion(vendor domain.AgentVendor, version domain.CLIVersion) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.versions == nil {
		c.versions = map[domain.AgentVendor]domain.CLIVersion{}
	}
	c.versions[vendor] = version
}

func (c *ComposedCordon) runningVersions() map[domain.AgentVendor]domain.CLIVersion {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.versions)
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
	account, err := cordon.LookupAccount()
	if err != nil {
		return nil, cordonCheckError(fmt.Errorf("configure the cordon: %w", err))
	}
	return composeCordonForAccount(ctx, proofs, cfg, account, seeder)
}

func composeCordonForAccount(
	ctx context.Context, proofs *cordonProofs, cfg ClaudeDriverConfig, account cordon.Account, seeder cordon.Seeder,
) (*ComposedCordon, error) {
	config, secrets, err := daemonCordonConfig(cfg, account)
	if err != nil {
		return nil, err
	}
	composed, err := ComposeCordonBackend(ctx, proofs, config, seeder, proveCordon, cordon.WithDaemonSecrets(secrets))
	if errors.Is(err, cordon.ErrInvalidConfig) {
		return nil, cordonCheckError(err)
	}
	return composed, err
}

func daemonCordonConfig(cfg ClaudeDriverConfig, account cordon.Account) (cordon.Config, cordon.DaemonSecrets, error) {
	var ports []int
	if cfg.HostVerification.Root != "" {
		ports = macverify.Config{Slots: cfg.HostVerification.Slots, PortBase: cfg.HostVerification.PortBase}.ReservedPortList()
	}
	config, err := cordon.NewDaemonConfig(cfg.Cordon, account, cfg.StateDir, cordonDaemonDirs(cfg), ports)
	if err != nil {
		return cordon.Config{}, cordon.DaemonSecrets{}, cordonCheckError(err)
	}
	secrets, err := daemonSecrets(cfg.StateDir)
	if err != nil {
		return cordon.Config{}, cordon.DaemonSecrets{}, fmt.Errorf("configure the cordon: %w", err)
	}
	return config, secrets, nil
}

func composeCandidateCordon(
	cfg ClaudeDriverConfig, account cordon.Account, seeder cordon.Seeder, settings domain.CordonSettings,
	recorder cordon.ConformanceRecorder,
) (*cordon.Backend, *cordon.Suite, error) {
	database := cfg.Cordon.Database
	cfg.Cordon = newCordonBackendConfig(&settings)
	cfg.Cordon.Database = database
	config, secrets, err := daemonCordonConfig(cfg, account)
	if err != nil {
		return nil, nil, err
	}
	backend, err := cordon.New(config, seeder)
	if err != nil {
		return nil, nil, err
	}
	suite, err := cordon.NewSuite(backend, cordon.WithConformanceRecorder(recorder), cordon.WithDaemonSecrets(secrets))
	return backend, suite, err
}

func newCordonCandidateProver(
	cfg ClaudeDriverConfig, live *CordonAdapterProof, serving *ComposedCordon, desktop *hostDesktop, seeder cordon.Seeder,
) (*cordonCandidateProver, error) {
	account, err := cordon.LookupAccount()
	if err != nil {
		return nil, cordonCheckError(fmt.Errorf("configure the cordon: %w", err))
	}
	return &cordonCandidateProver{
		live: live, serving: serving, desktop: desktop, home: account.Home, stateDir: cfg.StateDir,
		compose: func(
			settings domain.CordonSettings, recorder cordon.ConformanceRecorder,
		) (*cordon.Backend, *cordon.Suite, error) {
			return composeCandidateCordon(cfg, account, seeder, settings, recorder)
		},
	}, nil
}

func cordonCheckError(err error) *HostCheckError {
	return &HostCheckError{
		Check: cordonHostCheck, Evidence: err.Error(),
		Fix: "correct the path the evidence names: a cordon field with freesided settings set -section cordon " +
			"(the -cordon-* flags on a daemon started by hand), or the daemon directory it names",
		Err: err,
	}
}

func cordonDaemonDirs(cfg ClaudeDriverConfig) []cordon.DaemonDir {
	var dirs []cordon.DaemonDir
	for _, dir := range []cordon.DaemonDir{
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
