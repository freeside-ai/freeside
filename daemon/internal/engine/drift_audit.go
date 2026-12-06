package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const driftAuditFailureVersion = "freeside.drift-audit-failure/v1"

const (
	driftAuditFailureInput = "input_unavailable"
	driftAuditFailureSite  = "site_unavailable"
	driftAuditFailureAudit = "audit_unavailable"
)

var errDriftAuditInputUnavailable = errors.New("drift audit input unavailable")

type driftAuditFailure struct {
	Version string       `json:"version"`
	RunID   domain.RunID `json:"run_id"`
	Round   int          `json:"round"`
	HeadSHA string       `json:"head_sha"`
	Reason  string       `json:"reason"`
}

func driftAuditFailureArtifactID(runID domain.RunID, round int) domain.ArtifactID {
	return domain.ArtifactID(fmt.Sprintf("drift-audit-failure-%d-%s", round, runID))
}

type driftSimplification struct {
	auditDigest domain.Digest
	reversals   []remediationReversal
	superseded  []domain.ReviewDispositionRecord
	authority   domain.DispositionSupersessionAuthority
}

func (w *productionPublicationWorkflow) reconcileDriftAudit(
	ctx context.Context,
	task productionPublicationTask,
	record domain.ReviewRecord,
	artifact domain.FindingAdjudication,
	routes map[domain.FindingID]domain.AdjudicationRoute,
	diminishing reviewDiminishingRoute,
	baseRoot, candidateRoot string,
) (*driftSimplification, bool, error) {
	if task.reevaluation != nil || record.Outcome != domain.ReviewFindings {
		return nil, false, nil
	}
	routedFix := len(dispatchableRemediationFindingIDs(artifact, routes)) > 0
	if diminishing.item != nil {
		simplification, err := w.decidedDriftSimplification(
			ctx, task, record, diminishing, routedFix, baseRoot, candidateRoot)
		return simplification, false, err
	}
	convergence, err := w.reviewConvergenceState(ctx, record)
	if err != nil {
		return nil, false, err
	}
	after := convergence.Policy.DriftAuditAfter
	if after == 0 || record.Round < after {
		return nil, false, nil
	}
	audit, err := w.driftAuditForRound(ctx, task, record, candidateRoot)
	if err != nil || audit == nil {
		return nil, false, err
	}
	facts := domain.DriftAuditFacts{
		AuditDigest: audit.Digest, Verdict: audit.Verdict, Confidence: audit.Confidence,
		Explanation: audit.Explanation,
		Reversals:   append([]domain.DriftReversal{}, audit.Reversals...),
	}
	switch audit.Verdict {
	case domain.DriftVerdictConverged:
		return nil, false, nil
	case domain.DriftVerdictStuck:
	case domain.DriftVerdictOverHardened:
		gate, simplification, err := w.driftSimplificationForRound(
			ctx, task, record, baseRoot, candidateRoot)
		if err != nil {
			return nil, false, err
		}
		actionable := simplification != nil && routedFix
		if actionable && gate.Auto {
			simplification.authority = domain.DispositionSupersessionAuthority{
				Kind: domain.DispositionSupersessionAutoRoute,
			}
			return simplification, false, nil
		}
		facts.SimplificationOnContinue = actionable && gate.RoundRemains
	}
	if err := w.parkReviewDiminishing(ctx, task, record, artifact, convergence,
		domain.ReviewDiminishingFacts{
			Cause: domain.ReviewDiminishingDriftAudit, DriftAudit: &facts,
		}); err != nil {
		return nil, false, err
	}
	return nil, true, nil
}

func (w *productionPublicationWorkflow) decidedDriftSimplification(
	ctx context.Context,
	task productionPublicationTask,
	record domain.ReviewRecord,
	diminishing reviewDiminishingRoute,
	routedFix bool,
	baseRoot, candidateRoot string,
) (*driftSimplification, error) {
	facts := diminishing.item.ReviewDiminishing
	if diminishing.cause != domain.ReviewDiminishingDriftAudit ||
		diminishing.action != domain.ActionContinueUnderPolicy || diminishing.command == nil ||
		facts == nil || facts.DriftAudit == nil || !facts.DriftAudit.SimplificationOnContinue ||
		!routedFix {
		return nil, nil
	}
	gate, simplification, err := w.driftSimplificationForRound(
		ctx, task, record, baseRoot, candidateRoot)
	if err != nil {
		return nil, err
	}
	if simplification == nil || !gate.RoundRemains ||
		gate.Audit.Digest != facts.DriftAudit.AuditDigest {
		return nil, nil
	}
	simplification.authority = domain.DispositionSupersessionAuthority{
		Kind: domain.DispositionSupersessionHumanCommand,
		Command: &domain.DispositionSupersessionCommand{
			ItemID:      diminishing.item.ID,
			ItemVersion: diminishing.command.ItemVersion,
			CommandID:   diminishing.command.CommandID,
		},
	}
	return simplification, nil
}

