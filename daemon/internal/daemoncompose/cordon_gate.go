package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/exportscan"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type cordonLauncher interface {
	Launch(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error)
	Export(context.Context, cordon.ExportRequest) (cordon.ExportResult, error)
	Started(context.Context, string) (bool, error)
	RequestCancellation(context.Context, string) error
	Recover(context.Context, cordon.RecoverRequest) (cordon.RecoveryResult, error)
	AuthenticateReleasedExport(ctx context.Context, runID, dir string, writer *runnerio.ACPWriterLaunch) error
	ReleaseFinished(context.Context, []string) error
	SendMessage(ctx context.Context, runID string, ordinal int64, commandID, text string) error
	Check(context.Context, cordon.CheckRequest) (cordon.CheckResult, error)
	RecoverCheck(context.Context, cordon.CheckRecoverRequest) (cordon.CheckResult, error)
	Detach()
	DeviceHold(ctx context.Context, runID string) (*cordon.DeviceHold, error)
	ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error)
	Leftovers(context.Context) (cordon.Leftovers, error)
	AntigravityCall(context.Context, cordon.AntigravityCallRequest) (cordon.AntigravityAnswer, error)
	AntigravityWriter(context.Context, cordon.AntigravityWriterRequest) (cordon.LaunchResult, error)
}

type codexWriteLauncher interface {
	CodexWrite(context.Context, cordon.CodexWriteRequest) (cordon.LaunchResult, error)
	HasCodexCLI() bool
}

type codexWriterAccessFunc func(
	ctx context.Context, runID domain.RunID, identity domain.AuthIdentityID, snapshotPath string,
	admitted *credential.CodexAdmissionGeneration,
) (runnerio.CodexAccessSnapshot, error)

type cordonGate struct {
	backend      cordonLauncher
	codexBackend codexWriteLauncher
	host         domain.ExecutionHostID
	probe        func(context.Context, domain.RunnerBackendClass) error
	settle       func(context.Context, domain.RunnerBackendClass, error) error
	deviceHold   func(ctx context.Context, runID string, hold *cordon.DeviceHold) error
	desktop      *hostDesktop
	facts        func() *cordon.HostFacts
	lost         func(context.Context) (bool, error)
	admission    func(context.Context, domain.InvocationID) (domain.ExecutionAdmission, error)
	readToken    func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error)
	codexAccess  codexWriterAccessFunc
	antigravity  antigravityWriters
	inputBlobs   runnerio.InputBlobSource
	unattended   bool
	scanRoot     string
	logger       *slog.Logger
	detaching    atomic.Bool
	unreleased   unreleasedWriters
}

var (
	_ stage.CordonGate   = (*cordonGate)(nil)
	_ cordonLauncher     = (*cordon.Backend)(nil)
	_ cordonLauncher     = (*cordonhost.Client)(nil)
	_ codexWriteLauncher = (*cordon.Backend)(nil)
)

type cordonGateConfig struct {
	store        *store.Store
	readToken    func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error)
	codexAccess  codexWriterAccessFunc
	inputBlobs   runnerio.InputBlobSource
	unattended   bool
	scanRoot     string
	logger       *slog.Logger
	hostsChanged func()
}

