package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	cordonAdoptionSetBy          = "daemon:cordon-adoption"
	cordonAdoptionInterval       = 5 * time.Second
	cordonAdoptionScanInterval   = 10 * time.Minute
	cordonAdoptionProofAge       = 4 * time.Hour
	cordonAdoptionConfirmEvery   = 5 * time.Minute
	cordonAdoptionConfirmFor     = 30 * time.Minute
	cordonAdoptionProofAttempts  = 3
	cordonAdoptionFirstDeferral  = 10 * time.Minute
	cordonAdoptionLongestRetry   = 6 * time.Hour
	cordonAdoptionFirstProofWait = time.Hour
)

type cordonAdoptionTools struct {
	source        func(domain.AgentVendor) (cordon.PinSource, error)
	version       func(context.Context, cordon.RetainedCLI) (domain.CLIVersion, error)
	prove         func(context.Context, domain.CordonSettings, cordon.RetainedCLI) (domain.Digest, error)
	configuration func(domain.CordonSettings) (domain.Digest, error)
	confirm       func(ctx context.Context, started time.Time) (bool, error)
	unconfirmed   func(context.Context) ([]cordonedLaunchProof, error)
	recover       func(context.Context) error
	report        func(domain.AgentVendor, domain.CLIVersion)
	codexApproved func(context.Context, domain.CordonPin) error
}

type cordonAdoptionWorker struct {
	store     *store.Store
	stateDir  string
	build     domain.Digest
	started   time.Time
	running   *cordon.Pins
	failure   error
	readiness func(context.Context) (signet.RestartReadinessResponse, error)
	work      *engine.RunningWork
	restart   func()
	settled   func(context.Context) error
	now       func() time.Time
	logger    *slog.Logger
	tools     cordonAdoptionTools

	scanned   time.Time
	confirmed time.Time
	blockedAt time.Time
	reported  map[domain.AgentVendor]bool
	installed map[domain.AgentVendor]cordon.InstalledBuild
	trouble   map[domain.AgentVendor]string
	pending   *pendingCordonAdoption
}

type pendingCordonAdoption struct {
	id   int64
	kept cordon.RetainedCLI
}

type cordonAdoptionEnd struct {
	state  domain.CordonAdoptionState
	reason domain.CordonAdoptionReason
	detail string
}

func (e *cordonAdoptionEnd) Error() string { return e.detail }