func (w *productionPublicationWorkflow) driftSimplificationForRound(
	ctx context.Context,
	task productionPublicationTask,
	record domain.ReviewRecord,
	baseRoot, candidateRoot string,
) (store.DriftRouteGate, *driftSimplification, error) {
	var (
		gate     store.DriftRouteGate
		findings []domain.Finding
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		gate, err = tx.DriftAuditRouteGate(ctx, task.RunID, record.Round)
		if err != nil || !gate.ListValid {
			return err
		}
		findings = make([]domain.Finding, len(gate.Audit.Reversals))
		for index, reversal := range gate.Audit.Reversals {
			findings[index], err = tx.GetFinding(ctx, reversal.FindingID)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return store.DriftRouteGate{}, nil, err
	}
	if !gate.ListValid {
		return gate, nil, nil
	}
	reversals := make([]remediationReversal, len(findings))
	for index, finding := range findings {
		surface, err := domain.DeriveRemediationSurface(finding.Location,
			func(path string) (bool, bool, error) {
				inBase, baseErr := pathExists(baseRoot, path)
				if baseErr != nil {
					return false, false, baseErr
				}
				inCandidate, candidateErr := pathExists(candidateRoot, path)
				return inBase, inCandidate, candidateErr
			})
		if err != nil {
			return store.DriftRouteGate{}, nil, err
		}
		if surface == nil {
			return gate, nil, nil
		}
		reversals[index] = remediationReversalFor(gate.Audit.Reversals[index], finding)
	}
	return gate, &driftSimplification{
		auditDigest: gate.Audit.Digest, reversals: reversals,
		superseded: gate.Superseded,
	}, nil
}

func (w *productionPublicationWorkflow) driftAuditForRound(
	ctx context.Context,
	task productionPublicationTask,
	record domain.ReviewRecord,
	candidateRoot string,
) (*domain.DriftAudit, error) {
	var (
		stored *domain.DriftAudit
		failed bool
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		audit, err := tx.GetDriftAuditForRound(ctx, task.RunID, record.Round)
		if err == nil {
			stored = &audit
			return nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		_, err = tx.GetArtifact(ctx, driftAuditFailureArtifactID(task.RunID, record.Round))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		failed = err == nil
		return err
	}); err != nil {
		return nil, err
	}
	if stored != nil || failed {
		return stored, nil
	}
	if w.inference == nil || !w.inference.SupportsSite(inference.DriftAuditorSiteID) {
		return nil, w.recordDriftAuditFailure(ctx, task, record, driftAuditFailureSite)
	}
	project, input, err := w.driftAuditorInput(ctx, task, record, candidateRoot)
	if errors.Is(err, errDriftAuditInputUnavailable) {
		return nil, w.recordDriftAuditFailure(ctx, task, record, driftAuditFailureInput)
	}
	if err != nil {
		return nil, err
	}
	if err := w.claimProviderDispatch(ctx, task.RunID); err != nil {
		return nil, err
	}
	audit, err := w.inference.AuditDrift(ctx, project, string(task.RunID), input)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, w.recordDriftAuditFailure(ctx, task, record, driftAuditFailureAudit)
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDriftAudit(ctx, audit)
	}); err != nil {
		return nil, err
	}
	return &audit, nil
}

func (w *productionPublicationWorkflow) recordDriftAuditFailure(
	ctx context.Context,
	task productionPublicationTask,
	record domain.ReviewRecord,
	reason string,
) error {
	body, err := json.Marshal(driftAuditFailure{
		Version: driftAuditFailureVersion, RunID: task.RunID, Round: record.Round,
		HeadSHA: record.HeadSHA, Reason: reason,
	})
	if err != nil {
		return err
	}
	digest := domain.Digest(contentaddr.Sum(body))
	if _, err := w.artifacts.Put(digest, bytes.NewReader(body)); err != nil {
		return fmt.Errorf("store drift audit failure: %w", err)
	}
	artifactID := driftAuditFailureArtifactID(task.RunID, record.Round)
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: artifactID, Type: domain.ArtifactKindEvidence, Digest: digest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerDaemon, ProducerInvocationID: record.InvocationID,
			HeadBinding: domain.HeadBound, SourceHeadSHA: record.HeadSHA,
			SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: int64(len(body)),
			CreatedAt: w.now().UTC(), Source: domain.EvidenceSourceRun,
			Availability: domain.EvidenceAvailable,
		},
	}, w.operatorRecipes)
	if err != nil {
		return err
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.GetArtifact(ctx, artifactID)
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		return tx.PutArtifact(ctx, artifact)
	})
}

func driftAuditEntries(
	adjudications []domain.FindingAdjudication, external []domain.Finding,
) []domain.FindingAdjudicationEntry {
	var entries []domain.FindingAdjudicationEntry
	for index, adjudication := range adjudications {
		if index+1 < len(adjudications) && adjudications[index+1].Round == adjudication.Round {
			continue
		}
		for _, entry := range adjudication.Entries {
			if slices.ContainsFunc(external, func(finding domain.Finding) bool {
				return finding.ID == entry.FindingID
			}) {
				continue
			}
			entries = append(entries, entry)
		}
	}
	return entries
}