func newCordonGate(
	launcher cordonLauncher, host domain.ExecutionHostID, proofs *cordonProofs, cfg cordonGateConfig,
) *cordonGate {
	var codexBackend codexWriteLauncher
	if host == domain.DaemonHostID {
		codexBackend, _ = launcher.(codexWriteLauncher)
	}
	return &cordonGate{
		backend: launcher, codexBackend: codexBackend, host: host,
		probe: func(ctx context.Context, class domain.RunnerBackendClass) error {
			return proofs.PreJob(ctx, host, class)
		},
		settle: func(ctx context.Context, class domain.RunnerBackendClass, failed error) error {
			return proofs.Settle(ctx, host, class, failed)
		},
		deviceHold: simulatorHoldNotice(cfg.store, host, func() time.Time { return time.Now().UTC() }),
		desktop:    proofs.Desktop(host),
		lost:       func(ctx context.Context) (bool, error) { return hostLost(cfg.store)(ctx, host) },
		admission: func(ctx context.Context, id domain.InvocationID) (domain.ExecutionAdmission, error) {
			var admission domain.ExecutionAdmission
			err := cfg.store.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				admission, err = tx.GetExecutionAdmission(ctx, id)
				return err
			})
			return admission, err
		},
		readToken: cfg.readToken, codexAccess: cfg.codexAccess, antigravity: newAntigravityWriters(cfg.store),
		inputBlobs: cfg.inputBlobs,
		unattended: cfg.unattended, scanRoot: cfg.scanRoot, logger: cfg.logger,
	}
}

func cordonDriverLifetime(ctx context.Context, detach func()) context.Context {
	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	context.AfterFunc(ctx, func() {
		detach()
		cancel()
	})
	return lifetime
}

func (g *cordonGate) Detach() {
	g.detaching.Store(true)
	g.backend.Detach()
}

func (g *cordonGate) Close(context.Context) error {
	g.Detach()
	return nil
}

func (g *cordonGate) PreJob(ctx context.Context, id domain.InvocationID) error {
	if err := g.refuseLost(ctx); err != nil {
		return err
	}
	_, err := untilHostLost(ctx, g, func() (struct{}, error) { return struct{}{}, g.preJob(ctx, id) })
	return err
}

func (g *cordonGate) preJob(ctx context.Context, id domain.InvocationID) error {
	admission, err := g.admission(ctx, id)
	if err != nil {
		return fmt.Errorf("read the admission of %s: %w", id, err)
	}
	class := domain.RunnerBackendClass(admission.Backend)
	if g.requiresProof(admission) {
		return g.probe(ctx, class)
	}
	if g.desktop.usedByPass(class) && !g.desktop.free() {
		return errDesktopPass(hostClass{g.host, class})
	}
	if g.facts == nil {
		return nil
	}
	facts := g.facts()
	switch {
	case facts != nil:
		return facts.Refusal(class)
	case class.NeedsDesktopControl():
		return fmt.Errorf("cordon gate: host %q hasn't reported that it can grant desktop control", g.host)
	}
	return nil
}

func (g *cordonGate) requiresProof(admission domain.ExecutionAdmission) bool {
	return g.unattended || admission.OperatingMode == domain.ModeUnattended ||
		admission.AgentBinding != nil && admission.AgentBinding.HarnessClient == domain.HarnessClientAntigravityCLI
}

func pinCheckFailed(err error) bool {
	var failed *cordon.ConformanceFailure
	return errors.As(err, &failed) && (failed.Check == cordon.CheckAgentCLIPin || failed.Check == cordon.CheckCodexCLIPin)
}

func (g *cordonGate) Launch(ctx context.Context, launch stage.CordonLaunch) (stage.CordonEnd, error) {
	if g.detaching.Load() {
		return stage.CordonEnd{}, stage.ErrCordonDetached
	}
	if err := g.refuseLost(ctx); err != nil {
		return stage.CordonEnd{}, err
	}
	class, requireProof, runLaunch, err := g.prepareLaunch(ctx, launch)
	if err != nil {
		if g.detaching.Load() {
			return stage.CordonEnd{}, fmt.Errorf("%w: %w", stage.ErrCordonDetached, err)
		}
		return stage.CordonEnd{}, err
	}
	launchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		if !g.detaching.Load() {
			cancel()
		}
	})
	defer stop()
	waitCtx, giveUp := context.WithCancel(ctx)
	defer giveUp()
	res, err := untilHostLost(ctx, g, func() (cordon.LaunchResult, error) {
		if class.NeedsDesktopControl() {
			done, err := g.takeDesktop(waitCtx)
			if err != nil {
				return cordon.LaunchResult{}, err
			}
			defer done()
		}
		ended := func(error) {}
		if class.NeedsSimulator() {
			ended = g.watchDeviceHold(ctx, launch.RunID)
		}
		res, err := runLaunch(launchCtx)
		ended(err)
		if err != nil && (requireProof || pinCheckFailed(err)) {
			if settleErr := g.settle(ctx, class, err); settleErr != nil {
				g.logger.Warn("settle the host's proof condition after a failed launch", "error", settleErr)
			}
		}
		return res, err
	})
	if err != nil {
		return stage.CordonEnd{}, cordonPortError(err)
	}
	end, err := g.end(ctx, res.EndedBy, res.ExitCode, res.TranscriptPath, res.StderrPath)
	end.Writer = res.Writer
	return end, err
}

