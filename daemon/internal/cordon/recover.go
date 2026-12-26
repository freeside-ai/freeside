package cordon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var (
	ErrNoRun    = errors.New("cordon: no such run")
	ErrDetached = errors.New("cordon: the backend is detached")
)

type RecoveryOutcome string

const (
	RecoveryExported RecoveryOutcome = "exported"
	RecoveryFailed   RecoveryOutcome = "failed"
	RecoveryCanceled RecoveryOutcome = "canceled"
	RecoveryLost     RecoveryOutcome = "lost"
)

var AllRecoveryOutcomes = []RecoveryOutcome{RecoveryExported, RecoveryFailed, RecoveryCanceled, RecoveryLost}

func (o RecoveryOutcome) valid() bool {
	switch o {
	case RecoveryExported, RecoveryFailed, RecoveryCanceled, RecoveryLost:
		return true
	default:
		return false
	}
}

type RecoverRequest struct {
	RunID  string
	Export ExportRequest
}

type RecoveryResult struct {
	Outcome                    RecoveryOutcome
	EndedBy                    EndedBy
	ExitCode                   int
	Reason                     string
	Export                     ExportResult
	TranscriptPath, StderrPath string
	Writer                     *runnerio.ACPWriterEvidence
}

func (b *Backend) Detach() {
	if b.detached != nil {
		b.detachOnce.Do(func() { close(b.detached) })
	}
}

func (b *Backend) attached() error {
	select {
	case <-b.detached:
		return ErrDetached
	default:
		return nil
	}
}

func (b *Backend) Started(ctx context.Context, runID string) (bool, error) {
	_, err := b.existingRun(ctx, runID)
	if errors.Is(err, ErrNoRun) {
		return false, nil
	}
	return err == nil, err
}

func (b *Backend) existingRun(ctx context.Context, runID string) (layout, error) {
	if err := ctx.Err(); err != nil {
		return layout{}, err
	}
	if !plainRunID(runID) {
		return layout{}, fmt.Errorf("cordon: run id %q must be one plain path component", runID)
	}
	l := layoutFor(b.cfg.RunsRoot, runID)
	if _, err := os.Lstat(l.dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return layout{}, fmt.Errorf("%w: %s", ErrNoRun, runID)
		}
		return layout{}, fmt.Errorf("cordon: inspect %s: %w", l.dir, err)
	}
	return l, nil
}

func (b *Backend) RequestCancellation(ctx context.Context, runID string) error {
	l, err := b.existingRun(ctx, runID)
	if err != nil {
		return err
	}
	if err := os.Mkdir(l.ctl, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("cordon: create %s: %w", l.ctl, err)
	}
	err = writeRecord(l.cancel, cancelMarker{Version: cancelVersion, RunID: runID})
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	claim, err := readClaim(l, runID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || claim.Supervisor == nil {
		return err
	}
	host, err := b.newHost()
	if err != nil {
		return err
	}
	alive, err := host.same(claim.Supervisor.hostProcess())
	if err != nil || !alive {
		return err
	}
	return host.terminate(claim.Supervisor.PID)
}

func (b *Backend) Recover(ctx context.Context, req RecoverRequest) (RecoveryResult, error) {
	if err := b.attached(); err != nil {
		return RecoveryResult{}, err
	}
	if req.Export.RunID != req.RunID {
		return RecoveryResult{}, fmt.Errorf("cordon: recovering %s with %s's export", req.RunID, req.Export.RunID)
	}
	if err := req.Export.validate(); err != nil {
		return RecoveryResult{}, err
	}
	l, err := b.existingRun(ctx, req.RunID)
	if err != nil {
		return RecoveryResult{}, err
	}
	if _, err := os.Lstat(l.exportRecord); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return RecoveryResult{}, fmt.Errorf("cordon: inspect %s: %w", l.exportRecord, err)
		}
		return b.recoveredExport(ctx, l, req.Export)
	}
	end, reason, err := b.awaitEnd(ctx, l, req.RunID)
	if err != nil {
		return RecoveryResult{}, err
	}
	return b.recoverEnded(ctx, l, req, end, reason)
}

