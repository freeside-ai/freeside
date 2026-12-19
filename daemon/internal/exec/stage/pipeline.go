package stage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var errDefinitiveExportRejection = errors.New("released export was definitively rejected")

type definitiveRejection struct {
	findings []domain.ExportRejectionFinding
	fatal    int
	total    int
}

func (r *definitiveRejection) Error() string {
	if r.fatal == r.total {
		return fmt.Sprintf("%s: gauntlet containment reported %d publish-blocking findings",
			errDefinitiveExportRejection.Error(), r.total)
	}
	return fmt.Sprintf("%s: gauntlet containment reported %d publish-blocking of %d findings",
		errDefinitiveExportRejection.Error(), r.fatal, r.total)
}

func (r *definitiveRejection) Unwrap() error { return errDefinitiveExportRejection }

var errExportAuthorityConflict = errors.New("released export conflicts with durable authority")

var errRelaunchRefused = errors.New("relaunch of a handed-over run that never started is refused")

func (d *Driver) runPipeline(ctx context.Context, in intent) {
	defer d.releaseTerminalHandoff(in.InvocationID)
	log := d.logger.With("invocation", string(in.InvocationID), "run", in.RunID)
	log.Debug("pipeline started", "phase", string(in.Phase))
	result, err := d.handoffAndImport(ctx, in)
	if err == nil {
		if result.Status == exec.StatusFailed || result.Status == exec.StatusCanceled {
			if err := d.commitRecoveredTerminal(in.InvocationID, result); err != nil {
				log.Error("failed writer terminal remains pending", "error", err)
			}
			return
		}
		d.commit(log, in.InvocationID, result)
		return
	}
	if errors.Is(err, errExportAuthorityConflict) {
		log.Error("released export conflicts with durable authority; preserved for repair",
			"error", err)
		return
	}
	if errors.Is(err, ErrRecoveryRetryable) {
		log.Debug("pipeline left the window to recovery", "error", err)
		return
	}
	status := exec.StatusFailed
	if ctx.Err() != nil && !errors.Is(err, ErrSeedRefused) {
		status = exec.StatusCanceled
	}
	if status == exec.StatusCanceled {
		log.Info("stage canceled", "error", err)
	} else {
		log.Error("stage failed", "error", err)
	}
	var rej *definitiveRejection
	if errors.As(err, &rej) {
		if commitErr := d.commitRejection(ctx, log, in, status, rej, result.Usage, result.ClaudeUsage); commitErr != nil {
			log.Error("terminal result write failed; retained for retry",
				"status", string(status), "error", commitErr)
		}
		return
	}
	var cause domain.FailureCause
	var check *domain.HandoffCheckFailure
	var refusal handoffSpecRefusal
	if status == exec.StatusFailed {
		cause, check = failureCause(err)
		if errors.As(err, &refusal) {
			cause, check = domain.FailureCauseInvalidConfiguration, nil
		}
	}
	d.commit(log, in.InvocationID, exec.StageResult{
		InvocationID: in.InvocationID, Status: status,
		Summary: truncateFailureSummary(err.Error()), Cause: cause, CheckFailure: check,
		Usage: result.Usage, Artifacts: result.Artifacts, ClaudeUsage: result.ClaudeUsage,
	})
}

func (d *Driver) releaseTerminalHandoff(id domain.InvocationID) {
	d.mu.Lock()
	in, err := d.loadIntentAdmission(context.Background(), id)
	d.mu.Unlock()
	if err != nil || (in.Phase != phaseCommitted && in.Phase != phaseLost) {
		return
	}
	d.releaseFinished(context.Background(), []intent{in})
}

type handoffSpecRefusal struct{ err error }

func (r handoffSpecRefusal) Error() string { return r.err.Error() }

func (r handoffSpecRefusal) Unwrap() error { return r.err }

func failureCause(err error) (domain.FailureCause, *domain.HandoffCheckFailure) {
	if errors.Is(err, ErrSeedBaseLeftBranch) {
		return domain.FailureCauseBaseLeftBranch, nil
	}
	if errors.Is(err, importer.ErrEvidenceInvalid) || errors.Is(err, importer.ErrEvidenceMediaMismatch) {
		return domain.FailureCauseInvalidEvidence, nil
	}
	if check := runnerio.HandoffCheckFailureOf(err); check != nil {
		return domain.FailureCauseHandoffCheck, check
	}
	return "", nil
}

func (d *Driver) commit(log *slog.Logger, id domain.InvocationID, result exec.StageResult) {
	if err := d.commitResult(id, result); err != nil {
		log.Error("terminal result write failed; retained for retry",
			"status", string(result.Status), "error", err)
		return
	}
	log.Debug("terminal result committed", "status", string(result.Status))
}

const rejectionDetailWriteTimeout = 15 * time.Second

func (d *Driver) commitRejection(
	ctx context.Context, log *slog.Logger, in intent, status exec.Status, rej *definitiveRejection,
	usage []exec.UsageMeasurement, capture *exec.ClaudeUsageCapture,
) error {
	var cause domain.FailureCause
	if status == exec.StatusFailed {
		cause = domain.FailureCauseExportRejected
	}
	detailCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx), rejectionDetailWriteTimeout)
	defer cancel()
	d.recordRejectionDetail(detailCtx, in, rej)
	if err := d.commitResult(in.InvocationID, exec.StageResult{
		InvocationID: in.InvocationID, Status: status,
		Summary: truncateFailureSummary(rej.Error()), Cause: cause, Usage: usage, ClaudeUsage: capture,
	}); err != nil {
		return err
	}
	log.Debug("terminal result committed", "status", string(status))
	return nil
}

func (d *Driver) handoffAndImport(ctx context.Context, in intent) (exec.StageResult, error) {
	cordoned, err := runnerClassOf(in.Spec)
	if err != nil {
		return exec.StageResult{}, handoffSpecRefusal{err}
	}
	if cordoned {
		return d.cordonHandoff(ctx, in)
	}
	if err := d.seedBase(ctx, in); err != nil {
		return exec.StageResult{}, err
	}
	hs, err := d.handoffSpec(ctx, in)
	if err != nil {
		if !errors.Is(err, ErrUnsupportedStart) {
			return exec.StageResult{}, fmt.Errorf(
				"%w: rebuild pre-journal handoff: %w", ErrRecoveryRetryable, err)
		}
		return exec.StageResult{}, handoffSpecRefusal{err}
	}
	if err := d.advance(&in, phaseRunning, nil); err != nil {
		return exec.StageResult{}, err
	}
	if d.stall != nil {
		id := in.InvocationID
		hs.Stall = func(ctx context.Context, report runnerio.StallReport) error {
			return d.stall(ctx, id, report)
		}
	}
	closeLive := d.openLiveTranscript(in.InvocationID, d.wardLiveTranscript(in.RunID))
	handoff, err := d.gate.Handoff(ctx, hs)
	closeLive()
	if err != nil {
		if errors.Is(err, runnerio.ErrWriterFailed) {
			recovered, recoveryErr := d.gate.Recover(ctx, in.RunID, hs)
			if recoveryErr != nil {
				return exec.StageResult{}, fmt.Errorf("%w: recover failed writer: %w", ErrRecoveryRetryable, recoveryErr)
			}
			if recovered.Outcome == runnerio.RecoveryFailed {
				return d.failedWriterResult(ctx, in, recovered, hs.Size)
			}
			return exec.StageResult{}, fmt.Errorf("%w: failed writer recovery returned %s", ErrRecoveryRetryable, recovered.Outcome)
		}
		return exec.StageResult{}, fmt.Errorf("ward handoff: %w", err)
	}
	out := exportOutcome{
		dir: handoff.ExportDir, manifest: handoff.Manifest,
		evidence: handoff.Evidence, evidencePresent: handoff.EvidencePresent,
		commitPlanPresent: handoff.CommitPlanPresent,
		observedBaseSHA:   handoff.Workspace.ObservedBaseSHA,
	}
	return d.importReleased(ctx, in, out)
}

func (d *Driver) importReleased(ctx context.Context, in intent, out exportOutcome) (exec.StageResult, error) {
	if err := d.advance(&in, phaseExported, releasedFrom(out)); err != nil {
		if retainErr := d.retainPendingIntent(in, err); retainErr != nil {
			return exec.StageResult{}, errors.Join(err, retainErr)
		}
		return exec.StageResult{}, fmt.Errorf("%w: persist returned handoff: %w",
			ErrRecoveryRetryable, err)
	}
	if err := d.authenticateReleasedExport(ctx, in, out.dir); err != nil {
		return exec.StageResult{}, classifyReleasedExportAuthentication(err)
	}
	if err := d.recordCurrentImportStart(ctx, in); err != nil {
		return exec.StageResult{}, fmt.Errorf("%w: record current-policy import authority: %w",
			ErrRecoveryRetryable, err)
	}
	if err := d.advance(&in, phaseImportPending, nil); err != nil {
		if retainErr := d.retainPendingIntent(in, err); retainErr != nil {
			return exec.StageResult{}, errors.Join(err, retainErr)
		}
		return exec.StageResult{}, fmt.Errorf("%w: record current-policy import: %w",
			ErrRecoveryRetryable, err)
	}
	return d.completeReleasedExport(ctx, in, out)
}

func (d *Driver) advance(in *intent, next phase, released *releasedExport) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	in.Phase = next
	if released != nil {
		if next == phaseExported {
			released.RecordedAt = d.now().UTC()
			if released.RecordedAt.Before(in.RecordedAt) {
				released.RecordedAt = in.RecordedAt
			}
		}
		in.Export = released
	}
	if err := d.saveIntent(*in); err != nil {
		return fmt.Errorf("record %s phase: %w", next, err)
	}
	return nil
}

type exportOutcome struct {
	dir               string
	manifest          export.Manifest
	evidence          export.EvidenceManifest
	evidencePresent   bool
	commitPlanPresent bool
	observedBaseSHA   string
}

type importOptionsProvider func(
	context.Context, domain.InvocationID, exec.StartSpec, importer.Options,
) (importer.Options, error)

