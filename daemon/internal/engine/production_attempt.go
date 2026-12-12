package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ProductionReattemptSpec struct {
	ParentRunID              domain.RunID
	CampaignID               domain.CampaignID
	Reason                   string
	OperatorCommandID        string
	RetryOfInvocationID      domain.InvocationID
	CapabilityManifestDigest domain.Digest
	AlternateAgentRetryID    domain.Digest
}

type ProductionReattempt struct {
	Created                   bool
	Run                       ProductionRun
	Attempt                   domain.ProductionAttempt
	SpecificationInvocationID domain.InvocationID
	SpecificationStageID      domain.StageID
	SourceArtifactID          domain.ArtifactID
	RootSourceArtifactID      domain.ArtifactID
	PolicyArtifactID          domain.ArtifactID
	PolicyDigest              domain.Digest
	Publication               ProductionPublication
	HasWorkUnit               bool
}

func ReattemptProductionRun(
	ctx context.Context, st *store.Store, spec ProductionReattemptSpec,
) (ProductionReattempt, error) {
	if st == nil {
		return ProductionReattempt{}, errors.New("reattempt production run: nil store")
	}
	var result ProductionReattempt
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		var wrote bool
		var err error
		result, wrote, err = reattemptProductionRunTx(ctx, tx, spec)
		if err != nil {
			return err
		}
		if !wrote {
			return errReplay
		}
		return nil
	})
	if errors.Is(err, errReplay) {
		return result, nil
	}
	if err != nil {
		return ProductionReattempt{}, fmt.Errorf("reattempt production run: %w", err)
	}
	return result, nil
}