func (w *productionPublicationWorkflow) driftAuditorInput(
	ctx context.Context,
	task productionPublicationTask,
	record domain.ReviewRecord,
	candidateRoot string,
) (string, inference.DriftAuditorInput, error) {
	var (
		run           domain.Run
		policy        domain.ResolvedPolicy
		dispositions  []domain.ReviewDispositionRecord
		adjudications []domain.FindingAdjudication
		external      []domain.Finding
		records       []domain.ReviewRecord
		diffMetrics   *domain.ReviewRoundDiffMetrics
		roundOneInput *domain.Artifact
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if run, err = tx.GetRun(ctx, task.RunID); err != nil {
			return err
		}
		if policy, err = tx.GetResolvedPolicy(ctx, task.RunID); err != nil {
			return err
		}
		if dispositions, err = tx.ListFindingDispositions(ctx, task.RunID); err != nil {
			return err
		}
		if adjudications, err = tx.ListFindingAdjudications(ctx, task.RunID); err != nil {
			return err
		}
		if external, err = tx.ListExternalFindings(ctx, task.RunID); err != nil {
			return err
		}
		if records, err = tx.ListReviewRecords(ctx, task.RunID); err != nil {
			return err
		}
		input, err := tx.GetArtifact(ctx, remediationInputArtifactID(task.RunID, 1))
		if err == nil {
			roundOneInput = &input
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		metrics, err := tx.GetReviewRoundDiffMetrics(ctx, task.RunID, record.Round)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		diffMetrics = &metrics
		return nil
	}); err != nil {
		return "", inference.DriftAuditorInput{}, fmt.Errorf("load drift-auditor bindings: %w", err)
	}
	unavailable := func(what string, err error) (string, inference.DriftAuditorInput, error) {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", inference.DriftAuditorInput{}, ctxErr
		}
		return "", inference.DriftAuditorInput{}, fmt.Errorf(
			"%w: %s: %w", errDriftAuditInputUnavailable, what, err)
	}
	specification, err := loadArtifactBlob(w.artifacts, run.SpecDigest)
	if err != nil {
		return unavailable("approved specification", err)
	}
	instructions, err := loadArtifactBlob(w.artifacts, record.InstructionDigest)
	if err != nil {
		return unavailable("instruction snapshot", err)
	}
	currentDiff, err := remediationCandidatePatch(
		ctx, w.workDir, candidateRoot, record.BaseSHA, record.HeadSHA)
	if err != nil {
		return unavailable("current diff", err)
	}
	roundOneDiff, err := w.driftRoundOneDiff(records, record, roundOneInput, currentDiff)
	if err != nil {
		return unavailable("round-1 diff", err)
	}
	entries := driftAuditEntries(adjudications, external)
	return string(run.ProjectID), inference.DriftAuditorInput{
		RunID: task.RunID, Round: record.Round,
		BaseSHA: record.BaseSHA, HeadSHA: record.HeadSHA,
		ApprovedSpecDigest: run.SpecDigest, ApprovedSpecification: string(specification),
		InstructionSnapshotDigest: record.InstructionDigest,
		InstructionSnapshot:       string(instructions),
		ResolvedPolicyDigest:      policy.Digest,
		DeclaredPaths:             domain.CanonicalDeclaredPaths(policy),
		RoundOneDiff:              string(roundOneDiff), CurrentDiff: string(currentDiff),
		Dispositions: dispositions, AdjudicationEntries: entries,
		DiffMetrics: diffMetrics,
	}, nil
}

func (w *productionPublicationWorkflow) driftRoundOneDiff(
	records []domain.ReviewRecord,
	record domain.ReviewRecord,
	roundOneInput *domain.Artifact,
	currentDiff []byte,
) ([]byte, error) {
	var roundOne *domain.ReviewRecord
	for index := range records {
		if records[index].Round == 1 {
			roundOne = &records[index]
			break
		}
	}
	if roundOne == nil || roundOne.BaseSHA != record.BaseSHA {
		return nil, fmt.Errorf("round-1 review record on base %q: %w", record.BaseSHA, store.ErrNotFound)
	}
	if roundOne.HeadSHA == record.HeadSHA {
		return currentDiff, nil
	}
	if roundOneInput == nil {
		return nil, fmt.Errorf("round-1 head %q has no remediation input: %w",
			roundOne.HeadSHA, store.ErrNotFound)
	}
	input, _, err := loadRemediationInput(w.artifacts, roundOneInput.Digest)
	if err != nil {
		return nil, err
	}
	if input.RunID != record.RunID || input.Round != 1 ||
		input.BaseSHA != roundOne.BaseSHA || input.HeadSHA != roundOne.HeadSHA {
		return nil, fmt.Errorf("round-1 remediation input names %q..%q: %w",
			input.BaseSHA, input.HeadSHA, domain.ErrParentKeyMismatch)
	}
	return input.CandidatePatchBase64, nil
}
