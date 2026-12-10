package daemoncompose

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	cordonAdapterProofDir      = "cordon-adapter-conformance"
	cordonAdapterProofPrefix   = "cordon-adapter-conformance-"
	cordonAdapterSeedPrefix    = ".cordon-adapter-conformance-"
	cordonAdapterReleaseBudget = 3 * time.Minute
)

var (
	cordonedWriterProof        = CordonedAdapterProof(domain.StageNameImplementation)
	cordonedSpecificationProof = CordonedAdapterProof(domain.StageNameSpecification)
	cordonedReviewProof        = CordonedAdapterProof(domain.StageNameReview)
)

type cordonedLaunchProof struct {
	proof AdapterProof
	role  domain.RoleName
}

func (l cordonedLaunchProof) launch() domain.StageName { return *l.proof.Launch }

var cordonedLaunchProofs = []cordonedLaunchProof{
	{proof: cordonedWriterProof, role: domain.RoleImplementer},
	{proof: cordonedSpecificationProof, role: domain.RoleSpecifier},
	{proof: cordonedReviewProof, role: domain.RoleImplementer},
}

func cordonedLaunchProofFor(launch domain.StageName) (cordonedLaunchProof, bool) {
	if launch == "" {
		launch = domain.StageNameImplementation
	}
	at := slices.IndexFunc(cordonedLaunchProofs, func(proof cordonedLaunchProof) bool { return proof.launch() == launch })
	if at < 0 {
		return cordonedLaunchProof{}, false
	}
	return cordonedLaunchProofs[at], true
}

type CordonProofLauncher interface {
	Launch(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error)
	Export(context.Context, cordon.ExportRequest) (cordon.ExportResult, error)
	Started(context.Context, string) (bool, error)
	RequestCancellation(context.Context, string) error
	Recover(context.Context, cordon.RecoverRequest) (cordon.RecoveryResult, error)
	ReleaseFinished(context.Context, []string) error
}

type CordonProofHost struct {
	ID       domain.ExecutionHostID
	Launcher CordonProofLauncher
	Refuse   func(context.Context) error
}

func cordonProofHosts(gates map[domain.ExecutionHostID]*cordonGate) []CordonProofHost {
	ids := slices.Sorted(maps.Keys(gates))
	if at := slices.Index(ids, domain.DaemonHostID); at > 0 {
		ids = slices.Insert(slices.Delete(ids, at, at+1), 0, domain.DaemonHostID)
	}
	hosts := make([]CordonProofHost, 0, len(ids))
	for _, id := range ids {
		gate := gates[id]
		hosts = append(hosts, CordonProofHost{ID: id, Launcher: gate.backend, Refuse: gate.refuseLost})
	}
	return hosts
}

type CordonAdapterProof struct {
	Store        *store.Store
	Selection    func(context.Context) (*engine.AgentSelection, error)
	Hosts        []CordonProofHost
	ReadToken    func(context.Context, domain.ClientEnrollmentID, int) (ward.SetupToken, error)
	StateDir     string
	SeedRoot     string
	Base         domain.BaseRevision
	RequireProof bool
	Logger       *slog.Logger
	Reviewer     cordonReviewer

	unfinished map[domain.StageName]bool
	unreleased map[domain.ExecutionHostID]bool
}

type cordonProofRetryError struct{ err error }

func (e *cordonProofRetryError) Error() string {
	return fmt.Sprintf("the cordoned adapter proof didn't finish, and the daemon retries it after a backoff: %v", e.err)
}

func (e *cordonProofRetryError) Unwrap() error { return e.err }

var errNoCordonProofHost = errors.New("no host has a cordon")

var errCordonProofRunUnreleased = errors.New("an earlier proof's run there isn't released yet")

type cordonAdapterProofIntent struct {
	Version      int
	InvocationID domain.InvocationID
	Launch       domain.StageName `json:",omitempty"`
	Host         domain.ExecutionHostID
	Seed         string
	Export       cordon.ExportRequest
	Recorded     bool
}