func reattemptProductionRunTx(
	ctx context.Context, tx *store.WriteTx, spec ProductionReattemptSpec,
) (ProductionReattempt, bool, error) {
	reason := strings.TrimSpace(spec.Reason)
	if reason == "" || reason != spec.Reason {
		return ProductionReattempt{}, false, errors.New("a non-empty trimmed reason is required")
	}
	if (spec.ParentRunID == "") == (spec.CampaignID == "") {
		return ProductionReattempt{}, false, errors.New("exactly one parent run or campaign is required")
	}
	operatorBindings := 0
	if spec.OperatorCommandID != "" {
		operatorBindings++
	}
	if spec.RetryOfInvocationID != "" {
		operatorBindings++
	}
	if spec.CapabilityManifestDigest != "" && spec.AlternateAgentRetryID != "" {
		return ProductionReattempt{}, false, errors.New("an operator retry carries one choice")
	}
	choice := spec.CapabilityManifestDigest + spec.AlternateAgentRetryID
	if choice != "" && !contentaddr.Valid(string(choice)) {
		return ProductionReattempt{}, false, errors.New("operator retry choice digest is invalid")
	}
	if operatorBindings == 1 || (choice != "" && operatorBindings != 2) {
		return ProductionReattempt{}, false, errors.New("partial operator retry bindings")
	}
	if operatorBindings != 0 && spec.ParentRunID == "" {
		return ProductionReattempt{}, false, errors.New("operator retry requires a parent run")
	}

	var (
		attempt        domain.ProductionAttempt
		parentRun      domain.Run
		parentPolicy   domain.ResolvedPolicy
		request        specificationRequest
		sourceArtifact domain.Artifact
		policyArtifact domain.Artifact
		created        bool
		resumed        bool
		submitWrote    bool
	)
	var run ProductionRun
	err := func() error {
		if operatorBindings != 0 {
			command, err := tx.GetCommand(ctx, spec.OperatorCommandID)
			if err != nil {
				return err
			}
			item, err := tx.GetAttentionItem(ctx, command.ItemID)
			if err != nil {
				return err
			}
			if err := tx.RequireItemWorkflowOpen(ctx, item); err != nil {
				return err
			}
		}
		allocate := func() error {
			var latest domain.ProductionAttempt
			var err error
			if spec.CampaignID != "" {
				latest, err = tx.LatestProductionAttempt(ctx, spec.CampaignID)
			} else {
				latest, err = tx.GetProductionAttemptByRun(ctx, spec.ParentRunID)
				if err == nil {
					latest, err = tx.LatestProductionAttempt(ctx, latest.CampaignID)
				}
			}
			if err != nil {
				return err
			}
			if operatorBindings != 0 {
				existing, found, findErr := findOperatorRetryAttempt(
					ctx, tx, latest.CampaignID, latest.AttemptNumber, spec, reason,
				)
				if findErr != nil {
					return findErr
				}
				if found {
					if _, runErr := tx.GetRun(ctx, existing.ImplementationRunID); errors.Is(runErr, store.ErrNotFound) {
						resumed = true
					} else if runErr != nil {
						return runErr
					}
					attempt = existing
					return loadReattemptInputs(ctx, tx, attempt.ParentRunID, &parentRun,
						&parentPolicy, &request, &sourceArtifact, &policyArtifact)
				}
			}

			if latest.Kind == domain.ProductionAttemptRetry {
				_, runErr := tx.GetRun(ctx, latest.ImplementationRunID)
				if errors.Is(runErr, store.ErrNotFound) {
					parentMatches := spec.ParentRunID == "" || latest.ParentRunID == spec.ParentRunID
					intentMatches := latest.Reason == reason && parentMatches &&
						latest.OperatorCommandID == nil && latest.RetryOfInvocationID == nil &&
						latest.CapabilityManifestDigest == nil && latest.AlternateAgentRetryID == nil
					if operatorBindings != 0 {
						intentMatches = operatorRetryAttemptMatches(latest, spec, reason)
					}
					if !intentMatches {
						return fmt.Errorf("campaign %q has incomplete attempt %d: %w",
							latest.CampaignID, latest.AttemptNumber, domain.ErrImmutableTransition)
					}
					resumed = true
					attempt = latest
					return loadReattemptInputs(ctx, tx, attempt.ParentRunID, &parentRun,
						&parentPolicy, &request, &sourceArtifact, &policyArtifact)
				}
				if runErr != nil {
					return runErr
				}
			}

			parentAttempt := latest
			if spec.ParentRunID != "" {
				parentAttempt, err = tx.GetProductionAttemptByRun(ctx, spec.ParentRunID)
				if err != nil {
					return err
				}
			}
			if err := loadReattemptInputs(ctx, tx, parentAttempt.ImplementationRunID, &parentRun,
				&parentPolicy, &request, &sourceArtifact, &policyArtifact); err != nil {
				return err
			}
			closureErr := tx.RequireRunWorkflowOpen(ctx, parentRun.ID)
			if closureErr != nil && !errors.Is(closureErr, store.ErrTaskWorkflowClosed) {
				return closureErr
			}
			if closureErr == nil {
				observation, err := tx.ObserveRun(ctx, parentRun.ID)
				if err != nil {
					return err
				}
				conclusion, err := AuthenticatedProductionRunConclusion(ctx, &tx.ReadTx, parentRun, observation)
				if err != nil {
					return err
				}
				if !conclusion.Final {
					return fmt.Errorf("parent run %q is %s; use resume while it is live",
						parentRun.ID, conclusion.Outcome)
				}
			}
			number := latest.AttemptNumber + 1
			runID, err := ProductionAttemptRunID(latest.CampaignID, number)
			if err != nil {
				return err
			}
			attempt = domain.ProductionAttempt{
				CampaignID: latest.CampaignID, AttemptNumber: number,
				Kind: domain.ProductionAttemptRetry, Reason: reason,
				ParentRunID: parentRun.ID, SourceDigest: parentAttempt.SourceDigest,
				PublicationDigest:   parentAttempt.PublicationDigest,
				ApprovedSpecDigest:  parentRun.SpecDigest,
				SpecificationRunID:  parentAttempt.SpecificationRunID,
				ImplementationRunID: runID,
			}
			if operatorBindings != 0 {
				commandID := spec.OperatorCommandID
				retryOf := spec.RetryOfInvocationID
				attempt.OperatorCommandID = &commandID
				attempt.RetryOfInvocationID = &retryOf
				if manifest := spec.CapabilityManifestDigest; manifest != "" {
					attempt.CapabilityManifestDigest = &manifest
				}
				if record := spec.AlternateAgentRetryID; record != "" {
					attempt.AlternateAgentRetryID = &record
				}
			}
			if err := tx.PutProductionAttempt(ctx, attempt); err != nil {
				return err
			}
			created = true
			return nil
		}
		if err := allocate(); err != nil {
			return err
		}
		task, err := tx.GetTask(ctx, parentRun.TaskID)
		if err != nil {
			return err
		}
		if task.Cancellation != nil {
			return store.ErrTaskCancellationFenced
		}
		if err := tx.RequireTaskNotDeleted(ctx, task.ID); err != nil {
			return err
		}

		resolved, err := domain.NewResolvedPolicy(attempt.ImplementationRunID, parentPolicy.Keys)
		if err != nil {
			return err
		}
		run, submitWrote, err = submitProductionRunTx(ctx, tx, ProductionRunSpec{
			RunID: attempt.ImplementationRunID, ProjectID: parentRun.ProjectID,
			SpecArtifactID: sourceArtifact.ID, PolicyArtifactID: policyArtifact.ID,
			ResolvedPolicy: resolved, Publication: request.Publication,
			WorkUnit:   cloneSpecificationWorkUnit(request.WorkUnit),
			CampaignID: attempt.CampaignID, AttemptNumber: attempt.AttemptNumber,
			AttemptReason: attempt.Reason, ParentRunID: attempt.ParentRunID,
		}, nil, true)
		return err
	}()
	if err != nil {
		return ProductionReattempt{}, false, err
	}
	return ProductionReattempt{
		Created: created || resumed, Run: run, Attempt: attempt, SourceArtifactID: sourceArtifact.ID,
		RootSourceArtifactID:      request.InputArtifactIDs[0],
		SpecificationInvocationID: request.InvocationID,
		SpecificationStageID:      specificationStageID(attempt.SpecificationRunID),
		PolicyArtifactID:          policyArtifact.ID, PolicyDigest: policyArtifact.Digest,
		Publication: request.Publication, HasWorkUnit: request.WorkUnit != nil,
	}, created || resumed || submitWrote, nil
}

