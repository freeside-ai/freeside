package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type HostCheckOutcome string

const (
	HostCheckExited         HostCheckOutcome = "exited"
	HostCheckStalled        HostCheckOutcome = "stalled"
	HostCheckTimedOut       HostCheckOutcome = "timed_out"
	HostCheckLost           HostCheckOutcome = "lost"
	HostCheckNotStarted     HostCheckOutcome = "not_started"
	HostCheckHistoryRefused HostCheckOutcome = "history_refused"
)

type HostCheck struct {
	Host       domain.ExecutionHostID
	Repository string
	BaseRef    string
	Tip        string
	Commands   []verify.Command
	RetryEvery time.Duration

	Tree    func(ctx context.Context) (dir string, remove func() error, err error)
	Waiting func(reason string)
	Ended   func(HostCheckCommand)
}

type HostCheckCommand struct {
	Position  int
	Argv      []string
	Outcome   HostCheckOutcome
	ExitCode  int
	Output    []byte
	Truncated bool
	Reason    string
	Elapsed   time.Duration
}

func (c HostCheckCommand) Passed() bool { return c.Outcome == HostCheckExited && c.ExitCode == 0 }

var (
	ErrHostCheckRefused     = errors.New("the host check is refused")
	ErrHostCheckInterrupted = errors.New("the host check was interrupted")
	ErrHostCheckUnproven    = errors.New("a check's end isn't proven, so the host check keeps its place")
)

type liveHostChecks struct {
	mu   sync.Mutex
	live map[domain.InvocationID]bool
}

func (h *liveHostChecks) begin() (domain.InvocationID, func()) {
	invocation := domain.InvocationID("host-check-" + rand.Text())
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.live == nil {
		h.live = map[domain.InvocationID]bool{}
	}
	h.live[invocation] = true
	return invocation, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.live, invocation)
	}
}

func (h *liveHostChecks) running(invocation domain.InvocationID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.live[invocation]
}

func (e *Engine) RunHostCheck(ctx context.Context, check HostCheck) (failed int, err error) {
	port, err := e.hostCheckPort(ctx, check.Host)
	if err != nil {
		return 0, err
	}
	w := e.productionPublication
	invocation, forget := w.hostChecks.begin()
	defer forget()
	admission, workCtx, endWork, err := e.awaitHostCheckPlace(ctx, invocation, check)
	if err != nil {
		return 0, err
	}
	defer endWork()
	defer func() { err = errors.Join(err, w.releaseHostCheck(workCtx, admission)) }()
	for ordinal := range check.Commands {
		if workCtx.Err() != nil {
			return failed, hostCheckInterrupted(workCtx)
		}
		result, err := runHostCheckCommand(workCtx, port, admission, check, ordinal)
		if err != nil {
			return failed, fmt.Errorf("command %d: %w", ordinal+1, err)
		}
		if !result.Passed() {
			failed++
		}
		check.Ended(result)
	}
	return failed, nil
}

func (e *Engine) hostCheckPort(ctx context.Context, host domain.ExecutionHostID) (CordonedCheckPort, error) {
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.ExecutionHost(ctx, host)
		return err
	}); errors.Is(err, store.ErrNotFound) {
		return nil, unknownCheckHost(host)
	} else if err != nil {
		return nil, fmt.Errorf("read host %q: %w", host, err)
	}
	port := e.cordonedChecks[host]
	if port == nil || e.admission == nil || e.productionPublication == nil {
		return nil, fmt.Errorf("%w: the running daemon has no check port for host %q", ErrHostCheckRefused, host)
	}
	return port, nil
}

func unknownCheckHost(host domain.ExecutionHostID) error {
	return fmt.Errorf("%w: no execution host %q", ErrHostCheckRefused, host)
}

func hostCheckInterrupted(ctx context.Context) error {
	return fmt.Errorf("%w: %w", ErrHostCheckInterrupted, cmp.Or(ctx.Err(), context.Canceled))
}