func (d *Driver) finish(
	ctx context.Context, in intent, out exportOutcome, importOptions importOptionsProvider,
	usage []exec.UsageMeasurement, capture *exec.ClaudeUsageCapture,
) (exec.StageResult, error) {
	checkoutDir := filepath.Join(in.Seed+"-import", "checkout")
	if err := os.RemoveAll(filepath.Dir(checkoutDir)); err != nil {
		return exec.StageResult{}, fmt.Errorf("clear import checkout: %w", err)
	}
	if err := d.seeder.FetchBase(ctx,
		in.Spec.Base.Repo, in.Spec.Base.BaseRef, in.Spec.Base.BaseSHA, checkoutDir,
	); err != nil {
		return exec.StageResult{}, fmt.Errorf("fetch import base: %w", err)
	}
	defer func() { _ = os.RemoveAll(filepath.Dir(checkoutDir)) }()

	opts, err := importOptions(ctx, in.InvocationID, in.Spec, d.imports)
	if err != nil {
		return exec.StageResult{}, fmt.Errorf("derive import policy: %w", err)
	}
	opts.BaseSHA = in.Spec.Base.BaseSHA
	opts.CommitDate = in.CommitDate
	blocked, blockedPresent, err := releasedBlockedOutcome(out)
	if err != nil {
		return exec.StageResult{}, fmt.Errorf("%w: %w", errDefinitiveExportRejection, err)
	}
	opts.ExpectNoChanges = blockedPresent
	conflict, conflictPresent, err := releasedScopeConflict(out)
	if err != nil {
		return exec.StageResult{}, fmt.Errorf("%w: %w", errDefinitiveExportRejection, err)
	}
	if conflictPresent && (blockedPresent || !persistsRepositoryChannel(opts.Policy.FindingProfile)) {
		return exec.StageResult{}, fmt.Errorf("%w: scope conflict requires a completed implementation candidate", errDefinitiveExportRejection)
	}
	imported, err := importer.Import(ctx, out.dir, checkoutDir, opts)
	if err != nil {
		err = fmt.Errorf("gauntlet import: %w", err)
		if isDefinitiveImportRejection(err) {
			return exec.StageResult{}, fmt.Errorf("%w: %w",
				errDefinitiveExportRejection, err)
		}
		return exec.StageResult{}, err
	}
	if err := d.validateImportFindings(
		in, imported, opts.Policy.FindingProfile, opts.Policy.CandidateAutomationChanges, !blockedPresent,
	); err != nil {
		return exec.StageResult{}, err
	}
	if blockedPresent {
		return d.finishBlocked(ctx, in, out, imported, blocked, usage)
	}
	if conflictPresent {
		for _, p := range conflict.Paths {
			if importer.MatchesAllowlist(opts.Policy.Allowlist, p) {
				return exec.StageResult{}, fmt.Errorf("%w: scope conflict names an allowed path", errDefinitiveExportRejection)
			}
			for _, change := range imported.Changes {
				if change.Path == p {
					return exec.StageResult{}, fmt.Errorf("%w: scope conflict path was changed", errDefinitiveExportRejection)
				}
			}
		}
	}
	manifestDigest, err := fileDigest(filepath.Join(out.dir, export.ManifestFilename))
	if err != nil {
		return exec.StageResult{}, err
	}
	var evidenceDigest *domain.Digest
	if out.evidencePresent {
		digest, err := fileDigest(filepath.Join(out.dir, export.EvidenceFilename))
		if err != nil {
			return exec.StageResult{}, err
		}
		evidenceDigest = &digest
	}
	record, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID:           in.InvocationID,
		AdmissionID:            in.Spec.AdmissionID,
		ObservedBaseSHA:        out.observedBaseSHA,
		HeadSHA:                imported.CommitSHA,
		ManifestDigest:         manifestDigest,
		EvidenceManifestDigest: evidenceDigest,
		CommitPlanPresent:      out.commitPlanPresent,
		RecordedAt:             in.Export.RecordedAt,
	})
	if err != nil {
		return exec.StageResult{}, err
	}
	artifacts, replay, err := d.persistReleasedMaterial(
		ctx, in, out, record, imported.Claims, persistsRepositoryChannel(opts.Policy.FindingProfile))
	if err != nil {
		return exec.StageResult{}, err
	}
	if err := d.recordExecutionReplay(in, replay); err != nil {
		return exec.StageResult{}, err
	}
	durableReplay := ExecutionReplay{
		InvocationID: in.InvocationID, ObservedBaseSHA: record.ObservedBaseSHA,
		HeadSHA: record.HeadSHA, Manifest: out.manifest,
		ManifestDigest: record.ManifestDigest, Evidence: out.evidence,
		EvidenceManifestDigest: cloneDigest(record.EvidenceManifestDigest),
		CommitPlanDigest:       cloneDigest(replay.CommitPlanDigest),
		ImportOptions:          opts,
		Usage:                  usage,
		ClaudeUsage:            capture,
	}
	if err := d.recordExport(ctx, record, durableReplay); err != nil {
		return exec.StageResult{}, err
	}
	return exec.StageResult{
		InvocationID: in.InvocationID, Status: exec.StatusCompleted,
		HeadSHA:   record.HeadSHA,
		Artifacts: artifacts,
		Usage:     usage,
		Summary: fmt.Sprintf("Imported candidate %s over base %s.",
			record.HeadSHA, record.ObservedBaseSHA),
	}, nil
}

func releasedBlockedOutcome(out exportOutcome) (domain.BlockedOutcome, bool, error) {
	if !out.evidencePresent {
		return domain.BlockedOutcome{}, false, nil
	}
	for _, entry := range out.evidence.Entries {
		if entry.Label != export.BlockedEvidenceLabel {
			continue
		}
		if entry.Size > int64(domain.MaxBlockedOutcomeBytes) {
			return domain.BlockedOutcome{}, false, fmt.Errorf(
				"blocked outcome: declared %d bytes exceeds %d", entry.Size, domain.MaxBlockedOutcomeBytes)
		}
		body, err := readBoundedEvidenceBlob(out.dir, domain.Digest(entry.Digest), int64(domain.MaxBlockedOutcomeBytes))
		if err != nil {
			return domain.BlockedOutcome{}, false, fmt.Errorf("blocked outcome: %w", err)
		}
		if importer.ContainsSecret(body) {
			return domain.BlockedOutcome{}, false, errors.New("blocked outcome contains credential-shaped content")
		}
		blocked, err := domain.DecodeBlockedOutcome(body)
		if err != nil {
			return domain.BlockedOutcome{}, false, fmt.Errorf("blocked outcome: %w", err)
		}
		if blockedOutcomeContainsSecret(blocked) {
			return domain.BlockedOutcome{}, false, errors.New("blocked outcome contains credential-shaped content")
		}
		canonical, err := domain.EncodeBlockedOutcome(blocked)
		if err != nil {
			return domain.BlockedOutcome{}, false, fmt.Errorf("blocked outcome: %w", err)
		}
		if importer.ContainsSecret(canonical) {
			return domain.BlockedOutcome{}, false, errors.New("blocked outcome contains credential-shaped content")
		}
		return blocked, true, nil
	}
	return domain.BlockedOutcome{}, false, nil
}

func blockedOutcomeContainsSecret(blocked domain.BlockedOutcome) bool {
	for _, decision := range blocked.Decisions {
		if importer.ContainsSecret([]byte(decision.Question)) ||
			importer.ContainsSecret([]byte(decision.WhyBlocking)) ||
			importer.ContainsSecret([]byte(decision.Recommendation)) {
			return true
		}
		for _, option := range decision.Options {
			if importer.ContainsSecret([]byte(option.Label)) ||
				importer.ContainsSecret([]byte(option.Tradeoffs)) {
				return true
			}
		}
	}
	return false
}

func readBoundedEvidenceBlob(dir string, digest domain.Digest, limit int64) ([]byte, error) {
	hexDigits, ok := contentaddr.Parse(string(digest))
	if !ok {
		return nil, fmt.Errorf("evidence digest %q is not canonical", digest)
	}
	path := filepath.Join(dir, export.EvidenceBlobsDirname, "sha256", hexDigits)
	f, err := os.Open(path) //nolint:gosec // G304: gate-released export path addressed by verified digest
	if err != nil {
		return nil, fmt.Errorf("read evidence blob %s: %w", digest, releasedReadError(err))
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read evidence blob %s: %w", digest, err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("evidence blob %s exceeds %d bytes", digest, limit)
	}
	if got := sha256.Sum256(body); hex.EncodeToString(got[:]) != hexDigits {
		return nil, fmt.Errorf("evidence blob %s does not match its digest", digest)
	}
	return body, nil
}

func (d *Driver) finishBlocked(
	ctx context.Context, in intent, out exportOutcome, imported importer.Result,
	blocked domain.BlockedOutcome, usage []exec.UsageMeasurement,
) (exec.StageResult, error) {
	body, err := domain.EncodeBlockedOutcome(blocked)
	if err != nil {
		return exec.StageResult{}, err
	}
	canonical := &evidenceNormalization{
		label:  export.BlockedEvidenceLabel,
		digest: domain.Digest(contentaddr.Sum(body)), body: body,
	}
	artifacts, err := d.persistEvidence(ctx, in, out, imported.Claims, canonical)
	if err != nil {
		return exec.StageResult{}, err
	}
	return exec.StageResult{
		InvocationID: in.InvocationID, Status: exec.StatusBlocked,
		Artifacts: artifacts, Usage: usage,
		Summary: exec.TruncateSummary(blocked.Decisions[0].Question),
	}, nil
}

func (d *Driver) extractUsage(
	in intent, out exportOutcome, observedAt time.Time,
) ([]exec.UsageMeasurement, *exec.ClaudeUsageCapture) {
	attrs := []any{"invocation", string(in.InvocationID), "run", in.RunID}
	if !out.evidencePresent {
		d.logger.Warn("export has no evidence channel; recording no usage", attrs...)
		return nil, nil
	}
	provider, err := d.providerForIntent(in)
	if err != nil {
		d.logger.Warn("provider unavailable for usage extraction; recording no usage", append(attrs, "error", err)...)
		return nil, nil
	}
	extractor, ok := provider.(UsageExtractor)
	if !ok {
		d.logger.Warn("provider extracts no usage; recording no usage", attrs...)
		return nil, nil
	}
	usage, capture, err := extractor.ExtractUsage(
		filepath.Join(out.dir, export.EvidenceBlobsDirname), out.evidence, observedAt,
	)
	if err != nil {
		d.logger.Warn("usage extraction failed; continuing without measurements",
			append(attrs, "error", err)...)
		return nil, nil
	}
	if len(usage) == 0 {
		d.logger.Warn("export evidence carries no usage; recording no usage", attrs...)
	}
	return usage, capture
}

func (d *Driver) completeReleasedExport(
	ctx context.Context, in intent, out exportOutcome,
) (exec.StageResult, error) {
	return d.completeReleasedExportWithOptions(ctx, in, out, d.authority.ImportOptions)
}

func (d *Driver) completeReleasedExportFromAdmission(
	ctx context.Context, in intent, out exportOutcome,
) (exec.StageResult, error) {
	return d.completeReleasedExportWithOptions(ctx, in, out, d.authority.ImportOptionsRecord)
}

func (d *Driver) recordCurrentImportStart(ctx context.Context, in intent) error {
	return d.importStarts.RecordCurrentImportStart(ctx, domain.CurrentImportStart{
		InvocationID: in.InvocationID,
		AdmissionID:  in.Spec.AdmissionID,
	})
}

func (d *Driver) currentImportStarted(ctx context.Context, in intent) (bool, error) {
	start, found, err := d.importStarts.LookupCurrentImportStart(ctx, in.InvocationID)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	if start.InvocationID != in.InvocationID || start.AdmissionID != in.Spec.AdmissionID {
		return false, fmt.Errorf("current import start disagrees with intent %s: %w",
			in.InvocationID, domain.ErrParentKeyMismatch)
	}
	return true, nil
}

