package signet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ReviewSource struct {
	Kind   domain.ReviewSourceKind `json:"kind"`
	Status *string                 `json:"status"`
}

type RunReviewFacts struct {
	Rounds []RunReviewRound `json:"rounds"`
}

type ReviewRoundDispositions struct {
	Fixed    int `json:"fixed"`
	Declined int `json:"declined"`
	Deferred int `json:"deferred"`
	Open     int `json:"open"`
}

type ReviewRoundFailure struct {
	Class  domain.ReviewFailureClass `json:"class"`
	Reason string                    `json:"reason"`
}

type ReviewRoundEvidence struct {
	CompletionEvidence *domain.Digest                    `json:"completion_evidence"`
	Availability       domain.ReviewEvidenceAvailability `json:"availability"`
}

type ReviewRoundSubject struct {
	Kind            domain.ReviewSubjectKind `json:"kind"`
	InvocationID    domain.InvocationID      `json:"invocation_id"`
	RemediatesRound *int                     `json:"remediates_round"`
}

type ReviewRoundRemediation struct {
	InvocationID domain.InvocationID `json:"invocation_id"`
	FindingIDs   []domain.FindingID  `json:"finding_ids"`
	DecidedAt    *time.Time          `json:"decided_at"`
}

type RunReviewRound struct {
	Round              int                        `json:"round"`
	InvocationID       domain.InvocationID        `json:"invocation_id"`
	State              domain.ReviewProgressState `json:"state"`
	Source             ReviewSource               `json:"source"`
	BaseSHA            string                     `json:"base_sha"`
	HeadSHA            string                     `json:"head_sha"`
	RequestedAt        *time.Time                 `json:"requested_at"`
	CompletedAt        *time.Time                 `json:"completed_at"`
	Provider           *string                    `json:"provider"`
	ModelConfiguration *string                    `json:"model_configuration"`
	Outcome            *domain.ReviewOutcome      `json:"outcome"`
	FindingsCount      *int                       `json:"findings_count"`
	Dispositions       *ReviewRoundDispositions   `json:"dispositions"`
	Failure            *ReviewRoundFailure        `json:"failure"`
	RetryPending       bool                       `json:"retry_pending"`
	Evidence           ReviewRoundEvidence        `json:"evidence"`
	Subject            *ReviewRoundSubject        `json:"subject"`
	Remediation        *ReviewRoundRemediation    `json:"remediation"`
}

func reviewSource() ReviewSource { return ReviewSource{Kind: domain.ReviewSourceFreesideInvoked} }

type preloadedReviewInputs struct {
	requests     []domain.ReviewRequestRecord
	records      []domain.ReviewRecord
	failures     []domain.ReviewFailure
	dispositions []domain.ReviewDispositionRecord
}

func runReviewFacts(ctx context.Context, tx *store.ReadTx, runID domain.RunID, observations []domain.InvocationObservation) (*RunReviewFacts, error) {
	requests, err := tx.ListReviewRequests(ctx, runID)
	if err != nil {
		return nil, err
	}
	records, err := tx.ListReviewRecords(ctx, runID)
	if err != nil {
		return nil, err
	}
	failures, err := tx.ListReviewFailures(ctx, runID)
	if err != nil {
		return nil, err
	}
	dispositions, err := tx.ListFindingDispositions(ctx, runID)
	if err != nil {
		return nil, err
	}
	return runReviewFactsFromInputs(ctx, tx, runID, observations, preloadedReviewInputs{
		requests:     requests,
		records:      records,
		failures:     failures,
		dispositions: dispositions,
	})
}