func (w *cordonAdoptionWorker) run(ctx context.Context) {
	if w.tools.recover != nil {
		if err := w.tools.recover(ctx); err != nil && ctx.Err() == nil {
			w.logger.Warn("release an interrupted CLI update's proof runs; the next proof tries again", "error", err)
		}
	}
	ticker := time.NewTicker(cordonAdoptionInterval)
	defer ticker.Stop()
	shown := ""
	for {
		restart, err := w.step(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case restart:
			w.logger.Info("restarting into the CLI pins an automatic update saved")
			w.restart()
			<-ctx.Done()
			return
		case err == nil:
			shown = ""
		case err.Error() != shown:
			shown = err.Error()
			w.logger.Error("adopt a vendor CLI update", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *cordonAdoptionWorker) step(ctx context.Context) (restart bool, err error) {
	var (
		active domain.CordonAdoption
		found  bool
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		active, found, err = tx.ActiveCordonAdoption(ctx)
		return err
	}); err != nil {
		return false, err
	}
	switch {
	case !found:
		w.pending = nil
		return false, w.scan(ctx)
	case active.State.Saved():
		return w.settle(ctx, active)
	case w.pending == nil || w.pending.id != active.ID || active.State == domain.CordonAdoptionProving:
		return false, w.end(ctx, active, &cordonAdoptionEnd{
			domain.CordonAdoptionDeferred, domain.CordonAdoptionInterrupted, "the daemon stopped before the update was saved",
		})
	}
	return w.activate(ctx, active)
}

func (w *cordonAdoptionWorker) scan(ctx context.Context) error {
	now := w.now()
	if w.running == nil || !w.scanned.IsZero() && now.Sub(w.scanned) < cordonAdoptionScanInterval {
		return nil
	}
	var (
		policy  domain.CordonAdoptionPolicy
		found   bool
		blocked error
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) (err error) {
		if policy, found, err = tx.CordonAdoptionPolicy(ctx); err != nil || !found {
			return err
		}
		blocked, err = cordonAdoptionBlocked(ctx, tx)
		return err
	}); err != nil {
		return err
	}
	if !found || blocked != nil {
		return nil
	}
	var errs []error
	for _, vendor := range domain.AllAgentVendors {
		if !policy.Allows(vendor) || pinOf(*w.running, vendor) != policy.Settings.Pin(vendor) {
			continue
		}
		w.reportVersion(ctx, vendor, pinOf(*w.running, vendor))
		attempted, err := w.consider(ctx, policy, vendor)
		if attempted || ctx.Err() != nil {
			return errors.Join(append(errs, err)...)
		}
		errs = append(errs, err)
	}
	w.scanned = now
	return errors.Join(errs...)
}

func (w *cordonAdoptionWorker) reportVersion(ctx context.Context, vendor domain.AgentVendor, pin domain.CordonPin) {
	if w.tools.report == nil || w.reported[vendor] {
		return
	}
	if w.reported == nil {
		w.reported = map[domain.AgentVendor]bool{}
	}
	kept, err := w.keptBuild(vendor, pin)
	if err == nil {
		var version domain.CLIVersion
		if version, err = w.tools.version(ctx, kept); err == nil {
			w.tools.report(vendor, version)
			w.reported[vendor] = true
			return
		}
	}
	w.logger.Warn("can't read the running CLI's version; the status shows only its digest", "vendor", vendor, "error", err)
}

func pinOf(pins cordon.Pins, vendor domain.AgentVendor) domain.CordonPin {
	return domain.CordonSettings{
		AgentCLI: pins.AgentCLI, AgentCLISHA256: pins.AgentCLISHA256,
		CodexCLI: pins.CodexCLI, CodexCLISHA256: pins.CodexCLISHA256,
	}.Pin(vendor)
}

func (w *cordonAdoptionWorker) find(vendor domain.AgentVendor) (cordon.InstalledBuild, error) {
	if held, ok := w.installed[vendor]; ok && held.Recheck() == nil {
		return held, nil
	}
	delete(w.installed, vendor)
	source, err := w.tools.source(vendor)
	if err != nil {
		return cordon.InstalledBuild{}, err
	}
	installed, err := cordon.FindInstalledBuild(vendor, source)
	if err != nil {
		return installed, err
	}
	if w.installed == nil {
		w.installed = map[domain.AgentVendor]cordon.InstalledBuild{}
	}
	w.installed[vendor] = installed
	return installed, nil
}

func (w *cordonAdoptionWorker) consider(
	ctx context.Context, policy domain.CordonAdoptionPolicy, vendor domain.AgentVendor,
) (attempted bool, err error) {
	installed, findErr := w.find(vendor)
	refused := errors.Is(findErr, cordon.ErrSignatureRefused)
	if findErr != nil && !refused {
		w.noteTrouble(vendor, "can't read the installed CLI build; the pinned build keeps serving", findErr)
		return false, nil
	}
	saved := policy.Settings.Pin(vendor)
	if !refused && installed.Pin.SHA256 == saved.SHA256 {
		delete(w.trouble, vendor)
		return false, nil
	}
	if !refused {
		switch err := w.reviewApproved(ctx, vendor, installed.Pin); {
		case errors.Is(err, domain.ErrReviewConfigurationUnapproved):
			w.noteTrouble(vendor, "the owner hasn't approved the review configuration on the installed CLI build; "+
				"the pinned build keeps serving", err)
			return false, nil
		case err != nil:
			return false, err
		}
	}
	delete(w.trouble, vendor)
	candidate := domain.CordonAdoptionCandidate{
		Vendor: vendor, Prior: saved, ProposedPath: installed.Pin.Path, ProposedSHA256: installed.Pin.SHA256,
		PolicyRevision: policy.Revision, SourceRevision: policy.SettingsRevision, DaemonBuild: w.build,
	}
	adoption, begun, err := w.begin(ctx, candidate, refused, findErr)
	if err != nil || !begun {
		return false, err
	}
	attempt, workCtx, endWork, err := w.holdWork(ctx, adoption)
	if err != nil {
		return true, errors.Join(err, w.conclude(ctx, adoption, err))
	}
	defer endWork()
	return true, w.prove(ctx, workCtx, policy, attempt, installed)
}

func (w *cordonAdoptionWorker) noteTrouble(vendor domain.AgentVendor, message string, err error) {
	if w.trouble == nil {
		w.trouble = map[domain.AgentVendor]string{}
	}
	if w.trouble[vendor] != err.Error() {
		w.trouble[vendor] = err.Error()
		w.logger.Warn(message, "vendor", vendor, "error", err)
	}
}

func (w *cordonAdoptionWorker) reviewApproved(
	ctx context.Context, vendor domain.AgentVendor, pin domain.CordonPin,
) error {
	if vendor != domain.AgentVendorCodex || w.tools.codexApproved == nil {
		return nil
	}
	return w.tools.codexApproved(ctx, pin)
}

func (w *cordonAdoptionWorker) begin(
	ctx context.Context, candidate domain.CordonAdoptionCandidate, refused bool, refusal error,
) (adoption domain.CordonAdoption, begun bool, err error) {
	now := w.now()
	err = w.store.Write(ctx, func(tx *store.WriteTx) error {
		earlier, found, err := tx.CordonAdoptionFor(ctx, candidate)
		if err != nil {
			return err
		}
		if refused {
			if found {
				return nil
			}
			rejected, err := domain.RejectedCordonAdoption(candidate, domain.CordonAdoptionSignatureRefused, refusal.Error(), now)
			if err != nil {
				return err
			}
			w.logEnd(rejected)
			_, err = tx.AddCordonAdoption(ctx, rejected)
			return err
		}
		if !found {
			if adoption, err = domain.NewCordonAdoption(candidate, now); err != nil {
				return err
			}
			adoption, err = tx.AddCordonAdoption(ctx, adoption)
			begun = err == nil
			return err
		}
		if adoption, err = earlier.Retry(candidate, now); errors.Is(err, domain.ErrCordonAdoptionTransition) ||
			earlier.RetryAt != nil && now.Before(*earlier.RetryAt) {
			return nil
		} else if err != nil {
			return err
		}
		begun = true
		return tx.MoveCordonAdoption(ctx, earlier, adoption)
	})
	return adoption, begun && err == nil, err
}

func (w *cordonAdoptionWorker) holdWork(
	ctx context.Context, adoption domain.CordonAdoption,
) (domain.CordonAdoption, context.Context, func(), error) {
	workCtx, end, err := w.work.BeginInterruptibleUnlessDraining(ctx, w.store, domain.RestartBlockerProbe, engine.OperationWork("cordon-cli-adoption"))
	if store.NewWorkClosed(err) || errors.Is(err, engine.ErrWorkInterrupted) {
		err = &cordonAdoptionEnd{domain.CordonAdoptionDeferred, domain.CordonAdoptionOtherControl, err.Error()}
	}
	return adoption, workCtx, end, err
}

func (w *cordonAdoptionWorker) prove(
	ctx, workCtx context.Context, policy domain.CordonAdoptionPolicy, adoption domain.CordonAdoption, installed cordon.InstalledBuild,
) error {
	kept, proved, err := w.proveWhileWanted(workCtx, policy, adoption, installed)
	if err != nil {
		return w.conclude(ctx, adoption, err)
	}
	next, err := proved.Move(domain.CordonAdoptionDraining, "", "", w.now())
	if err != nil {
		return err
	}
	err = w.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := cordonAdoptionWanted(ctx, &tx.ReadTx, adoption); err != nil {
			return err
		}
		return tx.MoveCordonAdoption(ctx, adoption, next)
	})
	if err != nil {
		return w.conclude(ctx, adoption, err)
	}
	w.pending = &pendingCordonAdoption{id: adoption.ID, kept: kept}
	w.logger.Info("a vendor CLI update is proved; new work waits while running work finishes",
		"vendor", next.Vendor, "version", next.ProposedVersion, "prior_version", next.PriorVersion)
	return nil
}

