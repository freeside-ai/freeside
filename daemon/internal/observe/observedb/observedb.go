package observedb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
)

type Store struct {
	store           *store.Store
	borrowed        bool
	approvedRecipes []domain.Digest
}

func Borrow(st *store.Store, approvedRecipes ...domain.Digest) *Store {
	return &Store{store: st, borrowed: true, approvedRecipes: slices.Clone(approvedRecipes)}
}

func (s *Store) read(ctx context.Context, fn func(*store.ReadTx) error) error {
	if s.borrowed {
		return s.store.ReadWithRecipeScope(ctx, s.approvedRecipes, fn)
	}
	return s.store.Read(ctx, fn)
}

type AttentionItem struct {
	ID                          domain.ItemID                              `json:"id"`
	Type                        domain.AttentionType                       `json:"type"`
	Status                      domain.ItemStatus                          `json:"status"`
	CreatedAt                   *time.Time                                 `json:"created_at,omitempty"`
	RequestedDecision           []domain.Action                            `json:"requested_decision"`
	ReviewConfigurationRecovery *domain.ReviewConfigurationRecoveryBinding `json:"review_configuration_recovery,omitempty"`
}

type Admission struct {
	InvocationID              domain.InvocationID `json:"invocation_id"`
	Stage                     string              `json:"stage"`
	ImageRef                  *domain.ImageRef    `json:"image_ref"`
	ImageDigest               *domain.Digest      `json:"image_digest"`
	Base                      domain.BaseRevision `json:"base"`
	TrustProfileDigest        *domain.Digest      `json:"trust_profile_digest,omitempty"`
	ReviewConfigurationDigest *domain.Digest      `json:"review_configuration_digest,omitempty"`
}

type Lineage struct {
	CampaignID          domain.CampaignID            `json:"campaign_id"`
	AttemptNumber       int                          `json:"attempt_number"`
	Kind                domain.ProductionAttemptKind `json:"kind"`
	ParentRunID         domain.RunID                 `json:"parent_run_id,omitempty"`
	SourceDigest        domain.Digest                `json:"source_digest"`
	PublicationDigest   domain.Digest                `json:"publication_digest,omitempty"`
	ApprovedSpecDigest  domain.Digest                `json:"approved_spec_digest,omitempty"`
	SpecificationRunID  domain.RunID                 `json:"specification_run_id"`
	ImplementationRunID domain.RunID                 `json:"implementation_run_id"`
}

type ReviewYield struct {
	AttemptNumber       int                  `json:"attempt_number"`
	Round               int                  `json:"round"`
	ConfigurationDigest domain.Digest        `json:"configuration_digest"`
	FindingsIngested    int                  `json:"findings_ingested"`
	NewFindings         int                  `json:"new_findings"`
	RecurringFindings   int                  `json:"recurring_findings"`
	Fixed               int                  `json:"fixed"`
	Declined            int                  `json:"declined"`
	Deferred            int                  `json:"deferred"`
	Outcome             domain.ReviewOutcome `json:"outcome"`
	DecisionAction      *domain.Action       `json:"decision_action,omitempty"`
}

type AdjudicationDispatch struct {
	AttemptNumber          int                            `json:"attempt_number"`
	Round                  int                            `json:"round"`
	Revision               int                            `json:"revision"`
	FindingID              domain.FindingID               `json:"finding_id"`
	Producer               domain.AdjudicationProducer    `json:"producer"`
	Route                  domain.AdjudicationRoute       `json:"route"`
	AdjudicationConfidence *domain.AdjudicationConfidence `json:"adjudication_confidence"`
	FindingSeverity        domain.FindingSeverity         `json:"finding_severity"`
	ClassifierMateriality  string                         `json:"classifier_materiality"`
	ClassifierConfidence   string                         `json:"classifier_confidence"`
	InSurface              bool                           `json:"in_surface"`
	ResolvedPolicyDigest   domain.Digest                  `json:"resolved_policy_digest"`
}

type Snapshot struct {
	Observation                   domain.RunObservation             `json:"observation"`
	AuthenticatedConclusion       domain.RunConclusion              `json:"-"`
	LastStage                     string                            `json:"-"`
	ProducingInvocationID         domain.InvocationID               `json:"-"`
	PublicationInvocationID       domain.InvocationID               `json:"-"`
	PublicationReadyAuthenticated bool                              `json:"-"`
	Attempt                       *Lineage                          `json:"lineage,omitempty"`
	AttentionItems                []AttentionItem                   `json:"attention_items"`
	Admissions                    []Admission                       `json:"admissions"`
	ShadowReviews                 []domain.ShadowReviewRecord       `json:"shadow_reviews"`
	ClassifierSamples             []domain.ClassifierAccuracySample `json:"classifier_samples"`
	ReviewYield                   []ReviewYield                     `json:"review_yield"`
	Adjudications                 []AdjudicationDispatch            `json:"adjudications"`
}