func (d *Driver) completeReleasedExportWithOptions(
	ctx context.Context, in intent, out exportOutcome, importOptions importOptionsProvider,
) (exec.StageResult, error) {
	if err := validateReleasedExport(d.releasedExportRoots(), in, out); err != nil {
		return classifyExportCompletion(out.dir, exec.StageResult{}, err)
	}
	usage, capture := d.extractUsage(in, out, in.Export.RecordedAt)
	if err := d.validateExportCompletion(in, out); err != nil {
		return classifyExportCompletion(out.dir, exec.StageResult{Usage: usage, ClaudeUsage: capture}, err)
	}
	result, err := d.finish(ctx, in, out, importOptions, usage, capture)
	if err != nil {
		result.Usage = usage
	}
	result.ClaudeUsage = capture
	return classifyExportCompletion(out.dir, result, err)
}

func (d *Driver) validateExportCompletion(in intent, out exportOutcome) error {
	provider, err := d.providerForIntent(in)
	if err != nil {
		return fmt.Errorf("%w: %w", errDefinitiveExportRejection, err)
	}
	validator, ok := provider.(ExportCompletionValidator)
	if !ok {
		return nil
	}
	if !out.evidencePresent {
		return fmt.Errorf("%w: %w: released export has no evidence manifest",
			errDefinitiveExportRejection, importer.ErrEvidenceInvalid)
	}
	if err := validator.ValidateExportCompletion(
		filepath.Join(out.dir, export.EvidenceBlobsDirname), out.evidence,
	); err != nil {
		return fmt.Errorf("%w: %w: %w", errDefinitiveExportRejection, importer.ErrEvidenceInvalid, err)
	}
	return nil
}

func classifyExportCompletion(
	dir string, result exec.StageResult, err error,
) (exec.StageResult, error) {
	if err == nil {
		removeReleasedExport(dir)
		return result, nil
	}
	if errors.Is(err, errExportAuthorityConflict) {
		return result, err
	}
	if errors.Is(err, errDefinitiveExportRejection) {
		removeReleasedExport(dir)
		return result, err
	}
	if isMissingReleasedContent(err) {
		return result, fmt.Errorf(
			"released export is missing content the import needs: %w; export retained at %s",
			err, dir)
	}
	return result, fmt.Errorf("%w: finish released export: %w",
		ErrRecoveryRetryable, err)
}

var errReleasedContentMissing = errors.New("released export does not hold the content")

func isMissingReleasedContent(err error) bool {
	if errors.Is(err, errReleasedContentMissing) {
		return true
	}
	if !errors.Is(err, importer.ErrMissingBlob) {
		return false
	}
	var errno syscall.Errno
	var pathErr *fs.PathError
	if errors.As(err, &errno) || errors.As(err, &pathErr) {
		return errors.Is(err, fs.ErrNotExist)
	}
	return true
}

func isDefinitiveImportRejection(err error) bool {
	return errors.Is(err, importer.ErrManifestInvalid) ||
		errors.Is(err, importer.ErrManifestTooLarge) ||
		errors.Is(err, importer.ErrEvidenceInvalid) ||
		errors.Is(err, importer.ErrEvidenceMediaMismatch) ||
		errors.Is(err, importer.ErrCommitPlanCollision) ||
		errors.Is(err, importer.ErrUnexpectedChanges) ||
		errors.Is(err, importer.ErrGitPathInjection) ||
		errors.Is(err, importer.ErrPathConflict) ||
		errors.Is(err, importer.ErrOrphanBlob) ||
		errors.Is(err, importer.ErrDigestMismatch) ||
		errors.Is(err, importer.ErrSizeMismatch) ||
		errors.Is(err, importer.ErrBlobTooLarge)
}

func (d *Driver) validateImportFindings(
	in intent, imported importer.Result, profile *importer.FindingProfile,
	stance domain.AutomationChangePolicy, expectCommit bool,
) error {
	fatal, tolerated := partitionFindings(imported.Findings, profile, stance)
	if len(fatal) > 0 {
		return newDefinitiveRejection(fatal, tolerated)
	}
	if len(tolerated) > 0 {
		d.logger.Info("import tolerated non-fatal findings",
			"invocation", string(in.InvocationID), "profile", profileLabel(profile),
			"tolerated", len(tolerated))
	}
	if expectCommit && imported.CommitSHA == "" {
		return fmt.Errorf("%w: gauntlet containment withheld a candidate commit",
			errDefinitiveExportRejection)
	}
	return nil
}

func profileLabel(profile *importer.FindingProfile) string {
	if profile == nil {
		return string(importer.FindingProfilePublishStrict)
	}
	return string(*profile)
}

func partitionFindings(
	findings []importer.Finding, profile *importer.FindingProfile, stance domain.AutomationChangePolicy,
) (fatal, tolerated []importer.Finding) {
	for _, f := range findings {
		if f.Fatal(profile, stance) {
			fatal = append(fatal, f)
		} else {
			tolerated = append(tolerated, f)
		}
	}
	return fatal, tolerated
}

const maxPersistedRejectionFindings = 100

func newDefinitiveRejection(fatal, tolerated []importer.Finding) *definitiveRejection {
	total := len(fatal) + len(tolerated)
	sample := make([]importer.Finding, 0, min(total, maxPersistedRejectionFindings))
	for _, group := range [][]importer.Finding{fatal, tolerated} {
		for _, f := range group {
			if len(sample) == maxPersistedRejectionFindings {
				break
			}
			sample = append(sample, f)
		}
	}
	return &definitiveRejection{
		findings: domainRejectionFindings(sample), fatal: len(fatal), total: total,
	}
}

func (d *Driver) recordRejectionDetail(ctx context.Context, in intent, rej *definitiveRejection) {
	rejection, err := domain.NewExportRejection(domain.ExportRejectionInput{
		InvocationID:  in.InvocationID,
		AdmissionID:   in.Spec.AdmissionID,
		Findings:      rej.findings,
		TotalFindings: rej.total,
		RecordedAt:    in.RecordedAt,
	})
	if err != nil {
		d.logger.Error("build export rejection detail",
			"invocation", string(in.InvocationID), "error", err)
		return
	}
	if err := d.outcomes.RecordExportRejection(ctx, rejection); err != nil {
		d.logger.Error("record export rejection detail",
			"invocation", string(in.InvocationID), "error", err)
		return
	}
	d.logger.Error("released export definitively rejected by gauntlet containment",
		"invocation", string(in.InvocationID), "findings", rej.total,
		"detail", rejectionDetail(rejection.Findings))
}

func domainRejectionFindings(findings []importer.Finding) []domain.ExportRejectionFinding {
	out := make([]domain.ExportRejectionFinding, 0, len(findings))
	for _, f := range findings {
		out = append(out, domain.ExportRejectionFinding{
			Kind: string(f.Kind), Path: f.Path, PathHex: f.PathHex,
			Rule: f.Rule, Line: f.Line, Detail: f.Detail,
		})
	}
	return out
}

const maxSummaryFindings = 5

func persistsRepositoryChannel(profile *importer.FindingProfile) bool {
	return profile == nil || *profile != importer.FindingProfileSpecification
}

func (d *Driver) persistReleasedMaterial(
	ctx context.Context,
	in intent,
	out exportOutcome,
	record domain.ExecutionExport,
	claims []domain.AgentClaim,
	persistRepositoryChannel bool,
) ([]domain.Digest, executionReplay, error) {
	if err := d.persistManifests(ctx, out, record); err != nil {
		return nil, executionReplay{}, err
	}
	if persistRepositoryChannel {
		if err := d.persistRepositoryBlobs(ctx, out); err != nil {
			return nil, executionReplay{}, err
		}
	}
	var normalized *evidenceNormalization
	conflict, present, err := releasedScopeConflict(out)
	if err != nil {
		return nil, executionReplay{}, err
	}
	if present {
		body, err := domain.EncodeScopeConflict(conflict)
		if err != nil {
			return nil, executionReplay{}, err
		}
		normalized = &evidenceNormalization{label: export.ScopeConflictEvidenceLabel, digest: domain.Digest(contentaddr.Sum(body)), body: body}
		claims = append([]domain.AgentClaim(nil), claims...)
		for index := range claims {
			if claims[index].Label == export.ScopeConflictEvidenceLabel {
				claims[index].Artifact += "-canonical"
			}
		}
	}
	artifacts, err := d.persistEvidence(ctx, in, out, claims, normalized)
	if err != nil {
		return nil, executionReplay{}, err
	}
	if normalized != nil {
		for index, entry := range returnedEvidence(out.evidence.Entries) {
			if entry.Label != normalized.label {
				continue
			}
			rawDigest := domain.Digest(entry.Digest)
			raw, err := readEvidenceBlob(out.dir, rawDigest)
			if err != nil {
				return nil, executionReplay{}, err
			}
			if err := d.artifacts.PutBlob(ctx, rawDigest, raw); err != nil {
				return nil, executionReplay{}, err
			}
			artifacts[index] = rawDigest
		}
	}
	planDigest, err := d.persistCommitPlan(ctx, out)
	if err != nil {
		return nil, executionReplay{}, err
	}
	return artifacts, executionReplay{CommitPlanDigest: planDigest}, nil
}

func (d *Driver) persistRepositoryBlobs(ctx context.Context, out exportOutcome) error {
	for _, entry := range out.manifest.Entries {
		if entry.Kind != export.EntryRegular || entry.BlobOmitted {
			continue
		}
		if entry.Digest == nil {
			return fmt.Errorf("persist repository blob for %q: manifest content is unavailable: %w",
				entry.Path, errReleasedContentMissing)
		}
		digest := domain.Digest(*entry.Digest)
		hexDigits, ok := contentaddr.Parse(string(digest))
		if !ok {
			return fmt.Errorf("persist repository blob for %q: digest %q is not canonical", entry.Path, digest)
		}
		body, err := readDigestedFile(filepath.Join(out.dir, "blobs", "sha256", hexDigits), digest)
		if err != nil {
			return fmt.Errorf("persist repository blob for %q: %w", entry.Path, err)
		}
		if err := d.artifacts.PutBlob(ctx, digest, body); err != nil {
			return fmt.Errorf("persist repository blob for %q: %w", entry.Path, err)
		}
	}
	return nil
}

func (d *Driver) persistCommitPlan(
	ctx context.Context, out exportOutcome,
) (*domain.Digest, error) {
	if !out.commitPlanPresent {
		return nil, nil
	}
	path := filepath.Join(out.dir, export.CommitPlanFilename)
	digest, err := fileDigest(path)
	if err != nil {
		return nil, err
	}
	body, err := readDigestedFile(path, digest)
	if err != nil {
		return nil, err
	}
	if err := d.artifacts.PutBlob(ctx, digest, body); err != nil {
		return nil, fmt.Errorf("persist commit plan: %w", err)
	}
	return &digest, nil
}

func (d *Driver) recordExecutionReplay(in intent, replay executionReplay) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if (in.Phase != phaseExported && in.Phase != phaseImportPending) || in.Export == nil {
		return fmt.Errorf("record execution replay from phase %q: %w", in.Phase, ErrUnsupportedStart)
	}
	copyReplay := replay
	in.Export.Replay = &copyReplay
	if err := d.saveIntent(in); err != nil {
		return fmt.Errorf("record execution replay: %w", err)
	}
	return nil
}