func (w *cordonAdoptionWorker) proveWhileWanted(
	ctx context.Context, policy domain.CordonAdoptionPolicy, adoption domain.CordonAdoption, installed cordon.InstalledBuild,
) (cordon.RetainedCLI, domain.CordonAdoption, error) {
	proofCtx, cancel := context.WithCancelCause(ctx)
	var watch sync.WaitGroup
	watch.Go(func() {
		ticker := time.NewTicker(cordonAdoptionInterval)
		defer ticker.Stop()
		for {
			select {
			case <-proofCtx.Done():
				return
			case <-ticker.C:
			}
			var end *cordonAdoptionEnd
			if err := w.store.Read(proofCtx, func(tx *store.ReadTx) error {
				return cordonAdoptionWanted(proofCtx, tx, adoption)
			}); errors.As(err, &end) {
				cancel(end)
				return
			}
		}
	})
	kept, proved, err := w.proveCandidate(proofCtx, policy, adoption, installed)
	cancel(nil)
	watch.Wait()
	var end *cordonAdoptionEnd
	switch {
	case errors.Is(context.Cause(ctx), engine.ErrWorkInterrupted):
		err = &cordonAdoptionEnd{domain.CordonAdoptionDeferred, domain.CordonAdoptionOtherControl, engine.ErrWorkInterrupted.Error()}
	case ctx.Err() == nil && errors.As(context.Cause(proofCtx), &end):
		err = end
	}
	return kept, proved, err
}