func (g *cordonGate) prepareLaunch(
	ctx context.Context, launch stage.CordonLaunch,
) (domain.RunnerBackendClass, bool, func(context.Context) (cordon.LaunchResult, error), error) {
	admission, err := g.admission(ctx, launch.InvocationID)
	if err != nil {
		return "", false, nil, fmt.Errorf("read the admission of %s: %w", launch.InvocationID, err)
	}
	class := domain.RunnerBackendClass(admission.Backend)
	if !launchable(class, g.host) {
		return "", false, nil, fmt.Errorf(
			"admission %s names backend %q, which this host's cordon doesn't launch", launch.InvocationID, admission.Backend)
	}
	binding := admission.AgentBinding
	if binding == nil {
		return "", false, nil, fmt.Errorf("admission %s binds no enrollment generation", launch.InvocationID)
	}
	if launch.Writer != nil && binding.HarnessClient != domain.HarnessClientAntigravityCLI {
		return "", false, nil, fmt.Errorf("admission %s names harness %q, and its launch is an ACP writer's",
			launch.InvocationID, binding.HarnessClient)
	}
	requireProof := g.requiresProof(admission)
	switch binding.HarnessClient {
	case "", domain.HarnessClientClaudeCode:
		token, err := g.readToken(ctx, binding.EnrollmentID, binding.EnrollmentGeneration)
		if err != nil {
			return "", false, nil, fmt.Errorf("enrollment %s generation %d: %w",
				binding.EnrollmentID, binding.EnrollmentGeneration, err)
		}
		req := cordon.LaunchRequest{
			Class: class, RunID: launch.RunID, Repository: launch.Base.Repo, BaseRef: launch.Base.BaseRef, BaseSHA: launch.Base.BaseSHA,
			Prompt: launch.Prompt, HostInstructions: launch.Instructions, Args: launch.Args, Token: token, RequireProof: requireProof,
			Inputs: launch.Inputs, InputBlobs: g.inputBlobs, AskUsage: launch.AskUsage,
		}
		return class, requireProof, func(launchCtx context.Context) (cordon.LaunchResult, error) {
			return g.backend.Launch(launchCtx, req)
		}, nil
	case domain.HarnessClientCodexCLI:
		if class != domain.BackendCordonedHostProcess {
			return "", false, nil, fmt.Errorf("a Codex writer runs only under %s, not %q",
				domain.BackendCordonedHostProcess, class)
		}
		if g.host != domain.DaemonHostID || g.codexBackend == nil || !g.codexBackend.HasCodexCLI() {
			return "", false, nil, fmt.Errorf("host %q has no pinned Codex CLI for a cordoned writer", g.host)
		}
		if g.codexAccess == nil {
			return "", false, nil, errors.New("cordon gate has no Codex access snapshot reader")
		}
		if admission.AuthIdentityID == nil || *admission.AuthIdentityID == "" {
			return "", false, nil, fmt.Errorf("admission %s names no auth identity for its Codex writer", launch.InvocationID)
		}
		if launch.Instructions.Vendor != domain.AgentVendorCodex {
			return "", false, nil, fmt.Errorf("codex writer launch carries %q instructions", launch.Instructions.Vendor)
		}
		if launch.AskUsage {
			return "", false, nil, errors.New("codex writer launch does not support Claude usage queries")
		}
		snapshot, err := g.codexAccess(ctx, admission.RunID, *admission.AuthIdentityID, binding.AuthStoreVolume,
			&credential.CodexAdmissionGeneration{
				EnrollmentID: binding.EnrollmentID, Generation: binding.EnrollmentGeneration,
			})
		if err != nil {
			return "", false, nil, fmt.Errorf("identity %s generation %d access snapshot: %w",
				*admission.AuthIdentityID, binding.EnrollmentGeneration, err)
		}
		instructions := launch.Instructions
		req := cordon.CodexWriteRequest{
			Class: class, RunID: launch.RunID, Repository: launch.Base.Repo, BaseRef: launch.Base.BaseRef, BaseSHA: launch.Base.BaseSHA,
			Prompt: launch.Prompt, HostInstructions: &instructions, Args: launch.Args, Credential: snapshot, RequireProof: requireProof,
			Inputs: launch.Inputs, InputBlobs: g.inputBlobs,
		}
		return class, requireProof, func(launchCtx context.Context) (cordon.LaunchResult, error) {
			return g.codexBackend.CodexWrite(launchCtx, req)
		}, nil
	case domain.HarnessClientAntigravityCLI:
		req, err := g.antigravityWriterRequest(admission, launch)
		if err != nil {
			return "", false, nil, err
		}
		if err := g.holdWriterHome(ctx, admission, launch.RunID); err != nil {
			return "", false, nil, err
		}
		return class, requireProof, func(launchCtx context.Context) (cordon.LaunchResult, error) {
			return g.antigravityWrite(launchCtx, req)
		}, nil
	}
	return "", false, nil, fmt.Errorf("admission %s names harness %q, which this cordon gate does not launch",
		launch.InvocationID, binding.HarnessClient)
}