func validateReleasedExport(roots releasedExportRoots, in intent, out exportOutcome) error {
	if err := validateReleasedExportPath(roots, in, out.dir); err != nil {
		return fmt.Errorf("%w: %w", errDefinitiveExportRejection, err)
	}
	clean := filepath.Clean(out.dir)
	info, err := os.Lstat(clean)
	if err != nil {
		return fmt.Errorf("inspect released export: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: released export %q is not a plain directory: %w",
			errDefinitiveExportRejection, clean, ErrUnsupportedStart)
	}
	if out.observedBaseSHA != in.Spec.Base.BaseSHA {
		return fmt.Errorf("%w: released export observed base %q, admission names %q: %w",
			errDefinitiveExportRejection, out.observedBaseSHA,
			in.Spec.Base.BaseSHA, domain.ErrParentKeyMismatch)
	}
	manifest, err := out.manifest.Encode()
	if err != nil {
		return fmt.Errorf("%w: validate released manifest: %w",
			errDefinitiveExportRejection, err)
	}
	onDisk, err := os.ReadFile(filepath.Join(clean, export.ManifestFilename)) //nolint:gosec // run-owned export directory authenticated above
	if err != nil {
		return fmt.Errorf("read released %s: %w", export.ManifestFilename, releasedReadError(err))
	}
	if !bytes.Equal(onDisk, manifest) {
		return fmt.Errorf("%w: released manifest disagrees with %s: %w",
			errDefinitiveExportRejection, export.ManifestFilename,
			domain.ErrParentKeyMismatch)
	}
	evidencePath := filepath.Join(clean, export.EvidenceFilename)
	if out.evidencePresent {
		evidence, err := out.evidence.Encode()
		if err != nil {
			return fmt.Errorf("%w: validate released evidence manifest: %w",
				errDefinitiveExportRejection, err)
		}
		onDisk, err := os.ReadFile(evidencePath) //nolint:gosec // run-owned export directory authenticated above
		if err != nil {
			return fmt.Errorf("read released %s: %w", export.EvidenceFilename, releasedReadError(err))
		}
		if !bytes.Equal(onDisk, evidence) {
			return fmt.Errorf("%w: released evidence disagrees with %s: %w",
				errDefinitiveExportRejection, export.EvidenceFilename,
				domain.ErrParentKeyMismatch)
		}
	} else if _, err := os.Lstat(evidencePath); err == nil {
		return fmt.Errorf("%w: released export carries unreported %s: %w",
			errDefinitiveExportRejection, export.EvidenceFilename,
			domain.ErrParentKeyMismatch)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect released %s: %w", export.EvidenceFilename, err)
	}
	commitPlanPath := filepath.Join(clean, export.CommitPlanFilename)
	_, planErr := os.Lstat(commitPlanPath)
	if out.commitPlanPresent != (planErr == nil) {
		if planErr != nil && !errors.Is(planErr, os.ErrNotExist) {
			return fmt.Errorf("inspect released commit plan: %w", planErr)
		}
		return fmt.Errorf("%w: released commit-plan presence disagrees with disk: %w",
			errDefinitiveExportRejection, domain.ErrParentKeyMismatch)
	}
	if planErr != nil && !errors.Is(planErr, os.ErrNotExist) {
		return fmt.Errorf("inspect released commit plan: %w", planErr)
	}
	return nil
}

func validateReleasedExportRecord(
	roots releasedExportRoots, in intent, out exportOutcome, record domain.ExecutionExport,
) ([]domain.Digest, error) {
	if err := validateReleasedExportPath(roots, in, out.dir); err != nil {
		return nil, err
	}
	if record.InvocationID != in.InvocationID ||
		record.AdmissionID != in.Spec.AdmissionID ||
		record.ObservedBaseSHA != in.Spec.Base.BaseSHA ||
		out.observedBaseSHA != record.ObservedBaseSHA ||
		out.commitPlanPresent != record.CommitPlanPresent {
		return nil, fmt.Errorf("stored execution export disagrees with invocation %s: %w",
			in.InvocationID, domain.ErrParentKeyMismatch)
	}
	manifest, err := out.manifest.Encode()
	if err != nil {
		return nil, fmt.Errorf("validate recovered manifest: %w", err)
	}
	if digestBytes(manifest) != record.ManifestDigest {
		return nil, fmt.Errorf("recovered manifest disagrees with export record: %w",
			domain.ErrParentKeyMismatch)
	}
	if out.evidencePresent != (record.EvidenceManifestDigest != nil) {
		return nil, fmt.Errorf("recovered evidence presence disagrees with export record: %w",
			domain.ErrParentKeyMismatch)
	}
	if !out.evidencePresent {
		return nil, nil
	}
	evidence, err := out.evidence.Encode()
	if err != nil {
		return nil, fmt.Errorf("validate recovered evidence: %w", err)
	}
	if digestBytes(evidence) != *record.EvidenceManifestDigest {
		return nil, fmt.Errorf("recovered evidence disagrees with export record: %w",
			domain.ErrParentKeyMismatch)
	}
	returned := returnedEvidence(out.evidence.Entries)
	artifacts := make([]domain.Digest, 0, len(returned))
	for _, entry := range returned {
		artifacts = append(artifacts, domain.Digest(entry.Digest))
	}
	return artifacts, nil
}

func digestBytes(body []byte) domain.Digest {
	sum := sha256.Sum256(body)
	return domain.Digest(contentaddr.Format(sum[:]))
}

type releasedExportRoots struct {
	ward       string
	cordonRuns string
}

func (d *Driver) releasedExportRoots() releasedExportRoots {
	return releasedExportRoots{ward: d.exportRoot, cordonRuns: d.cordonRunsRoot}
}

func validateReleasedExportPath(roots releasedExportRoots, in intent, dir string) error {
	cordoned, err := runnerClassOf(in.Spec)
	if err != nil {
		return err
	}
	if cordoned {
		if roots.cordonRuns == "" || dir != filepath.Join(roots.cordonRuns, in.RunID, "export") {
			return fmt.Errorf("released export path %q is not cordoned run %s's export: %w",
				dir, in.RunID, ErrUnsupportedStart)
		}
		return nil
	}
	clean := filepath.Clean(dir)
	wantPrefix := "freeside-handoff-" + in.RunID + "-out-"
	if clean != dir || filepath.Dir(clean) != roots.ward ||
		!strings.HasPrefix(filepath.Base(clean), wantPrefix) ||
		len(filepath.Base(clean)) == len(wantPrefix) {
		return fmt.Errorf("released export path %q is not owned by run %s: %w",
			dir, in.RunID, ErrUnsupportedStart)
	}
	return nil
}

func (d *Driver) authenticateReleasedExport(ctx context.Context, in intent, dir string) error {
	if err := validateReleasedExportPath(d.releasedExportRoots(), in, dir); err != nil {
		return err
	}
	cordoned, err := runnerClassOf(in.Spec)
	if err != nil {
		return err
	}
	authenticate := d.gate.AuthenticateReleasedExport
	if cordoned {
		authenticate = func(ctx context.Context, _, dir string) error {
			return d.authenticateCordonExport(ctx, in, dir)
		}
	}
	if err := authenticate(ctx, in.RunID, dir); err != nil {
		return fmt.Errorf("authenticate released export for %s: %w", in.InvocationID, err)
	}
	return nil
}

func classifyReleasedExportAuthentication(err error) error {
	if errors.Is(err, ErrUnsupportedStart) ||
		errors.Is(err, runnerio.ErrInvalidJournalRecord) {
		return err
	}
	return fmt.Errorf("%w: authenticate returned handoff: %w",
		ErrRecoveryRetryable, err)
}

func removeReleasedExport(dir string) {
	_ = os.RemoveAll(dir)
}

func (d *Driver) persistManifests(
	ctx context.Context, out exportOutcome, record domain.ExecutionExport,
) error {
	manifest, err := readDigestedFile(filepath.Join(out.dir, export.ManifestFilename), record.ManifestDigest)
	if err != nil {
		return err
	}
	if err := d.artifacts.PutBlob(ctx, record.ManifestDigest, manifest); err != nil {
		return fmt.Errorf("persist repo manifest: %w", err)
	}
	if record.EvidenceManifestDigest == nil {
		return nil
	}
	evidence, err := readDigestedFile(
		filepath.Join(out.dir, export.EvidenceFilename), *record.EvidenceManifestDigest)
	if err != nil {
		return err
	}
	if err := d.artifacts.PutBlob(ctx, *record.EvidenceManifestDigest, evidence); err != nil {
		return fmt.Errorf("persist evidence manifest: %w", err)
	}
	return nil
}

func readDigestedFile(path string, digest domain.Digest) ([]byte, error) {
	body, err := os.ReadFile(path) //nolint:gosec // G304: gate-released export path this driver just received
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Base(path), releasedReadError(err))
	}
	sum := sha256.Sum256(body)
	if got := domain.Digest(contentaddr.Format(sum[:])); got != digest {
		return nil, fmt.Errorf("%s hashes to %s, record names %s", filepath.Base(path), got, digest)
	}
	return body, nil
}

func releasedReadError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %w", errReleasedContentMissing, err)
	}
	return err
}

func returnedEvidence(entries []export.EvidenceEntry) []export.EvidenceEntry {
	return slices.DeleteFunc(slices.Clone(entries), importer.ReviewGuideOmitted)
}

type evidenceNormalization struct {
	label  string
	digest domain.Digest
	body   []byte
}

func (d *Driver) persistEvidence(
	ctx context.Context, in intent, out exportOutcome, claims []domain.AgentClaim,
	normalized *evidenceNormalization,
) ([]domain.Digest, error) {
	if !out.evidencePresent {
		if len(claims) > 0 {
			return nil, fmt.Errorf("import returned %d claims with no evidence channel", len(claims))
		}
		return nil, nil
	}
	if normalized != nil {
		entries := 0
		for _, entry := range out.evidence.Entries {
			if entry.Label == normalized.label {
				entries++
			}
		}
		if entries != 1 {
			return nil, fmt.Errorf("normalize evidence %q: found %d manifest entries",
				normalized.label, entries)
		}
		claims = append([]domain.AgentClaim(nil), claims...)
		normalizedClaims := 0
		for index := range claims {
			if claims[index].Label != normalized.label {
				continue
			}
			claims[index].Digest = normalized.digest
			claims[index].Metadata.SizeBytes = int64(len(normalized.body))
			normalizedClaims++
		}
		if normalizedClaims != 1 {
			return nil, fmt.Errorf("normalize evidence %q: found %d claims",
				normalized.label, normalizedClaims)
		}
	}
	durable := func(entry export.EvidenceEntry) domain.Digest {
		if normalized != nil && entry.Label == normalized.label {
			return normalized.digest
		}
		return domain.Digest(entry.Digest)
	}
	for _, entry := range out.evidence.Entries {
		body, err := readEvidenceBlob(out.dir, domain.Digest(entry.Digest))
		if err != nil {
			return nil, err
		}
		if normalized != nil && entry.Label == normalized.label {
			body = normalized.body
		}
		if err := d.artifacts.PutBlob(ctx, durable(entry), body); err != nil {
			return nil, fmt.Errorf("persist evidence %s: %w", entry.Label, err)
		}
	}
	returned := returnedEvidence(out.evidence.Entries)
	digests := make([]domain.Digest, 0, len(returned))
	for _, entry := range returned {
		digests = append(digests, durable(entry))
	}
	if err := d.artifacts.RecordClaims(ctx, in.InvocationID, claims); err != nil {
		return nil, fmt.Errorf("record agent claims: %w", err)
	}
	return digests, nil
}