func adapterProofStands(ctx context.Context, st *store.Store, proof AdapterProof) (bool, error) {
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		return false, err
	}
	var (
		record domain.AdapterConformance
		found  bool
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, found, err = tx.LatestAdapterConformance(ctx, adapter.Digest, proof.Class, proof.Launch)
		return err
	}); err != nil {
		return false, fmt.Errorf("read the adapter's newest %s proof: %w", proof.Class, err)
	}
	return found && record.Outcome == domain.ConformancePassed &&
		len(domain.MissingLaunchCapabilities(record.ProvedCapabilities, proof.provable(adapter))) == 0, nil
}

func (p *CordonAdapterProof) ProveHeld(ctx context.Context) (ran bool, err error) {
	var held []cordonedLaunchProof
	for _, launch := range p.launchProofs() {
		stands, err := adapterProofStands(ctx, p.Store, launch.proof)
		if err != nil {
			return false, err
		}
		if !stands || p.unfinished[launch.launch()] {
			held = append(held, launch)
		}
	}
	if len(held) == 0 {
		return false, p.recover(ctx)
	}
	return true, p.prove(ctx, held)
}

func (p *CordonAdapterProof) Recover(ctx context.Context) error { return p.recover(ctx) }

func (p *CordonAdapterProof) ProveAtStart(ctx context.Context) (retry bool, err error) {
	err = p.Prove(ctx)
	if ctx.Err() != nil {
		return false, errors.Join(ctx.Err(), err)
	}
	if adapterProofRetryable(err) {
		p.Logger.Warn("the start's cordoned adapter proof didn't finish; the cordoned launches it covers hold while the "+
			"daemon retries it after a backoff", "error", err)
		return true, nil
	}
	return false, err
}

func (p *CordonAdapterProof) Prove(ctx context.Context) error {
	return p.prove(ctx, p.launchProofs())
}

func (p *CordonAdapterProof) launchProofs() []cordonedLaunchProof {
	if p.Reviewer != nil {
		return cordonedLaunchProofs
	}
	return slices.DeleteFunc(slices.Clone(cordonedLaunchProofs), func(launch cordonedLaunchProof) bool {
		return launch.launch() == domain.StageNameReview
	})
}

func (p *CordonAdapterProof) prove(ctx context.Context, launches []cordonedLaunchProof) error {
	if p.unfinished == nil {
		p.unfinished = make(map[domain.StageName]bool, len(cordonedLaunchProofs))
	}
	if err := p.recover(ctx); err != nil {
		for _, launch := range launches {
			p.unfinished[launch.launch()] = adapterProofRetryable(err)
		}
		return err
	}
	selection, selectionErr := p.Selection(ctx)
	var errs []error
	for _, launch := range launches {
		err := p.proveLaunch(ctx, launch, selection, selectionErr)
		p.unfinished[launch.launch()] = adapterProofRetryable(err)
		if err != nil {
			errs = append(errs, fmt.Errorf("the %s launch's proof: %w", launch.launch(), err))
		}
	}
	return errors.Join(errs...)
}

func (p *CordonAdapterProof) proveLaunch(
	ctx context.Context, launch cordonedLaunchProof, selection *engine.AgentSelection, selectionErr error,
) error {
	if selectionErr != nil {
		return RecordObservedAdapterConformance(ctx, p.Store, launch.proof, nil, selectionErr, time.Now().UTC())
	}
	observe := func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) { return p.observe(ctx, launch, agent) }
	if launch.launch() == domain.StageNameReview {
		observe = func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) { return p.observeReview(ctx, agent) }
	}
	err := ProveSelectedClaudeAdapter(ctx, p.Store, launch.proof, launch.role, *selection, observe)
	var pending *adapterRecoveryPending
	if errors.As(err, &pending) {
		return &cordonProofRetryError{err}
	}
	return err
}