func Open(ctx context.Context, path string, approvedRecipes ...domain.Digest) (*Store, error) {
	approved := make(map[domain.Digest]bool, len(approvedRecipes))
	for _, recipe := range approvedRecipes {
		approved[recipe] = true
	}
	st, _, err := topicstore.Open(ctx, path, store.Options{ApprovedRecipes: approved})
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	return &Store{store: st}, nil
}

func (s *Store) ObserveRun(
	ctx context.Context, runID domain.RunID,
) (domain.RunObservation, error) {
	var observation domain.RunObservation
	if err := s.read(ctx, func(tx *store.ReadTx) error {
		var err error
		observation, _, err = readRunObservation(ctx, tx, runID)
		return err
	}); err != nil {
		return domain.RunObservation{}, fmt.Errorf("observe run: %w", err)
	}
	return observation, nil
}

func (s *Store) ObserveConclusion(
	ctx context.Context, runID domain.RunID,
) (domain.RunObservation, domain.RunConclusion, error) {
	var observation domain.RunObservation
	var conclusion domain.RunConclusion
	if err := s.read(ctx, func(tx *store.ReadTx) error {
		var (
			run *domain.Run
			err error
		)
		observation, run, err = readRunObservation(ctx, tx, runID)
		if err != nil {
			return err
		}
		if run == nil {
			conclusion = domain.ConcludeRun(observation)
			if conclusion.Outcome == domain.RunOutcomeCompleted {
				return fmt.Errorf(
					"run %q has a completion milestone but no run to authenticate it: %w",
					runID, domain.ErrParentKeyMismatch,
				)
			}
			return nil
		}
		_, _, conclusion, err = authenticateRunConclusion(ctx, tx, *run, observation)
		return err
	}); err != nil {
		return domain.RunObservation{}, domain.RunConclusion{}, fmt.Errorf(
			"observe run conclusion: %w", err,
		)
	}
	return observation, conclusion, nil
}

func readRunObservation(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID,
) (domain.RunObservation, *domain.Run, error) {
	run, err := tx.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		observation, err := tx.ObserveRun(ctx, runID) //nolint:forbidigo // a legacy run has no Run row to authenticate statuses against
		return observation, nil, err
	}
	if err != nil {
		return domain.RunObservation{}, nil, err
	}
	observation, err := signet.ReadRunObservation(ctx, tx, run)
	if err != nil {
		return domain.RunObservation{}, nil, err
	}
	return observation, &run, nil
}

