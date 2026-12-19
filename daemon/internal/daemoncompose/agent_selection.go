package daemoncompose

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

type AdapterConformanceLeaser struct {
	*wardstore.Leaser
	Store    *store.Store
	mu       sync.RWMutex
	bindings map[domain.InvocationID]engine.RoleAgent
}

func (l *AdapterConformanceLeaser) AuthStoreVolume(ctx context.Context, identity domain.AuthIdentityID, holder domain.InvocationID) (string, error) {
	l.mu.RLock()
	agent, bound := l.bindings[holder]
	l.mu.RUnlock()
	if !bound {
		return l.Leaser.AuthStoreVolume(ctx, identity, holder)
	}
	if agent.Identity.ID != identity {
		return "", fmt.Errorf("adapter conformance holder belongs to another identity")
	}
	var volume string
	err := l.Store.Read(ctx, func(tx *store.ReadTx) error {
		enrollment, err := tx.GetClientEnrollment(ctx, agent.Enrollment.ID)
		if err != nil {
			return err
		}
		if enrollment.AuthIdentityID != identity {
			return fmt.Errorf("adapter conformance enrollment belongs to another identity")
		}
		generation, err := tx.GetEnrollmentGeneration(ctx, agent.Enrollment.ID, agent.Generation.Ordinal)
		if err != nil {
			return err
		}
		volume = generation.AuthStoreVolume
		return nil
	})
	return volume, err
}

func (l *AdapterConformanceLeaser) Bind(id domain.InvocationID, agent engine.RoleAgent) func() {
	l.mu.Lock()
	if l.bindings == nil {
		l.bindings = make(map[domain.InvocationID]engine.RoleAgent)
	}
	l.bindings[id] = agent
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		delete(l.bindings, id)
		l.mu.Unlock()
	}
}

type AdapterProof struct {
	Class   domain.RunnerBackendClass
	Launch  *domain.StageName
	adapter func() (domain.AdapterFragment, error)

	candidate *candidateAdapterProofs
}

var WardAdapterProof = AdapterProof{
	Class: domain.BackendFreshVMReadOnlyVolumeHandoff, adapter: agentbaseline.ClaudeWardAdapter,
}

func CordonedAdapterProof(launch domain.StageName) AdapterProof {
	return AdapterProof{Class: domain.BackendCordonedHostProcess, Launch: &launch, adapter: agentbaseline.ClaudeWardAdapter}
}

func (p AdapterProof) provable(adapter domain.AdapterFragment) domain.LaunchCapabilitySet {
	return domain.LaunchCapabilitiesProvableUnder(p.Class, adapter.LaunchCapabilities)
}

var reviewLaunchWaivers = []domain.LaunchCapability{domain.LaunchCapAuxiliaryInferenceControl}

func launchWaivers(stage domain.StageName) []domain.LaunchCapability {
	if stage == domain.StageNameReview {
		return reviewLaunchWaivers
	}
	return nil
}

func (p AdapterProof) expected(adapter domain.AdapterFragment) (domain.LaunchCapabilitySet, error) {
	if p.Launch == nil || *p.Launch != domain.StageNameReview {
		return p.provable(adapter), nil
	}
	launch, err := agentbaseline.Launch(*p.Launch)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(launch.RequiredCapabilitiesUnder(p.Class), func(capability domain.LaunchCapability) bool {
		return slices.Contains(launchWaivers(launch.Stage), capability)
	}), nil
}

const classWideLaunch = "class-wide"

func (p AdapterProof) launchName() string {
	if p.Launch == nil {
		return classWideLaunch
	}
	return string(*p.Launch)
}

func (p AdapterProof) scopedLogger(logger *slog.Logger, adapter domain.AdapterFragment) *slog.Logger {
	return logger.With("runner_class", string(p.Class), "launch", p.launchName(), "vendor", string(adapter.Vendor))
}