func (b *Backend) awaitEnd(ctx context.Context, l layout, runID string) (endRecord, string, error) {
	host, err := b.newHost()
	if err != nil {
		return endRecord{}, "", err
	}
	for {
		end, err := readEndRecord(l, runID)
		if err == nil {
			return end, "", nil
		}
		if !errors.Is(err, ErrNoEndRecord) {
			return endRecord{}, "", err
		}
		claim, err := readClaim(l, runID)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if err := os.Mkdir(l.ctl, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return endRecord{}, "", fmt.Errorf("cordon: create %s: %w", l.ctl, err)
			}
			won, err := claimRun(l, runID, nil)
			if err != nil {
				return endRecord{}, "", err
			}
			if !won {
				continue
			}
			return b.endLost(ctx, l, runID, nil, "no supervisor started it")
		case err != nil:
			return endRecord{}, "", err
		case claim.Supervisor == nil:
			return b.endLost(ctx, l, runID, nil, "no supervisor started it")
		}
		sup := claim.Supervisor.hostProcess()
		alive, err := host.same(sup)
		if err != nil {
			return endRecord{}, "", err
		}
		if !alive {
			return b.endLost(ctx, l, runID, host, "its supervisor ended before it recorded an end")
		}
		gone := func() (bool, error) {
			alive, err := host.same(sup)
			return !alive, err
		}
		if _, err := b.awaitSupervisor(ctx, runID, nil, gone, false); err != nil {
			return endRecord{}, "", err
		}
	}
}

func (b *Backend) endLost(ctx context.Context, l layout, runID string, host hostProcesses, reason string) (endRecord, string, error) {
	if err := dropStagedCredential(l); err != nil {
		return endRecord{}, "", err
	}
	if host != nil {
		c, target, err := b.proofCanary(l, host)
		if err == nil {
			err = endLaunch(context.WithoutCancel(ctx), host, target, b.cfg.EndProofTimeout)
			c.close()
		}
		if err != nil {
			return endRecord{}, "", &BlockedError{RunID: runID, EndedBy: EndedByLost, Err: err}
		}
	}
	end := endRecord{RunID: runID, EndedBy: EndedByLost, ExitCode: -1}
	var hdr requestHeader
	hdr, hdrErr := readRequestHeader(l, runID)
	switch {
	case hdrErr == nil:
		end.Kind, end.Configuration = hdr.Kind, hdr.Configuration
	case errors.Is(hdrErr, os.ErrNotExist) || errors.Is(hdrErr, errMalformedRecord):
	default:
		return endRecord{}, "", hdrErr
	}
	if host != nil {
		held, err := b.endHeldDevices(ctx, l, runID)
		if err != nil {
			return endRecord{}, "", err
		}
		if held != nil {
			end, reason = *held, ""
			if end.Kind == "" {
				if hdr.Kind == "" {
					return endRecord{}, "", fmt.Errorf("cordon: %s's held end needs its request kind: %w", runID, hdrErr)
				}
				end.Kind, end.Configuration = hdr.Kind, hdr.Configuration
			}
		}
	}
	err := writeEndRecord(l, end)
	switch {
	case errors.Is(err, fs.ErrExist):
		reason = ""
	case err != nil:
		return endRecord{}, "", err
	}
	end, err = readEndRecord(l, runID)
	if err != nil {
		return endRecord{}, "", err
	}
	return end, reason, nil
}

func (b *Backend) proofCanary(l layout, host hostProcesses) (*canary, proofTarget, error) {
	target := proofTarget{tag: l.tag, control: l.control}
	c, err := startCanary(b.start, host, &target,
		processSpec{argv: confinedArgv(b.cfg, l, canaryProgram), dir: l.runRoot, env: launchEnv(b.cfg, l)}, b.cfg.EndProofTimeout)
	return c, target, err
}

func (b *Backend) endHeldDevices(ctx context.Context, l layout, runID string) (*endRecord, error) {
	held, err := readHeld(l, runID)
	if err != nil {
		return nil, err
	}
	devices, err := b.recoveredDeviceEnd(l, runID)
	if err != nil {
		return nil, err
	}
	if devices == nil {
		if held != nil {
			return nil, fmt.Errorf("cordon: %s's end is held, and its device baseline is gone", runID)
		}
		return nil, nil
	}
	return held, b.endDevices(ctx, devices)
}

func lostReason(reason string) string {
	if reason == "" {
		return "no supervisor recorded its end"
	}
	return reason
}