func runReviewFactsFromInputs(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID,
	observations []domain.InvocationObservation, inputs preloadedReviewInputs,
) (*RunReviewFacts, error) {
	requests := inputs.requests
	records := inputs.records
	failures := inputs.failures
	dispositions := inputs.dispositions
	retry, retryErr := tx.GetReviewRetry(ctx, runID)
	if retryErr != nil && !errors.Is(retryErr, store.ErrNotFound) {
		return nil, retryErr
	}
	rounds := make(map[int]*RunReviewRound)
	bind := func(id domain.InvocationID, boundRun domain.RunID, round int, base, head string) (*RunReviewRound, error) {
		if boundRun != runID {
			return nil, domain.ErrParentKeyMismatch
		}
		if existing, ok := rounds[round]; ok {
			if existing.InvocationID != id || existing.BaseSHA != base || existing.HeadSHA != head {
				return nil, domain.ErrParentKeyMismatch
			}
			return existing, nil
		}
		r := &RunReviewRound{
			Round: round, InvocationID: id, State: domain.ReviewPending,
			Source: reviewSource(), BaseSHA: base, HeadSHA: head,
			Evidence: ReviewRoundEvidence{Availability: domain.ReviewEvidenceUnavailable},
		}
		rounds[round] = r
		return r, nil
	}
	for _, request := range requests {
		if record, err := tx.GetReviewRecord(ctx, request.InvocationID); err == nil {
			if record.RunID != request.RunID || record.Round != request.Round || record.BaseSHA != request.BaseSHA || record.HeadSHA != request.HeadSHA {
				return nil, domain.ErrParentKeyMismatch
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if failure, err := tx.GetReviewFailure(ctx, request.InvocationID); err == nil {
			if failure.RunID != request.RunID || failure.Round != request.Round || failure.BaseSHA != request.BaseSHA || failure.HeadSHA != request.HeadSHA {
				return nil, domain.ErrParentKeyMismatch
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		r, err := bind(request.InvocationID, request.RunID, request.Round, request.BaseSHA, request.HeadSHA)
		if err != nil {
			return nil, err
		}
		r.RequestedAt = &request.RequestedAt
		if admission, err := tx.GetReviewAdmission(ctx, request.InvocationID); err == nil {
			if admission.RunID != runID || admission.Role != domain.RoleReviewer {
				return nil, domain.ErrParentKeyMismatch
			}
			r.Provider, r.ModelConfiguration = new(admission.ProviderLabel()), new(admission.ModelConfiguration())
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		for _, observation := range observations {
			if observation.InvocationID != request.InvocationID {
				continue
			}
			if observation.RunID != runID {
				return nil, domain.ErrParentKeyMismatch
			}
			if observation.Status == domain.ObservedStatusRunning || observation.Status == domain.ObservedStatusPending {
				r.State = domain.ReviewRunning
			}
		}
	}
	for _, record := range records {
		r, err := bind(record.InvocationID, record.RunID, record.Round, record.BaseSHA, record.HeadSHA)
		if err != nil {
			return nil, err
		}
		r.State, r.CompletedAt = domain.ReviewCompleted, &record.CompletedAt
		r.Provider, r.ModelConfiguration = new(record.Provider()), new(record.ModelConfiguration())
		r.Outcome, r.FindingsCount = &record.Outcome, new(len(record.FindingIDs))
		r.Evidence.CompletionEvidence = &record.CompletionEvidence
		r.Dispositions = &ReviewRoundDispositions{Open: len(record.FindingIDs)}
		for _, disposition := range dispositions {
			if disposition.Round != record.Round {
				continue
			}
			if disposition.RunID != runID || !slices.Contains(record.FindingIDs, disposition.FindingID) {
				return nil, domain.ErrParentKeyMismatch
			}
			switch disposition.Disposition {
			case domain.ReviewDispositionFixed:
				r.Dispositions.Fixed++
			case domain.ReviewDispositionDeclined:
				r.Dispositions.Declined++
			case domain.ReviewDispositionDeferred:
				r.Dispositions.Deferred++
			}
			r.Dispositions.Open--
		}
	}
	for _, failure := range failures {
		r, err := bind(failure.InvocationID, failure.RunID, failure.Round, failure.BaseSHA, failure.HeadSHA)
		if err != nil {
			return nil, err
		}
		if r.State == domain.ReviewCompleted {
			return nil, fmt.Errorf("review round has two terminal facts: %w", domain.ErrParentKeyMismatch)
		}
		r.State, r.CompletedAt = domain.ReviewFailed, &failure.ObservedAt
		r.Failure = &ReviewRoundFailure{Class: failure.Class, Reason: reviewjournal.ServableText(failure.Reason)}
	}
	if retryErr == nil {
		r, err := bind(retry.InvocationID, retry.RunID, retry.Round, retry.BaseSHA, retry.HeadSHA)
		if err != nil {
			return nil, err
		}
		if r.State == domain.ReviewCompleted || r.State == domain.ReviewFailed {
			return nil, domain.ErrParentKeyMismatch
		}
		r.RetryPending = true
	}
	if len(rounds) == 0 {
		return nil, nil
	}
	producers, err := reviewedHeadProducers(ctx, tx, runID)
	if err != nil {
		return nil, err
	}
	facts := &RunReviewFacts{Rounds: make([]RunReviewRound, 0, len(rounds))}
	for _, r := range rounds {
		if candidates := producers[r.HeadSHA]; len(candidates) == 1 {
			if r.Subject, err = reviewRoundSubject(ctx, tx, runID, candidates[0]); err != nil {
				return nil, err
			}
		}
		if r.Remediation, err = reviewRoundRemediation(ctx, tx, runID, *r); err != nil {
			return nil, err
		}
		evidence, err := retainedReviewEvidence(ctx, tx, runID, *r)
		if err != nil {
			r.Evidence.Availability = domain.ReviewEvidenceUnknown
		} else {
			r.Evidence.Availability = evidence.Availability
		}
		facts.Rounds = append(facts.Rounds, *r)
	}
	slices.SortFunc(facts.Rounds, func(a, b RunReviewRound) int { return a.Round - b.Round })
	return facts, nil
}

func reviewedHeadProducers(ctx context.Context, tx *store.ReadTx, runID domain.RunID) (map[string][]domain.Attempt, error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	producers := make(map[string][]domain.Attempt)
	for _, stage := range run.Stages {
		for _, attempt := range stage.Attempts {
			export, err := tx.GetExecutionExportRecord(ctx, attempt.InvocationID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			producers[export.HeadSHA] = append(producers[export.HeadSHA], attempt)
		}
	}
	return producers, nil
}

func reviewRoundSubject(ctx context.Context, tx *store.ReadTx, runID domain.RunID, producer domain.Attempt) (*ReviewRoundSubject, error) {
	entry, err := tx.GetOutbox(ctx, string(producer.InvocationID))
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := domain.AuthenticateInvocationDispatchIntent(domain.InvocationDispatchIntent{
		Kind: entry.Kind, IdempotencyKey: entry.IdempotencyKey, Payload: entry.Payload,
	}, producer.InvocationID, runID, producer.StageID); err != nil {
		return nil, err
	}
	subject := &ReviewRoundSubject{InvocationID: producer.InvocationID}
	switch domain.InvocationIntentKind(entry.Kind) {
	case domain.ProductionInvocationRequestedKind:
		subject.Kind = domain.ReviewSubjectImplementation
		return subject, nil
	case domain.RemediationInvocationRequestedKind:
		intent, err := domain.DecodeRemediationInvocationIntent(entry.Payload)
		if err != nil {
			return nil, err
		}
		if _, err := authenticateRemediationLineage(ctx, tx, runID, intent); err != nil {
			return nil, err
		}
		subject.Kind, subject.RemediatesRound = domain.ReviewSubjectRemediation, &intent.Round
		return subject, nil
	case domain.OperatorFeedbackInvocationRequestedKind:
		subject.Kind = domain.ReviewSubjectOperatorFeedback
		return subject, nil
	case domain.AgentInvocationRequestedKind, domain.SpecificationInvocationRequestedKind,
		domain.SpecificationDiscussionRequestedKind:
		return nil, nil
	}
	return nil, nil
}

func reviewRoundRemediation(ctx context.Context, tx *store.ReadTx, runID domain.RunID, r RunReviewRound) (*ReviewRoundRemediation, error) {
	id := domain.RemediationInvocationID(runID, r.Round)
	entry, err := tx.GetOutbox(ctx, string(id))
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if domain.InvocationIntentKind(entry.Kind) != domain.RemediationInvocationRequestedKind {
		return nil, fmt.Errorf("remediation intent %q has kind %q: %w", id, entry.Kind, domain.ErrParentKeyMismatch)
	}
	if err := domain.AuthenticateInvocationDispatchIntent(domain.InvocationDispatchIntent{
		Kind: entry.Kind, IdempotencyKey: entry.IdempotencyKey, Payload: entry.Payload,
	}, id, runID, domain.RemediationStageID(runID, r.Round)); err != nil {
		return nil, err
	}
	intent, err := domain.DecodeRemediationInvocationIntent(entry.Payload)
	if err != nil {
		return nil, err
	}
	if intent.ReviewInvocationID != r.InvocationID || intent.HeadSHA != r.HeadSHA {
		return nil, nil
	}
	if intent.BaseSHA != r.BaseSHA {
		successor, err := remediationSuccessor(ctx, tx, runID, intent)
		if err != nil {
			return nil, err
		}
		if successor == nil || !successor.AdmitsHandoffConflictRemediation(intent) {
			return nil, nil
		}
	}
	adjudication, err := authenticateRemediationLineage(ctx, tx, runID, intent)
	if err != nil {
		return nil, err
	}
	var decidedAt *time.Time
	if adjudication != nil {
		if decidedAt, err = findingAdjudicationDecidedAt(ctx, tx, *adjudication); err != nil {
			return nil, err
		}
	}
	return &ReviewRoundRemediation{InvocationID: id, FindingIDs: slices.Clone(intent.FindingIDs), DecidedAt: decidedAt}, nil
}

func authenticateRemediationLineage(ctx context.Context, tx *store.ReadTx, runID domain.RunID, intent domain.RemediationInvocationIntent) (*domain.FindingAdjudication, error) {
	mismatch := fmt.Errorf("remediation intent %q lineage: %w", intent.InvocationID, domain.ErrParentKeyMismatch)
	review, err := tx.GetReviewRecord(ctx, intent.ReviewInvocationID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, mismatch
	}
	if err != nil {
		return nil, err
	}
	if review.RunID != runID || review.Round != intent.Round || review.HeadSHA != intent.HeadSHA {
		return nil, mismatch
	}
	if len(intent.FindingIDs) == 0 {
		return nil, authenticateFindinglessLineage(ctx, tx, runID, intent, review, mismatch)
	}
	if review.BaseSHA != intent.BaseSHA {
		return nil, mismatch
	}
	var (
		externalRound bool
		external      []domain.Finding
	)
	if intent.SuccessorPublicationID != "" {
		successor, err := tx.GetPublicationSuccessor(ctx, runID, intent.SuccessorPublicationID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, mismatch
		}
		if err != nil {
			return nil, err
		}
		if successor.AnswersExternalFindings() && successor.Reentry != nil && intent.Round == successor.ReviewRound {
			externalRound = true
			if external, err = tx.ExternalReviewCycleFindings(ctx, runID, intent.SuccessorPublicationID); err != nil {
				return nil, err
			}
		}
	}
	reviewed := 0
	for _, finding := range intent.FindingIDs {
		if slices.Contains(review.FindingIDs, finding) {
			reviewed++
			continue
		}
		if !slices.ContainsFunc(external, func(admitted domain.Finding) bool { return admitted.ID == finding }) {
			return nil, mismatch
		}
	}
	if review.Outcome != domain.ReviewFindings &&
		(review.Outcome != domain.ReviewClean || !externalRound || reviewed != 0) {
		return nil, mismatch
	}
	adjudication, err := tx.GetFindingAdjudication(ctx, intent.AdjudicationDigest)
	if errors.Is(err, store.ErrNotFound) {
		return nil, mismatch
	}
	if err != nil {
		return nil, err
	}
	if adjudication.Digest != intent.AdjudicationDigest || adjudication.RunID != runID || adjudication.Round != intent.Round {
		return nil, mismatch
	}
	for _, finding := range intent.FindingIDs {
		if !slices.Contains(review.FindingIDs, finding) &&
			!slices.ContainsFunc(adjudication.Entries, func(entry domain.FindingAdjudicationEntry) bool {
				return entry.FindingID == finding && entry.Route == domain.RouteRemediate
			}) {
			return nil, mismatch
		}
	}
	return &adjudication, nil
}

func authenticateFindinglessLineage(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, intent domain.RemediationInvocationIntent,
	review domain.ReviewRecord, mismatch error,
) error {
	successor, err := remediationSuccessor(ctx, tx, runID, intent)
	if err != nil {
		return err
	}
	if successor == nil {
		return mismatch
	}
	if successor.AdmitsHandoffConflictRemediation(intent) {
		return nil
	}
	if review.BaseSHA != intent.BaseSHA || review.Outcome != domain.ReviewClean ||
		!successor.AdmitsCheckFailureRemediation(intent) {
		return mismatch
	}
	return nil
}

func remediationSuccessor(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, intent domain.RemediationInvocationIntent,
) (*domain.PublicationSuccessor, error) {
	if intent.SuccessorPublicationID == "" {
		return nil, nil
	}
	successor, err := tx.GetPublicationSuccessor(ctx, runID, intent.SuccessorPublicationID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &successor, nil
}

func findingAdjudicationDecidedAt(ctx context.Context, tx *store.ReadTx, adjudication domain.FindingAdjudication) (*time.Time, error) {
	if adjudication.Decision != nil {
		return &adjudication.CreatedAt, nil
	}
	runID, round, digest := adjudication.RunID, adjudication.Round, adjudication.Digest
	item, decision, err := tx.FindingAdjudicationDecision(ctx,
		domain.ProductionFindingAdjudicationItemID(runID, round, adjudication.Revision))
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil && !errors.Is(err, store.ErrTaskWorkflowClosed) {
		return nil, err
	}
	binding := item.FindingAdjudication
	if binding.RunID != runID || binding.Round != round || binding.AdjudicationDigest != digest {
		return nil, domain.ErrParentKeyMismatch
	}
	if decision == nil {
		return nil, nil
	}
	return item.DecidedAt, nil
}

func authenticateReviewObservation(ctx context.Context, tx *store.ReadTx, runID domain.RunID, id domain.InvocationID) error {
	r, err := tx.GetReviewRequest(ctx, id)
	if err != nil {
		return err
	}
	if r.RunID != runID {
		return domain.ErrParentKeyMismatch
	}
	return nil
}