func (p AdapterProof) admittedStages() []domain.StageName {
	if p.Launch != nil {
		return []domain.StageName{*p.Launch}
	}
	return []domain.StageName{domain.StageNameImplementation, domain.StageNameSpecification}
}

type LaunchHold struct {
	RunnerClass domain.RunnerBackendClass
	Launch      domain.StageName
	ClassWide   bool
	Reason      string
}

func (p AdapterProof) holds(
	adapter domain.Digest, record domain.AdapterConformance, found bool,
) ([]LaunchHold, error) {
	var holds []LaunchHold
	for _, stage := range p.admittedStages() {
		launch, err := agentbaseline.Launch(stage)
		if err != nil {
			return nil, err
		}
		reason := fmt.Sprintf("adapter %s has no conformance record for the %s launch under %s", adapter, stage, p.Class)
		if found {
			err := domain.ValidateAdapterLaunchCoverage(record, adapter, p.Class, launch, launchWaivers(stage)...)
			if err == nil {
				continue
			}
			reason = err.Error()
		}
		holds = append(holds, LaunchHold{RunnerClass: p.Class, Launch: stage, ClassWide: p.Launch == nil, Reason: reason})
	}
	return holds, nil
}

func ClaudeAdapterProofsFor(classes []domain.RunnerBackendClass) []AdapterProof {
	var proofs []AdapterProof
	if slices.Contains(classes, domain.BackendFreshVMReadOnlyVolumeHandoff) {
		proofs = append(proofs, WardAdapterProof)
	}
	if slices.Contains(classes, domain.BackendCordonedHostProcess) {
		proofs = append(proofs, cordonedWriterProof, cordonedSpecificationProof, cordonedReviewProof)
	}
	return proofs
}

func ClaudeLaunchHolds(ctx context.Context, tx *store.ReadTx, proofs []AdapterProof) ([]LaunchHold, error) {
	var holds []LaunchHold
	for _, proof := range proofs {
		adapter, err := proof.adapter()
		if err != nil {
			return nil, err
		}
		record, found, err := tx.LatestAdapterConformance(ctx, adapter.Digest, proof.Class, proof.Launch)
		if err != nil {
			return nil, fmt.Errorf("read the adapter's newest %s %s proof: %w", proof.Class, proof.launchName(), err)
		}
		held, err := proof.holds(adapter.Digest, record, found)
		if err != nil {
			return nil, err
		}
		holds = append(holds, held...)
	}
	return holds, nil
}

func RecordObservedAdapterConformance(
	ctx context.Context, st *store.Store, proof AdapterProof,
	observed domain.LaunchCapabilitySet, runErr error, provedAt time.Time,
) error {
	_, err := recordObservedAdapterConformance(ctx, st, proof, observed, runErr, provedAt)
	return err
}