func readEvidenceBlob(dir string, digest domain.Digest) ([]byte, error) {
	hexDigits, ok := contentaddr.Parse(string(digest))
	if !ok {
		return nil, fmt.Errorf("evidence digest %q is not canonical", digest)
	}
	path := filepath.Join(dir, export.EvidenceBlobsDirname, "sha256", hexDigits)
	body, err := os.ReadFile(path) //nolint:gosec // G304: gate-released export path addressed by verified digest
	if err != nil {
		return nil, fmt.Errorf("read evidence blob %s: %w", digest, releasedReadError(err))
	}
	if got := sha256.Sum256(body); hex.EncodeToString(got[:]) != hexDigits {
		return nil, fmt.Errorf("evidence blob %s does not match its digest", digest)
	}
	return body, nil
}

func (d *Driver) recordExport(
	ctx context.Context,
	record domain.ExecutionExport,
	replay ExecutionReplay,
) error {
	if err := d.exports.RecordExecutionExport(ctx, record, replay); err != nil {
		if errors.Is(err, domain.ErrImmutableTransition) ||
			errors.Is(err, domain.ErrParentKeyMismatch) {
			return fmt.Errorf("%w: %w", errExportAuthorityConflict, err)
		}
		return fmt.Errorf("record execution export and replay: %w", err)
	}
	return nil
}

func (d *Driver) seedBase(ctx context.Context, in intent) error {
	if err := os.MkdirAll(d.seedRoot, 0o700); err != nil {
		return fmt.Errorf("create seed root: %w", err)
	}
	if err := os.RemoveAll(in.Seed); err != nil {
		return fmt.Errorf("clear seed checkout: %w", err)
	}
	if err := d.seeder.FetchBaseWorktree(ctx,
		in.Spec.Base.Repo, in.Spec.Base.BaseRef, in.Spec.Base.BaseSHA, in.Seed,
	); err != nil {
		if errors.Is(err, ErrSeedRefused) {
			if ctx.Err() != nil && errors.Is(err, ErrSeedBaseLeftBranch) {
				return fmt.Errorf("fetch exact base: %w: %s", ErrSeedRefused, err.Error())
			}
			return fmt.Errorf("fetch exact base: %w", err)
		}
		if errors.Is(err, ErrSeedRetryable) || ctx.Err() != nil {
			return fmt.Errorf("%w: fetch exact base: %w", ErrRecoveryRetryable, err)
		}
		return fmt.Errorf("fetch exact base: %w", err)
	}
	return nil
}

var errSeedCleanupAfterClose = errors.New("terminal seed cleanup after driver close")

func (d *Driver) cleanupTerminalSeed(in intent) error {
	if !in.Phase.valid() {
		return fmt.Errorf("refuse seed cleanup for invalid phase %q", in.Phase)
	}
	switch in.Phase {
	case phaseCommitted, phaseLost:
	case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
		return fmt.Errorf("refuse seed cleanup for nonterminal invocation %s in phase %q",
			in.InvocationID, in.Phase)
	}
	d.seedMu.Lock()
	defer d.seedMu.Unlock()
	if d.seedFS == nil {
		return errSeedCleanupAfterClose
	}
	runID, err := d.validatedProviderRunID(in.InvocationID)
	if err != nil {
		return err
	}
	if runID != in.RunID {
		return fmt.Errorf(
			"%w: refuse seed cleanup for invocation %s run %q, derivation gives %q",
			ErrUnsupportedStart, in.InvocationID, in.RunID, runID,
		)
	}
	for _, name := range []string{runID, runID + "-import"} {
		if err := d.seedFS.RemoveAll(name); err != nil {
			return fmt.Errorf("%w: remove terminal seed %s: %w",
				ErrRecoveryRetryable, name, err)
		}
	}
	return nil
}

func (d *Driver) reportTerminalSeedCleanup(in intent) {
	err := d.cleanupTerminalSeed(in)
	if errors.Is(err, errSeedCleanupAfterClose) {
		return
	}
	d.seedMu.Lock()
	defer d.seedMu.Unlock()
	if err == nil {
		delete(d.seedCleanupWarned, in.InvocationID)
		return
	}
	if d.seedCleanupWarned[in.InvocationID] == err.Error() {
		return
	}
	d.seedCleanupWarned[in.InvocationID] = err.Error()
	d.logger.Warn("terminal seed cleanup failed",
		"invocation", string(in.InvocationID), "run", in.RunID, "error", err)
}

func (d *Driver) commitResult(id domain.InvocationID, result exec.StageResult) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.commitResultLocked(id, result)
	if err != nil {
		if sess := d.running[id]; sess != nil {
			pending := result
			pending.Artifacts = append([]domain.Digest(nil), result.Artifacts...)
			sess.pendingResult = &pending
			sess.commitErr = err
		}
	}
	return err
}

func (d *Driver) retainPendingIntent(in intent, cause error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	sess := d.running[in.InvocationID]
	if sess == nil {
		return fmt.Errorf("invocation %s has no live session for returned handoff retry",
			in.InvocationID)
	}
	pending := in
	sess.pendingIntent = &pending
	sess.intentErr = cause
	return nil
}

func (d *Driver) retainRecoveredIntent(in intent, cause error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.running[in.InvocationID] != nil {
		return fmt.Errorf("invocation %s already has a live session while retaining recovery",
			in.InvocationID)
	}
	done := make(chan struct{})
	close(done)
	pending := in
	d.running[in.InvocationID] = &session{
		cancel:        func() {},
		done:          done,
		pendingIntent: &pending,
		intentErr:     cause,
	}
	return nil
}

func (d *Driver) retryPendingIntentLocked(id domain.InvocationID) error {
	sess := d.running[id]
	if sess == nil || sess.pendingIntent == nil {
		return nil
	}
	if err := d.saveIntent(*sess.pendingIntent); err != nil {
		previous := sess.intentErr
		sess.intentErr = err
		return fmt.Errorf("%w: retry returned handoff persistence: %w",
			ErrRecoveryRetryable, errors.Join(previous, err))
	}
	sess.pendingIntent = nil
	sess.intentErr = nil
	select {
	case <-sess.done:
		if sess.pendingResult == nil {
			delete(d.running, id)
		}
	default:
	}
	return nil
}

func (d *Driver) commitResultLocked(
	id domain.InvocationID, result exec.StageResult,
) (committed bool, err error) {
	in, err := d.loadIntentAdmission(context.Background(), id)
	if err != nil {
		return false, err
	}
	if in.Phase == phaseCommitted || in.Phase == phaseLost {
		delete(d.deferred, id)
		d.reportTerminalSeedCleanup(in)
		return true, nil
	}
	if result.Status != exec.StatusCompleted && in.Phase == phaseRunning {
		d.keepHandoffCheck(in, result.CheckFailure)
		return false, nil
	}
	if result.Status != exec.StatusCompleted {
		if len(result.Usage) > 0 {
			in.PendingUsage = slices.Clone(result.Usage)
			if err := d.saveIntent(in); err != nil {
				return false, err
			}
		}
		if err := d.recordOutcome(context.Background(), in, result); err != nil {
			return false, err
		}
	}
	in.Phase = phaseCommitted
	in.Result = &result
	in.PendingUsage = nil
	if err := d.saveIntent(in); err != nil {
		return false, err
	}
	delete(d.deferred, id)
	d.reportTerminalSeedCleanup(in)
	return true, nil
}

func (d *Driver) keepHandoffCheck(in intent, check *domain.HandoffCheckFailure) {
	if check == nil || check.Equal(in.HandoffCheck) {
		return
	}
	in.HandoffCheck = check
	if err := d.saveIntent(in); err != nil {
		d.logger.Warn("handoff check for a later loss not kept",
			"invocation", string(in.InvocationID), "check", string(check.Check), "error", err)
	}
}

func (d *Driver) retryPendingResultLocked(id domain.InvocationID) error {
	sess := d.running[id]
	if sess == nil || sess.pendingResult == nil {
		return nil
	}
	var committed bool
	var err error
	if sess.preJournalCancellation {
		committed, err = d.commitPreJournalCancellationLocked(id, *sess.pendingResult)
	} else {
		committed, err = d.commitResultLocked(id, *sess.pendingResult)
	}
	if err != nil {
		previous := sess.commitErr
		sess.commitErr = err
		return errors.Join(previous, err)
	}
	if !committed {
		return fmt.Errorf("pending terminal result is not safe to commit")
	}
	sess.pendingResult = nil
	sess.commitErr = nil
	sess.preJournalCancellation = false
	delete(d.running, id)
	if in, err := d.loadIntentAdmission(context.Background(), id); err == nil {
		if cordoned, classErr := runnerClassOf(in.Spec); classErr == nil && cordoned {
			d.releaseFinished(context.Background(), []intent{in})
			return nil
		}
	}
	d.gate.ReleaseFinishedHandoffs(context.Background(), []string{d.provider.RunID(id)})
	return nil
}

func (d *Driver) commitLost(ctx context.Context, id domain.InvocationID, check *domain.HandoffCheckFailure) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	in, err := d.loadIntentAdmission(ctx, id)
	if err != nil {
		return err
	}
	switch in.Phase {
	case phaseCommitted, phaseLost:
		delete(d.deferred, id)
		d.reportTerminalSeedCleanup(in)
		return nil
	case phaseRunning, phaseExported, phaseImportPending:
	case phaseSeeding:
		return fmt.Errorf("cannot record invocation %s lost before handoff: %w",
			id, exec.ErrInvalidStatus)
	}
	if check == nil && in.Phase == phaseRunning {
		check = in.HandoffCheck
	}
	return d.commitLostLocked(ctx, in, check)
}

func (d *Driver) commitLostLocked(ctx context.Context, in intent, check *domain.HandoffCheckFailure) error {
	if err := d.recordLost(ctx, in, check); err != nil {
		return err
	}
	delete(d.deferred, in.InvocationID)
	in.Phase = phaseLost
	if err := d.saveIntent(in); err != nil {
		return err
	}
	d.reportTerminalSeedCleanup(in)
	return nil
}

func outcomeStatus(status exec.Status) (domain.ExecutionOutcomeStatus, error) {
	switch status {
	case exec.StatusFailed:
		return domain.ExecutionOutcomeFailed, nil
	case exec.StatusCanceled:
		return domain.ExecutionOutcomeCanceled, nil
	case exec.StatusBlocked:
		return domain.ExecutionOutcomeBlocked, nil
	case exec.StatusCompleted, exec.StatusPending, exec.StatusRunning, exec.StatusGone:
		return "", fmt.Errorf("status %q is not a non-export terminal outcome", status)
	}
	return "", fmt.Errorf("status %q is not a non-export terminal outcome", status)
}

func (d *Driver) recordOutcome(
	ctx context.Context, in intent, result exec.StageResult,
) error {
	status, err := outcomeStatus(result.Status)
	if err != nil {
		return err
	}
	want := domain.ExecutionOutcome{
		InvocationID: in.InvocationID,
		AdmissionID:  in.Spec.AdmissionID,
		Status:       status,
		Summary:      result.Summary,
		Cause:        domain.CanonicalFailureCause(status, result.Cause),
		CheckFailure: result.CheckFailure,
		RecordedAt:   d.now().UTC(),
	}
	return d.recordOrConvergeOutcome(ctx, want)
}