func operatorRetryAttemptMatches(
	attempt domain.ProductionAttempt, spec ProductionReattemptSpec, reason string,
) bool {
	return attempt.OperatorCommandID != nil && *attempt.OperatorCommandID == spec.OperatorCommandID &&
		attempt.RetryOfInvocationID != nil && *attempt.RetryOfInvocationID == spec.RetryOfInvocationID &&
		optionalDigestIs(attempt.CapabilityManifestDigest, spec.CapabilityManifestDigest) &&
		optionalDigestIs(attempt.AlternateAgentRetryID, spec.AlternateAgentRetryID) &&
		attempt.ParentRunID == spec.ParentRunID && attempt.Reason == reason
}

func optionalDigestIs(bound *domain.Digest, want domain.Digest) bool {
	if bound == nil {
		return want == ""
	}
	return *bound == want
}

type productionAttemptReader interface {
	GetProductionAttempt(context.Context, domain.CampaignID, int) (domain.ProductionAttempt, error)
}

func findOperatorRetryAttempt(
	ctx context.Context,
	tx productionAttemptReader,
	campaignID domain.CampaignID,
	latestAttemptNumber int,
	spec ProductionReattemptSpec,
	reason string,
) (domain.ProductionAttempt, bool, error) {
	for number := 2; number <= latestAttemptNumber; number++ {
		existing, err := tx.GetProductionAttempt(ctx, campaignID, number)
		if err != nil {
			return domain.ProductionAttempt{}, false, err
		}
		if existing.OperatorCommandID == nil || *existing.OperatorCommandID != spec.OperatorCommandID {
			continue
		}
		if !operatorRetryAttemptMatches(existing, spec, reason) {
			return domain.ProductionAttempt{}, false, fmt.Errorf(
				"operator command %q retry binding disagrees: %w",
				spec.OperatorCommandID, domain.ErrImmutableTransition,
			)
		}
		return existing, true, nil
	}
	return domain.ProductionAttempt{}, false, nil
}