func recordObservedAdapterConformance(
	ctx context.Context, st *store.Store, proof AdapterProof,
	observed domain.LaunchCapabilitySet, runErr error, provedAt time.Time,
) (domain.AdapterConformance, error) {
	adapter, err := proof.adapter()
	if err != nil {
		return domain.AdapterConformance{}, err
	}
	input := domain.AdapterConformanceInput{
		AdapterDigest: adapter.Digest, RunnerClass: proof.Class, Launch: proof.Launch,
		Outcome: domain.ConformanceFailed, ProvedAt: provedAt,
	}
	if runErr == nil {
		input.Outcome = domain.ConformancePassed
		provable := proof.provable(adapter)
		for _, capability := range observed {
			if provable.Has(capability) {
				input.ProvedCapabilities = append(input.ProvedCapabilities, capability)
			}
		}
	}
	record, err := domain.NewAdapterConformance(input)
	if err != nil {
		return domain.AdapterConformance{}, err
	}
	if proof.candidate != nil {
		return proof.candidate.record(proof, record), nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := st.WriteInternal(writeCtx, func(tx *store.InternalTx) error {
		_, err := tx.RecordAdapterConformance(writeCtx, record)
		return err
	}); err != nil {
		return domain.AdapterConformance{}, err
	}
	return record, nil
}

func (p AdapterProof) logRecorded(
	logger *slog.Logger, record domain.AdapterConformance, held, covered string, args ...any,
) error {
	holds, err := p.holds(record.AdapterDigest, record, true)
	if err != nil {
		return err
	}
	if len(holds) == 0 {
		logger.Warn(covered, args...)
		return nil
	}
	stages := make([]string, 0, len(holds))
	for _, hold := range holds {
		stages = append(stages, string(hold.Launch))
	}
	logger.Warn(held, append(args, "held_launches", stages, "reason", holds[0].Reason)...)
	return nil
}

type adapterConformanceGate interface {
	Handoff(context.Context, runnerio.HandoffSpec) (*runnerio.HandoffResult, error)
}

const adapterProofBudget = 3 * time.Minute

var errAdapterProofBudget = fmt.Errorf("adapter proof passed its adapterProofBudget of %s: %w",
	adapterProofBudget, context.DeadlineExceeded)

func runAdapterConformance(ctx context.Context, gate adapterConformanceGate, input claude.ConformanceInput, authorities []string) (domain.LaunchCapabilitySet, error) {
	started := time.Now()
	ctx, cancel := context.WithTimeoutCause(ctx, adapterProofBudget, errAdapterProofBudget)
	defer cancel()
	spec, err := claude.ConformanceHandoff(ctx, input)
	if err != nil {
		return nil, err
	}
	result, err := gate.Handoff(ctx, spec)
	if result != nil && result.ExportDir != "" {
		defer func() { _ = os.RemoveAll(result.ExportDir) }()
	}
	if err != nil {
		return nil, adapterProofBudgetError(ctx, started, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, adapterProofBudgetError(ctx, started, err)
	}
	return claude.JudgeConformance(result, input.Task, input.InvocationID, authorities)
}

func adapterProofBudgetError(ctx context.Context, started time.Time, err error) error {
	if !errors.Is(context.Cause(ctx), errAdapterProofBudget) {
		return err
	}
	return &adapterProofOverranError{elapsed: time.Since(started).Round(100 * time.Millisecond), err: err}
}

type adapterProofOverranError struct {
	elapsed time.Duration
	err     error
}

func (e *adapterProofOverranError) Error() string {
	return fmt.Sprintf("adapter proof ran %s and passed its %s budget; "+
		"if the machine was loaded, the daemon retries the proof after a backoff: %v",
		e.elapsed, adapterProofBudget, e.err)
}

func (e *adapterProofOverranError) Unwrap() error { return e.err }

func adapterProofRetryable(err error) bool {
	switch e := err.(type) { //nolint:errorlint // walks the chain itself: errors.As would take one overran member of a join for the whole
	case nil:
		return false
	case *adapterProofOverranError, *cordonProofRetryError:
		return true
	case interface{ Unwrap() []error }:
		members := e.Unwrap()
		for _, member := range members {
			if !adapterProofRetryable(member) {
				return false
			}
		}
		return len(members) > 0
	case interface{ Unwrap() error }:
		return adapterProofRetryable(e.Unwrap())
	}
	return false
}

func proveClaudeAdapter(
	ctx context.Context, st *store.Store, logger *slog.Logger, backend *ward.Backend, cfg ClaudeDriverConfig,
	image domain.ImageRef, base domain.BaseRevision, leaser *AdapterConformanceLeaser,
) error {
	selection, err := LoadAgentSelection(ctx, cfg)
	if err != nil {
		return RecordObservedAdapterConformance(ctx, st, WardAdapterProof, nil, err, time.Now().UTC())
	}
	return ProveSelectedAdapter(ctx, st, logger, WardAdapterProof, domain.RoleImplementer, *selection, func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
		return observeClaudeAdapter(ctx, backend, cfg, image, base, leaser, agent)
	})
}

func ProveSelectedAdapter(
	ctx context.Context, st *store.Store, logger *slog.Logger, proof AdapterProof, role domain.RoleName,
	selection engine.AgentSelection, observe func(engine.RoleAgent) (domain.LaunchCapabilitySet, error),
) error {
	adapter, err := proof.adapter()
	if err != nil {
		return err
	}
	logger = proof.scopedLogger(logger, adapter)
	var candidates []engine.RoleAgent
	resolved, err := engine.ResolveRole(ctx, st, selection.Tree, role)
	if err == nil {
		resolved, err = selectForLaunch(selection, role, resolved)
	}
	switch {
	case errors.Is(err, domain.ErrGenerationIntegrityMarked):
		logger.Warn("adapter conformance skips the role's subscription: its generation is marked",
			"role", role, "error", err)
	case err != nil:
		logger.Warn("cannot resolve the role for adapter conformance", "role", role, "error", err)
		return RecordObservedAdapterConformance(ctx, st, proof, nil, err, time.Now().UTC())
	default:
		candidates = append(candidates, resolved)
	}
	substitutes, err := selection.AdapterProofSubstitutes(ctx, st, role)
	if err != nil {
		return fmt.Errorf("adapter proof substitutes: %w", err)
	}
	for _, substitute := range substitutes {
		selected, err := selectForLaunch(selection, role, substitute)
		if err != nil {
			logger.Info("adapter conformance skips a subscription whose launch does not resolve",
				"enrollment", substitute.Enrollment.ID, "error", err)
			continue
		}
		candidates = append(candidates, selected)
	}
	recheck := func(agent engine.RoleAgent) error { return recheckProofCandidate(ctx, st, agent) }
	return proveAdapterOnCandidates(ctx, st, logger, proof, candidates, recheck, observe)
}

func clientForServiceOperator(operator string) (domain.HarnessClientKind, bool) {
	switch strings.ToLower(strings.TrimSpace(operator)) {
	case "anthropic":
		return domain.HarnessClientClaudeCode, true
	case "openai":
		return domain.HarnessClientCodexCLI, true
	case "google":
		return domain.HarnessClientAntigravityCLI, true
	default:
		return "", false
	}
}

func roleLineClient(
	ctx context.Context, st *store.Store, tree agenttree.Tree, line domain.LineupSelection,
) (domain.HarnessClientKind, bool, error) {
	var (
		client domain.HarnessClientKind
		found  bool
	)
	if st != nil {
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			enrollment, err := tx.GetClientEnrollment(ctx, domain.ClientEnrollmentID(line.Names.Enrollment))
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			client, found = enrollment.HarnessClient, true
			return nil
		}); err != nil {
			return "", false, err
		}
	}
	if found {
		return client, true, nil
	}
	var matched domain.HarnessClientKind
	for _, route := range tree.Routes {
		if route.Models == nil || route.Models.Mode != domain.ModelListAllow ||
			!slices.Contains(route.Models.Models, line.Names.Model) {
			continue
		}
		routeClient, ok := clientForServiceOperator(route.Fragment.ServiceOperator)
		if !ok {
			continue
		}
		if matched != "" && matched != routeClient {
			return "", false, nil
		}
		matched = routeClient
	}
	if matched != "" {
		return matched, true, nil
	}
	return "", false, nil
}