func (g *cordonGate) takeDesktop(ctx context.Context) (done func(), err error) {
	done, err = g.desktop.launch(ctx)
	if err != nil {
		if g.detaching.Load() {
			return nil, fmt.Errorf("%w: %w", stage.ErrCordonDetached, err)
		}
		return nil, err
	}
	if err := g.refuseLost(context.WithoutCancel(ctx)); err != nil {
		done()
		return nil, err
	}
	return done, nil
}

func launchable(class domain.RunnerBackendClass, host domain.ExecutionHostID) bool {
	switch class {
	case domain.BackendCordonedHostProcess:
		return true
	case domain.BackendUncordonedSimulatorHostProcess, domain.BackendUncordonedDesktopHostProcess,
		domain.BackendUncordonedSimulatorDesktopHostProcess:
		return host != domain.DaemonHostID
	case domain.BackendFreshVMReadOnlyVolumeHandoff, domain.BackendCredentialFreeHostVerification:
	}
	return false
}

func (g *cordonGate) Export(ctx context.Context, req stage.CordonExportRequest) (stage.CordonExport, error) {
	if err := g.checkWriter(ctx, req.Writer); err != nil {
		return stage.CordonExport{}, cordonPortError(err)
	}
	res, err := untilHostLost(ctx, g, func() (cordon.ExportResult, error) {
		return g.backend.Export(ctx, cordonExportRequest(req))
	})
	if err == nil {
		err = cordon.CheckExportedWriter(req.RunID, req.Writer, res.Writer)
	}
	if err != nil {
		return stage.CordonExport{}, cordonPortError(err)
	}
	return cordonExportResult(res), nil
}

func (g *cordonGate) Started(ctx context.Context, runID string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, hostHelloTimeout)
	defer cancel()
	return g.backend.Started(ctx, runID)
}

