package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type alternateAgentFailure struct {
	taskID       domain.TaskID
	role         domain.RoleName
	cause        domain.FailureCause
	invocationID domain.InvocationID
	policyOnly   bool
}

type failedAlternateFacts struct {
	enrollment domain.ClientEnrollmentID
	generation int
	facts      domain.FailureFacts
}

func (f failedAlternateFacts) freshCredential(
	enrollment domain.ClientEnrollmentID, generation domain.EnrollmentGeneration,
) bool {
	return enrollment != f.enrollment || generation.Ordinal != f.generation
}

func readFailedAlternateFacts(
	ctx context.Context, tx *store.ReadTx, invocationID domain.InvocationID,
) (failedAlternateFacts, bool, error) {
	binding, found, err := failedBinding(ctx, tx, invocationID)
	if err != nil || !found {
		return failedAlternateFacts{}, false, err
	}
	failed := failedAlternateFacts{enrollment: binding.EnrollmentID, generation: binding.EnrollmentGeneration}
	pool, found, err := quotaRefusalPool(ctx, tx, invocationID)
	if err != nil {
		return failedAlternateFacts{}, false, err
	}
	if found {
		failed.facts.UsagePool = string(pool)
	}
	enrollment, err := tx.GetClientEnrollment(ctx, binding.EnrollmentID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return failedAlternateFacts{}, false, err
	default:
		failed.facts.Route = enrollment.Route
	}
	return failed, true, nil
}

func failedBinding(
	ctx context.Context, tx *store.ReadTx, invocationID domain.InvocationID,
) (*domain.AdmissionAgentBinding, bool, error) {
	admission, err := tx.GetExecutionAdmissionRecord(ctx, invocationID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return admission.AgentBinding, admission.AgentBinding != nil, nil
}

func lineupServes(
	enrollment domain.ClientEnrollment, catalog *domain.DiscoveredModelCatalog, line domain.LineupSelection,
	lineupClient domain.HarnessClientKind,
) bool {
	if catalog == nil && enrollment.HarnessClient != lineupClient {
		return false
	}
	return domain.SelectionServed(enrollment.HarnessClient, catalog, line.Names.Model, line.Names.Effort) == nil
}

func lineupClient(ctx context.Context, tx *store.ReadTx, line domain.LineupSelection) (domain.HarnessClientKind, error) {
	enrollment, err := tx.GetClientEnrollment(ctx, domain.ClientEnrollmentID(line.Names.Enrollment))
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return enrollment.HarnessClient, nil
}

func (s AgentSelection) alternateAgentOffers(
	ctx context.Context, tx *store.ReadTx, failure alternateAgentFailure, now time.Time,
) ([]domain.AlternateAgentOffer, error) {
	failed, found, err := readFailedAlternateFacts(ctx, tx, failure.invocationID)
	if err != nil || !found {
		return nil, err
	}
	line, err := lineupLine(s.Tree, failure.role)
	if err != nil {
		return nil, nil
	}
	client, err := lineupClient(ctx, tx, line)
	if err != nil {
		return nil, err
	}
	candidates, err := s.alternateCandidates(ctx, tx, failure, now)
	if err != nil {
		return nil, err
	}
	var offers []domain.AlternateAgentOffer
	for _, candidate := range candidates {
		offer, ok, err := s.alternateOffer(ctx, tx, candidate, line, client, failure.cause, failed, now)
		if err != nil {
			return nil, err
		}
		if ok {
			offers = append(offers, offer)
		}
	}
	domain.SortAlternateAgentOffers(offers)
	return offers, nil
}

type alternateCandidate struct {
	enrollment domain.ClientEnrollment
	identity   domain.AuthIdentity
}

func (s AgentSelection) alternateCandidates(
	ctx context.Context, tx *store.ReadTx, failure alternateAgentFailure, now time.Time,
) ([]alternateCandidate, error) {
	var ordered []domain.ClientEnrollmentID
	if failure.policyOnly {
		policy, found, err := policyInEffect(ctx, tx, now)
		if err != nil || !found {
			return nil, err
		}
		ordered = roleOrder(policy, failure.role)
	}
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return nil, err
	}
	var candidates []alternateCandidate
	for _, identity := range identities {
		if !identity.Enabled {
			continue
		}
		enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
		if err != nil {
			return nil, err
		}
		for _, enrollment := range enrollments {
			if !failure.policyOnly || slices.Contains(ordered, enrollment.ID) {
				candidates = append(candidates, alternateCandidate{enrollment: enrollment, identity: identity})
			}
		}
	}
	return candidates, nil
}