func treeHasCodexWriterAdapter(tree agenttree.Tree) bool {
	launch, err := agentbaseline.Launch(domain.StageNameImplementation)
	if err != nil {
		return false
	}
	required := launch.RequiredCapabilitiesUnder(domain.BackendCordonedHostProcess)
	for _, adapter := range tree.Adapters {
		if adapter.Fragment.ClientKind != domain.HarnessClientCodexCLI {
			continue
		}
		if len(domain.MissingLaunchCapabilities(adapter.Fragment.LaunchCapabilities, required)) == 0 {
			return true
		}
	}
	return false
}

func ProveSelectedAdapterForRoles(
	ctx context.Context, st *store.Store, logger *slog.Logger, proof AdapterProof, roles []domain.RoleName,
	selection engine.AgentSelection, observe func(engine.RoleAgent) (domain.LaunchCapabilitySet, error),
) error {
	adapter, err := proof.adapter()
	if err != nil {
		return err
	}
	logger = proof.scopedLogger(logger, adapter)
	lineup, err := selection.Tree.ResolveLineup()
	if err != nil {
		logger.Warn("cannot resolve lineup for adapter conformance", "error", err)
		return RecordObservedAdapterConformance(ctx, st, proof, nil, err, time.Now().UTC())
	}
	var (
		candidates        []engine.RoleAgent
		seenEnrollments   = map[domain.ClientEnrollmentID]bool{}
		sawOwnVendor      bool
		ownRoleErr        error
		ownFailedRole     domain.RoleName
		unknownRoleErr    error
		unknownFailedRole domain.RoleName
	)
	addCandidate := func(agent engine.RoleAgent) {
		if seenEnrollments[agent.Enrollment.ID] {
			return
		}
		seenEnrollments[agent.Enrollment.ID] = true
		candidates = append(candidates, agent)
	}
	for _, role := range roles {
		line, ok := lineup.Line(role)
		if !ok {
			continue
		}
		client, known, err := roleLineClient(ctx, st, selection.Tree, line)
		if err != nil {
			return fmt.Errorf("read role %s enrollment for adapter proof: %w", role, err)
		}
		if known && client != adapter.ClientKind {
			continue
		}
		if known {
			sawOwnVendor = true
		}
		resolved, err := engine.ResolveRole(ctx, st, selection.Tree, role)
		if err == nil {
			if resolved.Enrollment.HarnessClient != adapter.ClientKind {
				continue
			}
			sawOwnVendor = true
			resolved, err = selectForLaunch(selection, role, resolved)
		}
		switch {
		case errors.Is(err, domain.ErrGenerationIntegrityMarked):
			logger.Warn("adapter conformance skips the role's subscription: its generation is marked",
				"role", role, "error", err)
		case err != nil:
			if known {
				if ownRoleErr == nil {
					ownRoleErr, ownFailedRole = err, role
				}
			} else if unknownRoleErr == nil {
				unknownRoleErr, unknownFailedRole = err, role
			}
		default:
			addCandidate(resolved)
		}
		substitutes, subErr := selection.AdapterProofSubstitutes(ctx, st, role)
		if subErr != nil {
			return fmt.Errorf("adapter proof substitutes: %w", subErr)
		}
		for _, substitute := range substitutes {
			if substitute.Enrollment.HarnessClient != adapter.ClientKind {
				continue
			}
			selected, selErr := selectForLaunch(selection, role, substitute)
			if selErr != nil {
				logger.Info("adapter conformance skips a subscription whose launch does not resolve",
					"enrollment", substitute.Enrollment.ID, "error", selErr)
				continue
			}
			addCandidate(selected)
		}
	}
	if len(candidates) == 0 {
		if ownRoleErr != nil {
			logger.Warn("cannot resolve the role for adapter conformance", "role", ownFailedRole, "error", ownRoleErr)
			return RecordObservedAdapterConformance(ctx, st, proof, nil, ownRoleErr, time.Now().UTC())
		}
		if !sawOwnVendor && unknownRoleErr != nil {
			logger.Warn("cannot resolve the role for adapter conformance", "role", unknownFailedRole, "error", unknownRoleErr)
			return RecordObservedAdapterConformance(ctx, st, proof, nil, unknownRoleErr, time.Now().UTC())
		}
		logger.Warn("skipping adapter conformance: no subscription could run the proof; the adapter's last record stands")
		return nil
	}
	recheck := func(agent engine.RoleAgent) error { return recheckProofCandidate(ctx, st, agent) }
	return proveAdapterOnCandidates(ctx, st, logger, proof, candidates, recheck, observe)
}