func (p *CordonAdapterProof) observe(
	ctx context.Context, launch cordonedLaunchProof, agent engine.RoleAgent,
) (domain.LaunchCapabilitySet, error) {
	started := time.Now()
	runCtx, cancel := context.WithTimeoutCause(ctx, adapterProofBudget, errAdapterProofBudget)
	defer cancel()
	token, err := p.ReadToken(runCtx, agent.Enrollment.ID, agent.Generation.Ordinal)
	if err != nil {
		return nil, adapterProofBudgetError(runCtx, started, fmt.Errorf("read the setup token of enrollment %s generation %d: %w",
			agent.Enrollment.ID, agent.Generation.Ordinal, err))
	}
	var refusals []error
	for _, host := range p.Hosts {
		if runCtx.Err() != nil {
			break
		}
		observed, ran, err := p.observeOn(ctx, runCtx, host, launch, agent, token)
		if ran {
			if err != nil {
				err = adapterProofBudgetError(runCtx, started, err)
			}
			return observed, err
		}
		refusals = append(refusals, fmt.Errorf("host %q: %w", host.ID, err))
	}
	if len(refusals) == 0 {
		refusals = append(refusals, cmp.Or(context.Cause(runCtx), errNoCordonProofHost))
	}
	return nil, &cordonProofRetryError{fmt.Errorf("no host could launch it: %w", errors.Join(refusals...))}
}

type cordonProofRun struct {
	launch  domain.StageName
	intent  cordonAdapterProofIntent
	request cordon.LaunchRequest
	task    claude.ConformanceTask
}

func (p *CordonAdapterProof) prepare(
	ctx context.Context, host domain.ExecutionHostID, proof cordonedLaunchProof, agent engine.RoleAgent,
	token ward.SetupToken,
) (_ cordonProofRun, err error) {
	model, nativeEffort := agent.Selection.LaunchValues(agent.Adapter.ClientKind)
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return cordonProofRun{}, err
	}
	id := domain.InvocationID(cordonAdapterProofPrefix + hex.EncodeToString(nonce[:]))
	if err := os.MkdirAll(p.SeedRoot, 0o700); err != nil {
		return cordonProofRun{}, err
	}
	seed, err := os.MkdirTemp(filepath.Clean(p.SeedRoot), cordonAdapterSeedPrefix)
	if err != nil {
		return cordonProofRun{}, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(seed)
		}
	}()
	task, err := claude.NewConformanceTask(ctx, seed, p.Base)
	if err != nil {
		return cordonProofRun{}, err
	}
	launch, export, err := claude.CordonConformanceLaunch(ctx, claude.CordonConformanceInput{
		Task: task, Launch: proof.launch(), InvocationID: id, Identity: agent.Identity.ID,
		RouteModelID: model, NativeEffort: nativeEffort,
	})
	if err != nil {
		return cordonProofRun{}, err
	}
	return cordonProofRun{
		launch: proof.launch(),
		intent: cordonAdapterProofIntent{
			Version: 1, InvocationID: id, Launch: proof.launch(), Host: host, Seed: seed,
			Export: cordonExportRequest(export),
		},
		request: cordon.LaunchRequest{
			Class: proof.proof.Class, RunID: launch.RunID,
			Repository: launch.Base.Repo, BaseRef: launch.Base.BaseRef, BaseSHA: launch.Base.BaseSHA,
			Prompt: launch.Prompt, HostInstructions: launch.Instructions, Args: launch.Args,
			Token: token, RequireProof: p.RequireProof,
			Seeder: workspaceSeeder{workspace: task.Seed},
		},
		task: task,
	}, nil
}

func (p *CordonAdapterProof) observeOn(
	ctx, runCtx context.Context, host CordonProofHost, proof cordonedLaunchProof, agent engine.RoleAgent,
	token ward.SetupToken,
) (observed domain.LaunchCapabilitySet, ran bool, err error) {
	if p.unreleased[host.ID] {
		return nil, false, errCordonProofRunUnreleased
	}
	if host.Refuse != nil {
		if err := host.Refuse(runCtx); err != nil {
			return nil, false, err
		}
	}
	run, err := p.prepare(runCtx, host.ID, proof, agent, token)
	if err != nil {
		return nil, true, err
	}
	if err := p.writeIntent(run.intent); err != nil {
		return nil, true, errors.Join(err, os.RemoveAll(run.intent.Seed))
	}
	result, launchErr := host.Launcher.Launch(runCtx, run.request)
	if launchErr != nil {
		checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cordonAdapterReleaseBudget)
		defer cancel()
		began, startedErr := host.Launcher.Started(checkCtx, run.request.RunID)
		if startedErr != nil {
			p.unreleased[host.ID] = true
			run.intent.Recorded = true
			return nil, false, errors.Join(launchErr, startedErr, p.writeIntent(run.intent))
		}
		if !began {
			if err := p.forget(run.intent); err != nil {
				return nil, true, &adapterRecoveryPending{errors.Join(launchErr, err)}
			}
			return nil, false, launchErr
		}
	}
	var runErr error
	if launchErr != nil {
		runErr = fmt.Errorf("launch the cordoned adapter proof on host %q: %w", host.ID, launchErr)
	} else {
		observed, runErr = judgeCordonProof(runCtx, host.Launcher, result, run)
	}
	if err := p.retire(ctx, host, run.intent); err != nil {
		p.unreleased[host.ID] = true
		return nil, true, &adapterRecoveryPending{errors.Join(runErr, err)}
	}
	return observed, true, runErr
}