func (e *Engine) awaitHostCheckPlace(
	ctx context.Context, invocation domain.InvocationID, check HostCheck,
) (domain.CordonedCheckAdmission, context.Context, func(), error) {
	var said string
	for {
		admission, workCtx, endWork, err := e.admitHostCheck(ctx, invocation, check)
		if err == nil {
			return admission, workCtx, endWork, nil
		}
		if ctx.Err() != nil || errors.Is(err, ErrWorkInterrupted) {
			return domain.CordonedCheckAdmission{}, nil, nil, hostCheckInterrupted(ctx)
		}
		var capped *domain.CordonedLaunchCapError
		switch {
		case store.ConformanceRefusal(err):
			return domain.CordonedCheckAdmission{}, nil, nil, fmt.Errorf(
				"%w: host %q has no current proof: %w", ErrHostCheckRefused, check.Host, err)
		case store.NewWorkClosed(err):
			return domain.CordonedCheckAdmission{}, nil, nil, fmt.Errorf("%w: %w", ErrHostCheckRefused, err)
		case errors.Is(err, store.ErrNotFound):
			return domain.CordonedCheckAdmission{}, nil, nil, unknownCheckHost(check.Host)
		case !errors.As(err, &capped):
			return domain.CordonedCheckAdmission{}, nil, nil, err
		case lacksProof(capped.Hold):
			return domain.CordonedCheckAdmission{}, nil, nil, fmt.Errorf(
				"%w: host %q has no current proof", ErrHostCheckRefused, check.Host)
		}
		if reason := hostCheckWait(capped.Hold); reason != said {
			said = reason
			check.Waiting(reason)
		}
		retry := time.NewTimer(check.RetryEvery)
		select {
		case <-ctx.Done():
			retry.Stop()
			return domain.CordonedCheckAdmission{}, nil, nil, hostCheckInterrupted(ctx)
		case <-e.running.InterruptSignal():
			retry.Stop()
			return domain.CordonedCheckAdmission{}, nil, nil, hostCheckInterrupted(ctx)
		case <-retry.C:
		}
	}
}

func lacksProof(hold domain.CordonedLaunchHold) bool {
	return slices.ContainsFunc(hold.Hosts, func(host domain.CordonedLaunchHost) bool {
		return slices.Contains(host.Conditions, domain.ExecutionHostProofNotCurrent)
	})
}

func hostCheckWait(hold domain.CordonedLaunchHold) string {
	var reasons []string
	for _, host := range hold.Hosts {
		for _, condition := range host.Conditions {
			if condition == domain.ExecutionHostCordonedCountFull && host.CordonedCount != nil {
				reasons = append(reasons, fmt.Sprintf("a free place on host %s (%d of %d in use)",
					host.HostID, host.CordonedCount.Running, host.CordonedCount.Limit))
				continue
			}
			reasons = append(reasons, fmt.Sprintf("host %s to clear %s", host.HostID, condition))
		}
	}
	if hold.Ahead > 0 {
		reasons = append(reasons, fmt.Sprintf("%d waiting task launches to start", hold.Ahead))
	}
	return strings.Join(reasons, ", ")
}