var errProofCandidateStale = errors.New("the subscription changed after the adapter proof's candidates were read")

func recheckProofCandidate(ctx context.Context, st *store.Store, agent engine.RoleAgent) error {
	return st.Read(ctx, func(tx *store.ReadTx) error {
		enrollment, err := tx.GetClientEnrollment(ctx, agent.Enrollment.ID)
		if errors.Is(err, store.ErrNotFound) {
			return errProofCandidateStale
		}
		if err != nil {
			return err
		}
		identity, err := tx.GetAuthIdentity(ctx, enrollment.AuthIdentityID)
		if err != nil {
			return err
		}
		if identity.ID != agent.Identity.ID || !identity.Enabled ||
			domain.ValidateEnrollmentIdentityBinding(identity, enrollment) != nil {
			return errProofCandidateStale
		}
		generation, err := tx.CurrentEnrollmentGenerationOn(ctx, enrollment.ID, domain.DaemonHostID)
		if err != nil {
			return err
		}
		if generation.Ordinal != agent.Generation.Ordinal {
			return errProofCandidateStale
		}
		err = tx.RequireGenerationUnmarked(ctx, enrollment.ID, generation.Ordinal)
		if errors.Is(err, domain.ErrGenerationIntegrityMarked) {
			return fmt.Errorf("%w: %w", errProofCandidateStale, err)
		}
		return err
	})
}