func (w *cordonAdoptionWorker) proveCandidate(
	ctx context.Context, policy domain.CordonAdoptionPolicy, adoption domain.CordonAdoption, installed cordon.InstalledBuild,
) (kept cordon.RetainedCLI, _ domain.CordonAdoption, err error) {
	if policy.MovedOff(adoption.Vendor, adoption.ProposedSHA256) {
		return kept, adoption, rejectedAdoption(domain.CordonAdoptionMovedOff,
			errors.New("this host already pinned the installed build and moved off it"))
	}
	if kept, err = installed.Retain(w.stateDir); err != nil {
		if errors.Is(err, cordon.ErrSignatureRefused) {
			return kept, adoption, rejectedAdoption(domain.CordonAdoptionSignatureRefused, err)
		}
		return kept, adoption, adoptionFailure(domain.CordonAdoptionBuildChanged, "keep a private copy of the build: %w", err)
	}
	prior, err := w.priorVersion(ctx, adoption)
	if err != nil {
		return kept, adoption, err
	}
	proposed, err := w.tools.version(ctx, kept)
	switch {
	case errors.Is(err, cordon.ErrPrerelease):
		return kept, adoption, rejectedAdoption(domain.CordonAdoptionPrerelease, err)
	case errors.Is(err, cordon.ErrVersionUnreadable):
		return kept, adoption, rejectedAdoption(domain.CordonAdoptionVersionUnreadable, err)
	case err != nil:
		return kept, adoption, adoptionFailure(domain.CordonAdoptionProofUnavailable, "%w", err)
	}
	floor, err := w.versionFloor(ctx, adoption.Vendor, prior)
	if err != nil {
		return kept, adoption, err
	}
	if proposed.Compare(floor) <= 0 {
		return kept, adoption, rejectedAdoption(domain.CordonAdoptionNotNewer,
			fmt.Errorf("the installed build is %s and the newest accepted one is %s", proposed, floor))
	}
	digest, err := w.tools.prove(ctx, policy.Settings.WithPin(adoption.Vendor, adoption.Proposed()), kept)
	if err != nil {
		return kept, adoption, err
	}
	at := w.now().UTC()
	adoption.PriorVersion, adoption.ProposedVersion = &prior, &proposed
	adoption.ConfigurationDigest, adoption.ProvedAt = digest, &at
	return kept, adoption, nil
}

func rejectedAdoption(reason domain.CordonAdoptionReason, err error) error {
	return &cordonAdoptionEnd{domain.CordonAdoptionRejected, reason, err.Error()}
}

func (w *cordonAdoptionWorker) keptPrior(adoption domain.CordonAdoption) (cordon.RetainedCLI, error) {
	return w.keptBuild(adoption.Vendor, adoption.Prior)
}

func (w *cordonAdoptionWorker) keptBuild(vendor domain.AgentVendor, pin domain.CordonPin) (cordon.RetainedCLI, error) {
	source, err := w.tools.source(vendor)
	if err != nil {
		return cordon.RetainedCLI{}, err
	}
	kept, err := cordon.RetainedBuild(w.stateDir, vendor, pin, source)
	if err != nil {
		return cordon.RetainedCLI{}, err
	}
	return kept, kept.Intact()
}

func (w *cordonAdoptionWorker) priorVersion(
	ctx context.Context, adoption domain.CordonAdoption,
) (domain.CLIVersion, error) {
	kept, err := w.keptPrior(adoption)
	if err != nil {
		return domain.CLIVersion{}, adoptionFailure(domain.CordonAdoptionBaselineUnknown, "read the pinned build: %w", err)
	}
	version, err := w.tools.version(ctx, kept)
	if err != nil {
		return domain.CLIVersion{}, adoptionFailure(domain.CordonAdoptionBaselineUnknown, "read the pinned build's version: %w", err)
	}
	return version, nil
}

func (w *cordonAdoptionWorker) versionFloor(
	ctx context.Context, vendor domain.AgentVendor, prior domain.CLIVersion,
) (domain.CLIVersion, error) {
	floor := prior
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		accepted, found, err := tx.CordonVersionFloor(ctx, vendor)
		if found && accepted.Compare(floor) > 0 {
			floor = accepted
		}
		return err
	})
	return floor, err
}

func cordonAdoptionBlocked(ctx context.Context, tx *store.ReadTx) (blocked, err error) {
	drain, err := tx.UpdateDrainInForce(ctx)
	if err != nil {
		return nil, err
	}
	if drain != nil {
		return store.ErrUpdateDrainInForce, nil
	}
	pause, err := tx.ExecutionPause(ctx)
	if err != nil {
		return nil, err
	}
	if pause != nil {
		return store.ErrExecutionPauseInForce, nil
	}
	transition, found, err := tx.LatestUnattendedOperationTransition(ctx)
	if err != nil {
		return nil, err
	}
	if found && transition.State == domain.UnattendedStopped {
		return domain.ErrUnattendedOperationStopped, nil
	}
	return nil, nil
}

