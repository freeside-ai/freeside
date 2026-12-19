package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordon/clicontract"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
)

const (
	cordonAdoptionDir = "cordon-adoption"

	contractClaudeModel = "claude-opus-5-5"
	contractCodexModel  = "gpt-6-codex"
	contractEffort      = "high"
)

type candidateAdapterProofs struct {
	mu     sync.Mutex
	newest map[string]domain.AdapterConformance
	count  uint64
}

func newCandidateAdapterProofs() *candidateAdapterProofs {
	return &candidateAdapterProofs{newest: map[string]domain.AdapterConformance{}}
}

func (c *candidateAdapterProofs) record(proof AdapterProof, record domain.AdapterConformance) domain.AdapterConformance {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count++
	record.Generation = c.count
	c.newest[proof.launchName()+"/"+string(record.AdapterDigest)] = record
	return record
}

func (c *candidateAdapterProofs) latest(proof AdapterProof) (domain.AdapterConformance, bool) {
	adapter, err := proof.adapter()
	if err != nil {
		return domain.AdapterConformance{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	record, found := c.newest[proof.launchName()+"/"+string(adapter.Digest)]
	return record, found
}

type candidateSuiteRecorder struct {
	mu     sync.Mutex
	newest domain.BackendConformance
}

func (r *candidateSuiteRecorder) RecordBackendConformance(_ context.Context, record domain.BackendConformance) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.newest = record
	return nil
}

func (r *candidateSuiteRecorder) passedOn(digest domain.Digest) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.newest.Outcome == domain.ConformancePassed && r.newest.ConfigurationDigest == digest
}

type cordonAdoptionFailure struct {
	reason domain.CordonAdoptionReason
	err    error
}

func adoptionFailure(reason domain.CordonAdoptionReason, format string, args ...any) error {
	return &cordonAdoptionFailure{reason: reason, err: fmt.Errorf(format, args...)}
}

func (f *cordonAdoptionFailure) Error() string { return f.err.Error() }

func (f *cordonAdoptionFailure) Unwrap() error { return f.err }

type cordonCandidateProver struct {
	live     *CordonAdapterProof
	serving  *ComposedCordon
	desktop  *hostDesktop
	home     string
	stateDir string
	compose  func(domain.CordonSettings, cordon.ConformanceRecorder) (*cordon.Backend, *cordon.Suite, error)
}

func (p *cordonCandidateProver) adapterProof(backend *cordon.Backend) *CordonAdapterProof {
	return &CordonAdapterProof{
		Store: p.live.Store, Selection: p.live.Selection, ReadToken: p.live.ReadToken,
		CodexAccess: p.live.CodexAccess, CodexWriterAccess: p.live.CodexWriterAccess,
		SeedRoot: p.live.SeedRoot, Base: p.live.Base, RequireProof: p.live.RequireProof,
		Logger: p.live.Logger.With("candidate", true),
		Hosts: []CordonProofHost{{
			ID: domain.DaemonHostID, Launcher: backend, Configuration: backend.ConfigurationDigest,
		}},
		Reviewer: backend, CodexWriter: backend,
		StateDir: filepath.Join(p.stateDir, cordonAdoptionDir), candidate: newCandidateAdapterProofs(),
	}
}

func (p *cordonCandidateProver) recover(ctx context.Context) error {
	return p.adapterProof(p.serving.Backend).Recover(ctx)
}

func (p *cordonCandidateProver) configuration(settings domain.CordonSettings) (domain.Digest, error) {
	backend, _, err := p.compose(settings, nil)
	if err != nil {
		return "", err
	}
	return backend.ConfigurationDigest(), nil
}