func judgeCordonProof(
	ctx context.Context, launcher CordonProofLauncher, result cordon.LaunchResult, run cordonProofRun,
) (domain.LaunchCapabilitySet, error) {
	if result.EndedBy != cordon.EndedByExited || result.ExitCode != 0 {
		return nil, fmt.Errorf("the cordoned adapter proof's run ended %q with exit code %d", result.EndedBy, result.ExitCode)
	}
	exported, err := launcher.Export(ctx, run.intent.Export)
	if err != nil {
		return nil, fmt.Errorf("export the cordoned adapter proof's run: %w", err)
	}
	return claude.JudgeCordonConformance(exported, run.task, run.launch, run.intent.InvocationID)
}

func (p *CordonAdapterProof) intentPath(id domain.InvocationID) string {
	return filepath.Join(p.StateDir, cordonAdapterProofDir, string(id)+".json")
}

func (p *CordonAdapterProof) writeIntent(intent cordonAdapterProofIntent) error {
	body, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	path := p.intentPath(intent.InvocationID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, body, 0o600)
}

func (p *CordonAdapterProof) retire(ctx context.Context, host CordonProofHost, intent cordonAdapterProofIntent) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cordonAdapterReleaseBudget)
	defer cancel()
	release := releaseCordonProofRun(ctx, host, intent.Export)
	if intent.Launch == domain.StageNameReview {
		release = releaseCordonReviewProofRun(ctx, p.Reviewer, intent.Export.RunID)
	}
	if release != nil {
		return release
	}
	return p.forget(intent)
}

func (p *CordonAdapterProof) forget(intent cordonAdapterProofIntent) error {
	if err := os.RemoveAll(intent.Seed); err != nil {
		return err
	}
	return os.Remove(p.intentPath(intent.InvocationID))
}

func releaseCordonProofRun(ctx context.Context, host CordonProofHost, export cordon.ExportRequest) error {
	runID := export.RunID
	if err := host.Launcher.ReleaseFinished(ctx, []string{runID}); err != nil {
		return err
	}
	left, err := host.Launcher.Started(ctx, runID)
	if err != nil || !left {
		return err
	}
	if err := host.Launcher.RequestCancellation(ctx, runID); err != nil &&
		!errors.Is(err, cordon.ErrNoRun) && !errors.Is(err, cordon.ErrRunEnded) {
		return err
	}
	if _, err := host.Launcher.Recover(ctx, cordon.RecoverRequest{RunID: runID, Export: export}); err != nil {
		return err
	}
	if err := host.Launcher.ReleaseFinished(ctx, []string{runID}); err != nil {
		return err
	}
	left, err = host.Launcher.Started(ctx, runID)
	if err == nil && left {
		err = fmt.Errorf("the cordoned adapter proof's run %s is still on host %q after its release", runID, host.ID)
	}
	return err
}

