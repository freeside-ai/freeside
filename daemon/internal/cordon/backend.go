package cordon

import (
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

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

// Backend runs writer launches of one class under the cordon, on the host
// it runs on. Construct it with New or NewForClass; the zero value declares
// nothing and has no configuration digest. Two backends of different classes
// may share one RunsRoot: a run's directory is its own, and what a backend
// does to a run that already started (Export, Recover, Started,
// RequestCancellation, ReleaseFinished) reads the run's records alone, so
// either does it.
type Backend struct {
	cfg Config
	// class is what the backend launches: it fixes the rule file, the
	// declaration's capabilities, and, for an uncordoned class, part of the
	// configuration digest.
	class  domain.RunnerBackendClass
	rules  []byte
	seeder Seeder
	// daemonPath and daemonDigest are the executable this process started
	// as. The digest enters ConfigurationDigest, and a probe launch runs a
	// copy of that path only once the copy hashes to it, so the probe is the
	// binary a proof is bound to.
	daemonPath, daemonDigest string
	// newHost, start, and startSupervisor are the run-end proof's kernel
	// queries, the process starter recovery's canary uses, and the
	// supervisor starter; tests replace them.
	newHost         func() (hostProcesses, error)
	start           func(processSpec) (process, error)
	startSupervisor func(supervisorSpec) (supervisorProcess, error)
	// newSimulator is the Simulator under an environment, for recovery's
	// device step; tests replace it.
	newSimulator func(env []string) simulatorHost
	// facts reads the approvals the program that starts runs holds
	// (hostfacts.go). New sets the real reader, and only this package's
	// tests replace it.
	facts func() (HostFacts, error)
	// held are the approvals the program that starts runs held when the
	// backend was built, and nil when the backend keeps none from its runs
	// (approvals.go). With it nil, nothing about a launch changes.
	held *heldApprovals
	// launcher is daemonPath with its symlinks resolved, the path the rule
	// file denies while held is set.
	launcher string
	// programs are the programs a run can start whose approvals each launch
	// asks about (programs.go), and none for an uncordoned class. Only this
	// package's tests replace them.
	programs []string

	// detached closes once Detach runs.
	detached   chan struct{}
	detachOnce sync.Once

	// proven is the declaration: set only by a recorded, generation-current
	// passing Suite.Full.
	proven atomic.Bool
	// proofMu makes the generation check and the publication one decision,
	// so a pass that a newer pass or a pre-job failure superseded never
	// publishes over it.
	proofMu         sync.Mutex
	proofGeneration uint64
	// suite is the conformance suite NewSuite attached, which runs the
	// pre-job probe of a launch that requires proof.
	suite atomic.Pointer[Suite]
}

// Compile-time contract assertion (exec package convention).
var _ exec.ConfigurationBoundBackend = (*Backend)(nil)

// New is NewForClass for the cordoned class as the daemon runs it on its own
// host. It keeps no approvals from its runs, so while the daemon's program
// holds one that host runs no cordoned work (docs/plan.md §5.7, Host states).
func New(cfg Config, seeder Seeder) (*Backend, error) {
	return newBackend(cfg, domain.BackendCordonedHostProcess, seeder, hostFactsReader, func() bool { return false })
}

// NewForClass validates cfg and renders class's rule file once, so every
// launch the backend runs uses the same bytes. The backend declares nothing
// until a Suite's Full pass is recorded. A class with no rule file is
// refused.
//
// A cordoned backend also reads the approvals the host launcher, which builds
// it, holds, and keeps the ones it finds from every run (approvals.go). It reads
// them once, so a program that gains or loses one restarts before its
// cordoned launches run again.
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
	return &Backend{
		cfg: cfg, class: class, rules: rules, seeder: seeder, held: held, launcher: launcher,
		programs:   programsFor(cfg, class),
		daemonPath: daemonPath, daemonDigest: daemonDigest,
		newHost: newHostProcesses, start: startExec, startSupervisor: startSupervisorExec, newSimulator: newSimulatorHost,
		facts: facts, detached: make(chan struct{}),
	}, nil
}

// Name identifies the backend by its runner class, so the name admission
// uses and the class conformance records name can't drift.
func (b *Backend) Name() string { return string(b.class) }

// Class is the runner class the backend launches.
func (b *Backend) Class() domain.RunnerBackendClass { return b.class }