func (e *Engine) admitHostCheck(
	ctx context.Context, invocation domain.InvocationID, check HostCheck,
) (_ domain.CordonedCheckAdmission, _ context.Context, _ func(), err error) {
	const class = domain.BackendCordonedHostProcess
	workCtx, endWork, err := e.running.BeginInterruptibleUnlessDraining(ctx, e.store, domain.RestartBlockerVerificationJob, InvocationWork(invocation))
	if err != nil {
		return domain.CordonedCheckAdmission{}, nil, nil, err
	}
	defer func() {
		if err != nil {
			endWork()
		}
	}()
	offer, err := e.offerHostCheck(workCtx, check.Host)
	if err != nil {
		if errors.Is(context.Cause(workCtx), ErrWorkInterrupted) {
			return domain.CordonedCheckAdmission{}, nil, nil, ErrWorkInterrupted
		}
		return domain.CordonedCheckAdmission{}, nil, nil, err
	}
	admission := domain.CordonedCheckAdmission{
		InvocationID: invocation, IsolationClass: class, ExecutionHostID: check.Host,
		BackendConfigurationDigest: cmp.Or(offer.configurationDigest, domain.UnboundBackendConfigurationDigest),
		OperatingMode:              e.admission.environment.OperatingMode,
		Commands:                   len(check.Commands), Places: 1, AdmittedAt: e.admission.now().UTC(),
	}
	err = e.store.Write(workCtx, func(tx *store.WriteTx) error {
		var err error
		admission, err = tx.AdmitCordonedCheck(workCtx, admission, offer.snapshot.Declared.Snapshot())
		return err
	})
	if err != nil && errors.Is(context.Cause(workCtx), ErrWorkInterrupted) {
		return domain.CordonedCheckAdmission{}, nil, nil, ErrWorkInterrupted
	}
	return admission, workCtx, endWork, err
}

func (e *Engine) offerHostCheck(ctx context.Context, host domain.ExecutionHostID) (hostAdmission, error) {
	mode := e.admission.environment.OperatingMode
	floor, err := domain.RequiredCapabilities(mode, domain.BackendCordonedHostProcess, nil)
	if err != nil {
		return hostAdmission{}, err
	}
	closed := map[domain.ExecutionHostID][]domain.ExecutionHostCondition{}
	offered, err := e.admission.namedCordonOffers(ctx, e.store, mode, floor, closed)
	if err != nil {
		return hostAdmission{}, err
	}
	if cordon, composed := e.admission.cordons[domain.DaemonHostID]; composed && host == domain.DaemonHostID {
		declared, err := exec.CheckCapabilities(cordon.backend, floor)
		if err != nil {
			return hostAdmission{}, errors.Join(store.ErrBackendNotConformant, err)
		}
		offered = append(offered, hostAdmission{
			host: host, snapshot: declared, configurationDigest: cordon.configurationDigest,
		})
	}
	offered, hold, err := e.closeCheckHosts(ctx, mode, offered, closed)
	if err != nil {
		return hostAdmission{}, err
	}
	if at := slices.IndexFunc(offered, func(offer hostAdmission) bool { return offer.host == host }); at >= 0 {
		return offered[at], nil
	}
	at := slices.IndexFunc(hold.Hosts, func(held domain.CordonedLaunchHost) bool { return held.HostID == host })
	if at < 0 {
		return hostAdmission{}, unknownCheckHost(host)
	}
	return hostAdmission{}, &domain.CordonedLaunchCapError{
		Hold: domain.CordonedLaunchHold{Hosts: hold.Hosts[at : at+1]},
	}
}