func (s *Store) ObserveSnapshot(ctx context.Context, runID domain.RunID) (Snapshot, error) {
	var snapshot Snapshot
	if err := s.read(ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		observation, err := signet.ReadRunObservation(ctx, tx, run)
		if err != nil {
			return err
		}
		attemptNumber := run.AttemptNumber
		if attempt, attemptErr := tx.GetProductionAttemptByRun(ctx, runID); attemptErr == nil {
			attemptNumber = attempt.AttemptNumber
		} else if !errors.Is(attemptErr, store.ErrNotFound) {
			return attemptErr
		}
		snapshot.Observation = observation
		snapshot.LastStage = lastStage(run)
		publicationIdentity, publicationReady, conclusion, err := authenticateRunConclusion(
			ctx, tx, run, observation,
		)
		if err != nil {
			return err
		}
		if publicationIdentity != (engine.ProductionPublicationIdentity{}) {
			snapshot.ProducingInvocationID = publicationIdentity.ProducingInvocationID
			snapshot.PublicationInvocationID = publicationIdentity.PublicationInvocationID
			snapshot.PublicationReadyAuthenticated = publicationReady
		}
		snapshot.AuthenticatedConclusion = conclusion
		snapshot.AttentionItems = []AttentionItem{}
		snapshot.Admissions = []Admission{}
		snapshot.ShadowReviews = []domain.ShadowReviewRecord{}
		snapshot.ClassifierSamples = []domain.ClassifierAccuracySample{}
		snapshot.ReviewYield = []ReviewYield{}
		snapshot.Adjudications = []AdjudicationDispatch{}
		snapshot.ShadowReviews, err = tx.ListShadowReviewRecords(ctx, runID)
		if err != nil {
			return err
		}
		snapshot.ClassifierSamples, err = tx.ListClassifierAccuracySamples(ctx, runID)
		if err != nil {
			return err
		}
		reviewRecords, err := tx.ListReviewRecords(ctx, runID)
		if err != nil {
			return err
		}
		if len(reviewRecords) > 0 {
			history, err := tx.ReviewYieldHistory(ctx, runID)
			if err != nil {
				return err
			}
			decisions, err := tx.ListReviewDiminishingDecisions(ctx, runID)
			if err != nil {
				return err
			}
			decisionActions := make(map[int]domain.Action, len(decisions))
			for _, decision := range decisions {
				if decision.Command != nil {
					decisionActions[decision.Binding.Round] = decision.Command.Action
				}
			}
			for index, round := range history.Rounds {
				if index >= len(reviewRecords) || reviewRecords[index].Round != round.Round {
					return domain.ErrReviewYieldHistoryInconsistent
				}
				projected := ReviewYield{
					AttemptNumber: attemptNumber, Round: round.Round,
					ConfigurationDigest: reviewRecords[index].ConfigurationDigest,
					FindingsIngested:    round.FindingsIngested, NewFindings: round.NewFindings,
					RecurringFindings: round.RecurringFindings, Fixed: round.Fixed,
					Declined: round.Declined, Deferred: round.Deferred, Outcome: round.Outcome,
				}
				if action, ok := decisionActions[round.Round]; ok {
					action := action
					projected.DecisionAction = &action
				}
				snapshot.ReviewYield = append(snapshot.ReviewYield, projected)
			}
		}

		adjudications, err := tx.ListFindingAdjudications(ctx, runID)
		if err != nil {
			return err
		}
		if len(adjudications) > 0 {
			var declaredPaths []string
			if policy, perr := tx.GetResolvedPolicy(ctx, runID); perr == nil {
				declaredPaths = domain.CanonicalDeclaredPaths(policy)
			} else if !errors.Is(perr, store.ErrNotFound) {
				return perr
			}
			for _, artifact := range adjudications {
				for _, entry := range artifact.Entries {
					dispatch := AdjudicationDispatch{
						AttemptNumber: attemptNumber, Round: artifact.Round, Revision: artifact.Revision,
						FindingID: entry.FindingID, Producer: entry.Producer, Route: entry.Route,
						ResolvedPolicyDigest: artifact.ResolvedPolicyDigest,
					}
					if entry.Confidence != nil {
						confidence := *entry.Confidence
						dispatch.AdjudicationConfidence = &confidence
					}
					finding, err := tx.GetFinding(ctx, entry.FindingID)
					if err != nil {
						return err
					}
					dispatch.FindingSeverity = finding.Severity
					dispatch.InSurface = findingInSurface(finding.Location, declaredPaths)
					if classification, cerr := tx.GetClassification(ctx, entry.FindingID, artifact.Round); cerr == nil {
						dispatch.ClassifierMateriality = classification.Materiality
						dispatch.ClassifierConfidence = classification.Confidence
					} else if !errors.Is(cerr, store.ErrNotFound) {
						return cerr
					}
					snapshot.Adjudications = append(snapshot.Adjudications, dispatch)
				}
			}
		}

		if run.CampaignID != "" {
			attempt, err := tx.GetProductionAttempt(ctx, run.CampaignID, run.AttemptNumber)
			if err != nil {
				return err
			}
			snapshot.Attempt = &Lineage{
				CampaignID: attempt.CampaignID, AttemptNumber: attempt.AttemptNumber,
				Kind: attempt.Kind, ParentRunID: attempt.ParentRunID,
				SourceDigest: attempt.SourceDigest, PublicationDigest: attempt.PublicationDigest,
				ApprovedSpecDigest: attempt.ApprovedSpecDigest,
				SpecificationRunID: attempt.SpecificationRunID, ImplementationRunID: attempt.ImplementationRunID,
			}
		}

		records, err := tx.ListOpenAttentionItemRecordsForRun(ctx, runID)
		if err != nil {
			return err
		}
		for _, record := range records {
			if record.Type == domain.AttentionReadyForFinalReview {
				continue
			}
			item, err := tx.GetAttentionItem(ctx, record.ID)
			if err != nil {
				return err
			}
			snapshot.AttentionItems = append(snapshot.AttentionItems, AttentionItem{
				ID: item.ID, Type: item.Type, Status: item.Status, CreatedAt: item.CreatedAt,
				RequestedDecision:           append([]domain.Action(nil), item.RequestedDecision...),
				ReviewConfigurationRecovery: item.ReviewConfigurationRecovery,
			})
		}
		sort.Slice(snapshot.AttentionItems, func(i, j int) bool {
			left, right := snapshot.AttentionItems[i], snapshot.AttentionItems[j]
			if left.CreatedAt != nil && right.CreatedAt != nil && !left.CreatedAt.Equal(*right.CreatedAt) {
				return left.CreatedAt.Before(*right.CreatedAt)
			}
			if left.CreatedAt == nil && right.CreatedAt != nil {
				return true
			}
			return left.ID < right.ID
		})

		for _, stage := range run.Stages {
			for _, runAttempt := range stage.Attempts {
				admission, err := tx.GetExecutionAdmissionRecord(ctx, runAttempt.InvocationID)
				if errors.Is(err, store.ErrNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				if admission.RunID != run.ID || admission.StageID != stage.ID ||
					admission.AttemptID != runAttempt.ID {
					return fmt.Errorf("execution admission %q does not bind run %q stage %q attempt %q: %w",
						admission.InvocationID, run.ID, stage.ID, runAttempt.ID, domain.ErrParentKeyMismatch)
				}
				projected := Admission{
					InvocationID: admission.InvocationID, Stage: stage.Name,
					ImageRef: admission.ImageRef, ImageDigest: imageDigest(admission.ImageRef),
					Base: admission.Base, TrustProfileDigest: admission.TrustProfileDigest,
				}
				if admission.TrustProfileDigest != nil {
					profile, err := tx.GetTrustProfile(ctx, *admission.TrustProfileDigest)
					if err != nil {
						return err
					}
					digest := profile.Review.ConfigDigest
					projected.ReviewConfigurationDigest = &digest
				}
				snapshot.Admissions = append(snapshot.Admissions, projected)
			}
		}
		return nil
	}); err != nil {
		return Snapshot{}, fmt.Errorf("observe snapshot: %w", err)
	}
	return snapshot, nil
}