func loadReattemptInputs(
	ctx context.Context,
	tx *store.WriteTx,
	parentRunID domain.RunID,
	parentRun *domain.Run,
	parentPolicy *domain.ResolvedPolicy,
	request *specificationRequest,
	sourceArtifact, policyArtifact *domain.Artifact,
) error {
	var err error
	*parentRun, err = tx.GetRun(ctx, parentRunID)
	if err != nil {
		return err
	}
	parentAttempt, err := tx.GetProductionAttemptByRun(ctx, parentRunID)
	if err != nil {
		return err
	}
	if parentRun.CampaignID != parentAttempt.CampaignID ||
		parentRun.AttemptNumber != parentAttempt.AttemptNumber ||
		parentAttempt.ApprovedSpecDigest == "" ||
		parentRun.SpecDigest != parentAttempt.ApprovedSpecDigest {
		return fmt.Errorf("parent run %q attempt binding disagrees: %w",
			parentRunID, domain.ErrParentKeyMismatch)
	}
	*parentPolicy, err = tx.GetResolvedPolicy(ctx, parentRunID)
	if err != nil {
		return err
	}
	marker, err := tx.GetOutbox(ctx, string(productionInvocationID(parentRunID)))
	if err != nil {
		return err
	}
	publication, err := ProductionInvocationPublication(marker)
	if err != nil {
		return fmt.Errorf("parent run %q publication metadata unavailable: %w",
			parentRunID, errors.Join(err, domain.ErrParentKeyMismatch))
	}
	specKey, present, err := tx.FirstSpecificationMarkerKey(ctx, parentAttempt.SpecificationRunID)
	if err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("parent run %q specification marker missing: %w",
			parentRunID, domain.ErrParentKeyMismatch)
	}
	specificationMarker, err := tx.GetOutbox(ctx, specKey)
	if err != nil {
		return err
	}
	*request, err = decodeSpecificationRequest(specificationMarker)
	if err != nil {
		return err
	}
	if err := authenticateSpecificationRoot(ctx, &tx.ReadTx, *request); err != nil {
		return err
	}
	initialAttempt, err := tx.GetProductionAttempt(ctx, parentAttempt.CampaignID, 1)
	if err != nil {
		return err
	}
	if request.CampaignID != parentAttempt.CampaignID || request.AttemptNumber != 1 ||
		request.SpecificationRunID != initialAttempt.SpecificationRunID ||
		request.ImplementationRunID != initialAttempt.ImplementationRunID ||
		request.PublicationDigest != initialAttempt.PublicationDigest {
		return fmt.Errorf("parent run %q campaign root disagrees: %w",
			parentRunID, domain.ErrParentKeyMismatch)
	}
	rootSource, err := tx.GetArtifact(ctx, request.InputArtifactIDs[0])
	if err != nil {
		return err
	}
	if rootSource.Digest != parentAttempt.SourceDigest {
		return fmt.Errorf("parent run %q source lineage disagrees: %w",
			parentRunID, domain.ErrParentKeyMismatch)
	}
	if request.Publication != publication || request.ProjectID != parentRun.ProjectID {
		return fmt.Errorf("parent run %q specification binding disagrees: %w",
			parentRunID, domain.ErrParentKeyMismatch)
	}
	invocation, err := tx.GetAgentInvocation(ctx, productionInvocationID(parentRunID))
	if err != nil {
		return err
	}
	if len(invocation.InputIDs) != 1 {
		return fmt.Errorf("parent run %q has %d implementation inputs: %w",
			parentRunID, len(invocation.InputIDs), domain.ErrParentKeyMismatch)
	}
	*sourceArtifact, err = tx.GetArtifact(ctx, invocation.InputIDs[0])
	if err != nil {
		return err
	}
	*policyArtifact, err = tx.GetArtifact(ctx, request.PolicyArtifactID)
	if err != nil {
		return err
	}
	if sourceArtifact.Digest != parentRun.SpecDigest || policyArtifact.Digest != parentPolicy.Digest {
		return fmt.Errorf("parent run %q artifacts disagree: %w", parentRunID, domain.ErrParentKeyMismatch)
	}
	return nil
}