func (d *Driver) recordLost(ctx context.Context, in intent, check *domain.HandoffCheckFailure) error {
	return d.recordOrConvergeOutcome(ctx, domain.ExecutionOutcome{
		InvocationID: in.InvocationID,
		AdmissionID:  in.Spec.AdmissionID,
		Status:       domain.ExecutionOutcomeLost,
		CheckFailure: check,
		RecordedAt:   d.now().UTC(),
	})
}

func (d *Driver) recordOrConvergeOutcome(
	ctx context.Context, want domain.ExecutionOutcome,
) error {
	stored, found, err := d.outcomes.LookupExecutionOutcome(ctx, want.InvocationID)
	if err != nil {
		return fmt.Errorf("lookup execution outcome: %w", err)
	}
	if found {
		if sameOutcome(stored, want) {
			return nil
		}
		return fmt.Errorf("execution outcome for %s disagrees with durable record: %w",
			want.InvocationID, domain.ErrImmutableTransition)
	}
	recordErr := d.outcomes.RecordExecutionOutcome(ctx, want)
	if recordErr == nil {
		return nil
	}
	stored, found, lookupErr := d.outcomes.LookupExecutionOutcome(ctx, want.InvocationID)
	if lookupErr == nil && found && sameOutcome(stored, want) {
		return nil
	}
	_, exportFound, exportErr := d.exports.LookupExecutionExport(ctx, want.InvocationID)
	if exportErr == nil && exportFound {
		return fmt.Errorf("%w: non-export outcome for %s conflicts with durable export: %w",
			errExportAuthorityConflict, want.InvocationID, recordErr)
	}
	return fmt.Errorf("record execution outcome for %s: %w",
		want.InvocationID, errors.Join(recordErr, lookupErr, exportErr))
}

func sameOutcome(a, b domain.ExecutionOutcome) bool {
	return a.InvocationID == b.InvocationID &&
		a.AdmissionID == b.AdmissionID &&
		a.Status == b.Status &&
		a.Summary == b.Summary &&
		domain.CanonicalFailureCause(a.Status, a.Cause) ==
			domain.CanonicalFailureCause(b.Status, b.Cause) &&
		(a.Status == domain.ExecutionOutcomeLost || a.CheckFailure.Equal(b.CheckFailure))
}

func (d *Driver) authenticateOutcome(
	ctx context.Context, in intent, result exec.StageResult,
) error {
	status, err := outcomeStatus(result.Status)
	if err != nil {
		return fmt.Errorf("%w: committed intent %s: %w",
			ErrUnsupportedStart, in.InvocationID, err)
	}
	stored, found, err := d.outcomes.LookupExecutionOutcomeRecord(ctx, in.InvocationID)
	if err != nil {
		return fmt.Errorf("authenticate outcome %s: %w", in.InvocationID, err)
	}
	want := domain.ExecutionOutcome{
		InvocationID: in.InvocationID,
		AdmissionID:  in.Spec.AdmissionID,
		Status:       status,
		Summary:      result.Summary,
		Cause:        result.Cause,
		CheckFailure: result.CheckFailure,
	}
	if !found || !sameOutcome(stored, want) {
		return fmt.Errorf("%w: committed intent %s has no matching durable outcome",
			ErrUnsupportedStart, in.InvocationID)
	}
	return nil
}

func (d *Driver) authenticateLost(ctx context.Context, in intent) error {
	stored, found, err := d.outcomes.LookupExecutionOutcomeRecord(ctx, in.InvocationID)
	if err != nil {
		return fmt.Errorf("authenticate lost outcome %s: %w", in.InvocationID, err)
	}
	want := domain.ExecutionOutcome{
		InvocationID: in.InvocationID,
		AdmissionID:  in.Spec.AdmissionID,
		Status:       domain.ExecutionOutcomeLost,
	}
	if !found || !sameOutcome(stored, want) {
		return fmt.Errorf("%w: lost intent %s has no matching durable outcome",
			ErrUnsupportedStart, in.InvocationID)
	}
	return nil
}

type QuarantineCause string

const (
	QuarantineUnreadable      QuarantineCause = "unreadable"
	QuarantineUnauthenticated QuarantineCause = "unauthenticated"
	QuarantineExportConflict  QuarantineCause = "export_conflict"
)

var AllQuarantineCauses = []QuarantineCause{
	QuarantineUnreadable, QuarantineUnauthenticated, QuarantineExportConflict,
}

func (c QuarantineCause) valid() bool {
	switch c {
	case QuarantineUnreadable, QuarantineUnauthenticated, QuarantineExportConflict:
		return true
	default:
		return false
	}
}

type IntentFailure struct {
	Entry, Path string
	Invocation  domain.InvocationID
	Cause       QuarantineCause
	Err         error
}

type RecoveryReport struct {
	Held        []IntentFailure
	Quarantined []IntentFailure
}

func (d *Driver) Reconcile(ctx context.Context, held func(error) bool) (RecoveryReport, error) {
	d.mu.Lock()
	intents, listingFailures, err := d.listIntents(ctx)
	d.mu.Unlock()
	if err != nil {
		return RecoveryReport{}, err
	}
	var report RecoveryReport
	record := func(failure IntentFailure) {
		failure.Path = filepath.Join(d.dir, failure.Entry)
		if failure.Invocation != "" && !d.isIntentEntryOf(failure.Entry, failure.Invocation) {
			failure.Invocation = ""
		}
		if errors.Is(failure.Err, ErrRecoveryRetryable) || errors.Is(failure.Err, errRelaunchRefused) ||
			(held != nil && held(failure.Err)) {
			d.logger.Debug("stage recovery held",
				"intent", failure.Entry, "invocation", string(failure.Invocation),
				"error", failure.Err.Error())
			report.Held = append(report.Held, failure)
			return
		}
		d.logger.Error("stage intent quarantined",
			"intent", failure.Path, "invocation", string(failure.Invocation),
			"cause", string(failure.Cause), "error", failure.Err.Error())
		report.Quarantined = append(report.Quarantined, failure)
	}
	for _, failure := range listingFailures {
		record(IntentFailure{
			Entry: failure.entry, Invocation: failure.invocation,
			Cause: failure.cause, Err: failure.err,
		})
	}
	var terminal []intent
	for _, in := range intents {
		if in.Phase == phaseCommitted || in.Phase == phaseLost {
			d.reportTerminalSeedCleanup(in)
			terminal = append(terminal, in)
			continue
		}
		d.mu.Lock()
		_, live := d.running[in.InvocationID]
		d.mu.Unlock()
		if live {
			continue
		}
		if lost, err := d.lostHostEnds(ctx, in); lost || err != nil {
			if err == nil {
				err = d.reconcileIntent(ctx, in)
			}
			if err != nil {
				record(IntentFailure{
					Entry: filepath.Base(d.intentPath(in.RunID)), Invocation: in.InvocationID, Err: err,
				})
			}
			continue
		}
		if err := d.regate(ctx, in, false); err != nil {
			record(IntentFailure{
				Entry: filepath.Base(d.intentPath(in.RunID)), Invocation: in.InvocationID,
				Cause: unauthenticatedCause(err), Err: err,
			})
			continue
		}
		if cordoned, err := runnerClassOf(in.Spec); err == nil && cordoned && in.Phase == phaseRunning {
			record(IntentFailure{
				Entry: filepath.Base(d.intentPath(in.RunID)), Invocation: in.InvocationID,
				Err: fmt.Errorf("%w: cordoned run %s is recovered by its attempt's Inspect",
					ErrRecoveryRetryable, in.RunID),
			})
			continue
		}
		if err := d.reconcileIntent(ctx, in); err != nil {
			record(IntentFailure{
				Entry: filepath.Base(d.intentPath(in.RunID)), Invocation: in.InvocationID,
				Cause: unauthenticatedCause(err), Err: err,
			})
		}
	}
	d.releaseFinished(ctx, terminal)
	quarantined := make(map[string]struct{}, len(report.Quarantined))
	for _, failure := range report.Quarantined {
		quarantined[failure.Entry] = struct{}{}
	}
	d.mu.Lock()
	d.quarantined = quarantined
	d.mu.Unlock()
	return report, nil
}

func (d *Driver) isIntentEntryOf(entry string, id domain.InvocationID) bool {
	runID, err := d.validatedProviderRunID(id)
	return err == nil && entry == filepath.Base(d.intentPath(runID))
}

func (d *Driver) quarantinedLocked(id domain.InvocationID) bool {
	runID, err := d.validatedProviderRunID(id)
	if err != nil {
		return false
	}
	_, found := d.quarantined[filepath.Base(d.intentPath(runID))]
	return found
}

var errIntentQuarantined = errors.New("stage intent is quarantined until a restart adopts it")

func (d *Driver) reconcileIntent(ctx context.Context, in intent) error {
	defer d.resolveRecoveryNotices(ctx)
	d.mu.Lock()
	if _, live := d.running[in.InvocationID]; live {
		d.mu.Unlock()
		return nil
	}
	if _, alreadyRecovering := d.recovering[in.InvocationID]; alreadyRecovering {
		d.mu.Unlock()
		return nil
	}
	if current, err := d.loadIntentAdmission(ctx, in.InvocationID); err == nil &&
		(current.Phase == phaseCommitted || current.Phase == phaseLost) {
		d.mu.Unlock()
		return nil
	}
	d.recovering[in.InvocationID] = struct{}{}
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.recovering, in.InvocationID)
		d.mu.Unlock()
	}()

	if err := d.recoverIntent(ctx, in); err != nil {
		if errors.Is(err, ErrWorkflowClosed) {
			return nil
		}
		if errors.Is(err, errExportAuthorityConflict) || errors.Is(err, errRelaunchRefused) {
			return err
		}
		if errors.Is(err, ErrRecoveryRetryable) {
			if in.Phase == phaseExported || in.Phase == phaseImportPending {
				return d.deferExportRecovery(ctx, in, err)
			}
			return err
		}
		cause, check := failureCause(err)
		if commitErr := d.commitResult(in.InvocationID, exec.StageResult{
			InvocationID: in.InvocationID, Status: exec.StatusFailed,
			Summary: truncateFailureSummary("recovery failed: " + err.Error()),
			Cause:   cause, CheckFailure: check,
		}); commitErr != nil {
			return fmt.Errorf("%w: commit recovery failure: %w",
				ErrRecoveryRetryable, commitErr)
		}
		return nil
	}
	d.clearDeferral(in.InvocationID)
	return nil
}