func (p *CordonAdapterProof) recover(ctx context.Context) error {
	p.unreleased = map[domain.ExecutionHostID]bool{}
	root := filepath.Join(p.StateDir, cordonAdapterProofDir)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		body, err := os.ReadFile(path) //nolint:gosec // G304: the daemon's own recovery directory
		if err != nil {
			return err
		}
		var intent cordonAdapterProofIntent
		if err := json.Unmarshal(body, &intent); err != nil {
			return fmt.Errorf("decode cordoned adapter proof recovery record %s: %w", path, err)
		}
		launch, known := cordonedLaunchProofFor(intent.Launch)
		if !known || !p.ownIntent(intent, entry.Name()) {
			return fmt.Errorf("invalid cordoned adapter proof recovery record %s", path)
		}
		if !intent.Recorded {
			if err := RecordObservedAdapterConformance(ctx, p.Store, launch.proof, nil,
				errors.New("interrupted cordoned adapter proof"), time.Now().UTC()); err != nil {
				return err
			}
			intent.Recorded = true
			if err := p.writeIntent(intent); err != nil {
				return err
			}
		}
		at := slices.IndexFunc(p.Hosts, func(host CordonProofHost) bool { return host.ID == intent.Host })
		if intent.Launch == domain.StageNameReview && p.Reviewer == nil {
			at = -1
		}
		if at < 0 {
			p.Logger.Warn("an interrupted cordoned adapter proof ran on a host this daemon no longer has; its run stays there",
				"host", string(intent.Host), "run", intent.Export.RunID)
			if err := p.forget(intent); err != nil {
				return err
			}
			continue
		}
		if err := p.retire(ctx, p.Hosts[at], intent); err != nil {
			p.unreleased[intent.Host] = true
			p.Logger.Warn("an interrupted cordoned adapter proof's run isn't released yet; the next proof tries again",
				"host", string(intent.Host), "run", intent.Export.RunID, "error", err)
		}
	}
	return nil
}

func (p *CordonAdapterProof) ownIntent(intent cordonAdapterProofIntent, name string) bool {
	id := string(intent.InvocationID)
	return intent.Version == 1 && (intent.Launch != domain.StageNameReview || intent.Host == domain.DaemonHostID) &&
		strings.HasPrefix(id, cordonAdapterProofPrefix) && filepath.Base(id) == id && name == id+".json" &&
		intent.Export.RunID == claude.RunIDFor(intent.InvocationID) &&
		filepath.IsAbs(p.SeedRoot) &&
		intent.Seed == filepath.Join(filepath.Clean(p.SeedRoot), filepath.Base(intent.Seed)) &&
		strings.HasPrefix(filepath.Base(intent.Seed), cordonAdapterSeedPrefix)
}

func (p *CordonAdapterProof) daemonHost() (CordonProofHost, bool) {
	at := slices.IndexFunc(p.Hosts, func(host CordonProofHost) bool { return host.ID == domain.DaemonHostID })
	if at < 0 {
		return CordonProofHost{}, false
	}
	return p.Hosts[at], true
}

func (p *CordonAdapterProof) observeReview(ctx context.Context, agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
	host, ok := p.daemonHost()
	if !ok {
		return nil, &cordonProofRetryError{errNoCordonProofHost}
	}
	if p.unreleased[host.ID] {
		return nil, &cordonProofRetryError{errCordonProofRunUnreleased}
	}
	started := time.Now()
	runCtx, cancel := context.WithTimeoutCause(ctx, adapterProofBudget, errAdapterProofBudget)
	defer cancel()
	token, err := p.ReadToken(runCtx, agent.Enrollment.ID, agent.Generation.Ordinal)
	if err != nil {
		return nil, adapterProofBudgetError(runCtx, started, fmt.Errorf("read the setup token of enrollment %s generation %d: %w",
			agent.Enrollment.ID, agent.Generation.Ordinal, err))
	}
	intent, request, task, err := p.prepareReview(runCtx, agent, token)
	if err != nil {
		return nil, adapterProofBudgetError(runCtx, started, err)
	}
	if err := p.writeIntent(intent); err != nil {
		return nil, errors.Join(err, os.RemoveAll(intent.Seed))
	}
	result, launchErr := p.Reviewer.Review(runCtx, request)
	if launchErr != nil {
		checkCtx, cancelCheck := context.WithTimeout(context.WithoutCancel(ctx), cordonAdapterReleaseBudget)
		defer cancelCheck()
		began, startedErr := p.Reviewer.Started(checkCtx, request.RunID)
		switch {
		case startedErr != nil:
			p.unreleased[host.ID] = true
			intent.Recorded = true
			return nil, &cordonProofRetryError{errors.Join(launchErr, startedErr, p.writeIntent(intent))}
		case !began:
			if err := p.forget(intent); err != nil {
				return nil, &adapterRecoveryPending{errors.Join(launchErr, err)}
			}
			return nil, &cordonProofRetryError{launchErr}
		}
	}
	var (
		observed domain.LaunchCapabilitySet
		runErr   error
	)
	switch {
	case launchErr != nil:
		runErr = fmt.Errorf("launch the cordoned review proof: %w", launchErr)
	case result.EndedBy != cordon.EndedByExited || result.ExitCode != 0:
		runErr = fmt.Errorf("the cordoned review proof's run ended %q with exit code %d", result.EndedBy, result.ExitCode)
	default:
		var events []byte
		if events, runErr = readReviewTranscript(result.TranscriptPath); runErr == nil {
			observed, runErr = claude.JudgeCordonReviewConformance(events, task)
		}
	}
	if err := p.retire(ctx, host, intent); err != nil {
		return nil, &adapterRecoveryPending{errors.Join(runErr, err)}
	}
	if runErr != nil {
		runErr = adapterProofBudgetError(runCtx, started, runErr)
	}
	return observed, runErr
}