func cordonAdoptionWanted(ctx context.Context, tx *store.ReadTx, adoption domain.CordonAdoption) error {
	policy, found, err := tx.CordonAdoptionPolicy(ctx)
	if err != nil {
		return err
	}
	switch {
	case !found || policy.Settings.Pin(adoption.Vendor) != adoption.Prior:
		return &cordonAdoptionEnd{
			domain.CordonAdoptionSuperseded, domain.CordonAdoptionSettingsChanged, "the saved cordon pins changed",
		}
	case !policy.Allows(adoption.Vendor):
		return &cordonAdoptionEnd{
			domain.CordonAdoptionCanceled, domain.CordonAdoptionRevoked, "the owner turned automatic updates off",
		}
	case policy.Revision != adoption.PolicyRevision || policy.SettingsRevision != adoption.SourceRevision:
		return &cordonAdoptionEnd{
			domain.CordonAdoptionSuperseded, domain.CordonAdoptionSettingsChanged, "the instance settings changed",
		}
	}
	blocked, err := cordonAdoptionBlocked(ctx, tx)
	if err != nil || blocked == nil {
		return err
	}
	return &cordonAdoptionEnd{domain.CordonAdoptionDeferred, domain.CordonAdoptionOtherControl, blocked.Error()}
}

func (w *cordonAdoptionWorker) conclude(ctx context.Context, adoption domain.CordonAdoption, cause error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var (
		end    *cordonAdoptionEnd
		failed *cordonAdoptionFailure
	)
	switch {
	case errors.As(cause, &end):
	case errors.Is(cause, store.ErrCordonAdoptionMoved):
		return nil
	case errors.As(cause, &failed):
		end = &cordonAdoptionEnd{domain.CordonAdoptionDeferred, failed.reason, failed.Error()}
		if failed.reason.ProofFailure() && adoption.ProofFailures+1 >= cordonAdoptionProofAttempts {
			end.state = domain.CordonAdoptionRejected
		}
	default:
		end = &cordonAdoptionEnd{domain.CordonAdoptionDeferred, domain.CordonAdoptionProofUnavailable, cause.Error()}
	}
	return w.end(ctx, adoption, end)
}

func (w *cordonAdoptionWorker) end(ctx context.Context, adoption domain.CordonAdoption, end *cordonAdoptionEnd) error {
	now := w.now()
	next, err := adoption.Move(end.state, end.reason, end.detail, now)
	if err != nil {
		return err
	}
	if next.State == domain.CordonAdoptionDeferred {
		retry := now.Add(cordonAdoptionRetryWait(next)).UTC()
		next.RetryAt = &retry
	}
	withdrawn, err := w.unconfirmedProofs(ctx, adoption, next)
	if err != nil {
		return err
	}
	err = w.store.Write(ctx, func(tx *store.WriteTx) error {
		for _, record := range withdrawn {
			if _, err := tx.RecordAdapterConformance(ctx, record); err != nil {
				return err
			}
		}
		return tx.MoveCordonAdoption(ctx, adoption, next)
	})
	if errors.Is(err, store.ErrCordonAdoptionMoved) {
		return nil
	}
	if err != nil {
		return err
	}
	w.pending = nil
	w.logEnd(next)
	if !adoption.State.Saved() || w.settled == nil {
		return nil
	}
	return w.settled(ctx)
}

func (w *cordonAdoptionWorker) unconfirmedProofs(
	ctx context.Context, from, to domain.CordonAdoption,
) ([]domain.AdapterConformance, error) {
	unserved := to.State == domain.CordonAdoptionUnserved
	if !unserved && (!from.State.Saved() || to.State != domain.CordonAdoptionSuperseded || w.running == nil) {
		return nil, nil
	}
	read := w.tools.unconfirmed
	if read == nil {
		read = func(ctx context.Context) ([]cordonedLaunchProof, error) { return standingLaunchProofs(ctx, w.store) }
	}
	launches, err := read(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the launch proofs the running build lacks: %w", err)
	}
	records := make([]domain.AdapterConformance, 0, len(launches))
	for _, launch := range launches {
		adapter, err := launch.proof.adapter()
		if err != nil {
			return nil, err
		}
		record, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
			AdapterDigest: adapter.Digest, RunnerClass: launch.proof.Class, Launch: launch.proof.Launch,
			Outcome: domain.ConformanceSuperseded, ProvedAt: to.UpdatedAt,
		})
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, nil
}

func standingLaunchProofs(ctx context.Context, st *store.Store) ([]cordonedLaunchProof, error) {
	var standing []cordonedLaunchProof
	for _, launch := range cordonedLaunchProofs {
		stands, err := adapterProofStands(ctx, st, launch.proof)
		if err != nil {
			return nil, err
		}
		if stands {
			standing = append(standing, launch)
		}
	}
	return standing, nil
}

func cordonAdoptionRetryWait(adoption domain.CordonAdoption) time.Duration {
	if adoption.Reason == domain.CordonAdoptionProofExpired {
		return cordonAdoptionLongestRetry
	}
	if adoption.Reason.ProofFailure() {
		if adoption.ProofFailures <= 1 {
			return cordonAdoptionFirstProofWait
		}
		return cordonAdoptionLongestRetry
	}
	wait := cordonAdoptionFirstDeferral
	for range adoption.Tries - 1 {
		if wait *= 2; wait >= cordonAdoptionLongestRetry {
			return cordonAdoptionLongestRetry
		}
	}
	return wait
}