// Capabilities returns the class's declaration: empty until a recorded,
// passing Suite.Full for this configuration, then the class's
// capabilities. A newer pass beginning or a failed pre-job probe empties it
// again. Declaring admits nothing by itself: unattended admission also
// needs the durable passed record for this ConfigurationDigest (#3472).
func (b *Backend) Capabilities() exec.CapabilitySet {
	if b == nil || b.rules == nil || !b.proven.Load() {
		return exec.NewCapabilitySet()
	}
	return exec.NewCapabilitySet(b.classCapabilities()...)
}

// classCapabilities are what a pass of the backend's class proves.
func (b *Backend) classCapabilities() domain.CapabilitySnapshot {
	if b.class.Uncordoned() {
		return domain.UncordonedCapabilities(b.class)
	}
	return domain.CordonedCapabilities()
}

type conformanceConfiguration struct {
	Version string `json:"version"`
	// Daemon is the probe binary: the executable this process started as,
	// by path and digest.
	Daemon            string   `json:"daemon"`
	Rules             string   `json:"rules"`
	RunsRoot          string   `json:"runs_root"`
	Home              string   `json:"home"`
	OwnerClaudeConfig string   `json:"owner_claude_config"`
	Projects          string   `json:"projects"`
	ProtectedRoots    []string `json:"protected_roots"`
	UserTemp          string   `json:"user_temp"`
	UserCache         string   `json:"user_cache"`
	ReservedPorts     []int    `json:"reserved_ports"`
	AgentCLI          string   `json:"agent_cli"`
	AgentCLISHA256    string   `json:"agent_cli_sha256"`
	AgentCLISettings  []string `json:"agent_cli_settings"`
	AgentCLIInput     []string `json:"agent_cli_input"`
	Path              []string `json:"path"`
	StallLimit        int64    `json:"stall_limit_ns"`
	EndGrace          int64    `json:"end_grace_ns"`
	EndProofTimeout   int64    `json:"end_proof_timeout_ns"`
	// Class is set for an uncordoned class only, so a cordoned digest is
	// what it was before a second class had one.
	Class string `json:"class,omitempty"`
	// Held is set only while the backend keeps approvals from its runs, so
	// a pass over a program that held none, or others, proves nothing for
	// it.
	Held *heldApprovals `json:"held_approvals,omitempty"`
}

// ConfigurationDigest is the stable identity of the configuration a
// conformance pass proves: the daemon executable, the agent CLI's fixed
// settings and input format, and every Config field, with the rule file entered by its
// digest, an uncordoned class's name, and the approvals the backend keeps
// from its runs.
func (b *Backend) ConfigurationDigest() domain.Digest {
	if b == nil || b.rules == nil {
		return ""
	}
	var class string
	if b.class.Uncordoned() {
		class = string(b.class)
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
		AgentCLISHA256:    b.cfg.AgentCLISHA256,
		AgentCLISettings:  cliSettings,
		AgentCLIInput:     cliInput,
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

// beginConformanceProof starts a new proof generation: it clears the
// declaration and, still under the guard, runs the durable superseding step
// (nil with no recorder). A failed superseding append aborts the begin with
// the declaration cleared, the safe direction.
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

// concludeConformanceProof runs a pass's durable record step and then
// publishes its result, both under the guard and only while generation is
// still current, so an older pass that finishes last records and publishes
// nothing. The record runs first and a failed record publishes false: the
// declaration is never observable before the pass's own row is
// durable-latest. published reports whether generation was still current.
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

// declaredGeneration reports the current proof generation and whether it
// declares the class, read together under the guard.
func (b *Backend) declaredGeneration() (uint64, bool) {
	b.proofMu.Lock()
	defer b.proofMu.Unlock()
	return b.proofGeneration, b.proven.Load()
}

// withdrawConformance clears the declaration after a pre-job probe failed,
// and runs the durable failure step under the guard. It moves to a new
// generation, so a pass that began before the failure can't publish over
// it. Only a new Full pass declares again.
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

// binaryReplaced returns ErrBinaryReplaced when the executable on disk is
// gone or isn't the one this process started as. A read that fails otherwise
// says neither, and returns nil: what runs the executable reports it.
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

// fileSHA256 is the SHA-256 of the file at path, in lowercase hex.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the daemon's own executable, the pinned agent CLI, or a probe launch's copy
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
