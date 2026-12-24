package cordon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

type Backend struct {
	cfg                      Config
	class                    domain.RunnerBackendClass
	rules                    []byte
	seeder                   Seeder
	daemonPath, daemonDigest string
	newHost                  func() (hostProcesses, error)
	start                    func(processSpec) (process, error)
	startSupervisor          func(supervisorSpec) (supervisorProcess, error)
	newSimulator             func(env []string) simulatorHost
	facts                    func() (HostFacts, error)
	held                     *heldApprovals
	launcher                 string
	programs                 []string
	antigravity              antigravityPin
	consoleArgv              func(rules string) []string
	codexModels              func(context.Context) ([]byte, error)
	proveCodexClosure        func(ctx context.Context, catalog []byte, model string) error
	codexSeal                codexSeal
	exportWorkspace          func(fs.FS, string, export.Options) (export.Manifest, error)
	syncExportTree           func(string) error

	detached   chan struct{}
	detachOnce sync.Once

	proven          atomic.Bool
	proofMu         sync.Mutex
	proofGeneration uint64
	suite           atomic.Pointer[Suite]
}

var _ exec.ConfigurationBoundBackend = (*Backend)(nil)

func New(cfg Config, seeder Seeder) (*Backend, error) {
	return newBackend(cfg, domain.BackendCordonedHostProcess, seeder, hostFactsReader, func() bool { return false })
}

func NewForClass(cfg Config, class domain.RunnerBackendClass, seeder Seeder) (*Backend, error) {
	return newBackend(cfg, class, seeder, hostFactsReader, chargedToItself)
}

func newBackend(cfg Config, class domain.RunnerBackendClass, seeder Seeder,
	facts func() (HostFacts, error), charged func() bool,
) (*Backend, error) {
	if seeder == nil {
		return nil, errors.New("cordon: a seeder is required")
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	cfg = cfg.clone()
	daemonPath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("%w: daemon executable: %w", ErrInvalidConfig, err)
	}
	daemonDigest, err := fileSHA256(daemonPath)
	if err != nil {
		return nil, fmt.Errorf("%w: daemon executable: %w", ErrInvalidConfig, err)
	}
	launcher, err := filepath.EvalSymlinks(daemonPath)
	if err != nil {
		return nil, fmt.Errorf("%w: daemon executable: %w", ErrInvalidConfig, err)
	}
	held := approvalsToKeep(class, launcher, facts, charged)
	if held == nil {
		launcher = ""
	}
	rules, err := renderRules(cfg, class, launcher)
	if err != nil {
		return nil, err
	}
	b := &Backend{
		cfg: cfg, class: class, rules: rules, seeder: seeder, held: held, launcher: launcher,
		programs: programsFor(cfg, class), antigravity: antigravityCLISHA256, consoleArgv: sandboxedConsole,
		daemonPath: daemonPath, daemonDigest: daemonDigest,
		newHost: newHostProcesses, start: startExec, startSupervisor: startSupervisorExec, newSimulator: newSimulatorHost,
		facts: facts, exportWorkspace: export.Export, syncExportTree: SyncTree, detached: make(chan struct{}),
	}
	b.codexModels, b.proveCodexClosure = b.codexBundledModels, b.proveCodexClosureCLI
	return b, nil
}

func (b *Backend) Name() string { return string(b.class) }

func (b *Backend) Class() domain.RunnerBackendClass { return b.class }

func (b *Backend) Capabilities() exec.CapabilitySet {
	if b == nil || b.rules == nil || !b.proven.Load() {
		return exec.NewCapabilitySet()
	}
	return exec.NewCapabilitySet(b.classCapabilities()...)
}

func (b *Backend) classCapabilities() domain.CapabilitySnapshot {
	if b.class.Uncordoned() {
		return domain.UncordonedCapabilities(b.class)
	}
	return domain.CordonedCapabilities()
}

type conformanceConfiguration struct {
	Version           string         `json:"version"`
	Daemon            string         `json:"daemon"`
	Rules             string         `json:"rules"`
	RunsRoot          string         `json:"runs_root"`
	Home              string         `json:"home"`
	OwnerClaudeConfig string         `json:"owner_claude_config"`
	Projects          string         `json:"projects"`
	ProtectedRoots    []string       `json:"protected_roots"`
	UserTemp          string         `json:"user_temp"`
	UserCache         string         `json:"user_cache"`
	ReservedPorts     []int          `json:"reserved_ports"`
	AgentCLI          string         `json:"agent_cli"`
	LauncherSource    string         `json:"launcher_source,omitempty"`
	AgentCLISHA256    string         `json:"agent_cli_sha256"`
	AgentCLISettings  []string       `json:"agent_cli_settings"`
	AgentCLIInput     []string       `json:"agent_cli_input"`
	CodexCLI          string         `json:"codex_cli,omitempty"`
	CodexCLISHA256    string         `json:"codex_cli_sha256,omitempty"`
	Path              []string       `json:"path"`
	StallLimit        int64          `json:"stall_limit_ns"`
	EndGrace          int64          `json:"end_grace_ns"`
	EndProofTimeout   int64          `json:"end_proof_timeout_ns"`
	Class             string         `json:"class,omitempty"`
	Held              *heldApprovals `json:"held_approvals,omitempty"`
}