func (g *cordonGate) RequestCancellation(ctx context.Context, runID string) error {
	_, err := untilHostLost(ctx, g, func() (struct{}, error) {
		return struct{}{}, g.backend.RequestCancellation(ctx, runID)
	})
	return cordonPortError(err)
}

func (g *cordonGate) Recover(ctx context.Context, req stage.CordonExportRequest) (stage.CordonRecovery, error) {
	if g.detaching.Load() {
		return stage.CordonRecovery{}, stage.ErrCordonDetached
	}
	if err := g.refuseLost(ctx); err != nil {
		return stage.CordonRecovery{}, err
	}
	if err := g.checkWriter(ctx, req.Writer); err != nil {
		return stage.CordonRecovery{}, fmt.Errorf("recover before its end is proven: %w", err)
	}
	res, err := untilHostLost(ctx, g, func() (cordon.RecoveryResult, error) {
		ended := func(error) {}
		if g.host != domain.DaemonHostID {
			ended = g.watchDeviceHold(ctx, req.RunID)
		}
		res, err := g.backend.Recover(ctx, cordon.RecoverRequest{RunID: req.RunID, Export: cordonExportRequest(req)})
		ended(err)
		return res, err
	})
	if evidence := cordon.UnprovenWriterEvidence(req.Writer, err); evidence != nil {
		res, err = cordon.RecoveryResult{
			Outcome: cordon.RecoveryFailed, EndedBy: cordon.EndedBy(evidence.End.EndedBy),
			ExitCode: evidence.End.ExitCode, Writer: evidence,
		}, nil
	}
	if err != nil {
		refused := cordonPortError(err)
		var refusal *stage.CordonExportRefusal
		if errors.As(refused, &refusal) {
			refusal.Writer = cordon.WriterExportEvidence(req.Writer, err)
		}
		return stage.CordonRecovery{}, refused
	}
	if err := g.confirmWriter(ctx, req.Writer, res.EndedBy, res.ExitCode, res.Writer); err != nil {
		return stage.CordonRecovery{}, writerConfirmError(err, res.Writer)
	}
	out := stage.CordonRecovery{Reason: res.Reason}
	switch res.Outcome {
	case cordon.RecoveryExported:
		out.Outcome, out.Export = stage.CordonRecoveryExported, cordonExportResult(res.Export)
		out.End = stage.CordonEnd{EndedBy: stage.CordonEndedByExited, Writer: res.Export.Writer}
		return out, nil
	case cordon.RecoveryFailed:
		end, err := g.end(ctx, res.EndedBy, res.ExitCode, res.TranscriptPath, res.StderrPath)
		if err != nil {
			return stage.CordonRecovery{}, err
		}
		end.Writer = res.Writer
		out.Outcome, out.End = stage.CordonRecoveryFailed, end
		return out, nil
	case cordon.RecoveryCanceled:
		out.Outcome = stage.CordonRecoveryCanceled
		out.End = stage.CordonEnd{EndedBy: stage.CordonEndedByCanceled, ExitCode: res.ExitCode, Writer: res.Writer}
		return out, nil
	case cordon.RecoveryLost:
		out.Outcome = stage.CordonRecoveryLost
		out.End = stage.CordonEnd{EndedBy: stage.CordonEndedByLost, ExitCode: res.ExitCode}
		return out, nil
	}
	return stage.CordonRecovery{}, fmt.Errorf("cordon recovery reported outcome %q", res.Outcome)
}

func (g *cordonGate) SendMessage(ctx context.Context, runID string, ordinal int64, commandID, text string) error {
	return cordonPortError(g.backend.SendMessage(ctx, runID, ordinal, commandID, text))
}

func (g *cordonGate) ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error) {
	if err := g.refuseLost(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, hostHelloTimeout)
	defer cancel()
	data, err := g.backend.ReadLiveTranscript(ctx, runID, offset, maxBytes)
	return data, cordonPortError(err)
}

