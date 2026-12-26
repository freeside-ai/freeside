package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type antigravityWriters struct {
	homes  antigravityHomes
	public publicRepositoryCheck
}

func newAntigravityWriters(st *store.Store) antigravityWriters {
	return antigravityWriters{
		homes:  antigravityHomes{store: st, now: func() time.Time { return time.Now().UTC() }},
		public: gitHubPublicRepositoryCheck(),
	}
}

func (g *cordonGate) checkWriter(ctx context.Context, writer *runnerio.ACPWriterLaunch) error {
	if writer == nil {
		return nil
	}
	admission, err := g.admission(ctx, writer.InvocationID)
	if err != nil {
		return fmt.Errorf("read the admission of %s: %w", writer.InvocationID, err)
	}
	return writerMatchesAdmission(*writer, admission, g.host)
}

func writerMatchesAdmission(
	writer runnerio.ACPWriterLaunch, admission domain.ExecutionAdmission, host domain.ExecutionHostID,
) error {
	binding := admission.AgentBinding
	if binding == nil {
		return fmt.Errorf("%w: admission %s binds no agent", runnerio.ErrACPWriterUnproven, admission.InvocationID)
	}
	admitted := writer
	admitted.InvocationID, admitted.WorkflowRunID = admission.InvocationID, admission.RunID
	admitted.AdmissionID, admitted.Base = admission.ID, admission.Base
	admitted.Host, admitted.Class = admission.Host(), domain.RunnerBackendClass(admission.Backend)
	admitted.Harness, admitted.Model, admitted.Effort = binding.HarnessClient, binding.RouteModelID, binding.NativeEffort
	if writer != admitted || writer.Host != host {
		return fmt.Errorf("%w: the launch is not the one admission %s approved on host %q",
			runnerio.ErrACPWriterUnproven, admission.InvocationID, host)
	}
	return nil
}

func (g *cordonGate) antigravityWriterRequest(
	admission domain.ExecutionAdmission, launch stage.CordonLaunch,
) (cordon.AntigravityWriterRequest, error) {
	if launch.Writer == nil {
		return cordon.AntigravityWriterRequest{}, fmt.Errorf("admission %s names harness %q, and its launch names no ACP writer",
			launch.InvocationID, admission.AgentBinding.HarnessClient)
	}
	if launch.Writer.RunID != launch.RunID || launch.Writer.Base != launch.Base || len(launch.Args) != 0 || launch.AskUsage {
		return cordon.AntigravityWriterRequest{}, fmt.Errorf("launch %s mixes an ACP writer with another launch", launch.InvocationID)
	}
	if err := writerMatchesAdmission(*launch.Writer, admission, g.host); err != nil {
		return cordon.AntigravityWriterRequest{}, err
	}
	if err := antigravityEffortAgrees(admission.AgentBinding); err != nil {
		return cordon.AntigravityWriterRequest{}, err
	}
	home, err := cordon.ParseAntigravityHome(admission.AgentBinding.AuthStoreVolume)
	if err != nil {
		return cordon.AntigravityWriterRequest{}, err
	}
	req := cordon.AntigravityWriterRequest{
		Launch: *launch.Writer, Prompt: launch.Prompt, Home: home, RequireProof: g.requiresProof(admission),
		Inputs: launch.Inputs, InputBlobs: g.inputBlobs, ProtectedPaths: launch.ProtectedPaths,
	}
	return req, req.Validate()
}

func (g *cordonGate) holdWriterHome(ctx context.Context, admission domain.ExecutionAdmission, runID string) error {
	if admission.AuthIdentityID == nil {
		return fmt.Errorf("admission %s names no auth identity for its Antigravity writer", admission.InvocationID)
	}
	started, err := g.Started(ctx, runID)
	if err != nil {
		return fmt.Errorf("ask host %q whether %s already runs: %w", g.host, runID, err)
	}
	if started {
		return fmt.Errorf("%s already runs on host %q, and its recovery owns it", runID, g.host)
	}
	if err := g.antigravity.public(ctx, admission.Base.RepositoryID); err != nil {
		return err
	}
	binding, holder := admission.AgentBinding, domain.InvocationID(runID)
	if err := g.antigravity.homes.releaseHolder(ctx, binding.EnrollmentID, g.host, holder); err != nil {
		return err
	}
	hold, err := g.antigravity.homes.acquire(ctx, antigravitySignIn{
		enrollment: binding.EnrollmentID, identity: *admission.AuthIdentityID,
		host: g.host, generation: binding.EnrollmentGeneration,
	}, domain.AntigravityCallWriter, holder, antigravityUntilReleased)
	if err != nil {
		return err
	}
	if hold.home.Locator() != binding.AuthStoreVolume {
		return fmt.Errorf("admission %s names another home than its sign-in's: %w",
			admission.InvocationID, domain.ErrEnrollmentPairing)
	}
	return nil
}