func (p *cordonCandidateProver) prove(
	ctx context.Context, settings domain.CordonSettings, build cordon.RetainedCLI,
) (domain.Digest, error) {
	recorder := &candidateSuiteRecorder{}
	backend, suite, err := p.compose(settings, recorder)
	if err != nil {
		return "", adoptionFailure(domain.CordonAdoptionProofUnavailable, "configure the candidate's cordon: %w", err)
	}
	adapters := p.adapterProof(backend)
	if !slices.ContainsFunc(adapters.launchProofs(ctx), func(launch cordonedLaunchProof) bool { return launch.vendor == build.Vendor }) {
		return "", adoptionFailure(domain.CordonAdoptionProofUnavailable,
			"no launch on this host uses the %s CLI, so nothing can prove it", build.Vendor)
	}
	if err := p.checkContract(ctx, build); err != nil {
		return "", err
	}
	if err := p.proveSuite(ctx, suite); err != nil {
		return "", err
	}
	digest := backend.ConfigurationDigest()
	if !recorder.passedOn(digest) {
		return "", adoptionFailure(domain.CordonAdoptionProofUnavailable, "the host configuration changed during the candidate's proof")
	}
	return digest, proveLaunches(ctx, adapters, digest)
}

func (p *cordonCandidateProver) checkContract(ctx context.Context, build cordon.RetainedCLI) error {
	err := clicontract.Check(ctx, p.stateDir, clicontract.Subject{
		Vendor: build.Vendor, CLI: build.Path, Build: build.Build(), OwnerHome: p.home,
		Schema: reviewjournal.ReviewFindingsJSONSchema,
		Args: func(launch clicontract.Launch) ([]string, error) {
			return contractArgs(ctx, build.Vendor, launch)
		},
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, clicontract.ErrBroken):
		return adoptionFailure(domain.CordonAdoptionContractFailed, "%w", err)
	}
	return adoptionFailure(domain.CordonAdoptionProofUnavailable, "check the CLI's behavior: %w", err)
}

func contractArgs(ctx context.Context, vendor domain.AgentVendor, launch clicontract.Launch) ([]string, error) {
	if vendor == domain.AgentVendorCodex {
		return codex.CordonReviewArgs(contractCodexModel, contractEffort, launch.Checkout, launch.Schema)
	}
	writer, _, err := claude.CordonConformanceLaunch(ctx, claude.CordonConformanceInput{
		Task:   claude.ConformanceTask{ReadNonce: "contract", InstructionNonce: "contract"},
		Launch: domain.StageNameImplementation, InvocationID: "cli-contract", Identity: "cli-contract",
		RouteModelID: contractClaudeModel, NativeEffort: contractEffort,
	})
	if err != nil {
		return nil, err
	}
	args := slices.Clone(writer.Args)
	at := slices.Index(args, "--session-id")
	if at < 0 || at+1 == len(args) {
		return nil, errors.New("the writer's launch names no session")
	}
	args[at+1] = launch.Session
	return cordon.AgentArgs(launch.Instructions, args), nil
}

func (p *cordonCandidateProver) proveSuite(ctx context.Context, suite *cordon.Suite) error {
	if err := p.desktop.take(ctx); err != nil {
		return err
	}
	defer p.desktop.release()
	used, err := p.desktop.inUse(ctx)
	if err != nil {
		return adoptionFailure(domain.CordonAdoptionProofUnavailable, "%w", err)
	}
	if used {
		return adoptionFailure(domain.CordonAdoptionProofUnavailable, "a run is using the host's desktop")
	}
	if err := suite.HostRefusal(); err != nil {
		return adoptionFailure(domain.CordonAdoptionProofUnavailable, "the host isn't ready to prove a build: %w", err)
	}
	err = suite.Full(ctx)
	var failed *cordon.ConformanceFailure
	switch {
	case err == nil || ctx.Err() != nil:
		return err
	case errors.As(err, &failed) && (failed.Check == cordon.CheckDesktop || failed.Check == cordon.CheckApprovals):
		return adoptionFailure(domain.CordonAdoptionProofUnavailable, "%w", err)
	case errors.As(err, &failed), errors.Is(err, cordon.ErrRunEndUnproven):
		return adoptionFailure(domain.CordonAdoptionConformanceFailed, "%w", err)
	}
	return adoptionFailure(domain.CordonAdoptionProofUnavailable, "%w", err)
}