func authenticateRunConclusion(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	observation domain.RunObservation,
) (engine.ProductionPublicationIdentity, bool, domain.RunConclusion, error) {
	identity, completed, err := engine.ProductionPublicationCompletion(ctx, tx, run)
	if err != nil {
		return engine.ProductionPublicationIdentity{}, false, domain.RunConclusion{}, err
	}
	readyAuthenticated := false
	if completed {
		readyAuthenticated, err = engine.AuthenticateProductionPublicationReady(
			ctx, tx, run, observation, identity,
		)
		if err != nil {
			return engine.ProductionPublicationIdentity{}, false, domain.RunConclusion{}, err
		}
	}
	conclusion, err := signet.AuthenticatedRunConclusion(
		ctx, tx, run, observation, readyAuthenticated,
	)
	if err != nil {
		return engine.ProductionPublicationIdentity{}, false, domain.RunConclusion{},
			fmt.Errorf("authenticate run conclusion: %w", err)
	}
	conclusion, err = signet.SettledRunConclusion(ctx, tx, run, observation, conclusion)
	if err != nil {
		return engine.ProductionPublicationIdentity{}, false, domain.RunConclusion{},
			fmt.Errorf("settle run conclusion: %w", err)
	}
	if !completed {
		identity = engine.ProductionPublicationIdentity{}
	}
	return identity, readyAuthenticated, conclusion, nil
}

func findingInSurface(location *domain.FindingLocation, declaredPaths []string) bool {
	if location == nil || !canonicalRepoPath(location.Path) {
		return false
	}
	return pathfold.MatchAny(declaredPaths, location.Path, false)
}

func canonicalRepoPath(p string) bool {
	if p == "" || !utf8.ValidString(p) {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func imageDigest(ref *domain.ImageRef) *domain.Digest {
	if ref == nil {
		return nil
	}
	_, text, _ := strings.Cut(string(*ref), "@")
	digest := domain.Digest(text)
	return &digest
}

func lastStage(run domain.Run) string {
	for i := len(run.Stages) - 1; i >= 0; i-- {
		if len(run.Stages[i].Attempts) > 0 {
			return run.Stages[i].Name
		}
	}
	return ""
}

func (s *Store) Close() error {
	if s.borrowed {
		return nil
	}
	if err := s.store.Close(); err != nil {
		return fmt.Errorf("close store: %w", err)
	}
	return nil
}