func selectForLaunch(selection engine.AgentSelection, role domain.RoleName, agent engine.RoleAgent) (engine.RoleAgent, error) {
	launch, err := selection.Launch(role)
	if err != nil {
		return engine.RoleAgent{}, err
	}
	adapter, err := selection.Tree.AdapterForLaunch(
		agent.Enrollment.HarnessClient, launch, agent.Line.Names.Effort, launchWaivers(launch.Stage)...)
	if err != nil {
		return engine.RoleAgent{}, err
	}
	return agent.Select(adapter)
}

func proveAdapterOnCandidates(
	ctx context.Context, st *store.Store, logger *slog.Logger, proof AdapterProof, candidates []engine.RoleAgent,
	recheck func(engine.RoleAgent) error, observe func(engine.RoleAgent) (domain.LaunchCapabilitySet, error),
) error {
	adapter, err := proof.adapter()
	if err != nil {
		return err
	}
	expected, err := proof.expected(adapter)
	if err != nil {
		return err
	}
	var (
		ran        bool
		allOverran = true
		firstSeen  domain.LaunchCapabilitySet
		firstErr   error
		firstAgent domain.ClientEnrollmentID
	)
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			break
		}
		if candidate.Adapter.Digest != adapter.Digest {
			logger.Info("adapter conformance skips a subscription whose launch uses another adapter",
				"enrollment", candidate.Enrollment.ID)
			continue
		}
		if candidate.Enrollment.RefreshStrategy != domain.RefreshOnDemand {
			if err := domain.ValidateGenerationExpiryMargin(candidate.Enrollment, candidate.Generation,
				time.Now().Add(adapterProofBudget), 0); err != nil {
				logger.Warn("adapter conformance skips a subscription whose credential does not cover the proof",
					"enrollment", candidate.Enrollment.ID, "error", err)
				continue
			}
		}
		if err := recheck(candidate); errors.Is(err, errProofCandidateStale) {
			logger.Warn("adapter conformance skips a subscription that changed while earlier proofs ran",
				"enrollment", candidate.Enrollment.ID, "error", err)
			continue
		} else if err != nil {
			return fmt.Errorf("recheck adapter proof candidate %s: %w", candidate.Enrollment.ID, err)
		}
		observed, runErr := observe(candidate)
		var unlaunched *cordonProofRetryError
		if errors.As(runErr, &unlaunched) && ran {
			record, err := recordObservedAdapterConformance(ctx, st, proof, firstSeen, firstErr, time.Now().UTC())
			if err != nil {
				return err
			}
			if err := proof.logRecorded(logger, record,
				"adapter conformance fell short on one subscription and didn't run on the next; "+
					"admission of the launch it proves held while the daemon retries it",
				"adapter conformance fell short on one subscription and didn't run on the next; "+
					"the recorded proof still covers admission while the daemon retries it",
				"enrollment", firstAgent, "error", firstErr, "unlaunched", candidate.Enrollment.ID, "unlaunched_error", runErr,
			); err != nil {
				return err
			}
			return runErr
		}
		if errors.As(runErr, &unlaunched) {
			logger.Warn("adapter conformance didn't run; the adapter's last record stands while the daemon retries it",
				"enrollment", candidate.Enrollment.ID, "error", runErr)
			return runErr
		}
		var pending *adapterRecoveryPending
		if errors.As(runErr, &pending) {
			if err := RecordObservedAdapterConformance(ctx, st, proof, observed, runErr, time.Now().UTC()); err != nil {
				return err
			}
			logger.Warn("adapter conformance failed; admission of the launch it proves held",
				"enrollment", candidate.Enrollment.ID, "error", runErr)
			return runErr
		}
		missing := domain.MissingLaunchCapabilities(domain.NewLaunchCapabilitySet(observed...), expected)
		if runErr == nil && len(missing) == 0 {
			return RecordObservedAdapterConformance(ctx, st, proof, observed, nil, time.Now().UTC())
		}
		logger.Warn("adapter conformance fell short on one subscription",
			"enrollment", candidate.Enrollment.ID, "missing", missing, "error", runErr)
		allOverran = allOverran && adapterProofRetryable(runErr)
		if !ran {
			ran, firstSeen, firstErr, firstAgent = true, observed, runErr, candidate.Enrollment.ID
		}
	}
	if !ran {
		logger.Warn("skipping adapter conformance: no subscription could run the proof; the adapter's last record stands")
		return nil
	}
	record, err := recordObservedAdapterConformance(ctx, st, proof, firstSeen, firstErr, time.Now().UTC())
	if err != nil {
		return err
	}
	if allOverran {
		logger.Warn("adapter conformance ran out its budget on every subscription; admission of the launch it proves held "+
			"while the daemon retries the proof", "enrollment", firstAgent, "error", firstErr)
		return fmt.Errorf("adapter proof ran out its budget on every subscription it ran on: %w", firstErr)
	}
	return proof.logRecorded(logger, record,
		"adapter conformance failed on every subscription; admission of the launch it proves held",
		"adapter conformance fell short on every subscription; the recorded proof still covers admission",
		"enrollment", firstAgent, "error", firstErr)
}