func (p *CordonAdapterProof) prepareReview(
	ctx context.Context, agent engine.RoleAgent, token ward.SetupToken,
) (_ cordonAdapterProofIntent, _ cordon.ReviewRequest, _ claude.ConformanceTask, err error) {
	model, nativeEffort := agent.Selection.LaunchValues(agent.Adapter.ClientKind)
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return cordonAdapterProofIntent{}, cordon.ReviewRequest{}, claude.ConformanceTask{}, err
	}
	id := domain.InvocationID(cordonAdapterProofPrefix + hex.EncodeToString(nonce[:]))
	if err := os.MkdirAll(p.SeedRoot, 0o700); err != nil {
		return cordonAdapterProofIntent{}, cordon.ReviewRequest{}, claude.ConformanceTask{}, err
	}
	seed, err := os.MkdirTemp(filepath.Clean(p.SeedRoot), cordonAdapterSeedPrefix)
	if err != nil {
		return cordonAdapterProofIntent{}, cordon.ReviewRequest{}, claude.ConformanceTask{}, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(seed)
		}
	}()
	task, err := claude.NewConformanceTask(ctx, seed, p.Base)
	if err != nil {
		return cordonAdapterProofIntent{}, cordon.ReviewRequest{}, claude.ConformanceTask{}, err
	}
	launch, err := claude.CordonReviewConformanceLaunch(task, model, nativeEffort)
	if err != nil {
		return cordonAdapterProofIntent{}, cordon.ReviewRequest{}, claude.ConformanceTask{}, err
	}
	runID := claude.RunIDFor(id)
	return cordonAdapterProofIntent{
		Version: 1, InvocationID: id, Host: domain.DaemonHostID, Seed: seed,
		Launch: domain.StageNameReview, Export: cordon.ExportRequest{RunID: runID},
	}, cordon.ReviewRequest{
		Class: cordonedReviewProof.Class, RunID: runID,
		Repository: task.Base.Repo, BaseRef: task.Base.BaseRef, HeadSHA: task.Base.BaseSHA,
		Prompt: launch.Prompt, Instructions: launch.Instructions, Args: launch.Args,
		Token: token, RequireProof: p.RequireProof,
		Checkout: workspaceSeeder{workspace: task.Seed},
	}, task, nil
}

func releaseCordonReviewProofRun(ctx context.Context, reviewer cordonReviewer, runID string) error {
	if reviewer == nil {
		return errors.New("this daemon has no cordon to release a review proof's run on")
	}
	if err := reviewer.ReleaseFinished(ctx, []string{runID}); err != nil {
		return err
	}
	left, err := reviewer.Started(ctx, runID)
	if err != nil || !left {
		return err
	}
	if err := reviewer.RequestCancellation(ctx, runID); err != nil &&
		!errors.Is(err, cordon.ErrNoRun) && !errors.Is(err, cordon.ErrRunEnded) {
		return err
	}
	if _, err := reviewer.RecoverReview(ctx, runID); err != nil {
		return err
	}
	if err := reviewer.ReleaseFinished(ctx, []string{runID}); err != nil {
		return err
	}
	left, err = reviewer.Started(ctx, runID)
	if err == nil && left {
		err = fmt.Errorf("the cordoned review proof's run %s is still on the daemon's host after its release", runID)
	}
	return err
}