func (s AgentSelection) alternateOffer(
	ctx context.Context, tx *store.ReadTx, candidate alternateCandidate, line domain.LineupSelection,
	client domain.HarnessClientKind, cause domain.FailureCause, failed failedAlternateFacts, now time.Time,
) (domain.AlternateAgentOffer, bool, error) {
	enrollment, identity := candidate.enrollment, candidate.identity
	if domain.ValidateEnrollmentIdentityBinding(identity, enrollment) != nil {
		return domain.AlternateAgentOffer{}, false, nil
	}
	catalog, err := readCatalog(ctx, tx, enrollment.ID)
	if err != nil {
		return domain.AlternateAgentOffer{}, false, err
	}
	if !lineupServes(enrollment, catalog, line, client) {
		return domain.AlternateAgentOffer{}, false, nil
	}
	generations, err := usableGenerations(ctx, tx, enrollment)
	if err != nil {
		return domain.AlternateAgentOffer{}, false, err
	}
	generations = slices.DeleteFunc(generations, func(generation domain.EnrollmentGeneration) bool {
		return domain.ValidateGenerationExpiryMargin(
			enrollment, generation, now.Add(s.AttemptBudget), s.ExpiryMargin) != nil
	})
	if len(generations) == 0 {
		return domain.AlternateAgentOffer{}, false, nil
	}
	route, ok := s.Tree.Route(enrollment.Route)
	if !ok {
		return domain.AlternateAgentOffer{}, false, nil
	}
	for _, authority := range s.EffectiveEgress {
		if !slices.Contains(route.InferenceAuthorities, authority) {
			return domain.AlternateAgentOffer{}, false, nil
		}
	}
	pool := identity.EffectiveUsagePool()
	marks, err := poolMarks(ctx, tx, pool, line.Names.Model, now)
	if err != nil {
		return domain.AlternateAgentOffer{}, false, err
	}
	if _, held := heldUntil(marks); held {
		return domain.AlternateAgentOffer{}, false, nil
	}
	qualification, ok := domain.QualifyAlternate(cause, failed.facts, domain.FailureAlternate{
		Route: enrollment.Route, UsagePool: string(pool),
		GenerationValid: slices.ContainsFunc(generations, func(generation domain.EnrollmentGeneration) bool {
			return failed.freshCredential(enrollment.ID, generation)
		}),
	})
	if !ok {
		return domain.AlternateAgentOffer{}, false, nil
	}
	offer := domain.AlternateAgentOffer{
		Enrollment: enrollment.ID, Pool: pool, Harness: enrollment.HarnessClient,
		Model: line.Names.Model, Qualification: qualification,
	}
	if err := offer.Validate(); err != nil {
		return domain.AlternateAgentOffer{}, false, fmt.Errorf("alternate enrollment %s: %w", enrollment.ID, err)
	}
	return offer, true, nil
}

func usableGenerations(
	ctx context.Context, tx *store.ReadTx, enrollment domain.ClientEnrollment,
) ([]domain.EnrollmentGeneration, error) {
	current, err := tx.CurrentEnrollmentGenerations(ctx, enrollment.ID)
	if err != nil {
		return nil, err
	}
	var usable []domain.EnrollmentGeneration
	for _, generation := range current {
		refusal := domain.ErrGenerationIntegrityMarked
		if enrollment.AuthMethod.SignsInPerHost() {
			refusal = domain.ErrNoAntigravitySignIn
			err = tx.RequireAntigravitySignIn(ctx, enrollment.ID, generation.ExecutionHostID, generation.Ordinal)
		} else {
			err = tx.RequireGenerationUnmarked(ctx, enrollment.ID, generation.Ordinal)
		}
		if errors.Is(err, refusal) {
			continue
		}
		if err != nil {
			return nil, err
		}
		usable = append(usable, generation)
	}
	return usable, nil
}