func observeClaudeAdapter(
	ctx context.Context, backend *ward.Backend, cfg ClaudeDriverConfig, image domain.ImageRef,
	base domain.BaseRevision, leaser *AdapterConformanceLeaser, agent engine.RoleAgent,
) (domain.LaunchCapabilitySet, error) {
	model, nativeEffort := agent.Selection.LaunchValues(agent.Adapter.ClientKind)
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	id := domain.InvocationID("adapter-conformance-" + hex.EncodeToString(nonce[:]))
	release := leaser.Bind(id, agent)
	defer release()
	if err := bindRigInvocationResources(cfg.StateDir, cfg.RigTokenFile, id); err != nil {
		return nil, err
	}
	seed, err := os.MkdirTemp(cfg.SeedRoot, ".adapter-conformance-")
	if err != nil {
		return nil, err
	}
	retained := false
	defer func() {
		if !retained {
			_ = os.RemoveAll(seed)
		}
	}()
	task, err := claude.NewConformanceTask(ctx, seed, base)
	if err != nil {
		return nil, err
	}
	input := claude.ConformanceInput{
		Task: task, InvocationID: id, Image: image, Identity: agent.Identity.ID,
		RouteModelID: model, NativeEffort: nativeEffort, Volumes: leaser,
	}
	spec, err := claude.ConformanceHandoff(ctx, input)
	if err != nil {
		return nil, err
	}
	intent := adapterConformanceIntent{Version: 1, InvocationID: id, Agent: agent, Spec: spec}
	path := filepath.Join(cfg.StateDir, adapterConformanceDir, string(id)+".json")
	body, err := json.Marshal(intent)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := atomicfile.WriteFile(path, body, 0o600); err != nil {
		return nil, err
	}
	retained = true
	observed, runErr := runAdapterConformance(ctx, backend, input, agent.Route.InferenceAuthorities)
	if err := retireAdapterConformance(ctx, backend, intent, path); err != nil {
		return nil, &adapterRecoveryPending{errors.Join(runErr, err)}
	}
	return observed, runErr
}