func (w *cordonAdoptionWorker) logEnd(adoption domain.CordonAdoption) {
	level := slog.LevelWarn
	if adoption.State == domain.CordonAdoptionServing {
		level = slog.LevelInfo
	}
	w.logger.Log(context.Background(), level, "a vendor CLI update's adoption ended",
		"vendor", adoption.Vendor, "state", adoption.State, "reason", adoption.Reason, "detail", adoption.Detail,
		"proposed", adoption.ProposedPath, "proposed_sha256", adoption.ProposedSHA256)
}

func (w *cordonAdoptionWorker) idle(ctx context.Context) (bool, error) {
	readiness, err := w.readiness(ctx)
	return err == nil && len(readiness.Blockers) == 0, err
}

func (w *cordonAdoptionWorker) activate(ctx context.Context, adoption domain.CordonAdoption) (bool, error) {
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		return cordonAdoptionWanted(ctx, tx, adoption)
	}); err != nil {
		return false, w.conclude(ctx, adoption, err)
	}
	if w.proofExpired(adoption) {
		return false, w.conclude(ctx, adoption, adoptionFailure(domain.CordonAdoptionProofExpired,
			"running work outlasted the proof, which is good for %s", cordonAdoptionProofAge))
	}
	if idle, err := w.idle(ctx); err != nil || !idle {
		return false, err
	}
	if err := w.commit(ctx, adoption); err != nil {
		return false, w.conclude(ctx, adoption, err)
	}
	return true, nil
}

func (w *cordonAdoptionWorker) proofExpired(adoption domain.CordonAdoption) bool {
	age := w.now().Sub(*adoption.ProvedAt)
	return age < 0 || age > cordonAdoptionProofAge
}

func (w *cordonAdoptionWorker) commit(ctx context.Context, adoption domain.CordonAdoption) error {
	if err := w.pending.kept.Authenticate(); err != nil {
		return adoptionFailure(domain.CordonAdoptionBuildChanged, "check the private copy again: %w", err)
	}
	source, err := w.tools.source(adoption.Vendor)
	if err != nil {
		return err
	}
	installed, err := cordon.FindInstalledBuild(adoption.Vendor, source)
	if err != nil {
		return adoptionFailure(domain.CordonAdoptionBuildChanged, "check the installed build again: %w", err)
	}
	if installed.Pin != adoption.Proposed() {
		return adoptionFailure(domain.CordonAdoptionBuildChanged, "the installed build changed after the proof")
	}
	if err := w.reviewApproved(ctx, adoption.Vendor, adoption.Proposed()); errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
		return &cordonAdoptionEnd{domain.CordonAdoptionDeferred, domain.CordonAdoptionOtherControl, err.Error()}
	} else if err != nil {
		return err
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := cordonAdoptionWanted(ctx, &tx.ReadTx, adoption); err != nil {
			return err
		}
		policy, _, err := tx.CordonAdoptionPolicy(ctx)
		if err != nil {
			return err
		}
		settings := policy.Settings.WithPin(adoption.Vendor, adoption.Proposed())
		digest, err := w.tools.configuration(settings)
		if err != nil {
			return adoptionFailure(domain.CordonAdoptionProofExpired, "configure the proved cordon again: %w", err)
		}
		if digest != adoption.ConfigurationDigest || w.proofExpired(adoption) {
			return adoptionFailure(domain.CordonAdoptionProofExpired, "the host configuration changed after the proof")
		}
		if err := installed.Recheck(); err != nil {
			return adoptionFailure(domain.CordonAdoptionBuildChanged, "the installed build changed after the proof: %w", err)
		}
		next, err := adoption.Move(domain.CordonAdoptionCommitted, "", "", w.now())
		if err != nil {
			return err
		}
		if next.ActivatedRevision, err = appendCordonSection(ctx, tx, settings, w.now()); err != nil {
			return err
		}
		return tx.MoveCordonAdoption(ctx, adoption, next)
	})
}

func appendCordonSection(
	ctx context.Context, tx *store.WriteTx, settings domain.CordonSettings, at time.Time,
) (int, error) {
	value, err := json.Marshal(settings)
	if err != nil {
		return 0, err
	}
	decoded, canonical, err := domain.DecodeInstanceSection(domain.InstanceSectionCordon, value)
	if err != nil {
		return 0, err
	}
	if err := CheckInstanceSettingsSection(decoded, domain.InstanceSectionCordon); err != nil {
		return 0, err
	}
	revision, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
		Section: domain.InstanceSectionCordon, Value: canonical, SetBy: cordonAdoptionSetBy,
	}, at.UTC())
	return revision.Revision, err
}