func runHostCheckCommand(
	ctx context.Context, port CordonedCheckPort, admission domain.CordonedCheckAdmission, check HostCheck, ordinal int,
) (_ HostCheckCommand, err error) {
	command := check.Commands[ordinal]
	result := HostCheckCommand{Position: ordinal + 1, Argv: command.Argv}
	if command.History {
		result.Outcome = HostCheckHistoryRefused
		result.Reason = "it asks for git history, which a check launch can't give"
		return result, nil
	}
	workspace, remove, err := check.Tree(ctx)
	if ctx.Err() != nil {
		if err == nil {
			err = remove()
		}
		return HostCheckCommand{}, errors.Join(hostCheckInterrupted(ctx), err)
	}
	if err != nil {
		return HostCheckCommand{}, fmt.Errorf("write the tip's tree: %w", err)
	}
	defer func() { err = errors.Join(err, remove()) }()
	runID := cordonedCheckRunID(admission.InvocationID, ordinal)
	limited, cancel := context.WithTimeout(ctx, verify.DefaultCommandTimeout)
	defer cancel()
	started := time.Now()
	type checkOutcome struct {
		end CordonedCheckEnd
		err error
	}
	done := make(chan checkOutcome, 1)
	go func() {
		end, err := port.Check(limited, CordonedCheck{
			RunID: runID, Workspace: workspace, Class: admission.IsolationClass,
			Repository: check.Repository, BaseRef: check.BaseRef, BaseSHA: check.Tip,
			Argv: command.Argv, OperatingMode: admission.OperatingMode,
		})
		done <- checkOutcome{end: end, err: err}
	}()
	var end CordonedCheckEnd
	select {
	case out := <-done:
		end, err = out.end, out.err
	case <-ctx.Done():
		if errors.Is(context.Cause(ctx), ErrWorkInterrupted) {
			result.Elapsed = time.Since(started)
			return HostCheckCommand{}, hostCheckInterrupted(ctx)
		}
		out := <-done
		end, err = out.end, out.err
	}
	result.Elapsed = time.Since(started)
	if err != nil {
		if ctx.Err() != nil {
			return HostCheckCommand{}, hostCheckInterrupted(ctx)
		}
		checkErr := err
		if end, err = recoverHostCheck(ctx, port, runID); errors.Is(err, stage.ErrCordonNoRun) {
			result.Outcome, result.Reason = HostCheckNotStarted, checkErr.Error()
			return result, nil
		}
		if err != nil {
			return HostCheckCommand{}, errors.Join(ErrHostCheckUnproven, checkErr, err)
		}
	}
	port.ReleaseFinished(context.WithoutCancel(ctx), []string{runID})
	return endedHostCheck(ctx, limited, result, end)
}

func recoverHostCheck(ctx context.Context, port CordonedCheckPort, runID string) (CordonedCheckEnd, error) {
	ctx, cancel := context.WithTimeout(ctx, verificationCleanupTimeout)
	defer cancel()
	return port.RecoverCheck(ctx, runID)
}

func endedHostCheck(
	ctx, limited context.Context, result HostCheckCommand, end CordonedCheckEnd,
) (HostCheckCommand, error) {
	result.ExitCode, result.Output, result.Truncated, result.Reason = end.ExitCode, end.Output, end.Truncated, end.Reason
	switch end.EndedBy {
	case stage.CordonEndedByExited:
		result.Outcome = HostCheckExited
		return result, nil
	case stage.CordonEndedByStalled:
		result.Outcome = HostCheckStalled
		return result, nil
	case stage.CordonEndedByLost:
		result.Outcome = HostCheckLost
		return result, nil
	case stage.CordonEndedByCanceled:
		switch {
		case ctx.Err() != nil:
			return HostCheckCommand{}, hostCheckInterrupted(ctx)
		case limited.Err() != nil:
			result.Outcome = HostCheckTimedOut
		default:
			result.Outcome = HostCheckLost
			result.Reason = cmp.Or(end.Reason, "something other than this host check canceled it")
		}
		return result, nil
	}
	return HostCheckCommand{}, fmt.Errorf("check ended by %q", end.EndedBy)
}

func (w *productionPublicationWorkflow) releaseHostCheck(
	ctx context.Context, admission domain.CordonedCheckAdmission,
) error {
	if w.checkCleanupInterrupted(ctx) {
		return nil
	}
	if err := w.releaseCordonedChecks(ctx, admission); err != nil {
		return fmt.Errorf("release the host check's place: %w", err)
	}
	if w.checkCleanupInterrupted(ctx) {
		return nil
	}
	_, open, err := w.openChecks(context.WithoutCancel(ctx), admission.InvocationID)
	if err != nil {
		return fmt.Errorf("read the host check's place: %w", err)
	}
	if open {
		return ErrHostCheckUnproven
	}
	return nil
}
