package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const externalReviewItemFindingLimit = 5

func (t productionPublicationTask) answersExternalReview() bool {
	return t.reentersInPlace() && t.Successor.AnswersExternalFindings()
}

func (t productionPublicationTask) externalReviewFirstRound(record domain.ReviewRecord) bool {
	return t.answersExternalReview() && record.Round == t.Successor.ReviewRound
}

func remediatesExternalFindings(successor domain.PublicationSuccessor, round int) bool {
	return successor.AnswersExternalFindings() && successor.Reentry != nil && round == successor.ReviewRound
}

type externalCycleFindings struct {
	open     []domain.Finding
	answered []domain.Finding
}

func loadExternalCycleFindings(
	ctx context.Context, tx *store.ReadTx, task productionPublicationTask,
) (externalCycleFindings, error) {
	admitted, err := tx.ExternalReviewCycleFindings(ctx, task.RunID, task.PublicationID)
	if err != nil {
		return externalCycleFindings{}, err
	}
	dispositions, err := tx.ListExternalFindingDispositions(ctx, task.RunID)
	if err != nil {
		return externalCycleFindings{}, err
	}
	var findings externalCycleFindings
	for _, finding := range admitted {
		if slices.ContainsFunc(dispositions, func(disposition domain.ExternalFindingDisposition) bool {
			return disposition.FindingID == finding.ID && disposition.Round < task.Successor.ReviewRound
		}) {
			findings.answered = append(findings.answered, finding)
			continue
		}
		findings.open = append(findings.open, finding)
	}
	return findings, nil
}

func (w *productionPublicationWorkflow) openExternalFindings(
	ctx context.Context, task productionPublicationTask, record domain.ReviewRecord,
) ([]domain.Finding, error) {
	if !task.externalReviewFirstRound(record) {
		return nil, nil
	}
	var (
		findings externalCycleFindings
		judged   *domain.FindingAdjudication
		disputed *domain.ReviewDisputeBinding
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if findings, err = loadExternalCycleFindings(ctx, tx, task); err != nil {
			return err
		}
		artifact, err := tx.GetFindingAdjudicationForRound(ctx, task.RunID, record.Round)
		if errors.Is(err, store.ErrNotFound) {
			item, itemErr := tx.GetAttentionItem(ctx, productionReviewItemID(task.RunID, record.Round))
			if errors.Is(itemErr, store.ErrNotFound) {
				return nil
			}
			disputed = item.ReviewDispute
			return itemErr
		}
		judged = &artifact
		return err
	}); err != nil {
		return nil, err
	}
	if judged == nil {
		if disputed != nil {
			return slices.DeleteFunc(findings.open, func(finding domain.Finding) bool {
				return !slices.Contains(disputed.FindingIDs, finding.ID)
			}), nil
		}
		return findings.open, nil
	}
	return slices.DeleteFunc(findings.open, func(finding domain.Finding) bool {
		return !slices.ContainsFunc(judged.Entries, func(entry domain.FindingAdjudicationEntry) bool {
			return entry.FindingID == finding.ID
		})
	}), nil
}

func (w *productionPublicationWorkflow) awaitExternalReviewDecision(
	ctx context.Context, task productionPublicationTask, record domain.ReviewRecord, reason string,
) (productionReviewGateState, error) {
	reason, err := w.withExternalReviewFindings(ctx, task, reason)
	if err != nil {
		return productionReviewPending, err
	}
	reason += " Choose a route for each finding: fix it in this pull request, decline it with a reply, or defer it with a reply and no follow-up issue. Fix is available only inside this run's declared paths. Declining every finding restores readiness for the unchanged head after the cycle completes."
	if err := w.putReviewAttentionWithActionsAndID(ctx, task, record, reason,
		domain.AttentionReviewDispute, productionReviewItemID(task.RunID, record.Round),
		[]domain.Action{domain.ActionAdjudicateFindings, domain.ActionDiscuss, domain.ActionStop}, nil); err != nil {
		return productionReviewPending, err
	}
	return productionReviewPending, nil
}

type externalRoundCard struct {
	answered []domain.Finding
}

func loadExternalRoundCard(
	ctx context.Context, tx *store.ReadTx, task productionPublicationTask, record domain.ReviewRecord,
) (*externalRoundCard, error) {
	if !task.externalReviewFirstRound(record) {
		return nil, nil
	}
	findings, err := loadExternalCycleFindings(ctx, tx, task)
	if err != nil {
		return nil, err
	}
	return &externalRoundCard{answered: findings.answered}, nil
}

func (t productionPublicationTask) externalReviewMayAdjudicate(
	record domain.ReviewRecord, reentry *reentryCycle,
) bool {
	return t.externalReviewFirstRound(record) && reentry != nil &&
		(t.Successor.HandsBack() || reentry.admittedBaseSHA == t.Successor.Reentry.BaseSHA)
}