func proveLaunches(ctx context.Context, adapters *CordonAdapterProof, digest domain.Digest) error {
	if _, err := adapters.Selection(ctx); err != nil {
		return adoptionFailure(domain.CordonAdoptionProofUnavailable, "choose the agents that prove the launches: %w", err)
	}
	if err := adapters.Prove(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return adoptionFailure(domain.CordonAdoptionProofUnavailable, "%w", err)
	}
	for _, launch := range adapters.launchProofs(ctx) {
		record, found, expected, err := latestAdapterProof(ctx, adapters.Store, launch.proof)
		if err != nil {
			return err
		}
		if !found {
			return adoptionFailure(domain.CordonAdoptionProofUnavailable,
				"no subscription could prove the %s %s launch", launch.vendor, launch.launch())
		}
		if !adapterProofRowStands(record, found, expected) {
			return adoptionFailure(domain.CordonAdoptionLaunchProofFailed,
				"the %s %s launch fell short of its proof", launch.vendor, launch.launch())
		}
		on := map[cordonProofObservation]struct{}{{host: domain.DaemonHostID, digest: digest}: {}}
		if !maps.Equal(adapters.ranOn[launch.key()], on) {
			return adoptionFailure(domain.CordonAdoptionProofUnavailable,
				"the host configuration changed during the %s %s launch's proof", launch.vendor, launch.launch())
		}
	}
	return nil
}

func (p *cordonCandidateProver) confirm(ctx context.Context, started time.Time) (confirmed bool, err error) {
	digest := p.serving.ConfigurationDigest()
	status, err := runningCordonStatus(ctx, p.live.Store, p.serving, started)
	if err != nil {
		return false, err
	}
	switch status.Proof {
	case domain.ConformancePassed:
	case domain.ConformanceFailed:
		return false, adoptionFailure(domain.CordonAdoptionConformanceFailed, "the host's conformance pass failed")
	case domain.ConformanceSuperseded, "":
		return false, nil
	}
	launches := p.launchesDecidingAnUpdate(ctx)
	standing, unbound, err := p.launchesWithoutProofHere(ctx, launches)
	if err != nil {
		return false, err
	}
	if !standing {
		return false, p.launchFailedSince(ctx, launches, started)
	}
	if len(unbound) == 0 {
		return true, nil
	}
	err = proveLaunches(ctx, p.adapterProof(p.serving.Backend), digest)
	return err == nil, err
}

func (p *cordonCandidateProver) launchesDecidingAnUpdate(ctx context.Context) []cordonedLaunchProof {
	return slices.DeleteFunc(p.live.launchProofs(ctx), func(launch cordonedLaunchProof) bool {
		return launch.vendor == domain.AgentVendorAntigravity
	})
}

func (p *cordonCandidateProver) launchFailedSince(
	ctx context.Context, launches []cordonedLaunchProof, started time.Time,
) error {
	for _, launch := range launches {
		record, found, _, err := latestAdapterProof(ctx, p.live.Store, launch.proof)
		if err != nil {
			return err
		}
		if found && record.Outcome == domain.ConformanceFailed && !record.ProvedAt.Before(started) {
			return adoptionFailure(domain.CordonAdoptionLaunchProofFailed,
				"the %s %s launch fell short of its proof after the restart", launch.vendor, launch.launch())
		}
	}
	return nil
}

func (p *cordonCandidateProver) unconfirmed(ctx context.Context) ([]cordonedLaunchProof, error) {
	_, unbound, err := p.launchesWithoutProofHere(ctx, p.live.servedLaunches())
	return unbound, err
}

func (p *cordonCandidateProver) launchesWithoutProofHere(
	ctx context.Context, launches []cordonedLaunchProof,
) (allStand bool, unbound []cordonedLaunchProof, err error) {
	digest, bindings := p.serving.ConfigurationDigest(), p.live.readStandingBindings()
	allStand = true
	for _, launch := range launches {
		record, found, expected, err := latestAdapterProof(ctx, p.live.Store, launch.proof)
		if err != nil {
			return false, nil, err
		}
		if !adapterProofRowStands(record, found, expected) {
			allStand = false
			continue
		}
		binding, bound := bindings[launch.key()]
		if !bound || binding.Host != domain.DaemonHostID || binding.ConfigurationDigest != digest ||
			!standingCordonedProofApplies(launch.key(), record, found, expected, &binding,
				func(domain.ExecutionHostID) (domain.Digest, bool) { return digest, true }) {
			unbound = append(unbound, launch)
		}
	}
	return allStand, unbound, nil
}