func (b *Backend) ConfigurationDigest() domain.Digest {
	if b == nil || b.rules == nil {
		return ""
	}
	var class string
	if b.class.Uncordoned() {
		class = string(b.class)
	}
	var launcherSource string
	if b.cfg.launcherPin {
		launcherSource = b.cfg.agentSource
	}
	body, err := json.Marshal(conformanceConfiguration{
		Version:           "freeside.cordon.conformance-configuration/v3",
		Daemon:            b.daemonPath + "@" + b.daemonDigest,
		Rules:             contentaddr.Sum(b.rules),
		RunsRoot:          b.cfg.RunsRoot,
		Home:              b.cfg.Home,
		OwnerClaudeConfig: b.cfg.OwnerClaudeConfig,
		Projects:          b.cfg.Projects,
		ProtectedRoots:    b.cfg.ProtectedRoots,
		UserTemp:          b.cfg.UserTemp,
		UserCache:         b.cfg.UserCache,
		ReservedPorts:     b.cfg.ReservedPorts,
		AgentCLI:          b.cfg.AgentCLI,
		LauncherSource:    launcherSource,
		AgentCLISHA256:    b.cfg.AgentCLISHA256,
		AgentCLISettings:  cliSettings,
		AgentCLIInput:     cliInput,
		CodexCLI:          b.cfg.CodexCLI,
		CodexCLISHA256:    b.cfg.CodexCLISHA256,
		Path:              b.cfg.Path,
		StallLimit:        int64(b.cfg.StallLimit),
		EndGrace:          int64(b.cfg.EndGrace),
		EndProofTimeout:   int64(b.cfg.EndProofTimeout),
		Class:             class,
		Held:              b.held,
	})
	if err != nil {
		panic(fmt.Sprintf("marshal cordon conformance configuration: %v", err))
	}
	return domain.Digest(contentaddr.Sum(body))
}

func (b *Backend) beginConformanceProof(record func() error) (uint64, error) {
	b.proofMu.Lock()
	defer b.proofMu.Unlock()
	b.proofGeneration++
	b.proven.Store(false)
	if record != nil {
		if err := record(); err != nil {
			return 0, err
		}
	}
	return b.proofGeneration, nil
}

func (b *Backend) concludeConformanceProof(generation uint64, proved bool, record func() error) (published bool, recordErr error) {
	b.proofMu.Lock()
	defer b.proofMu.Unlock()
	if generation != b.proofGeneration {
		return false, nil
	}
	if record != nil {
		recordErr = record()
	}
	b.proven.Store(proved && recordErr == nil)
	return true, recordErr
}

func (b *Backend) declaredGeneration() (uint64, bool) {
	b.proofMu.Lock()
	defer b.proofMu.Unlock()
	return b.proofGeneration, b.proven.Load()
}

func (b *Backend) withdrawConformance(record func() error) error {
	b.proofMu.Lock()
	defer b.proofMu.Unlock()
	b.proofGeneration++
	b.proven.Store(false)
	if record == nil {
		return nil
	}
	return record()
}

func (b *Backend) binaryReplaced() error {
	digest, err := fileSHA256(b.daemonPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %s is gone; restart the program", ErrBinaryReplaced, b.daemonPath)
	case err != nil || digest == b.daemonDigest:
		return nil
	default:
		return fmt.Errorf("%w: %s is %s on disk, but the program started as %s; restart it",
			ErrBinaryReplaced, b.daemonPath, digest, b.daemonDigest)
	}
}

const maxCLISize = 1 << 30

func fileSHA256(path string) (string, error) {
	return hashFile(path, 0)
}

func hashFile(path string, limit int64) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: the daemon's own executable, the pinned agent CLI, or a probe launch's copy
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	if limit > 0 && info.Size() > limit {
		return "", fmt.Errorf("%q exceeds the CLI size limit of %d bytes", path, limit)
	}
	return copyAndHash(f, info.Size(), io.Discard)
}

func copyAndHash(f *os.File, size int64, dst io.Writer) (string, error) {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(h, dst), io.LimitReader(f, size+1))
	if err != nil {
		return "", err
	}
	if n != size {
		return "", fmt.Errorf("%q changed size while it was read", f.Name())
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