func (d *Driver) deferExportRecovery(ctx context.Context, in intent, cause error) error {
	now := d.now()
	d.mu.Lock()
	entry, existed := d.deferred[in.InvocationID]
	if !existed || entry.first.IsZero() {
		entry.first = now
	}
	changed := !existed || entry.lastError != cause.Error()
	entry.phase = in.Phase
	entry.lastError = cause.Error()
	elapsed := now.Sub(entry.first)
	notify := d.recoveryStall != nil && !entry.noticed &&
		elapsed >= d.recoveryNoticeAfter && elapsed < d.recoveryGrace
	if notify {
		entry.noticed = true
		notice := d.recoveryNotices[in.InvocationID]
		notice.deferral = true
		d.recoveryNotices[in.InvocationID] = notice
	}
	d.deferred[in.InvocationID] = entry
	usage := entry.usage
	d.mu.Unlock()

	if elapsed < d.recoveryGrace {
		if changed {
			d.logger.Warn("stage recovery deferred",
				"invocation", string(in.InvocationID), "run", in.RunID,
				"phase", string(in.Phase), "elapsed", elapsed.String(),
				"error", cause.Error())
		}
		if notify {
			d.raiseRecoveryNotice(ctx, in, elapsed, cause)
		}
		return cause
	}
	dir := in.Export.outcome().dir
	summary := truncateFailureSummary(fmt.Sprintf(
		"recovery of the released export failed for %s: %s; export retained at %s",
		elapsed, cause.Error(), dir,
	))
	if commitErr := d.commitResult(in.InvocationID, exec.StageResult{
		InvocationID: in.InvocationID, Status: exec.StatusFailed,
		Summary: summary, Usage: usage,
	}); commitErr != nil {
		return fmt.Errorf("%w: commit abandoned export recovery: %w",
			ErrRecoveryRetryable, commitErr)
	}
	d.clearDeferral(in.InvocationID)
	d.logger.Error("stage recovery abandoned after grace",
		"invocation", string(in.InvocationID), "run", in.RunID,
		"phase", string(in.Phase), "elapsed", elapsed.String(),
		"error", cause.Error())
	return nil
}

func (d *Driver) clearDeferral(id domain.InvocationID) {
	d.mu.Lock()
	delete(d.deferred, id)
	d.mu.Unlock()
}

func (d *Driver) raiseRecoveryNotice(ctx context.Context, in intent, elapsed time.Duration, cause error) {
	err := d.recoveryStall(ctx, RecoveryStall{
		InvocationID: in.InvocationID, RunID: in.RunID, Phase: string(in.Phase),
		Elapsed: elapsed, Grace: d.recoveryGrace,
		Error: truncateFailureSummary(cause.Error()), Stalled: true,
	})
	if err == nil {
		return
	}
	d.logger.Warn("stage recovery notice failed",
		"invocation", string(in.InvocationID), "run", in.RunID, "error", err.Error())
	d.mu.Lock()
	if entry, deferred := d.deferred[in.InvocationID]; deferred {
		entry.noticed = false
		d.deferred[in.InvocationID] = entry
	}
	d.mu.Unlock()
}

func (d *Driver) resolveRecoveryNotices(ctx context.Context) {
	if d.recoveryStall == nil {
		return
	}
	d.mu.Lock()
	var ended []domain.InvocationID
	for id, notice := range d.recoveryNotices {
		if d.recoveryNoticeEndedLocked(id, notice) {
			ended = append(ended, id)
		}
	}
	d.mu.Unlock()
	for _, id := range ended {
		if err := d.recoveryStall(ctx, RecoveryStall{InvocationID: id}); err != nil {
			d.logger.Warn("stage recovery notice resolve failed",
				"invocation", string(id), "error", err.Error())
			continue
		}
		d.mu.Lock()
		if notice, ok := d.recoveryNotices[id]; ok {
			if d.recoveryNoticeEndedLocked(id, notice) {
				delete(d.recoveryNotices, id)
			} else {
				d.clearRecoveryNoticeMarksLocked(id, notice)
			}
		}
		d.mu.Unlock()
	}
}

func (d *Driver) recoveryNoticeEndedLocked(id domain.InvocationID, notice recoveryNotice) bool {
	if notice.deferral {
		if _, deferred := d.deferred[id]; deferred {
			return false
		}
	}
	if notice.currentCheck {
		if _, held := d.currentCheckHolds[id]; held {
			return false
		}
	}
	return true
}

func (d *Driver) clearRecoveryNoticeMarksLocked(id domain.InvocationID, notice recoveryNotice) {
	if notice.deferral {
		if entry, deferred := d.deferred[id]; deferred {
			entry.noticed = false
			d.deferred[id] = entry
		}
	}
	if notice.currentCheck {
		if hold, held := d.currentCheckHolds[id]; held {
			hold.noticed = false
			d.currentCheckHolds[id] = hold
		}
	}
}

func (d *Driver) recordDeferredUsage(id domain.InvocationID, usage []exec.UsageMeasurement) {
	if len(usage) == 0 {
		return
	}
	d.mu.Lock()
	entry := d.deferred[id]
	entry.usage = slices.Clone(usage)
	d.deferred[id] = entry
	d.mu.Unlock()
}

func (d *Driver) recoverIntent(ctx context.Context, in intent) error {
	if lost, err := d.lostHostEnds(ctx, in); err != nil {
		return err
	} else if lost {
		return d.endOnLostHost(ctx, in.InvocationID)
	}
	switch in.Phase {
	case phaseSeeding:
		if err := in.refuseResumeRelaunch(); err != nil {
			return err
		}
		return d.resume(ctx, in)
	case phaseExported, phaseImportPending:
		return d.recoverExported(ctx, in)
	case phaseRunning:
		started, err := d.handoffStarted(ctx, in)
		if err != nil {
			return fmt.Errorf("%w: inspect running handoff authority: %w",
				ErrRecoveryRetryable, err)
		}
		if !started {
			if err := in.refuseResumeRelaunch(); err != nil {
				return err
			}
			if cordoned, err := runnerClassOf(in.Spec); err == nil && cordoned {
				if err := d.authority.AuthenticateStart(ctx, in.InvocationID, in.Spec); err != nil {
					return fmt.Errorf("%w: %w", errRelaunchRefused, currentAuthorityFailure(
						fmt.Errorf("authenticate relaunch of intent %s: %w", in.InvocationID, err)))
				}
				d.dropRelaunchRefusal(in.InvocationID)
				in.HandedOver = true
			}
			if err := d.advance(&in, phaseSeeding, nil); err != nil {
				return fmt.Errorf("%w: return pre-journal refusal to seeding: %w",
					ErrRecoveryRetryable, err)
			}
			return d.resume(ctx, in)
		}
		d.dropRelaunchRefusal(in.InvocationID)
	case phaseCommitted, phaseLost:
		return nil
	}
	observer := d.recoveryObserver
	if observer == nil {
		observer = d.recoveryLauncher
	}
	if observer != nil {
		entered := false
		err := observer(ctx, in.Spec.RunID, func(launchCtx context.Context) error {
			entered = true
			return d.recoverRunning(launchCtx, in)
		})
		if !errors.Is(err, ErrTaskCancelled) {
			return err
		}
		if entered {
			return fmt.Errorf("%w: %w", ErrRecoveryRetryable, err)
		}
		if err := d.requestCancellation(ctx, in); err != nil {
			return err
		}
	}
	return d.recoverRunning(ctx, in)
}

func (d *Driver) recoverRunning(ctx context.Context, in intent) error {
	cordoned, err := runnerClassOf(in.Spec)
	if err != nil {
		return fmt.Errorf("%w: rebuild running handoff: %w", ErrRecoveryRetryable, err)
	}
	if cordoned {
		return d.recoverCordoned(ctx, in)
	}
	hs, err := d.handoffSpecWithoutBuildCache(ctx, in)
	if err != nil {
		return fmt.Errorf("%w: rebuild running handoff: %w", ErrRecoveryRetryable, err)
	}
	recovered, err := d.gate.Recover(ctx, in.RunID, hs)
	if err != nil {
		return fmt.Errorf("%w: ward recovery: %w", ErrRecoveryRetryable, err)
	}
	switch recovered.Outcome {
	case runnerio.RecoveryExported:
		out := exportOutcome{
			dir: recovered.ExportDir, manifest: recovered.Manifest,
			evidence: recovered.Evidence, evidencePresent: recovered.EvidencePresent,
			commitPlanPresent: recovered.CommitPlanPresent,
			observedBaseSHA:   recovered.Workspace.ObservedBaseSHA,
		}
		return d.recoverReleased(ctx, in, out)
	case runnerio.RecoveryLoss:
		if recovered.LossCause != "" {
			d.logger.Error("stage recovery lost the invocation",
				"invocation", string(in.InvocationID), "run", in.RunID,
				"cause", recovered.LossCause)
		}
		return d.commitLost(ctx, in.InvocationID, recovered.LossCheck)
	case runnerio.RecoveryFailed:
		result, err := d.failedWriterResult(ctx, in, recovered, hs.Size)
		if err != nil {
			return err
		}
		return d.commitRecoveredTerminal(in.InvocationID, result)
	case runnerio.RecoveryCanceled:
		return d.commitRecoveredTerminal(in.InvocationID, exec.StageResult{
			InvocationID: in.InvocationID,
			Status:       exec.StatusCanceled,
			Summary:      d.displayName + " invocation canceled by daemon request.",
		})
	}
	return fmt.Errorf("%w: gate reported recovery outcome %q",
		ErrRecoveryRetryable, recovered.Outcome)
}

func (d *Driver) recoverReleased(ctx context.Context, in intent, out exportOutcome) error {
	if err := d.advance(&in, phaseExported, releasedFrom(out)); err != nil {
		if retainErr := d.retainRecoveredIntent(in, err); retainErr != nil {
			return errors.Join(err, retainErr)
		}
		return fmt.Errorf("%w: persist recovered handoff: %w",
			ErrRecoveryRetryable, err)
	}
	if err := d.authenticateReleasedExport(ctx, in, out.dir); err != nil {
		return classifyReleasedExportAuthentication(err)
	}
	if err := d.recordCurrentImportStart(ctx, in); err != nil {
		return fmt.Errorf("%w: record recovered current-policy import authority: %w",
			ErrRecoveryRetryable, err)
	}
	if err := d.advance(&in, phaseImportPending, nil); err != nil {
		if retainErr := d.retainRecoveredIntent(in, err); retainErr != nil {
			return errors.Join(err, retainErr)
		}
		return fmt.Errorf("%w: record recovered current-policy import: %w",
			ErrRecoveryRetryable, err)
	}
	result, err := d.completeReleasedExport(ctx, in, out)
	if err != nil {
		if errors.Is(err, errExportAuthorityConflict) {
			return err
		}
		if errors.Is(err, ErrRecoveryRetryable) {
			return err
		}
		status := exec.StatusFailed
		if ctx.Err() != nil {
			status = exec.StatusCanceled
		}
		var rej *definitiveRejection
		if errors.As(err, &rej) {
			if commitErr := d.commitRejection(ctx,
				d.logger.With("invocation", string(in.InvocationID), "run", in.RunID),
				in, status, rej, result.Usage, result.ClaudeUsage); commitErr != nil {
				return fmt.Errorf("%w: commit recovery result: %w",
					ErrRecoveryRetryable, commitErr)
			}
			return nil
		}
		var cause domain.FailureCause
		var check *domain.HandoffCheckFailure
		if status == exec.StatusFailed {
			cause, check = failureCause(err)
		}
		if commitErr := d.commitResult(in.InvocationID, exec.StageResult{
			InvocationID: in.InvocationID, Status: status,
			Summary: truncateFailureSummary(err.Error()), Usage: result.Usage,
			ClaudeUsage: result.ClaudeUsage, Cause: cause, CheckFailure: check,
		}); commitErr != nil {
			return fmt.Errorf("%w: commit recovery result: %w",
				ErrRecoveryRetryable, commitErr)
		}
		return nil
	}
	if err := d.commitResult(in.InvocationID, result); err != nil {
		return fmt.Errorf("%w: commit recovered result: %w",
			ErrRecoveryRetryable, err)
	}
	return nil
}