func (g *cordonGate) AuthenticateReleasedExport(
	ctx context.Context, runID, dir string, writer *runnerio.ACPWriterLaunch,
) error {
	err := g.checkWriter(ctx, writer)
	if err == nil {
		err = g.backend.AuthenticateReleasedExport(ctx, runID, dir, writer)
	}
	if errors.Is(err, cordon.ErrExportUnauthenticated) || errors.Is(err, runnerio.ErrACPWriterUnproven) {
		return fmt.Errorf("%w: %w", stage.ErrUnsupportedStart, err)
	}
	return err
}

func (g *cordonGate) ReleaseFinished(ctx context.Context, runIDs []string) {
	runIDs = g.unreleased.take(runIDs)
	if err := g.refuseLost(ctx); err != nil {
		g.unreleased.keep(runIDs...)
		return
	}
	if err := g.backend.ReleaseFinished(ctx, runIDs); err != nil {
		g.logger.Warn("release finished cordoned runs", "runs", runIDs, "error", err)
	}
	if err := g.releaseWriterHomes(ctx, runIDs); err != nil {
		g.logger.Warn("release finished writers' Antigravity homes; the next release retries", "runs", runIDs, "error", err)
	}
}

func (g *cordonGate) end(
	ctx context.Context, endedBy cordon.EndedBy, exitCode int, transcriptPath, stderrPath string,
) (stage.CordonEnd, error) {
	out := stage.CordonEnd{ExitCode: exitCode}
	switch endedBy {
	case cordon.EndedByExited:
		out.EndedBy = stage.CordonEndedByExited
		if exitCode == 0 {
			return out, nil
		}
	case cordon.EndedByStalled:
		out.EndedBy = stage.CordonEndedByStalled
	case cordon.EndedByCanceled:
		out.EndedBy = stage.CordonEndedByCanceled
		return out, nil
	case cordon.EndedByLost:
		out.EndedBy = stage.CordonEndedByLost
		return out, nil
	}
	if out.EndedBy == "" {
		return stage.CordonEnd{}, fmt.Errorf("cordon reported an end %q", endedBy)
	}
	evidence, err := g.failureEvidence(ctx, transcriptPath, stderrPath)
	if err != nil {
		return stage.CordonEnd{}, err
	}
	out.Failure = evidence
	return out, nil
}

func (g *cordonGate) failureEvidence(ctx context.Context, transcriptPath, stderrPath string) (*runnerio.FailureEvidence, error) {
	unavailable := &runnerio.FailureEvidence{Unavailable: true}
	transcript, ok, err := readBounded(transcriptPath)
	if err != nil {
		return nil, err
	}
	if !ok {
		return unavailable, nil
	}
	stderr, ok, err := readBounded(stderrPath)
	if err != nil {
		return nil, err
	}
	body := transcript
	if ok {
		body = append(body, stderr...)
	}
	if len(body) > runnerio.MaxFailureTranscriptBytes || !utf8.Valid(body) {
		return unavailable, nil
	}
	refused, err := g.scanRefuses(ctx, body)
	if err != nil {
		return nil, err
	}
	if refused {
		return unavailable, nil
	}
	return &runnerio.FailureEvidence{Body: body, Digest: contentaddr.Sum(body)}, nil
}

func readBounded(path string) ([]byte, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > runnerio.MaxFailureTranscriptBytes {
		return nil, false, nil
	}
	f, err := os.Open(path) //nolint:gosec // G304: a path the cordon derived from its runs root
	if err != nil {
		return nil, false, err
	}
	defer f.Close() //nolint:errcheck // read-only
	body, err := io.ReadAll(io.LimitReader(f, runnerio.MaxFailureTranscriptBytes+1))
	if err != nil {
		return nil, false, err
	}
	return body, len(body) <= runnerio.MaxFailureTranscriptBytes, nil
}