func (s AgentSelection) requalifyAlternate(
	ctx context.Context, tx *store.ReadTx, failure alternateAgentFailure, chosen domain.AlternateAgentOffer, now time.Time,
) error {
	offers, err := s.alternateAgentOffers(ctx, tx, failure, now)
	if err != nil {
		return err
	}
	offer, ok := domain.OfferedEnrollment(offers, chosen.Enrollment)
	if !ok || offer.Pool != chosen.Pool || offer.Qualification != chosen.Qualification {
		return signet.ErrAlternateAgentNotQualified
	}
	return nil
}

func (s AgentSelection) chosenSelection(
	ctx context.Context, tx *store.ReadTx, role domain.RoleName, choice domain.AlternateAgentChoice,
) (domain.TaskLineSelection, error) {
	line, err := lineupLine(s.Tree, role)
	if err != nil {
		return domain.TaskLineSelection{}, signet.ErrAlternateAgentNotQualified
	}
	selection := domain.TaskLineSelection{
		EnrollmentID: choice.EnrollmentID,
		ModelID:      cmp.Or(choice.ModelID, line.Names.Model),
		Effort:       cmp.Or(choice.Effort, line.Names.Effort),
	}
	enrollment, err := tx.GetClientEnrollment(ctx, selection.EnrollmentID)
	if err != nil {
		return domain.TaskLineSelection{}, err
	}
	catalog, err := readCatalog(ctx, tx, enrollment.ID)
	if err != nil {
		return domain.TaskLineSelection{}, err
	}
	modelServed, effortServed := selection.ModelID == line.Names.Model, selection.Effort == line.Names.Effort
	if catalog != nil {
		err := domain.SelectionServed(enrollment.HarnessClient, catalog, selection.ModelID, selection.Effort)
		modelServed = !errors.Is(err, domain.ErrDiscoveredModelUnserved)
		effortServed = err == nil
	}
	switch {
	case !modelServed:
		return domain.TaskLineSelection{}, fmt.Errorf("model_id: %w", signet.ErrAlternateAgentSelectionUnserved)
	case !effortServed:
		return domain.TaskLineSelection{}, fmt.Errorf("effort: %w", signet.ErrAlternateAgentSelectionUnserved)
	}
	return selection, nil
}

func attemptCard(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, role domain.RoleName,
) (domain.AlternateAgentRetry, bool, error) {
	attempt, err := tx.GetProductionAttemptByRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.AlternateAgentRetry{}, false, nil
	}
	if err != nil {
		return domain.AlternateAgentRetry{}, false, err
	}
	if attempt.AlternateAgentRetryID == nil {
		return domain.AlternateAgentRetry{}, false, nil
	}
	record, err := tx.GetAlternateAgentRetry(ctx, *attempt.AlternateAgentRetryID)
	if err != nil {
		return domain.AlternateAgentRetry{}, false, err
	}
	if record.Role != role {
		return domain.AlternateAgentRetry{}, false, nil
	}
	return record, true, nil
}

func regateCardAgent(
	ctx context.Context, tx *store.ReadTx, record domain.AlternateAgentRetry, agent RoleAgent,
) error {
	failed, found, err := readFailedAlternateFacts(ctx, tx, record.FailedInvocationID)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("its failed invocation was admitted with no agent to compare")
	}
	outcome, err := tx.GetExecutionOutcomeRecord(ctx, record.FailedInvocationID)
	if err != nil {
		return fmt.Errorf("its failed invocation's outcome: %w", err)
	}
	if !failed.freshCredential(agent.Enrollment.ID, agent.Generation) {
		refused := errors.New("it chose the credential that failed")
		if agent.Enrollment.AuthMethod.SignsInPerHost() {
			return fmt.Errorf("host %s: %w: %w", agent.Generation.ExecutionHostID, domain.ErrNoAntigravitySignIn, refused)
		}
		return refused
	}
	pool := agent.Identity.EffectiveUsagePool()
	if pool != record.Pool {
		return errors.New("the selection draws on another pool than the one chosen")
	}
	qualification, ok := domain.QualifyAlternate(outcome.Cause, failed.facts, domain.FailureAlternate{
		Route: agent.Enrollment.Route, UsagePool: string(pool), GenerationValid: true,
	})
	if !ok || qualification != record.Qualification {
		return fmt.Errorf("the selection no longer escapes the failure under %s", record.Qualification)
	}
	return nil
}