func (b *Backend) recoverEnded(ctx context.Context, l layout, req RecoverRequest, end endRecord, reason string) (RecoveryResult, error) {
	res := RecoveryResult{EndedBy: end.EndedBy, ExitCode: end.ExitCode, TranscriptPath: l.transcript, StderrPath: l.stderr}
	switch end.EndedBy {
	case EndedByCanceled:
		res.Outcome = RecoveryCanceled
		if writer, err := provenWriter(l, req.Export.Writer, end); err == nil {
			res.Writer = writer
		}
		return res, nil
	case EndedByLost:
		res.Outcome, res.Reason = RecoveryLost, lostReason(reason)
		return res, nil
	case EndedByStalled:
		return failedWriter(l, req.Export.Writer, end, res)
	case EndedByExited:
		if end.ExitCode != 0 {
			return failedWriter(l, req.Export.Writer, end, res)
		}
		if err := os.RemoveAll(l.export); err != nil {
			return RecoveryResult{}, fmt.Errorf("cordon: remove the interrupted export: %w", err)
		}
		exp, err := b.Export(ctx, req.Export)
		if err != nil {
			if writer, unproven := provenWriter(l, req.Export.Writer, end); unproven == nil && writer != nil {
				err = &WriterExportError{Evidence: writer, Err: err}
			}
			return RecoveryResult{}, err
		}
		res.Outcome, res.Export, res.Writer = RecoveryExported, exp, exp.Writer
		return res, nil
	}
	return RecoveryResult{}, fmt.Errorf("cordon: end record for %s has an invalid ending %q", req.RunID, end.EndedBy)
}

func failedWriter(l layout, want *runnerio.ACPWriterLaunch, end endRecord, res RecoveryResult) (RecoveryResult, error) {
	writer, err := provenWriter(l, want, end)
	if err != nil {
		return RecoveryResult{}, err
	}
	res.Outcome, res.Writer = RecoveryFailed, writer
	return res, nil
}

func (b *Backend) recoveredExport(ctx context.Context, l layout, req ExportRequest) (RecoveryResult, error) {
	rec, err := b.authenticatedExport(ctx, req.RunID, l.export, req.Writer)
	if err != nil {
		return RecoveryResult{}, err
	}
	end, err := readEndRecord(l, req.RunID)
	if err != nil {
		return RecoveryResult{}, err
	}
	exp, err := ReadExportDir(l.export)
	if err != nil {
		return RecoveryResult{}, err
	}
	exp.BaseSHA, exp.Writer = end.BaseSHA, rec.Writer
	return RecoveryResult{
		Outcome: RecoveryExported, EndedBy: end.EndedBy, ExitCode: end.ExitCode,
		TranscriptPath: l.transcript, StderrPath: l.stderr, Export: exp, Writer: rec.Writer,
	}, nil
}

func ReadExportDir(dir string) (ExportResult, error) {
	res := ExportResult{Dir: dir}
	manifest, err := readMember(dir, export.ManifestFilename)
	if err != nil {
		return ExportResult{}, err
	}
	if manifest == nil {
		return ExportResult{}, fmt.Errorf("cordon: the export has no %s", export.ManifestFilename)
	}
	if err := strictjson.Decode(manifest, &res.Manifest, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		return ExportResult{}, fmt.Errorf("cordon: decode the exported manifest: %w", err)
	}
	evidence, err := readMember(dir, export.EvidenceFilename)
	if err != nil {
		return ExportResult{}, err
	}
	if evidence != nil {
		res.EvidencePresent = true
		if res.Evidence, err = export.DecodeEvidenceManifest(evidence); err != nil {
			return ExportResult{}, fmt.Errorf("cordon: decode the exported evidence: %w", err)
		}
	}
	plan, err := openMember(dir, export.CommitPlanFilename)
	if err != nil {
		return ExportResult{}, err
	}
	if plan != nil {
		res.CommitPlanPresent = true
		_ = plan.Close()
	}
	return res, nil
}

func (b *Backend) ReleaseFinished(ctx context.Context, runIDs []string) error {
	host, err := b.newHost()
	if err != nil {
		return err
	}
	var errs []error
	for _, runID := range runIDs {
		l, err := b.existingRun(ctx, runID)
		if errors.Is(err, ErrNoRun) {
			continue
		}
		if err == nil {
			err = b.releaseIfFinished(l, runID, host)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (b *Backend) releaseIfFinished(l layout, runID string, host hostProcesses) error {
	if _, err := readEndRecord(l, runID); err != nil {
		if errors.Is(err, ErrNoEndRecord) {
			return nil
		}
		return err
	}
	claim, err := readClaim(l, runID)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	case claim.Supervisor != nil:
		alive, err := host.same(claim.Supervisor.hostProcess())
		if err != nil || alive {
			return err
		}
	}
	if err := os.RemoveAll(l.dir); err != nil {
		return fmt.Errorf("cordon: release %s: %w", runID, err)
	}
	return nil
}