func (g *cordonGate) scanRefuses(ctx context.Context, body []byte) (bool, error) {
	if err := os.MkdirAll(g.scanRoot, 0o700); err != nil {
		return false, fmt.Errorf("create the cordon's scan root: %w", err)
	}
	dir, err := os.MkdirTemp(g.scanRoot, "failure-scan-")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.WriteFile(filepath.Join(dir, "transcript.txt"), body, 0o600); err != nil {
		return false, err
	}
	err = (exportscan.Scanner{}).Scan(ctx, dir)
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, runnerio.ErrOutputScanRefused):
		return true, nil
	case ctx.Err() != nil:
		return false, ctx.Err()
	}
	return false, errors.New("failure transcript scan could not complete (details withheld)")
}

func cordonExportRequest(req stage.CordonExportRequest) cordon.ExportRequest {
	return cordon.ExportRequest{RunID: req.RunID, Transcript: req.Transcript, Sources: req.Sources, Writer: req.Writer}
}

func cordonExportResult(res cordon.ExportResult) stage.CordonExport {
	return stage.CordonExport{
		Dir: res.Dir, Manifest: res.Manifest, Evidence: res.Evidence,
		EvidencePresent: res.EvidencePresent, CommitPlanPresent: res.CommitPlanPresent, BaseSHA: res.BaseSHA,
	}
}

func cordonPortError(err error) error {
	var scan *cordon.ScanRefusalError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, cordon.ErrDetached):
		return fmt.Errorf("%w: %w", stage.ErrCordonDetached, err)
	case errors.Is(err, cordon.ErrRunEndUnproven):
		return fmt.Errorf("%w: %w", stage.ErrCordonEndUnproven, err)
	case errors.Is(err, cordon.ErrNoRun):
		return fmt.Errorf("%w: %w", stage.ErrCordonNoRun, err)
	case errors.Is(err, cordon.ErrRunEnded):
		return fmt.Errorf("%w: %w", stage.ErrCordonRunEnded, err)
	case errors.Is(err, cordon.ErrInputClosed):
		return fmt.Errorf("%w: %w", stage.ErrCordonInputClosed, err)
	case errors.Is(err, cordon.ErrNotStreamed):
		return fmt.Errorf("%w: %w", stage.ErrCordonNotStreamed, err)
	case errors.Is(err, cordon.ErrNotTaken):
		return fmt.Errorf("%w: %w", stage.ErrCordonNotTaken, err)
	case errors.Is(err, cordon.ErrNotStarted):
		return fmt.Errorf("%w: %w", stage.ErrCordonNotStarted, err)
	case errors.As(err, &scan):
		return &stage.CordonExportRefusal{Reason: "the credential scan refused it: " + scan.Reason, Err: err}
	case errors.Is(err, cordon.ErrWriterConfiguration):
		return &stage.CordonExportRefusal{Reason: "the writer's worktree holds agent configuration or a replacement for a withheld file", Err: err}
	case errors.Is(err, cordon.ErrWorktreeReplaced):
		return &stage.CordonExportRefusal{Reason: "the writer replaced its worktree", Err: err}
	case errors.Is(err, export.ErrLinkedFile):
		return &stage.CordonExportRefusal{Reason: "the worktree holds a hard-linked file", Err: err}
	case errors.Is(err, cordon.ErrCanceled):
		return fmt.Errorf("%w: %w", stage.ErrCordonCanceled, err)
	case errors.Is(err, runnerio.ErrACPWriterUnproven):
		return &stage.CordonExportRefusal{Reason: "its ACP result does not prove the approved launch completed", Err: err}
	case errors.Is(err, cordon.ErrNotExportable):
		return &stage.CordonExportRefusal{Reason: "the writer did not exit cleanly", Err: err}
	case errors.Is(err, cordonhost.ErrExportRefused):
		return &stage.CordonExportRefusal{Reason: "the export its host returned failed the receipt's checks", Err: err}
	}
	return err
}