func (d *Driver) commitRecoveredTerminal(
	id domain.InvocationID, result exec.StageResult,
) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	in, err := d.loadIntentAdmission(context.Background(), id)
	if err != nil {
		return err
	}
	if in.Phase == phaseCommitted {
		return nil
	}
	if in.Phase != phaseRunning ||
		(result.Status != exec.StatusFailed && result.Status != exec.StatusCanceled) {
		return fmt.Errorf("recovered terminal from phase %q with status %q: %w",
			in.Phase, result.Status, exec.ErrInvalidStatus)
	}
	if err := d.recordOutcome(context.Background(), in, result); err != nil {
		return err
	}
	in.Phase = phaseCommitted
	in.Result = &result
	if err := d.saveIntent(in); err != nil {
		return err
	}
	d.reportTerminalSeedCleanup(in)
	return nil
}

func fileDigest(path string) (domain.Digest, error) {
	body, err := os.ReadFile(path) //nolint:gosec // G304: gate-released export path this driver just received
	if err != nil {
		return "", fmt.Errorf("digest %s: %w", filepath.Base(path), releasedReadError(err))
	}
	sum := sha256.Sum256(body)
	return domain.Digest(contentaddr.Format(sum[:])), nil
}

const maxSummaryBytes = exec.MaxSummaryBytes

func truncateFailureSummary(s string) string {
	return exec.TruncateFailureSummary(s)
}

func (d *Driver) resume(ctx context.Context, in intent) error {
	if d.recoveryLauncher == nil {
		return d.resumePipeline(ctx, in)
	}
	err := d.recoveryLauncher(ctx, in.Spec.RunID, func(launchCtx context.Context) error {
		return d.resumePipeline(launchCtx, in)
	})
	if errors.Is(err, ErrTaskCancelled) {
		settled := &session{cancel: func() {}, done: make(chan struct{})}
		close(settled.done)
		return d.commitPreJournalCancellation(in.InvocationID, settled)
	}
	return err
}

func (d *Driver) resumePipeline(ctx context.Context, in intent) error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return fmt.Errorf("%w: %w", ErrRecoveryRetryable, ErrDriverClosed)
	}
	runCtx, cancel := context.WithCancel(d.lifetime)
	stopTaskCancellation := func() bool { return false }
	if task, ok := ctx.Value(taskCancellationKey{}).(context.Context); ok {
		stopTaskCancellation = context.AfterFunc(task, cancel)
	}
	sess := &session{cancel: cancel, done: make(chan struct{})}
	d.running[in.InvocationID] = sess
	d.mu.Unlock()
	go func() {
		defer close(sess.done)
		defer stopTaskCancellation()
		d.runPipeline(runCtx, in)
		d.mu.Lock()
		if sess.pendingIntent == nil && sess.pendingResult == nil {
			delete(d.running, in.InvocationID)
		}
		d.mu.Unlock()
	}()
	return nil
}

func (d *Driver) recoverExported(ctx context.Context, in intent) error {
	out := in.Export.outcome()
	if err := d.authenticateReleasedExport(ctx, in, out.dir); err != nil {
		return classifyReleasedExportAuthentication(err)
	}
	record, found, lookupErr := d.exports.LookupExecutionExportRecord(ctx, in.InvocationID)
	if lookupErr == nil && found {
		if err := d.commitRecordedExport(in, out, record); err != nil {
			return err
		}
		removeReleasedExport(out.dir)
		return nil
	}
	if outcome, outcomeFound, outcomeErr := d.outcomes.LookupExecutionOutcome(
		ctx, in.InvocationID,
	); outcomeErr != nil {
		return fmt.Errorf("%w: lookup execution outcome: %w", ErrRecoveryRetryable, outcomeErr)
	} else if outcomeFound {
		if err := d.adoptRecordedOutcome(ctx, in, outcome); err != nil {
			return err
		}
		removeReleasedExport(out.dir)
		return nil
	}
	if _, err := os.Stat(out.dir); err == nil {
		var result exec.StageResult
		var err error
		current, authorityErr := d.currentImportStarted(ctx, in)
		if authorityErr != nil {
			return fmt.Errorf("%w: authenticate current import start: %w",
				ErrRecoveryRetryable, authorityErr)
		}
		if current {
			result, err = d.completeReleasedExport(ctx, in, out)
		} else {
			result, err = d.completeReleasedExportFromAdmission(ctx, in, out)
		}
		if err != nil {
			var rej *definitiveRejection
			if errors.As(err, &rej) {
				if commitErr := d.commitRejection(ctx,
					d.logger.With("invocation", string(in.InvocationID), "run", in.RunID),
					in, exec.StatusFailed, rej, result.Usage, result.ClaudeUsage); commitErr != nil {
					return fmt.Errorf("%w: commit recovered rejection: %w",
						ErrRecoveryRetryable, commitErr)
				}
				return nil
			}
			if !errors.Is(err, ErrRecoveryRetryable) && isMissingReleasedContent(err) {
				if lookupErr != nil {
					return fmt.Errorf("%w: released export is missing content and its export record is unread: %w",
						ErrRecoveryRetryable, errors.Join(err, lookupErr))
				}
				if commitErr := d.commitResult(in.InvocationID, exec.StageResult{
					InvocationID: in.InvocationID, Status: exec.StatusFailed,
					Summary: truncateFailureSummary("recovery failed: " + err.Error()),
					Usage:   result.Usage, ClaudeUsage: result.ClaudeUsage,
				}); commitErr != nil {
					return fmt.Errorf("%w: commit missing-content failure: %w",
						ErrRecoveryRetryable, commitErr)
				}
				return nil
			}
			if errors.Is(err, ErrRecoveryRetryable) {
				d.recordDeferredUsage(in.InvocationID, result.Usage)
			}
			return err
		}
		if err := d.commitResult(in.InvocationID, result); err != nil {
			return fmt.Errorf("%w: commit recovered export result: %w",
				ErrRecoveryRetryable, err)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: inspect released export: %w",
			ErrRecoveryRetryable, err)
	}
	if lookupErr != nil {
		return fmt.Errorf("%w: lookup execution export: %w",
			ErrRecoveryRetryable, lookupErr)
	}
	return d.commitLost(ctx, in.InvocationID, nil)
}

func (d *Driver) adoptRecordedOutcome(
	ctx context.Context, in intent, outcome domain.ExecutionOutcome,
) error {
	switch outcome.Status {
	case domain.ExecutionOutcomeLost:
		return d.commitLost(ctx, in.InvocationID, nil)
	case domain.ExecutionOutcomeFailed, domain.ExecutionOutcomeCanceled, domain.ExecutionOutcomeBlocked:
		status := exec.StatusFailed
		switch outcome.Status {
		case domain.ExecutionOutcomeCanceled:
			status = exec.StatusCanceled
		case domain.ExecutionOutcomeBlocked:
			status = exec.StatusBlocked
		case domain.ExecutionOutcomeFailed, domain.ExecutionOutcomeLost:
		}
		if err := d.commitResult(in.InvocationID, exec.StageResult{
			InvocationID: in.InvocationID, Status: status, Summary: outcome.Summary,
			Cause: outcome.Cause, CheckFailure: outcome.CheckFailure,
		}); err != nil {
			return fmt.Errorf("%w: adopt recorded outcome: %w", ErrRecoveryRetryable, err)
		}
		return nil
	}
	return fmt.Errorf("%w: recorded outcome %q for %s has no stage status",
		errExportAuthorityConflict, outcome.Status, in.InvocationID)
}

func rejectionDetail(findings []domain.ExportRejectionFinding) string {
	var b strings.Builder
	for i, f := range findings {
		if i == maxSummaryFindings {
			fmt.Fprintf(&b, " (+%d more)", len(findings)-maxSummaryFindings)
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		loc := f.Path
		if loc == "" {
			loc = "hex:" + f.PathHex
		}
		fmt.Fprintf(&b, "%s:%s", f.Kind, loc)
	}
	return b.String()
}

func (d *Driver) LoadExecutionReplay(
	ctx context.Context, id domain.InvocationID,
) (ExecutionReplay, error) {
	in, err := d.loadIntentAdmission(ctx, id)
	if err != nil {
		return ExecutionReplay{}, err
	}
	if in.Phase != phaseCommitted || in.Result == nil ||
		in.Result.Status != exec.StatusCompleted || in.Export == nil ||
		in.Export.Replay == nil {
		return ExecutionReplay{}, fmt.Errorf("invocation %s has no completed execution replay: %w",
			id, ErrUnsupportedStart)
	}
	record, found, err := d.exports.LookupExecutionExportRecord(ctx, id)
	if err != nil {
		return ExecutionReplay{}, fmt.Errorf("load execution replay export: %w", err)
	}
	if !found || in.Result.HeadSHA != record.HeadSHA {
		return ExecutionReplay{}, fmt.Errorf("execution replay for %s disagrees with durable export: %w",
			id, domain.ErrParentKeyMismatch)
	}
	options, err := d.authority.ImportOptionsRecord(ctx, id, in.Spec, d.imports)
	if err != nil {
		return ExecutionReplay{}, fmt.Errorf("load execution replay import policy: %w", err)
	}
	options.BaseSHA = in.Spec.Base.BaseSHA
	options.CommitDate = in.CommitDate
	return ExecutionReplay{
		InvocationID: id, ObservedBaseSHA: record.ObservedBaseSHA,
		HeadSHA: record.HeadSHA, Manifest: in.Export.Manifest,
		ManifestDigest: record.ManifestDigest, Evidence: in.Export.Evidence,
		EvidenceManifestDigest: cloneDigest(record.EvidenceManifestDigest),
		CommitPlanDigest:       cloneDigest(in.Export.Replay.CommitPlanDigest),
		ImportOptions:          options,
	}, nil
}

func cloneDigest(digest *domain.Digest) *domain.Digest {
	if digest == nil {
		return nil
	}
	copyDigest := *digest
	return &copyDigest
}

func (d *Driver) commitRecordedExport(
	in intent, out exportOutcome, record domain.ExecutionExport,
) error {
	artifacts, err := validateReleasedExportRecord(d.releasedExportRoots(), in, out, record)
	if err != nil {
		return fmt.Errorf("%w: %w", errExportAuthorityConflict, err)
	}
	if err := d.commitResult(in.InvocationID, exec.StageResult{
		InvocationID: in.InvocationID, Status: exec.StatusCompleted,
		HeadSHA:   record.HeadSHA,
		Artifacts: artifacts,
		Summary: fmt.Sprintf("Recovered candidate %s over base %s.",
			record.HeadSHA, record.ObservedBaseSHA),
	}); err != nil {
		return fmt.Errorf("%w: commit recovered export record: %w",
			ErrRecoveryRetryable, err)
	}
	return nil
}