func (w *cordonAdoptionWorker) settle(ctx context.Context, adoption domain.CordonAdoption) (restart bool, err error) {
	expected := adoption.Proposed()
	if adoption.State == domain.CordonAdoptionRestoring {
		expected = adoption.Prior
	}
	var (
		policy  domain.CordonAdoptionPolicy
		found   bool
		blocked error
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) (err error) {
		if policy, found, err = tx.CordonAdoptionPolicy(ctx); err != nil {
			return err
		}
		blocked, err = cordonAdoptionBlocked(ctx, tx)
		return err
	}); err != nil {
		return false, err
	}
	if !found || policy.Settings.Pin(adoption.Vendor) != expected {
		return false, w.end(ctx, adoption, &cordonAdoptionEnd{
			domain.CordonAdoptionSuperseded, domain.CordonAdoptionSettingsChanged, "the saved cordon pins changed",
		})
	}
	if blocked != nil {
		w.blockedAt = w.now()
		return false, nil
	}
	if w.running == nil {
		if !cordonCheckFailed(w.failure) {
			return false, nil
		}
		return w.fallBack(ctx, policy, adoption, w.failure)
	}
	if pinOf(*w.running, adoption.Vendor) != expected {
		return w.idle(ctx)
	}
	if !w.confirmed.IsZero() && w.now().Sub(w.confirmed) < cordonAdoptionConfirmEvery {
		return false, nil
	}
	confirmed, err := w.confirm(ctx)
	w.confirmed = w.now()
	var failed *cordonAdoptionFailure
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.Is(err, engine.ErrWorkInterrupted):
		w.blockedAt = w.now()
		return false, nil
	case confirmed && adoption.State == domain.CordonAdoptionCommitted:
		return false, w.end(ctx, adoption, &cordonAdoptionEnd{state: domain.CordonAdoptionServing})
	case confirmed:
		return false, w.end(ctx, adoption, &cordonAdoptionEnd{
			domain.CordonAdoptionRestored, adoption.Reason, adoption.Detail,
		})
	case errors.As(err, &failed) && failed.reason.ProofFailure():
	case w.now().Sub(w.started) < cordonAdoptionConfirmFor || w.now().Sub(w.blockedAt) < cordonAdoptionConfirmFor:
		return false, err
	}
	if err == nil {
		err = fmt.Errorf("the running configuration wasn't proved within %s of the restart", cordonAdoptionConfirmFor)
	}
	return w.fallBack(ctx, policy, adoption, err)
}

func (w *cordonAdoptionWorker) confirm(ctx context.Context) (bool, error) {
	workCtx, end := w.work.BeginInterruptible(
		ctx, domain.RestartBlockerProbe, engine.OperationWork("cordon-cli-adoption"))
	defer end()
	var blocked error
	if err := w.store.Read(workCtx, func(tx *store.ReadTx) error {
		var err error
		blocked, err = cordonAdoptionBlocked(workCtx, tx)
		return err
	}); err != nil {
		if errors.Is(context.Cause(workCtx), engine.ErrWorkInterrupted) {
			return false, engine.ErrWorkInterrupted
		}
		return false, err
	}
	if blocked != nil || errors.Is(context.Cause(workCtx), engine.ErrWorkInterrupted) {
		return false, engine.ErrWorkInterrupted
	}
	confirmed, err := w.tools.confirm(workCtx, w.started)
	if errors.Is(context.Cause(workCtx), engine.ErrWorkInterrupted) {
		return false, engine.ErrWorkInterrupted
	}
	return confirmed, err
}

func cordonCheckFailed(err error) bool {
	var failed *HostCheckError
	return errors.As(err, &failed) && failed.Check == cordonHostCheck || launchCoverageRefusal(err)
}

func (w *cordonAdoptionWorker) fallBack(
	ctx context.Context, policy domain.CordonAdoptionPolicy, adoption domain.CordonAdoption, cause error,
) (restart bool, err error) {
	if adoption.State == domain.CordonAdoptionRestoring {
		return false, w.giveUp(ctx, adoption, domain.CordonAdoptionFallbackUnproved, cause)
	}
	if policy.Revision != adoption.PolicyRevision || !policy.Allows(adoption.Vendor) {
		return false, w.giveUp(ctx, adoption, domain.CordonAdoptionFallbackNotAllowed, cause)
	}
	if _, err := w.keptPrior(adoption); err != nil {
		return false, w.giveUp(ctx, adoption, domain.CordonAdoptionFallbackMissing, errors.Join(cause, err))
	}
	if err := w.reviewApproved(ctx, adoption.Vendor, adoption.Prior); err != nil {
		if !errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
			return false, err
		}
		return false, w.giveUp(ctx, adoption, domain.CordonAdoptionFallbackNotAllowed, errors.Join(cause, err))
	}
	if idle, err := w.idle(ctx); err != nil || !idle {
		return false, err
	}
	next, err := adoption.Move(domain.CordonAdoptionRestoring, domain.CordonAdoptionServingUnproved, cause.Error(), w.now())
	if err != nil {
		return false, err
	}
	err = w.store.Write(ctx, func(tx *store.WriteTx) error {
		current, found, err := tx.CordonAdoptionPolicy(ctx)
		if err != nil {
			return err
		}
		blocked, err := cordonAdoptionBlocked(ctx, &tx.ReadTx)
		if err != nil {
			return err
		}
		if !found || blocked != nil || current.Revision != policy.Revision ||
			current.SettingsRevision != policy.SettingsRevision {
			return store.ErrCordonAdoptionMoved
		}
		next.RestoredRevision, err = appendCordonSection(
			ctx, tx, current.Settings.WithPin(adoption.Vendor, adoption.Prior), w.now())
		if err != nil {
			return err
		}
		return tx.MoveCordonAdoption(ctx, adoption, next)
	})
	if errors.Is(err, store.ErrCordonAdoptionMoved) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	w.logger.Warn("a vendor CLI update didn't prove once it was running; restarting into the earlier build",
		"vendor", next.Vendor, "version", next.ProposedVersion, "prior_version", next.PriorVersion, "error", cause)
	return true, nil
}