func (g *cordonGate) antigravityWrite(
	ctx context.Context, req cordon.AntigravityWriterRequest,
) (cordon.LaunchResult, error) {
	res, err := g.backend.AntigravityWriter(ctx, req)
	if evidence := cordon.UnprovenWriterEvidence(&req.Launch, err); evidence != nil {
		res, err = cordon.LaunchResult{
			EndedBy: cordon.EndedBy(evidence.End.EndedBy), ExitCode: evidence.End.ExitCode, Writer: evidence,
		}, nil
	}
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	if err := g.confirmWriter(context.WithoutCancel(ctx), &req.Launch, res.EndedBy, res.ExitCode, res.Writer); err != nil {
		return cordon.LaunchResult{}, fmt.Errorf("keep the writer's result: %w", err)
	}
	return res, nil
}

func (g *cordonGate) confirmWriter(
	ctx context.Context, writer *runnerio.ACPWriterLaunch,
	endedBy cordon.EndedBy, exitCode int, evidence *runnerio.ACPWriterEvidence,
) error {
	if writer == nil {
		return nil
	}
	admission, err := g.admission(ctx, writer.InvocationID)
	if err != nil {
		return fmt.Errorf("read the admission of %s: %w", writer.InvocationID, err)
	}
	binding, homes := admission.AgentBinding, g.antigravity.homes
	if cordon.WriterSignedOut(writer, evidence) {
		return homes.recordSignedOut(ctx, binding.EnrollmentID, binding.EnrollmentGeneration)
	}
	if endedBy != cordon.EndedByExited || exitCode != 0 {
		return nil
	}
	hold := antigravityHold{kind: domain.AntigravityCallWriter}
	if err := homes.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		hold.CLIHeldHomeHold, err = tx.GetCLIHeldHomeHold(
			ctx, binding.EnrollmentID, g.host, domain.InvocationID(writer.RunID))
		return err
	}); err != nil {
		return err
	}
	return homes.confirm(ctx, hold, false)
}

func writerConfirmError(err error, evidence *runnerio.ACPWriterEvidence) error {
	for _, ended := range []error{
		domain.ErrNoAntigravitySignIn, domain.ErrAntigravityCallNotApproved, errAntigravityHoldEnded, store.ErrNotFound,
	} {
		if errors.Is(err, ended) {
			return &stage.CordonExportRefusal{
				Reason: "the approval it ran under ended before its result was kept", Err: err, Writer: evidence,
			}
		}
	}
	return err
}

type unreleasedWriters struct {
	mu     sync.Mutex
	runIDs []string
}

func (u *unreleasedWriters) take(runIDs []string) []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	taken := slices.Compact(slices.Sorted(slices.Values(slices.Concat(u.runIDs, runIDs))))
	u.runIDs = nil
	return taken
}

func (u *unreleasedWriters) keep(runIDs ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.runIDs = append(u.runIDs, runIDs...)
}

func (g *cordonGate) releaseWriterHomes(ctx context.Context, runIDs []string) error {
	var held []domain.CLIHeldHomeHold
	if err := g.antigravity.homes.store.Read(ctx, func(tx *store.ReadTx) error {
		return eachAntigravityEnrollment(ctx, tx, func(_ domain.AuthIdentity, enrollment domain.ClientEnrollment) error {
			for _, runID := range runIDs {
				hold, err := tx.GetCLIHeldHomeHold(ctx, enrollment.ID, g.host, domain.InvocationID(runID))
				if errors.Is(err, store.ErrNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				if hold.ReleasedAt == nil {
					held = append(held, hold)
				}
			}
			return nil
		})
	}); err != nil {
		g.unreleased.keep(runIDs...)
		return err
	}
	var errs []error
	for _, hold := range held {
		started, err := g.Started(ctx, string(hold.Holder))
		switch {
		case err != nil:
		case started:
			err = fmt.Errorf("host %q still holds the finished run %s", g.host, hold.Holder)
		default:
			err = g.antigravity.homes.release(ctx, antigravityHold{CLIHeldHomeHold: hold})
		}
		if err != nil {
			g.unreleased.keep(string(hold.Holder))
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