type adapterConformanceIntent struct {
	Version      int
	InvocationID domain.InvocationID
	Agent        engine.RoleAgent
	Spec         runnerio.HandoffSpec
}

type adapterRecoveryPending struct{ error }

type adapterRecoveryGate interface {
	HandoffStarted(context.Context, string) (bool, error)
	HandoffQuiescent(context.Context, string) error
	Recover(context.Context, string, runnerio.HandoffSpec) (*runnerio.RecoveryResult, error)
}

func retireAdapterConformance(ctx context.Context, backend adapterRecoveryGate, intent adapterConformanceIntent, path string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	started, err := backend.HandoffStarted(ctx, intent.Spec.RunID)
	if err != nil {
		return err
	}
	if started {
		if err := backend.HandoffQuiescent(ctx, intent.Spec.RunID); err != nil {
			recovered, err := backend.Recover(ctx, intent.Spec.RunID, intent.Spec)
			if err != nil {
				return err
			}
			if recovered != nil && recovered.ExportDir != "" {
				_ = os.RemoveAll(recovered.ExportDir)
			}
			if err := backend.HandoffQuiescent(ctx, intent.Spec.RunID); err != nil {
				return err
			}
		}
	}
	if err := os.RemoveAll(intent.Spec.Seed.SourceDir); err != nil {
		return err
	}
	return os.Remove(path)
}

const adapterConformanceDir = "adapter-conformance"

func recoverAdapterConformance(ctx context.Context, st *store.Store, backend adapterRecoveryGate, cfg ClaudeDriverConfig, leaser *AdapterConformanceLeaser) error {
	root := filepath.Join(cfg.StateDir, adapterConformanceDir)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		body, err := os.ReadFile(path) //nolint:gosec // daemon-owned recovery directory
		if err != nil {
			return err
		}
		var intent adapterConformanceIntent
		if err := json.Unmarshal(body, &intent); err != nil {
			return err
		}
		relative, err := filepath.Rel(cfg.SeedRoot, intent.Spec.Seed.SourceDir)
		if err != nil || !filepath.IsAbs(intent.Spec.Seed.SourceDir) || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) ||
			intent.Version != 1 || !strings.HasPrefix(string(intent.InvocationID), "adapter-conformance-") ||
			filepath.Base(string(intent.InvocationID)) != string(intent.InvocationID) || entry.Name() != string(intent.InvocationID)+".json" ||
			intent.Spec.RunID != claude.RunIDFor(intent.InvocationID) {
			return fmt.Errorf("invalid adapter conformance recovery record %s", path)
		}
		if err := RecordObservedAdapterConformance(ctx, st, WardAdapterProof, nil, errors.New("interrupted adapter proof"), time.Now().UTC()); err != nil {
			return err
		}
		release := leaser.Bind(intent.InvocationID, intent.Agent)
		err = retireAdapterConformance(ctx, backend, intent, path)
		release()
		if err != nil {
			return fmt.Errorf("recover adapter conformance: %w", err)
		}
	}
	return nil
}