func (w *productionPublicationWorkflow) adjudicatesExternalReview(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
	record domain.ReviewRecord,
) (bool, error) {
	if !task.externalReviewMayAdjudicate(record, binding.reentry) {
		return false, nil
	}
	open, err := w.openExternalFindings(ctx, task, record)
	return len(open) > 0, err
}

func externalReviewExhaustionItemID(runID domain.RunID, round int) domain.ItemID {
	return domain.ItemID(fmt.Sprintf("production-external-review-exhaustion-%s-%d", runID, round))
}

func externalReviewVerdict(record domain.ReviewRecord) string {
	if record.Outcome == domain.ReviewFindings {
		return "Freeside reviewed the published pull request again and found blocking findings of its own."
	}
	return "Freeside reviewed the published pull request again and found nothing blocking."
}

func externalReviewFindingList(findings []domain.Finding) string {
	shown := findings
	if len(shown) > externalReviewItemFindingLimit {
		shown = shown[:externalReviewItemFindingLimit]
	}
	lines := make([]string, len(shown))
	for i, finding := range shown {
		lines[i] = fmt.Sprintf("%s on %s: %s",
			finding.External.ReviewerLogin, finding.External.ThreadID, reentryQuoted(finding.Message))
	}
	listing := strings.Join(lines, "; ")
	if more := len(findings) - len(shown); more > 0 {
		listing += fmt.Sprintf("; and %d more", more)
	}
	return listing
}

func externalReviewAnsweredNote(answered []domain.Finding) string {
	if len(answered) == 0 {
		return ""
	}
	return fmt.Sprintf(" Already answered in an earlier cycle and not judged again: %s.",
		externalReviewFindingList(answered))
}

func externalReviewFindingsNote(head string, findings externalCycleFindings) string {
	return fmt.Sprintf(
		"An external reviewer's findings on %s started this cycle, and a person must decide what to do with them. External findings: %s.",
		head, externalReviewFindingList(findings.open)) + externalReviewAnsweredNote(findings.answered)
}

func (w *productionPublicationWorkflow) withExternalReviewFindings(
	ctx context.Context, task productionPublicationTask, reason string,
) (string, error) {
	if !task.answersExternalReview() {
		return reason, nil
	}
	var findings externalCycleFindings
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		findings, err = loadExternalCycleFindings(ctx, tx, task)
		return err
	}); err != nil {
		return "", err
	}
	return reason + " " + externalReviewFindingsNote(task.HeadSHA, findings), nil
}

func (w *productionPublicationWorkflow) escalateExternalReviewFindings(
	ctx context.Context, task productionPublicationTask, record domain.ReviewRecord,
) (productionReviewGateState, error) {
	if err := w.removeReviewWorkspace(record.InvocationID); err != nil {
		return productionReviewPending, err
	}
	if err := w.putReviewAttentionWithID(
		ctx, task, record, externalReviewVerdict(record), domain.AttentionReviewDispute,
		productionReviewItemID(task.RunID, record.Round),
	); err != nil {
		return productionReviewPending, err
	}
	return productionReviewEscalated, nil
}

func externalReviewHandoffItemID(runID domain.RunID, round int) domain.ItemID {
	return domain.ItemID(fmt.Sprintf("production-external-review-handoff-%s-%d", runID, round))
}

func externalReviewRoutesHandoff(
	artifact domain.FindingAdjudication, routes map[domain.FindingID]domain.AdjudicationRoute,
) string {
	for _, entry := range artifact.Entries {
		switch routes[entry.FindingID] {
		case domain.RouteDecline, domain.RouteDefer, domain.RouteRemediate:
		default:
			return "Adjudication left a finding that is neither declined, deferred, nor fixed in this pull request. An external review cycle records no other outcome, so a person must take the finding from here."
		}
	}
	return ""
}

func (w *productionPublicationWorkflow) externalReviewRoundEndsOnPerson(
	ctx context.Context, record domain.ReviewRecord, artifact domain.FindingAdjudication,
	routes map[domain.FindingID]domain.AdjudicationRoute,
) (string, error) {
	if reason := externalReviewRoutesHandoff(artifact, routes); reason != "" {
		return reason, nil
	}
	convergence, err := w.reviewConvergenceState(ctx, record)
	if err != nil {
		return "", err
	}
	if _, stop, err := store.EvaluateReviewConvergence(convergence, record); err != nil || !stop {
		return "", err
	}
	return "The review policy stops this run at this round, so a person must decide what to do with the findings.", nil
}

func (w *productionPublicationWorkflow) escalateExternalReviewHandoff(
	ctx context.Context, task productionPublicationTask, record domain.ReviewRecord, reason string,
) (productionReviewGateState, error) {
	if err := w.putReviewAttentionWithID(
		ctx, task, record, reason, domain.AttentionReviewDispute,
		externalReviewHandoffItemID(task.RunID, record.Round),
	); err != nil {
		return productionReviewPending, err
	}
	return productionReviewEscalated, nil
}