func (w *cordonAdoptionWorker) giveUp(
	ctx context.Context, adoption domain.CordonAdoption, reason domain.CordonAdoptionReason, cause error,
) error {
	return w.end(ctx, adoption, &cordonAdoptionEnd{domain.CordonAdoptionUnserved, reason, cause.Error()})
}

func cordonAdoptionSettling(ctx context.Context, st *store.Store) (settling bool, err error) {
	err = st.Read(ctx, func(tx *store.ReadTx) error {
		active, found, err := tx.ActiveCordonAdoption(ctx)
		settling = found && active.State.Saved()
		return err
	})
	return settling, err
}

type CordonAdoptionStatus struct {
	Policy       *domain.CordonAdoptionPolicy `json:"policy,omitempty"`
	HoldsNewWork bool                         `json:"holds_new_work"`
	Attempts     []domain.CordonAdoption      `json:"attempts,omitempty"`
}

func readCordonAdoptionStatus(ctx context.Context, st *store.Store) (*CordonAdoptionStatus, error) {
	var status CordonAdoptionStatus
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		policy, found, err := tx.CordonAdoptionPolicy(ctx)
		if err != nil {
			return err
		}
		if found && len(policy.Vendors) > 0 {
			status.Policy = &policy
		}
		adoptions, err := tx.CordonAdoptions(ctx)
		if err != nil {
			return err
		}
		newest := map[domain.AgentVendor]domain.CordonAdoption{}
		for _, adoption := range adoptions {
			status.HoldsNewWork = status.HoldsNewWork || adoption.State.HoldsNewWork()
			if at, ok := newest[adoption.Vendor]; !ok || !adoption.UpdatedAt.Before(at.UpdatedAt) {
				newest[adoption.Vendor] = adoption
			}
		}
		for _, vendor := range domain.AllAgentVendors {
			if adoption, ok := newest[vendor]; ok {
				status.Attempts = append(status.Attempts, adoption)
			}
		}
		return nil
	})
	if err != nil || status.Policy == nil && len(status.Attempts) == 0 {
		return nil, err
	}
	return &status, nil
}

func newCordonAdoptionWorker(
	st *store.Store, stateDir string, build domain.Digest, started time.Time, claudeWiring *ClaudeComposition,
	failure error, codexApproved func(context.Context, domain.CordonPin) error, logger *slog.Logger,
) *cordonAdoptionWorker {
	w := &cordonAdoptionWorker{
		store: st, stateDir: stateDir, build: build, started: started, failure: failure,
		logger: logger.With("subsystem", "cordon_cli_adoption"),
		tools: cordonAdoptionTools{
			source: func(vendor domain.AgentVendor) (cordon.PinSource, error) {
				account, err := cordon.LookupAccount()
				if err != nil {
					return cordon.PinSource{}, err
				}
				return cordon.VendorPinSource(vendor, account.Home)
			},
			version: func(ctx context.Context, kept cordon.RetainedCLI) (domain.CLIVersion, error) {
				return kept.Version(ctx)
			},
			codexApproved: codexApproved,
		},
	}
	if claudeWiring == nil || claudeWiring.cordonCandidates == nil {
		return w
	}
	candidates, pins := claudeWiring.cordonCandidates, claudeWiring.cordon.Backend.Pins()
	w.running = &pins
	w.settled = func(ctx context.Context) error {
		return ActivateAgentSelection(ctx, st, claudeWiring.selectionGate.holdUncovered(ctx), w.now().UTC())
	}
	w.tools.prove, w.tools.configuration = candidates.prove, candidates.configuration
	w.tools.confirm, w.tools.recover = candidates.confirm, candidates.recover
	w.tools.unconfirmed = candidates.unconfirmed
	w.tools.report = claudeWiring.cordon.reportVersion
	return w
}
