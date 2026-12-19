package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/intake"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const KindProductionInvocationRequested = string(domain.ProductionInvocationRequestedKind)

const kindProductionStageTerminal = "production_stage_terminal"

const productionStageName = "implement"

const productionSpecificationArtifactType = domain.ArtifactKindSpecification

const productionPolicyArtifactType = domain.ArtifactKindPolicy

const (
	maxProductionPublicationTitleBytes       = 256
	productionInvocationVersionNamespace     = "freeside.production-invocation/v"
	productionInvocationRequestVersionNumber = 2
	productionInvocationRequestVersion       = "freeside.production-invocation/v2"
)

var ErrImplementationRunReserved = errors.New("implementation run is reserved by specification")

func productionStageID(runID domain.RunID) domain.StageID {
	return domain.StageID("implement-" + string(runID))
}

const productionInvocationIDPrefix = "inv-implement-"

func productionInvocationID(runID domain.RunID) domain.InvocationID {
	return domain.InvocationID(productionInvocationIDPrefix + string(runID))
}

func productionRunIDFromInvocationID(id domain.InvocationID) (domain.RunID, bool) {
	runID, ok := strings.CutPrefix(string(id), productionInvocationIDPrefix)
	if !ok || runID == "" {
		return "", false
	}
	return domain.RunID(runID), true
}

func productionVerificationInvocationID(runID domain.RunID) domain.InvocationID {
	return domain.InvocationID("verify-production-" + string(runID))
}

func productionVerificationInvocationIDForProducer(
	runID domain.RunID, producer domain.InvocationID,
) domain.InvocationID {
	if producer == productionInvocationID(runID) {
		return productionVerificationInvocationID(runID)
	}
	if round, ok := remediationRoundForInvocation(runID, producer); ok {
		return domain.InvocationID(fmt.Sprintf("verify-remediation-%d-%s", round, runID))
	}
	if domain.HasOperatorFeedbackInvocationPrefix(producer) {
		return domain.InvocationID("verify-" + string(producer))
	}
	return ""
}

func ProductionLaneIDs(runID domain.RunID) (domain.StageID, domain.InvocationID) {
	return productionStageID(runID), productionInvocationID(runID)
}

func ProductionInvocationRequestPayload(runID domain.RunID, publication ProductionPublication) ([]byte, error) {
	stageID, invocationID := ProductionLaneIDs(runID)
	return json.Marshal(productionInvocationRequest{
		Version:      productionInvocationRequestVersion,
		InvocationID: invocationID, RunID: runID, StageID: stageID,
		Publication: publication,
	})
}

type productionInvocationRequest struct {
	Version      string                `json:"version"`
	InvocationID domain.InvocationID   `json:"invocation_id"`
	RunID        domain.RunID          `json:"run_id"`
	StageID      domain.StageID        `json:"stage_id"`
	Publication  ProductionPublication `json:"publication"`
}

type productionInvocationRequestWire struct {
	Version      json.RawMessage     `json:"version,omitempty"`
	InvocationID domain.InvocationID `json:"invocation_id"`
	RunID        domain.RunID        `json:"run_id"`
	StageID      domain.StageID      `json:"stage_id"`
	Publication  json.RawMessage     `json:"publication,omitempty"`
}

type ProductionPublication struct {
	Branch       string                 `json:"branch,omitempty"`
	Title        string                 `json:"title"`
	Body         string                 `json:"body"`
	CommitAuthor ProductionCommitAuthor `json:"commit_author"`
	Recipe       string                 `json:"recipe,omitempty"`
	SourceIssue  string                 `json:"source_issue,omitempty"`
}

type ProductionCommitAuthor struct {
	AppSlug   string `json:"app_slug"`
	BotUserID int64  `json:"bot_user_id"`
}

func (a ProductionCommitAuthor) Name() string { return a.AppSlug + "[bot]" }

func (a ProductionCommitAuthor) Email() string {
	return fmt.Sprintf("%d+%s@users.noreply.github.com", a.BotUserID, a.Name())
}

func (a ProductionCommitAuthor) Validate() error {
	if a.BotUserID <= 0 || a.AppSlug == "" || len(a.AppSlug) > 34 {
		return errors.New("production commit author requires a canonical App slug and positive bot user id")
	}
	for index, char := range a.AppSlug {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') ||
			(char == '-' && index > 0 && index < len(a.AppSlug)-1) {
			continue
		}
		return fmt.Errorf("production commit author App slug %q is invalid", a.AppSlug)
	}
	return nil
}

func (p ProductionPublication) Validate() error {
	if err := p.validateRetained(); err != nil {
		return err
	}
	if err := publish.ValidateCandidateBody(p.Body); err != nil {
		return fmt.Errorf("production publication body: %w", err)
	}
	return nil
}

func (p ProductionPublication) validateRetained() error {
	if p.Branch != "" {
		if err := publicationrecord.ValidateDeclaredBranch(p.Branch, ""); err != nil {
			return fmt.Errorf("production publication: %w", err)
		}
	}
	if p.Recipe != "" && !intakePublicationRecipe(p.Recipe) {
		if p.Recipe != clientPublicationRecipeV1 && p.Recipe != clientPublicationRecipeV2 &&
			p.Recipe != clientPublicationRecipeV3 {
			return errors.New(`publication "recipe" is not an accepted recipe: ` +
				`a recipe publication sets "recipe" to "` + clientPublicationRecipeV3 + `" ` +
				`(and "source_issue" when the task is one GitHub issue URL) with no "title" or "body"; ` +
				`a literal publication sets "title" and "body" with no "recipe"`)
		}
		if keys, verb := p.presentLiteralKeys(); keys != "" {
			return fmt.Errorf(`publication mixes the recipe form and the literal form: `+
				`"recipe" belongs to the recipe form and %[1]s %[2]s to the literal form; `+
				`keep "recipe" (with "source_issue" when the task is one GitHub issue URL) and remove %[1]s, `+
				`or, when the task is not one GitHub issue URL, remove "recipe" and any "source_issue" and set both "title" and "body"`,
				keys, verb)
		}
		if p.SourceIssue != "" && (canonicalSourceIssue(p.SourceIssue) != p.SourceIssue || screenPublicationText(p.SourceIssue) != nil) {
			return errors.New("invalid publication source issue")
		}
		return p.CommitAuthor.Validate()
	}
	if p.SourceIssue != "" {
		return errors.New("literal publication cannot declare a recipe source issue")
	}
	if !utf8.ValidString(p.Title) || !utf8.ValidString(p.Body) {
		return errors.New("production publication metadata is not valid UTF-8")
	}
	if p.Title == "" || p.Title != strings.TrimSpace(p.Title) ||
		strings.ContainsAny(p.Title, "\r\n") {
		return errors.New("production publication title must be one non-empty trimmed line")
	}
	if len(p.Title) > maxProductionPublicationTitleBytes {
		return fmt.Errorf("production publication title exceeds %d bytes", maxProductionPublicationTitleBytes)
	}
	if strings.TrimSpace(p.Body) == "" {
		return errors.New("production publication body must be non-empty")
	}
	if len(p.Body) > 64<<10 {
		return errors.New("production publication body exceeds the retained metadata limit")
	}
	if err := p.CommitAuthor.Validate(); err != nil {
		return err
	}
	return nil
}

func (p ProductionPublication) presentLiteralKeys() (keys, verb string) {
	switch {
	case p.Title != "" && p.Body != "":
		return `"title" and "body"`, "belong"
	case p.Title != "":
		return `"title"`, "belongs"
	case p.Body != "":
		return `"body"`, "belongs"
	}
	return "", ""
}

type ProductionRunSpec struct {
	RunID            domain.RunID
	ProjectID        domain.ProjectID
	SpecArtifactID   domain.ArtifactID
	PolicyArtifactID domain.ArtifactID
	ResolvedPolicy   domain.ResolvedPolicy
	Publication      ProductionPublication
	WorkUnit         *domain.WorkUnitDeclarationInput
	CampaignID       domain.CampaignID
	AttemptNumber    int
	AttemptReason    string
	ParentRunID      domain.RunID
}

type ProductionRun struct {
	Run          domain.Run
	InvocationID domain.InvocationID
	StageID      domain.StageID
}

func SubmitProductionRun(ctx context.Context, st *store.Store, spec ProductionRunSpec) (ProductionRun, error) {
	return submitProductionRun(ctx, st, spec, nil)
}

func submitProductionRun(
	ctx context.Context,
	st *store.Store,
	spec ProductionRunSpec,
	specificationGrant *specificationRequest,
) (ProductionRun, error) {
	if st == nil {
		return ProductionRun{}, errors.New("submit production run: nil store")
	}
	var result ProductionRun
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		var wrote bool
		var err error
		result, wrote, err = submitProductionRunTx(ctx, tx, spec, specificationGrant, false)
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
	return result, err
}

func submitProductionRunTx(ctx context.Context, tx *store.WriteTx, spec ProductionRunSpec, specificationGrant *specificationRequest, readmit bool) (ProductionRun, bool, error) {
	if spec.RunID == "" || spec.ProjectID == "" {
		return ProductionRun{}, false, fmt.Errorf("submit production run: run and project ids are required: %w", domain.ErrEmptyID)
	}
	if spec.SpecArtifactID == "" || spec.PolicyArtifactID == "" {
		return ProductionRun{}, false, fmt.Errorf("submit production run %q: spec and policy artifact ids are required: %w",
			spec.RunID, domain.ErrEmptyID)
	}
	if err := spec.Publication.Validate(); err != nil {
		return ProductionRun{}, false, fmt.Errorf("submit production run %q: %w", spec.RunID, err)
	}
	if err := spec.ResolvedPolicy.Validate(); err != nil {
		return ProductionRun{}, false, fmt.Errorf("submit production run %q resolved policy: %w", spec.RunID, err)
	}
	if spec.ResolvedPolicy.RunID != spec.RunID {
		return ProductionRun{}, false, fmt.Errorf(
			"submit production run %q resolved policy names run %q: %w",
			spec.RunID, spec.ResolvedPolicy.RunID, domain.ErrParentKeyMismatch)
	}

	stageID, invocationID := ProductionLaneIDs(spec.RunID)
	payload, err := ProductionInvocationRequestPayload(spec.RunID, spec.Publication)
	if err != nil {
		return ProductionRun{}, false, fmt.Errorf("submit production run %q: %w", spec.RunID, err)
	}
	invocation, err := domain.NewAgentInvocation(
		invocationID, []domain.ArtifactID{spec.SpecArtifactID}, nil, 0,
	)
	if err != nil {
		return ProductionRun{}, false, fmt.Errorf("submit production run %q: %w", spec.RunID, err)
	}
	publicationReservation, err := publish.NewReservation(
		domain.ProductionPublicationInvocationID(spec.RunID), spec.RunID,
	)
	if err != nil {
		return ProductionRun{}, false, fmt.Errorf("submit production run %q publication reservation: %w", spec.RunID, err)
	}

	var (
		run        domain.Run
		runCreated bool
		wrote      bool
	)
	err = func() error {
		if err := authorizeProductionSubmission(ctx, tx, spec, specificationGrant); err != nil {
			return err
		}
		specArtifact, err := tx.GetArtifact(ctx, spec.SpecArtifactID)
		if err != nil {
			return fmt.Errorf("specification artifact %q: %w", spec.SpecArtifactID, err)
		}
		policyArtifact, err := tx.GetArtifact(ctx, spec.PolicyArtifactID)
		if err != nil {
			return fmt.Errorf("policy artifact %q: %w", spec.PolicyArtifactID, err)
		}
		if specArtifact.Type != productionSpecificationArtifactType {
			return fmt.Errorf(
				"specification artifact %q has type %q: %w",
				spec.SpecArtifactID, specArtifact.Type, domain.ErrParentKeyMismatch,
			)
		}
		if policyArtifact.Type != productionPolicyArtifactType {
			return fmt.Errorf(
				"policy artifact %q has type %q: %w",
				spec.PolicyArtifactID, policyArtifact.Type, domain.ErrParentKeyMismatch,
			)
		}
		if policyArtifact.Digest != spec.ResolvedPolicy.Digest {
			return fmt.Errorf(
				"policy artifact %q digest %q disagrees with resolved policy %q: %w",
				spec.PolicyArtifactID, policyArtifact.Digest,
				spec.ResolvedPolicy.Digest, domain.ErrParentKeyMismatch)
		}

		want := domain.Run{
			ID: spec.RunID, ProjectID: spec.ProjectID,
			SpecDigest: specArtifact.Digest, PolicyDigest: policyArtifact.Digest,
			CampaignID: spec.CampaignID, AttemptNumber: spec.AttemptNumber,
			AttemptReason: spec.AttemptReason, ParentRunID: spec.ParentRunID,
			Stages: []domain.Stage{{
				ID: stageID, RunID: spec.RunID,
				Name: productionStageName, Attempts: []domain.Attempt{},
			}},
		}
		if err := want.Validate(); err != nil {
			return err
		}
		approvalWritesAttempt := false
		if spec.CampaignID != "" && specificationGrant != nil {
			prior, priorErr := tx.GetProductionAttempt(ctx, spec.CampaignID, spec.AttemptNumber)
			if priorErr != nil && !errors.Is(priorErr, store.ErrNotFound) {
				return priorErr
			}
			approvalWritesAttempt = priorErr == nil && prior.ApprovedSpecDigest == ""
		}
		if err := authenticateProductionAttempt(ctx, tx, spec, specArtifact.Digest, specificationGrant); err != nil {
			return err
		}
		if approvalWritesAttempt {
			wrote = true
		}
		if specificationGrant != nil {
			parent, err := tx.GetRun(ctx, specificationGrant.SpecificationRunID)
			if err != nil {
				return err
			}
			want.TaskID = parent.TaskID
		}
		if spec.CampaignID != "" && spec.AttemptNumber >= 2 {
			superseded, err := supersedeEarlierAttemptFailures(
				ctx, tx, spec.CampaignID, spec.AttemptNumber, spec.AttemptReason,
			)
			if err != nil {
				return err
			}
			if superseded > 0 {
				wrote = true
			}
		}

		existing, err := tx.GetRun(ctx, spec.RunID)
		switch {
		case err == nil:
			if existing.ProjectID != want.ProjectID || existing.SpecDigest != want.SpecDigest ||
				existing.PolicyDigest != want.PolicyDigest || existing.CampaignID != want.CampaignID ||
				existing.AttemptNumber != want.AttemptNumber || existing.AttemptReason != want.AttemptReason ||
				existing.ParentRunID != want.ParentRunID {
				return fmt.Errorf("fixed bindings disagree with stored run: %w", domain.ErrImmutableTransition)
			}
			if _, ok := findProductionStage(existing); !ok {
				return fmt.Errorf("stored run has no %q stage: %w", productionStageName, domain.ErrParentKeyMismatch)
			}
			entry, markerErr := tx.GetOutbox(ctx, string(invocationID))
			if markerErr != nil {
				if errors.Is(markerErr, store.ErrNotFound) {
					return fmt.Errorf(
						"stored run has no production ownership marker: %w",
						domain.ErrImmutableTransition,
					)
				}
				return markerErr
			}
			if entry.Kind != KindProductionInvocationRequested ||
				!bytes.Equal(entry.Payload, payload) {
				return fmt.Errorf(
					"stored run has a foreign production marker: %w",
					domain.ErrImmutableTransition,
				)
			}
			storedPolicy, policyErr := tx.GetResolvedPolicy(ctx, spec.RunID)
			if policyErr != nil {
				if errors.Is(policyErr, store.ErrNotFound) {
					return fmt.Errorf(
						"stored production run has no resolved policy: %w",
						domain.ErrImmutableTransition,
					)
				}
				return policyErr
			}
			if storedPolicy.RunID != spec.ResolvedPolicy.RunID ||
				storedPolicy.Digest != spec.ResolvedPolicy.Digest ||
				!slices.Equal(storedPolicy.Keys, spec.ResolvedPolicy.Keys) {
				return fmt.Errorf(
					"stored production run has a foreign resolved policy: %w",
					domain.ErrImmutableTransition,
				)
			}
			storedInvocation, invocationErr := tx.GetAgentInvocation(ctx, invocationID)
			if invocationErr != nil {
				if errors.Is(invocationErr, store.ErrNotFound) {
					return fmt.Errorf(
						"stored production run has no agent invocation: %w",
						domain.ErrImmutableTransition,
					)
				}
				return invocationErr
			}
			if storedInvocation.ID != invocation.ID ||
				!slices.Equal(storedInvocation.InputIDs, invocation.InputIDs) ||
				storedInvocation.ConversationID != nil ||
				storedInvocation.ThroughSequence != invocation.ThroughSequence {
				return fmt.Errorf(
					"stored production run has a foreign agent invocation: %w",
					domain.ErrImmutableTransition,
				)
			}
			run = existing
		case errors.Is(err, store.ErrNotFound):
			sourceRef := domain.SpecificationSource{Kind: domain.SpecificationSourceWorkItemArtifact, WorkItemArtifactID: spec.SpecArtifactID}
			if err := tx.AssignTask(ctx, &want, &sourceRef); err != nil {
				return err
			}
			if err := tx.PutRun(ctx, want); err != nil {
				return err
			}
			run = want
			runCreated = true
			wrote = true
		default:
			return err
		}

		if runCreated {
			if err := publish.CheckInvocationAvailable(ctx, tx, publicationReservation); err != nil {
				return err
			}
			if _, err := tx.GetResolvedPolicy(ctx, spec.RunID); err == nil {
				return fmt.Errorf(
					"new production run's resolved policy already exists: %w",
					domain.ErrImmutableTransition,
				)
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if _, err := tx.GetAgentInvocation(ctx, invocationID); err == nil {
				return fmt.Errorf(
					"new production run's invocation already exists: %w",
					domain.ErrImmutableTransition,
				)
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if _, err := tx.GetOutbox(ctx, string(invocationID)); err == nil {
				return fmt.Errorf(
					"new production run's ownership marker already exists: %w",
					domain.ErrImmutableTransition,
				)
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if err := tx.PutResolvedPolicy(ctx, spec.ResolvedPolicy); err != nil {
				return err
			}
			if err := tx.PutAgentInvocation(ctx, invocation); err != nil {
				return err
			}
			entry, inserted, err := tx.EnqueueOutbox(
				ctx, string(invocationID), KindProductionInvocationRequested, payload,
			)
			if err != nil {
				return err
			}
			if !inserted || entry.Kind != KindProductionInvocationRequested ||
				!bytes.Equal(entry.Payload, payload) {
				return fmt.Errorf(
					"new production run did not create its ownership marker: %w",
					domain.ErrImmutableTransition,
				)
			}
		}
		reservationKey, err := publicationReservation.Key()
		if err != nil {
			return err
		}
		_, reservationErr := tx.GetOutbox(ctx, reservationKey)
		if reservationErr != nil && !errors.Is(reservationErr, store.ErrNotFound) {
			return reservationErr
		}
		reservationMissing := errors.Is(reservationErr, store.ErrNotFound)
		if err := publish.ClaimInvocation(ctx, tx, publicationReservation); err != nil {
			return err
		}
		if reservationMissing {
			wrote = true
		}
		if spec.WorkUnit != nil {
			declared, err := domain.NewWorkUnitDeclaration(
				*spec.WorkUnit, spec.RunID, spec.ProjectID, time.Now().UTC())
			if err != nil {
				return fmt.Errorf("work unit declaration: %w", err)
			}
			existing, declErr := tx.GetWorkUnitDeclarationByRun(ctx, spec.RunID)
			switch {
			case declErr == nil:
				want := declared
				want.DeclaredAt = existing.DeclaredAt
				if !reflect.DeepEqual(want, existing) {
					return fmt.Errorf(
						"stored work-unit declaration disagrees with the submission: %w",
						domain.ErrImmutableTransition)
				}
			case errors.Is(declErr, store.ErrNotFound):
				if !runCreated {
					return fmt.Errorf(
						"stored run was submitted without a work-unit declaration: %w",
						domain.ErrImmutableTransition)
				}
				if err := tx.RecordWorkUnitDeclaration(ctx, declared); err != nil {
					return err
				}
			default:
				return declErr
			}
		}
		if !runCreated {
			return nil
		}
		submittedAt := time.Now().UTC()
		observedInvocation := invocationID
		if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: spec.RunID, Kind: domain.MilestoneRunSubmitted,
			InvocationID: &observedInvocation, RecordedAt: submittedAt,
		}); err != nil {
			return err
		}
		if readmit {
			task, err := tx.GetTask(ctx, run.TaskID)
			if err != nil {
				return err
			}
			if !domain.TaskWIP(task) {
				cap, err := intake.ParseTaskWIPCap(spec.ResolvedPolicy)
				if err != nil {
					return err
				}
				return tx.AdmitTaskStart(ctx, spec.RunID, submittedAt, cap)
			}
		}
		return tx.RecordTaskStart(ctx, spec.RunID, submittedAt)
	}()
	if err != nil {
		return ProductionRun{}, false, fmt.Errorf("submit production run %q: %w", spec.RunID, err)
	}
	return ProductionRun{Run: run, InvocationID: invocationID, StageID: stageID}, wrote, nil
}

func authorizeProductionSubmission(
	ctx context.Context,
	tx *store.WriteTx,
	spec ProductionRunSpec,
	grant *specificationRequest,
) error {
	claim, err := tx.GetOutbox(ctx, specificationImplementationClaimKey(spec.RunID))
	if errors.Is(err, store.ErrNotFound) {
		if grant != nil {
			return fmt.Errorf("specification grant for unreserved implementation run %q: %w",
				spec.RunID, domain.ErrParentKeyMismatch)
		}
		reserved, evidenceErr := hasSpecificationReservationEvidence(ctx, &tx.ReadTx, spec.RunID)
		if evidenceErr != nil {
			return evidenceErr
		}
		if reserved {
			return fmt.Errorf("implementation run %q has damaged specification reservation state: %w",
				spec.RunID, ErrImplementationRunReserved)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if grant == nil {
		return fmt.Errorf("implementation run %q: %w", spec.RunID, ErrImplementationRunReserved)
	}
	if err := grant.validate(); err != nil {
		return fmt.Errorf("authenticate implementation reservation: %w", err)
	}
	verified, err := verifySpecificationTerminal(ctx, &tx.ReadTx, *grant)
	if err != nil {
		return fmt.Errorf("authenticate implementation reservation: %w", err)
	}
	if err := authorizeSpecificationImplementation(verified, spec.SpecArtifactID); err != nil {
		return fmt.Errorf("authenticate implementation reservation: %w", err)
	}
	if claim.Kind != KindSpecificationImplementationClaim || !claim.Dispatched() ||
		grant.ImplementationRunID != spec.RunID || grant.ProjectID != spec.ProjectID ||
		grant.PolicyArtifactID != spec.PolicyArtifactID || grant.Publication != spec.Publication ||
		grant.CampaignID != spec.CampaignID || grant.AttemptNumber != spec.AttemptNumber ||
		!sameSpecificationWorkUnit(grant.WorkUnit, spec.WorkUnit) {
		return fmt.Errorf("implementation reservation disagrees with production submission: %w",
			domain.ErrParentKeyMismatch)
	}
	return nil
}

func authenticateProductionAttempt(
	ctx context.Context,
	tx *store.WriteTx,
	spec ProductionRunSpec,
	approvedSpecDigest domain.Digest,
	grant *specificationRequest,
) error {
	if spec.CampaignID == "" {
		if spec.AttemptNumber != 0 || spec.AttemptReason != "" || spec.ParentRunID != "" {
			return fmt.Errorf("partial production attempt lineage: %w", domain.ErrProductionAttemptInconsistent)
		}
		return nil
	}
	var (
		attempt domain.ProductionAttempt
		err     error
	)
	if grant != nil {
		attempt, err = tx.ApproveProductionAttempt(ctx, spec.CampaignID, spec.AttemptNumber, approvedSpecDigest)
	} else {
		attempt, err = tx.GetProductionAttempt(ctx, spec.CampaignID, spec.AttemptNumber)
	}
	if err != nil {
		return fmt.Errorf("authenticate production attempt %s/%d: %w", spec.CampaignID, spec.AttemptNumber, err)
	}
	if grant == nil && attempt.Kind != domain.ProductionAttemptRetry {
		return fmt.Errorf("initial production attempt requires specification grant: %w", domain.ErrParentKeyMismatch)
	}
	if grant == nil && attempt.Kind == domain.ProductionAttemptRetry {
		parentRun, err := tx.GetRun(ctx, attempt.ParentRunID)
		if err != nil {
			return fmt.Errorf("load retry parent %q: %w", attempt.ParentRunID, err)
		}
		if err := tx.RequireRunWorkflowOpen(ctx, parentRun.ID); !errors.Is(err, store.ErrTaskWorkflowClosed) {
			if err != nil {
				return err
			}
			observation, err := tx.ObserveRun(ctx, attempt.ParentRunID)
			if err != nil {
				return fmt.Errorf("observe retry parent %q: %w", attempt.ParentRunID, err)
			}
			conclusion, err := AuthenticatedProductionRunConclusion(ctx, &tx.ReadTx, parentRun, observation)
			if err != nil {
				return fmt.Errorf("conclude retry parent %q: %w", attempt.ParentRunID, err)
			}
			if !conclusion.Final {
				return fmt.Errorf("retry parent %q is still live: %w", attempt.ParentRunID, domain.ErrParentKeyMismatch)
			}
		}
	}
	if grant != nil {
		if len(grant.InputArtifactIDs) == 0 {
			return fmt.Errorf("specification grant source inputs: %w", domain.ErrParentKeyMismatch)
		}
		sourceArtifact, err := tx.GetArtifact(ctx, grant.InputArtifactIDs[0])
		if err != nil {
			return fmt.Errorf("load specification source artifact: %w", err)
		}
		if attempt.SourceDigest != sourceArtifact.Digest ||
			attempt.PublicationDigest != grant.PublicationDigest ||
			attempt.SpecificationRunID != grant.SpecificationRunID {
			return fmt.Errorf("production attempt disagrees with specification grant: %w", domain.ErrParentKeyMismatch)
		}
	}
	if attempt.ImplementationRunID != spec.RunID || attempt.ApprovedSpecDigest != approvedSpecDigest ||
		attempt.ParentRunID != spec.ParentRunID || attempt.Reason != spec.AttemptReason {
		return fmt.Errorf("production attempt disagrees with run: %w", domain.ErrParentKeyMismatch)
	}
	return nil
}

func hasSpecificationReservationEvidence(
	ctx context.Context, tx *store.ReadTx, implementationRunID domain.RunID,
) (bool, error) {
	specificationRunID := domain.SpecificationRunIDForImplementation(implementationRunID)
	if _, err := tx.GetRun(ctx, specificationRunID); err == nil {
		return true, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	if _, err := tx.GetOutbox(ctx, string(specificationInvocationID(specificationRunID, 1))); err == nil {
		return true, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	for _, list := range []func(context.Context, string) ([]store.QueueEntry, error){
		tx.ListPendingOutbox,
		tx.ListDispatchedOutbox,
		tx.ListQuarantinedOutbox,
	} {
		entries, err := list(ctx, KindSpecificationInvocationRequested)
		if err != nil {
			return false, err
		}
		for _, entry := range entries {
			request, err := decodeSpecificationRequest(entry)
			if err == nil && request.ImplementationRunID == implementationRunID {
				return true, nil
			}
		}
	}
	return false, nil
}

func ProductionInvocationBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	if _, err := decodeProductionRequestWithPublication(entry, ProductionPublication.validateRetained); err != nil {
		return nil, err
	}
	return nil, nil
}

func ProductionInvocationPublication(entry store.QueueEntry) (ProductionPublication, error) {
	request, err := decodeProductionRequest(entry)
	if err != nil {
		return ProductionPublication{}, err
	}
	return request.Publication, nil
}

var (
	errProductionMarkerUnsupportedVersion = errors.New("production marker version is not supported")
	errProductionMarkerUnreadable         = errors.New("production marker cannot be authenticated")
)

func authenticateProductionMarker(
	entry store.QueueEntry, runID domain.RunID,
) (productionInvocationRequest, error) {
	request, err := decodeProductionRequest(entry)
	switch {
	case errors.Is(err, errProductionMarkerUnsupportedVersion):
		return productionInvocationRequest{}, err
	case err != nil:
		return productionInvocationRequest{}, fmt.Errorf("%w: %w", errProductionMarkerUnreadable, err)
	}
	if request.RunID != runID {
		return productionInvocationRequest{}, fmt.Errorf(
			"%w: production marker names run %q, loaded under %q: %w",
			errProductionMarkerUnreadable, request.RunID, runID, domain.ErrParentKeyMismatch,
		)
	}
	return request, nil
}

func unsupportedProductionMarkerVersion(payload []byte) string {
	var envelope struct {
		Version json.RawMessage `json:"version"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil || len(envelope.Version) == 0 {
		return ""
	}
	version := ""
	if err := json.Unmarshal(envelope.Version, &version); err != nil {
		return ""
	}
	number, ok := strings.CutPrefix(version, productionInvocationVersionNamespace)
	if !ok {
		return ""
	}
	release, err := strconv.Atoi(number)
	if err != nil || strconv.Itoa(release) != number ||
		release <= productionInvocationRequestVersionNumber {
		return ""
	}
	return version
}

func decodeProductionRequest(entry store.QueueEntry) (productionInvocationRequest, error) {
	return decodeProductionRequestWithPublication(entry, ProductionPublication.Validate)
}

func decodeProductionRequestWithPublication(
	entry store.QueueEntry, validatePublication func(ProductionPublication) error,
) (productionInvocationRequest, error) {
	if unsupported := unsupportedProductionMarkerVersion(entry.Payload); unsupported != "" {
		return productionInvocationRequest{}, fmt.Errorf("decode payload: unsupported version %q: %w",
			unsupported, errProductionMarkerUnsupportedVersion)
	}
	var wire productionInvocationRequestWire
	if err := strictjson.Decode(entry.Payload, &wire, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return productionInvocationRequest{}, errors.New("decode payload: trailing JSON value")
		}
		return productionInvocationRequest{}, fmt.Errorf("decode payload: %w", err)
	}
	if entry.Kind != KindProductionInvocationRequested {
		return productionInvocationRequest{}, fmt.Errorf(
			"intent %q has kind %q: %w", entry.IdempotencyKey, entry.Kind, domain.ErrParentKeyMismatch)
	}
	if len(wire.Version) == 0 {
		return productionInvocationRequest{}, errors.New("decode payload: version is required")
	}
	version := ""
	if err := json.Unmarshal(wire.Version, &version); err != nil || version == "" {
		return productionInvocationRequest{}, errors.New("decode payload: version must be a non-empty string")
	}
	request := productionInvocationRequest{
		Version: version, InvocationID: wire.InvocationID,
		RunID: wire.RunID, StageID: wire.StageID,
	}
	if request.InvocationID == "" || request.RunID == "" || request.StageID == "" {
		return productionInvocationRequest{}, fmt.Errorf("decode payload: required identity is empty: %w", domain.ErrEmptyID)
	}
	if version != productionInvocationRequestVersion {
		return productionInvocationRequest{}, fmt.Errorf("decode payload: unsupported version %q: %w",
			version, errProductionMarkerUnsupportedVersion)
	}
	if len(wire.Publication) == 0 || bytes.Equal(wire.Publication, []byte("null")) {
		return productionInvocationRequest{}, errors.New("decode payload: publication is required")
	}
	if err := strictjson.Decode(
		wire.Publication, &request.Publication, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return productionInvocationRequest{}, errors.New("decode payload publication: trailing JSON value")
		}
		return productionInvocationRequest{}, fmt.Errorf("decode payload publication: %w", err)
	}
	if err := validatePublication(request.Publication); err != nil {
		return productionInvocationRequest{}, fmt.Errorf("decode payload: %w", err)
	}
	if string(request.InvocationID) != entry.IdempotencyKey {
		return productionInvocationRequest{}, fmt.Errorf(
			"payload invocation_id %q disagrees with key %q: %w",
			request.InvocationID, entry.IdempotencyKey, domain.ErrParentKeyMismatch)
	}
	if request.InvocationID != productionInvocationID(request.RunID) ||
		request.StageID != productionStageID(request.RunID) {
		return productionInvocationRequest{}, fmt.Errorf(
			"payload identities disagree with lane derivation for run %q: %w",
			request.RunID, domain.ErrParentKeyMismatch)
	}
	canonical, err := json.Marshal(request)
	if err != nil {
		return productionInvocationRequest{}, fmt.Errorf("encode canonical payload: %w", err)
	}
	if !bytes.Equal(entry.Payload, canonical) {
		return productionInvocationRequest{}, fmt.Errorf(
			"payload is not the canonical %s shape: %w", request.Version, domain.ErrParentKeyMismatch)
	}
	return request, nil
}

func (e *Engine) ownsProductionRun(ctx context.Context, run domain.Run) (bool, error) {
	var transition authenticatedProductionRunTransition
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		transition, err = authenticateProductionRunTransition(ctx, tx, run.ID)
		return err
	})
	if transition.run.ID != "" {
		run = transition.run
	}
	if err == nil {
		var artifacts ArtifactStore
		if e.productionPublication != nil {
			artifacts = e.productionPublication.artifacts
		}
		err = authenticateProductionRunInput(artifacts, transition)
	}
	if err == nil && transition.production == nil {
		if releaseErr := releaseProductionQuarantine(
			ctx, e.store, e.signet, productionMarkerQuarantinePrefix, run.ID,
		); releaseErr != nil {
			return false, releaseErr
		}
		return false, releaseProductionQuarantine(
			ctx, e.store, e.signet, remediationMarkerQuarantinePrefix, run.ID)
	}
	if _, markerFailure := productionQuarantineReason(err); markerFailure {
		quarantined, quarantineErr := quarantineProductionMarker(
			ctx, e.store, e.signet, run.ID, run.ProjectID, err)
		if quarantineErr != nil {
			return false, errors.Join(
				fmt.Errorf("authenticate production marker for run %q: %w", run.ID, err),
				quarantineErr)
		}
		if quarantined {
			return false, nil
		}
		return false, fmt.Errorf("authenticate production marker for run %q: %w", run.ID, err)
	}
	if errors.Is(err, errRemediationMarkerUnreadable) {
		if quarantineErr := recordProductionQuarantine(
			ctx, e.store, e.signet, remediationMarkerQuarantinePrefix,
			run.ID, run.ProjectID, remediationQuarantineUnreadable,
		); quarantineErr != nil {
			return false, errors.Join(err, quarantineErr)
		}
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("authenticate production transition for run %q: %w", run.ID, err)
	}
	if err := releaseProductionQuarantine(
		ctx, e.store, e.signet, productionMarkerQuarantinePrefix, run.ID); err != nil {
		return false, err
	}
	return true, releaseProductionQuarantine(
		ctx, e.store, e.signet, remediationMarkerQuarantinePrefix, run.ID)
}

func (e *Engine) loadProductionBinding(ctx context.Context, request productionInvocationRequest) (invocationBinding, error) {
	var binding invocationBinding
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		binding.invocation, err = tx.GetAgentInvocation(ctx, request.InvocationID)
		if err != nil {
			return err
		}
		if binding.invocation.ConversationID != nil {
			return fmt.Errorf("production invocation %q binds conversation %q: %w",
				request.InvocationID, *binding.invocation.ConversationID, domain.ErrParentKeyMismatch)
		}
		if len(binding.invocation.InputIDs) != 1 {
			return fmt.Errorf(
				"production invocation %q has %d input artifacts, want its one specification: %w",
				request.InvocationID, len(binding.invocation.InputIDs),
				domain.ErrParentKeyMismatch,
			)
		}
		specification, err := tx.GetArtifact(ctx, binding.invocation.InputIDs[0])
		if err != nil {
			return err
		}
		binding.run, err = tx.GetRun(ctx, request.RunID)
		if err != nil {
			return err
		}
		if specification.Type != productionSpecificationArtifactType ||
			specification.Digest != binding.run.SpecDigest {
			return fmt.Errorf(
				"production invocation %q input %q is not run %q's specification: %w",
				request.InvocationID, specification.ID, binding.run.ID,
				domain.ErrParentKeyMismatch,
			)
		}
		return nil
	})
	if err != nil {
		return invocationBinding{}, err
	}
	if _, ok := findProductionStage(binding.run); !ok {
		return invocationBinding{}, fmt.Errorf("run %q has no %q stage: %w",
			binding.run.ID, productionStageName, domain.ErrParentKeyMismatch)
	}
	return binding, nil
}

type productionTerminalRecord struct {
	InvocationID domain.InvocationID  `json:"invocation_id"`
	RunID        domain.RunID         `json:"run_id"`
	StageID      domain.StageID       `json:"stage_id"`
	Status       exec.Status          `json:"status"`
	HeadSHA      string               `json:"head_sha,omitempty"`
	Artifacts    []domain.Digest      `json:"artifacts,omitempty"`
	Summary      string               `json:"summary,omitempty"`
	Cause        domain.FailureCause  `json:"cause,omitempty"`
	QuotaRefusal *domain.QuotaRefusal `json:"quota_refusal,omitempty"`
}

func decodeProductionTerminal(
	entry store.QueueEntry, run domain.Run,
) (productionTerminalRecord, error) {
	if entry.Kind != kindProductionStageTerminal {
		return productionTerminalRecord{}, fmt.Errorf("inbox row %q has kind %q: %w",
			entry.IdempotencyKey, entry.Kind, domain.ErrParentKeyMismatch)
	}
	var terminal productionTerminalRecord
	if err := strictjson.Decode(entry.Payload, &terminal, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return productionTerminalRecord{}, fmt.Errorf(
				"decode terminal record %q: trailing JSON value", entry.IdempotencyKey)
		}
		return productionTerminalRecord{}, fmt.Errorf("decode terminal record %q: %w",
			entry.IdempotencyKey, err)
	}
	stage, stageFound := productionStageForInvocation(run, terminal.InvocationID)
	switch {
	case string(terminal.InvocationID) != entry.IdempotencyKey:
		return productionTerminalRecord{}, fmt.Errorf(
			"terminal record %q names invocation %q: %w",
			entry.IdempotencyKey, terminal.InvocationID, domain.ErrParentKeyMismatch)
	case terminal.RunID != run.ID:
		return productionTerminalRecord{}, fmt.Errorf(
			"terminal record %q names run %q, attempt is on %q: %w",
			entry.IdempotencyKey, terminal.RunID, run.ID, domain.ErrParentKeyMismatch)
	case !stageFound || terminal.StageID != stage.ID:
		return productionTerminalRecord{}, fmt.Errorf(
			"terminal record %q disagrees with lane derivation for run %q: %w",
			entry.IdempotencyKey, run.ID, domain.ErrParentKeyMismatch)
	case terminal.Status != exec.StatusGone && !terminal.Status.Terminal():
		return productionTerminalRecord{}, fmt.Errorf(
			"terminal record %q carries status %q: %w",
			entry.IdempotencyKey, terminal.Status, exec.ErrInvalidStatus)
	}
	if refusal := terminal.QuotaRefusal; refusal != nil {
		if terminal.Status != exec.StatusFailed || terminal.Cause != domain.FailureCauseQuota {
			return productionTerminalRecord{}, fmt.Errorf("terminal record %q: %w",
				entry.IdempotencyKey, exec.ErrQuotaRefusalWithoutQuota)
		}
		if err := refusal.Validate(); err != nil {
			return productionTerminalRecord{}, fmt.Errorf("terminal record %q quota refusal: %w",
				entry.IdempotencyKey, err)
		}
	}
	return terminal, nil
}

func (e *Engine) acceptProductionAttempt(ctx context.Context, run domain.Run, attempt domain.Attempt) (bool, error) {
	if attempt.ID != attemptIDFor(attempt.InvocationID) {
		return false, fmt.Errorf("attempt %q disagrees with invocation %q: %w",
			attempt.ID, attempt.InvocationID, domain.ErrParentKeyMismatch)
	}
	stage, ok := productionStageForInvocation(run, attempt.InvocationID)
	if !ok || attempt.StageID != stage.ID {
		return false, fmt.Errorf("attempt binding disagrees with run: %w", domain.ErrParentKeyMismatch)
	}
	operatorFeedback := false
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		operatorFeedback, err = authenticateOperatorFeedbackAttempt(
			ctx, tx, attempt.InvocationID, run.ID, attempt.StageID,
		)
		return err
	}); err != nil {
		return false, fmt.Errorf("authenticate operator-feedback attempt: %w", err)
	}
	_, err := (&productionPublicationWorkflow{store: e.store}).loadProductionRequest(ctx, run)
	if err != nil {
		return false, err
	}

	var (
		recorded        *productionTerminalRecord
		recordedEntry   store.QueueEntry
		outcomeRecorded bool
	)
	err = e.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(ctx, string(attempt.InvocationID))
		switch {
		case err == nil:
			terminal, err := decodeProductionTerminal(entry, run)
			if err != nil {
				return err
			}
			recorded = &terminal
			recordedEntry = entry
			return nil
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		if _, outcomeErr := tx.GetExecutionOutcomeRecord(ctx, attempt.InvocationID); errors.Is(outcomeErr, store.ErrNotFound) {
			return nil
		} else if outcomeErr != nil {
			return outcomeErr
		}
		if _, itemErr := tx.GetAttentionItem(
			ctx, domain.ExecutionFailureItemID(attempt.InvocationID),
		); errors.Is(itemErr, store.ErrNotFound) {
			return nil
		} else if itemErr != nil {
			return itemErr
		}
		outcomeRecorded = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if outcomeRecorded {
		return false, nil
	}
	if recorded != nil {
		if e.productionPublication != nil {
			durable, err := e.productionPublication.authenticatesTerminal(ctx, run, *recorded)
			if err != nil {
				return false, err
			}
			if durable {
				return false, nil
			}
		}
		if recordedEntry.Settled() {
			return false, nil
		}
		if err := e.authenticateProductionTerminal(ctx, run, attempt, *recorded); err != nil {
			return false, err
		}
		if err := e.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.SettleInbox(ctx, recordedEntry.IdempotencyKey, recordedEntry.Kind, recordedEntry.Payload)
		}); err != nil {
			return false, fmt.Errorf("settle terminal record for %q: %w", attempt.InvocationID, err)
		}
		return false, nil
	}
	if e.productionPublication != nil {
		queued, err := e.productionPublication.hasQueuedCompletion(ctx, run, attempt.InvocationID)
		if err != nil {
			return false, err
		}
		if queued {
			return false, nil
		}
	}

	accepted, recordedTerminal, err := e.settleProductionAttempt(ctx, run, attempt, operatorFeedback)
	switch {
	case MutableAdmissionPolicyRefusal(err):
		if obsErr := e.observeRefusalHold(ctx, run.ID, attempt.InvocationID, err); obsErr != nil {
			return false, obsErr
		}
		return false, nil
	case err != nil:
		return false, err
	}
	if !recordedTerminal {
		if err := e.clearRefusalHold(ctx, run.ID); err != nil {
			return false, err
		}
	}
	return accepted, nil
}

func (e *Engine) settleProductionAttempt(
	ctx context.Context, run domain.Run, attempt domain.Attempt, operatorFeedback bool,
) (accepted bool, recordedTerminal bool, err error) {
	result, ready, err := e.collectTerminal(ctx, run.ID, attempt)
	lost := false
	switch {
	case errors.Is(err, ErrInvocationLost):
		lost = true
	case err != nil:
		return false, false, err
	case !ready:
		return false, false, nil
	}

	terminal := productionTerminalRecord{
		InvocationID: attempt.InvocationID, RunID: run.ID, StageID: attempt.StageID,
		Status: exec.StatusGone,
	}
	if !lost {
		terminal.Status = result.Status
		terminal.HeadSHA = result.HeadSHA
		terminal.Artifacts = result.Artifacts
		terminal.Summary = result.Summary
		terminal.Cause = productionTerminalCause(result.Status, result.Cause)
		terminal.QuotaRefusal = result.QuotaRefusal
	}
	if terminal.Status == exec.StatusCompleted {
		admission, err := e.productionAdmission(ctx, attempt.InvocationID)
		if err != nil {
			return false, false, err
		}
		if operatorFeedback {
			accepted, err = e.recordProductionTerminal(ctx, run, terminal)
			return accepted, true, err
		}
		switch admission.OperatingMode {
		case domain.ModeAttendedDev:
			accepted, err = e.recordProductionTerminal(ctx, run, terminal)
			return accepted, true, err
		case domain.ModeUnattended:
			if e.productionPublication == nil {
				return false, false, errors.New("production publication workflow is not configured")
			}
			return false, false, fmt.Errorf(
				"completed production invocation %q has no atomic publication task: %w",
				attempt.InvocationID, domain.ErrParentKeyMismatch,
			)
		}
		return false, false, fmt.Errorf("production invocation %q has invalid operating mode %q: %w",
			attempt.InvocationID, admission.OperatingMode, domain.ErrInvalidOperatingMode)
	}
	accepted, err = e.recordProductionTerminal(ctx, run, terminal)
	return accepted, true, err
}

func (e *Engine) authenticateProductionTerminal(
	ctx context.Context, run domain.Run, attempt domain.Attempt, recorded productionTerminalRecord,
) error {
	if err := e.requireProductionAdmissionRecord(ctx, attempt.InvocationID); err != nil {
		return err
	}
	result, ready, err := e.collectTerminal(ctx, run.ID, attempt)
	lost := errors.Is(err, ErrInvocationLost)
	if err != nil && !lost {
		return err
	}
	if !lost && !ready {
		return fmt.Errorf("terminal record for %q has no collectable driver outcome: %w",
			attempt.InvocationID, domain.ErrParentKeyMismatch)
	}
	actual := productionTerminalRecord{
		InvocationID: attempt.InvocationID, RunID: run.ID, StageID: attempt.StageID,
		Status: exec.StatusGone,
	}
	if !lost {
		actual.Status = result.Status
		actual.HeadSHA = result.HeadSHA
		actual.Artifacts = result.Artifacts
		actual.Summary = result.Summary
		actual.Cause = productionTerminalCause(result.Status, result.Cause)
		actual.QuotaRefusal = result.QuotaRefusal
	}
	if !sameProductionTerminal(recorded, actual) {
		return fmt.Errorf("terminal record for %q disagrees with collected outcome: %w",
			attempt.InvocationID, domain.ErrParentKeyMismatch)
	}
	return nil
}

func sameProductionTerminal(recorded, actual productionTerminalRecord) bool {
	return recorded.InvocationID == actual.InvocationID &&
		recorded.RunID == actual.RunID &&
		recorded.StageID == actual.StageID &&
		recorded.Status == actual.Status &&
		recorded.HeadSHA == actual.HeadSHA &&
		slices.Equal(recorded.Artifacts, actual.Artifacts) &&
		recorded.Summary == actual.Summary &&
		productionTerminalCause(recorded.Status, recorded.Cause) ==
			productionTerminalCause(actual.Status, actual.Cause) &&
		sameQuotaRefusal(recorded.QuotaRefusal, actual.QuotaRefusal)
}

func sameQuotaRefusal(recorded, actual *domain.QuotaRefusal) bool {
	if recorded == nil || actual == nil {
		return recorded == actual
	}
	return recorded.Window == actual.Window &&
		(recorded.ResetsAt == nil) == (actual.ResetsAt == nil) &&
		(recorded.ResetsAt == nil || recorded.ResetsAt.Equal(*actual.ResetsAt))
}

func productionTerminalCause(status exec.Status, cause domain.FailureCause) domain.FailureCause {
	if status != exec.StatusFailed {
		return cause
	}
	return domain.CanonicalFailureCause(domain.ExecutionOutcomeFailed, cause)
}

func (e *Engine) requireProductionAdmissionRecord(
	ctx context.Context, invocationID domain.InvocationID,
) error {
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionAdmissionRecord(ctx, invocationID)
		return err
	})
	if err != nil {
		return fmt.Errorf("production invocation %q has no authentic admission record: %w",
			invocationID, err)
	}
	return nil
}

func (e *Engine) requireProductionAdmissible(
	ctx context.Context, invocationID domain.InvocationID,
) error {
	_, err := e.productionAdmission(ctx, invocationID)
	return err
}

func (e *Engine) productionAdmission(
	ctx context.Context, invocationID domain.InvocationID,
) (domain.ExecutionAdmission, error) {
	found := false
	var admission domain.ExecutionAdmission
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		loaded, foundNow, err := tx.LookupExecutionAdmission(ctx, invocationID)
		admission = loaded
		found = foundNow
		return err
	})
	if err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf("production invocation %q is no longer admissible: %w",
			invocationID, err)
	}
	if !found {
		return domain.ExecutionAdmission{}, fmt.Errorf("production invocation %q has no durable admission: %w",
			invocationID, store.ErrNotFound)
	}
	return admission, nil
}

func (e *Engine) recordProductionTerminal(
	ctx context.Context, run domain.Run, terminal productionTerminalRecord,
) (bool, error) {
	return e.recordProductionTerminalWithCompletion(ctx, run, terminal, true, nil, true)
}

func (e *Engine) recordProductionTerminalWithAuthority(
	ctx context.Context,
	run domain.Run,
	terminal productionTerminalRecord,
	requireCurrentAdmission bool,
) (bool, error) {
	return e.recordProductionTerminalWithCompletion(
		ctx, run, terminal, requireCurrentAdmission, nil, false,
	)
}

func (e *Engine) recordProductionTerminalWithCompletion(
	ctx context.Context,
	run domain.Run,
	terminal productionTerminalRecord,
	requireCurrentAdmission bool,
	completion *signet.PublicationReevaluationCompletion,
	collected bool,
) (bool, error) {
	payload, err := json.Marshal(terminal)
	if err != nil {
		return false, fmt.Errorf("record terminal for %q: %w", terminal.InvocationID, err)
	}
	inserted := false
	var parked *domain.QuotaWindowHold
	var rerun string
	rerunBoundary := completion == nil && daemonRerunCandidate(run, terminal)
	_, startedHere := e.startedRoots.Load(terminal.InvocationID)
	if rerunBoundary {
		if err := runDurableTransitionHook(e.transitionHook(),
			DurableTransitionDaemonRerun, DurableTransitionBefore); err != nil {
			return false, err
		}
	}
	err = e.store.Write(ctx, func(tx *store.WriteTx) error {
		parked = nil
		rerun = ""
		if terminal.Status == exec.StatusCompleted {
			var err error
			if requireCurrentAdmission {
				_, err = tx.GetExecutionAdmission(ctx, terminal.InvocationID)
			} else {
				_, err = tx.GetExecutionAdmissionRecord(ctx, terminal.InvocationID)
			}
			if err != nil {
				return err
			}
		}
		entry, insertedNow, err := tx.RecordInbox(
			ctx, string(terminal.InvocationID), kindProductionStageTerminal, payload)
		if err != nil {
			return err
		}
		if !insertedNow {
			if entry.Kind != kindProductionStageTerminal || !bytes.Equal(entry.Payload, payload) {
				return fmt.Errorf("terminal record for %q disagrees with stored row: %w",
					terminal.InvocationID, domain.ErrImmutableTransition)
			}
		}
		inserted = insertedNow
		if insertedNow && collected {
			if err := tx.SettleInbox(ctx, entry.IdempotencyKey, entry.Kind, entry.Payload); err != nil {
				return err
			}
		}
		if insertedNow && terminal.Status == exec.StatusBlocked {
			if err := e.recordProductionQuestion(ctx, tx, run, terminal, time.Now().UTC()); err != nil {
				return err
			}
		}
		if insertedNow && terminal.Status != exec.StatusCompleted && terminal.Status != exec.StatusBlocked {
			createdAt := time.Now().UTC()
			var role domain.RoleName
			if stage, ok := productionStageForInvocation(run, terminal.InvocationID); ok {
				role, _ = wardRole(run, stage, terminal.InvocationID)
			}
			facts, err := executionFailureFacts(
				ctx, tx, terminal.InvocationID, terminal.Status, terminal.Summary,
				terminal.Cause, createdAt, domain.StageNameImplementation, role,
			)
			if err != nil {
				return err
			}
			if completion == nil {
				if parked, err = quotaParkHold(ctx, tx, e.agentSelection(), run, terminal, createdAt); err != nil {
					return err
				}
				if rerun, err = daemonRerunReason(ctx, tx, run, terminal, startedHere); err != nil {
					return err
				}
			}
			if parked == nil && rerun == "" {
				stopped, err := runTaskHasStop(ctx, &tx.ReadTx, run.ID)
				if err != nil {
					return err
				}
				if !stopped && facts != nil && e.admission != nil {
					policy, policyErr := tx.GetResolvedPolicy(ctx, run.ID)
					admission, admissionErr := tx.GetExecutionAdmissionRecord(ctx, terminal.InvocationID)
					if policyErr != nil {
						return policyErr
					}
					if admissionErr != nil {
						return admissionErr
					}
					facts.OfferedManifests = append(facts.OfferedManifests, offerableManifests(
						e.admission.environment.EnforceableEgressProfiles, policy, admission.EgressProfile,
					)...)
				}
				names, err := tx.DisplayNamesFor(ctx, run.ProjectID, domain.Subject{
					Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &run.ID,
				})
				if err != nil {
					return err
				}
				claims, err := failureTranscriptClaims(ctx, tx, facts)
				if err != nil {
					return err
				}
				var offers []domain.AlternateAgentOffer
				if selection := e.agentSelection(); !stopped && selection != nil && facts != nil && role == domain.RoleImplementer {
					offers, err = selection.alternateAgentOffers(ctx, &tx.ReadTx, alternateAgentFailure{
						taskID: run.TaskID, role: role, cause: facts.Cause, invocationID: terminal.InvocationID,
					}, createdAt)
					if err != nil {
						return err
					}
				}
				item, err := productionFailureItem(run, terminal, createdAt, facts, offers, names, claims, !stopped)
				if err != nil {
					return err
				}
				if err := tx.PutAttentionItem(ctx, item); err != nil {
					return err
				}
			}
		}
		if insertedNow {
			observed, ok := observedStatus(terminal.Status)
			if !ok {
				return fmt.Errorf("terminal status %q cannot be observed: %w",
					terminal.Status, domain.ErrParentKeyMismatch)
			}
			invocation := terminal.InvocationID
			if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
				RunID: run.ID, Kind: domain.MilestoneTerminalRecorded,
				InvocationID: &invocation, Terminal: &observed,
				RecordedAt: time.Now().UTC(),
			}); err != nil {
				return err
			}
		}
		if parked != nil {
			if err := parkProductionAttempt(ctx, tx, run, *parked, time.Now().UTC()); err != nil {
				return err
			}
		}
		if rerun != "" {
			if err := rerunProductionAttempt(ctx, tx, run, rerun); err != nil {
				return err
			}
		}
		if completion != nil {
			completionTerminal := terminal
			completionTerminal.InvocationID = completion.TerminalInvocationID
			completionTerminalPayload, err := json.Marshal(completionTerminal)
			if err != nil {
				return err
			}
			completionTerminalEntry, completionTerminalInserted, err := tx.RecordInbox(
				ctx, string(completion.TerminalInvocationID), kindProductionStageTerminal,
				completionTerminalPayload)
			if err != nil {
				return err
			}
			if completionTerminalEntry.Kind != kindProductionStageTerminal ||
				!bytes.Equal(completionTerminalEntry.Payload, completionTerminalPayload) {
				return fmt.Errorf("publication reevaluation terminal %q disagrees with stored row: %w",
					completion.TerminalInvocationID, domain.ErrImmutableTransition)
			}
			completionPayload, err := signet.EncodePublicationReevaluationCompletion(*completion)
			if err != nil {
				return err
			}
			key := signet.PublicationReevaluationCompletionKey(completion.CommandID)
			marker, markerInserted, err := tx.RecordDispatchedOutbox(
				ctx, key, signet.PublicationReevaluationCompletedKind, completionPayload)
			if err != nil {
				return err
			}
			if markerInserted != completionTerminalInserted || marker.Kind != signet.PublicationReevaluationCompletedKind ||
				!bytes.Equal(marker.Payload, completionPayload) {
				return fmt.Errorf("publication reevaluation completion %q disagrees with terminal record: %w",
					key, domain.ErrImmutableTransition)
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("record terminal for %q: %w", terminal.InvocationID, err)
	}
	e.startedRoots.Delete(terminal.InvocationID)
	if rerunBoundary {
		if err := runDurableTransitionHook(e.transitionHook(),
			DurableTransitionDaemonRerun, DurableTransitionAfter); err != nil {
			return false, err
		}
	}
	if inserted && terminal.Status != exec.StatusCompleted && terminal.Status != exec.StatusBlocked &&
		parked == nil && rerun == "" && e.inference != nil {
		e.diagnoses.Go(run.ID, func() {
			if held, err := e.store.CrashLoopHoldInForce(ctx); err != nil || held {
				return
			}
			workCtx, finish, err := e.beginTaskWork(ctx, run)
			if err != nil {
				return
			}
			defer finish()
			if err := e.claimRunDispatch(workCtx, run.ID); err != nil {
				return
			}
			_ = e.inference.DiagnoseExecutionFailure(workCtx, inference.DiagnosticInput{
				Project: string(run.ProjectID), RootLineage: string(run.ID), RunID: string(run.ID),
				FailureClass: string(terminal.Status), FailingStep: string(terminal.StageID),
				Reason: terminal.Summary,
			})
		})
	}
	return inserted && terminal.Status == exec.StatusCompleted, nil
}

func (e *Engine) recordProductionDeliveryRefusal(
	ctx context.Context,
	run domain.Run,
	stage domain.Stage,
	invocationID domain.InvocationID,
	summary string,
	cause domain.FailureCause,
) error {
	terminal := productionTerminalRecord{
		InvocationID: invocationID,
		RunID:        run.ID,
		StageID:      stage.ID,
		Status:       exec.StatusFailed,
		Summary:      "Input delivery was refused before driver start: " + summary,
	}
	return e.store.Write(ctx, func(tx *store.WriteTx) error {
		current, err := tx.GetRun(ctx, run.ID)
		if err != nil {
			return err
		}
		currentStage, ok := productionStageForInvocation(current, invocationID)
		if !ok || currentStage.ID != stage.ID || current.ProjectID != run.ProjectID {
			return domain.ErrParentKeyMismatch
		}
		hasAttempt := attemptRecorded(current, invocationID)
		admission, admissionErr := tx.GetExecutionAdmissionRecord(ctx, invocationID)
		switch {
		case admissionErr == nil && !hasAttempt:
			return fmt.Errorf("delivery refusal admission has no attempt: %w", domain.ErrParentKeyMismatch)
		case errors.Is(admissionErr, store.ErrNotFound) && hasAttempt:
			return fmt.Errorf("delivery refusal attempt has no admission: %w", domain.ErrParentKeyMismatch)
		case admissionErr != nil && !errors.Is(admissionErr, store.ErrNotFound):
			return admissionErr
		case admissionErr == nil:
			outcome := domain.ExecutionOutcome{
				InvocationID: invocationID,
				AdmissionID:  admission.ID,
				Status:       domain.ExecutionOutcomeFailed,
				Summary:      terminal.Summary,
				Cause:        cause,
				RecordedAt:   time.Now().UTC(),
			}
			stored, outcomeErr := tx.GetExecutionOutcomeRecord(ctx, invocationID)
			if outcomeErr == nil {
				outcome.RecordedAt = stored.RecordedAt
				if !reflect.DeepEqual(stored, outcome) {
					return domain.ErrImmutableTransition
				}
			} else if errors.Is(outcomeErr, store.ErrNotFound) {
				if err := tx.RecordExecutionOutcome(ctx, outcome); err != nil {
					return err
				}
			} else {
				return outcomeErr
			}
		}

		itemID := domain.ExecutionFailureItemID(invocationID)
		names, err := tx.DisplayNamesFor(ctx, current.ProjectID, domain.Subject{
			Type: domain.SubjectRun, ID: domain.SubjectID(current.ID), RunID: &current.ID,
		})
		if err != nil {
			return err
		}
		var facts *domain.ExecutionFailureFacts
		if admissionErr == nil {
			role, _ := wardRole(current, currentStage, invocationID)
			facts = &domain.ExecutionFailureFacts{
				Outcome: domain.ExecutionOutcomeFailed, Cause: cause,
				Stage: domain.StageNameImplementation, InvocationID: invocationID,
				Admitted: admittedFacts(admission, role),
			}
		}
		item, itemErr := tx.GetAttentionItem(ctx, itemID)
		if errors.Is(itemErr, store.ErrNotFound) {
			item, err = productionDeliveryRefusalItem(current, terminal, time.Now().UTC(), facts, names)
			if err != nil {
				return err
			}
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		} else if itemErr != nil {
			return itemErr
		} else {
			want, err := productionDeliveryRefusalItem(current, terminal, *item.CreatedAt, facts, names)
			if err != nil {
				return err
			}
			if want.Subject.TaskID == nil {
				want.Subject.TaskID = item.Subject.TaskID
			}
			want.DecisionSurface = item.DecisionSurface
			want.Recommendation = item.Recommendation
			want.Timing = item.Timing
			want.DisplayNames = item.DisplayNames
			if !reflect.DeepEqual(item, want) {
				return domain.ErrImmutableTransition
			}
		}
		return tx.MarkOutboxDispatched(ctx, string(invocationID))
	})
}

func productionFailureItem(
	run domain.Run, terminal productionTerminalRecord, createdAt time.Time,
	facts *domain.ExecutionFailureFacts, offers []domain.AlternateAgentOffer,
	displayNames *domain.DisplayNames, claims []domain.AgentClaim, retryCanStart bool,
) (domain.AttentionItem, error) {
	runID := run.ID
	reason := fmt.Sprintf("Unattended %s stage ended %q without an accepted result.",
		productionStageName, terminal.Status)
	if terminal.Summary != "" {
		reason += " Summary: " + terminal.Summary
	}
	actions := []domain.Action{domain.ActionDiscuss, domain.ActionStop}
	if retryCanStart && facts != nil && facts.OffersSameAgentRetry() && run.CampaignID != "" &&
		!domain.HasOperatorFeedbackInvocationPrefix(terminal.InvocationID) {
		actions = append([]domain.Action{domain.ActionRetry}, actions...)
	}
	if facts != nil && len(facts.OfferedManifests) != 0 {
		actions = append([]domain.Action{domain.ActionRetryWithCapability}, actions...)
	}
	if offers != nil {
		actions = append([]domain.Action{domain.ActionRetryWithAlternateAgent}, actions...)
	}
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        domain.ExecutionFailureItemID(terminal.InvocationID),
		ProjectID: run.ProjectID,
		Subject:   domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &runID},
		Type:      domain.AttentionExecutionFailure, Priority: domain.PriorityHigh,
		Reason:            reason,
		RequestedDecision: actions,
		ExecutionFailure:  facts,
		AlternateAgents:   offers,
		AgentClaims:       claims,
		DisplayNames:      displayNames,
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt,
		Status:    domain.StatusOpen,
	}, nil)
}

func productionDeliveryRefusalItem(
	run domain.Run, terminal productionTerminalRecord, createdAt time.Time,
	facts *domain.ExecutionFailureFacts, displayNames *domain.DisplayNames,
) (domain.AttentionItem, error) {
	item, err := productionFailureItem(run, terminal, createdAt, facts, nil, displayNames, nil, false)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	item.RequestedDecision = []domain.Action{domain.ActionAcknowledge}
	return item, item.Validate()
}

const (
	productionQuarantineUnsupportedVersion = "A stored production marker was written by a newer daemon " +
		"than this one. The run is held out of the production lane, and resumes by itself once a " +
		"daemon that can read the marker runs again."
	productionQuarantineUnreadable = "A stored production marker could not be authenticated. " +
		"The run is held out of the production lane, and resumes by itself once the marker " +
		"reconstructs again."
	productionQuarantineUnreadableTask = "A stored production publication task could not be " +
		"reconstructed by this daemon. The run's publication is held, and resumes by itself once a " +
		"daemon that can read the task runs again."
	productionQuarantineScopeConflict = "Scope-conflict evidence or its decision could not be authenticated for this candidate. " +
		"Publication is held and the required out-of-scope work remains unmet. Correct the evidence or start a new run under an approved path policy."
	productionQuarantineTaskMarker = "A stored production publication task does not match its run's " +
		"remediation record. The run's publication is held, and resumes by itself once a daemon " +
		"that can authenticate the task runs again."
)

const (
	productionMarkerQuarantinePrefix     = "production-marker-quarantined-"
	productionTaskQuarantinePrefix       = "production-task-quarantined-"
	productionScopeQuarantinePrefix      = "production-scope-quarantined-"
	productionTaskMarkerQuarantinePrefix = "production-task-marker-quarantined-"
)

func productionQuarantineItemID(runID domain.RunID) domain.ItemID {
	return productionQuarantineOccurrenceID(productionMarkerQuarantinePrefix, runID, 1)
}

func productionQuarantineReason(err error) (string, bool) {
	switch {
	case errors.Is(err, errProductionMarkerUnsupportedVersion):
		return productionQuarantineUnsupportedVersion, true
	case errors.Is(err, errProductionMarkerUnreadable):
		return productionQuarantineUnreadable, true
	}
	return "", false
}

func productionQuarantineItem(
	itemID domain.ItemID, runID domain.RunID, projectID domain.ProjectID, reason string,
	names ...*domain.DisplayNames,
) (domain.AttentionItem, error) {
	subjectRunID := runID
	var displayNames *domain.DisplayNames
	if len(names) != 0 {
		displayNames = names[0]
	}
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        itemID,
		ProjectID: projectID,
		Subject: domain.Subject{
			Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &subjectRunID,
		},
		Type: domain.AttentionExecutionFailure, Priority: domain.PriorityHigh,
		Reason:            reason,
		RequestedDecision: []domain.Action{domain.ActionStop},
		DisplayNames:      displayNames,
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: nil,
		Status:    domain.StatusOpen,
	}, nil)
}

func quarantineProductionMarker(
	ctx context.Context,
	st *store.Store,
	attention attentionService,
	runID domain.RunID,
	projectID domain.ProjectID,
	cause error,
) (bool, error) {
	reason, ok := productionQuarantineReason(cause)
	if !ok {
		return false, nil
	}
	err := recordProductionQuarantine(
		ctx, st, attention, productionMarkerQuarantinePrefix, runID, projectID, reason)
	return true, err
}

func productionQuarantineOccurrenceID(
	prefix string, runID domain.RunID, occurrence int,
) domain.ItemID {
	return domain.ItemID(fmt.Sprintf("%s%d-%s", prefix, occurrence, runID))
}

func recordProductionQuarantine(
	ctx context.Context,
	st *store.Store,
	attention attentionService,
	prefix string,
	runID domain.RunID,
	projectID domain.ProjectID,
	reason string,
) error {
	var stop *domain.TaskCancellation
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		if err := tx.RequireRunWorkflowOpen(ctx, runID); err != nil {
			return err
		}
		var err error
		stop, err = tx.StopEndingRun(ctx, runID)
		return err
	}); err != nil {
		if errors.Is(err, store.ErrTaskWorkflowClosed) {
			return nil
		}
		return err
	}
	if stop != nil {
		return nil
	}
	subject := domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID}
	names, err := displayNames(ctx, st, projectID, subject)
	if err != nil {
		return fmt.Errorf("derive quarantine display names for run %q: %w", runID, err)
	}
	for occurrence := 1; ; occurrence++ {
		itemID := productionQuarantineOccurrenceID(prefix, runID, occurrence)
		current, found, err := readProductionQuarantineItem(ctx, st, itemID)
		if err != nil {
			return fmt.Errorf("read quarantine item for run %q: %w", runID, err)
		}
		if found {
			if current.Status == domain.StatusOpen {
				return refreshProductionQuarantine(ctx, attention, current, runID, projectID, reason)
			}
			continue
		}
		item, err := productionQuarantineItem(itemID, runID, projectID, reason, names)
		if err != nil {
			return fmt.Errorf("construct quarantine item for run %q: %w", runID, err)
		}
		createdAt := time.Now().UTC()
		item.CreatedAt = &createdAt
		if err := attention.PutItem(ctx, item); err != nil {
			if errors.Is(err, store.ErrTaskWorkflowClosed) {
				return nil
			}
			if !errors.Is(err, store.ErrStaleWrite) && !errors.Is(err, store.ErrImmutableConflict) {
				return fmt.Errorf("create quarantine item for run %q: %w", runID, err)
			}
			return confirmProductionQuarantineItem(ctx, st, itemID, item, err)
		}
		return nil
	}
}

func refreshProductionQuarantine(
	ctx context.Context,
	attention attentionService,
	current domain.AttentionItem,
	runID domain.RunID,
	projectID domain.ProjectID,
	reason string,
) error {
	want, err := productionQuarantineItem(
		current.ID, runID, projectID, reason, current.DisplayNames,
	)
	if err != nil {
		return fmt.Errorf("construct quarantine item for run %q: %w", runID, err)
	}
	want.CreatedAt = current.CreatedAt
	if !sameProductionQuarantineBinding(current, want) {
		return fmt.Errorf("quarantine item %q disagrees with run %q: %w",
			current.ID, runID, domain.ErrParentKeyMismatch)
	}
	if sameProductionQuarantineNotice(current, want) {
		return nil
	}
	want.Status = domain.StatusOpen
	want.ItemVersion = current.ItemVersion + 1
	want.Timing = current.Timing
	want.ConversationID = current.ConversationID
	want.ExpiresWhen = current.ExpiresWhen
	if err := attention.PutItem(ctx, want); err != nil {
		if errors.Is(err, store.ErrStaleWrite) || errors.Is(err, store.ErrImmutableConflict) ||
			errors.Is(err, store.ErrTaskWorkflowClosed) {
			return nil
		}
		return fmt.Errorf("refresh quarantine item for run %q: %w", runID, err)
	}
	return nil
}

func sameProductionQuarantineBinding(current, want domain.AttentionItem) bool {
	return current.ProjectID == want.ProjectID && current.Type == want.Type &&
		current.Subject.Type == want.Subject.Type && current.Subject.ID == want.Subject.ID
}

func sameProductionQuarantineNotice(current, want domain.AttentionItem) bool {
	want.Subject.TaskID = current.Subject.TaskID
	normalized := current
	normalized.Status = want.Status
	normalized.ItemVersion = want.ItemVersion
	normalized.Timing = want.Timing
	normalized.DecidedAt = want.DecidedAt
	normalized.Conclusion = want.Conclusion
	normalized.ExpiresWhen = want.ExpiresWhen
	normalized.ConversationID = want.ConversationID
	normalized.Recommendation = want.Recommendation
	normalized.DecisionSurface = want.DecisionSurface
	return reflect.DeepEqual(normalized, want)
}

func confirmProductionQuarantineItem(
	ctx context.Context,
	st *store.Store,
	itemID domain.ItemID,
	want domain.AttentionItem,
	conflict error,
) error {
	current, found, err := readProductionQuarantineItem(ctx, st, itemID)
	if err != nil {
		return errors.Join(conflict, err)
	}
	if !found {
		return conflict
	}
	if !sameProductionQuarantineBinding(current, want) || current.Status != domain.StatusOpen {
		return errors.Join(conflict, fmt.Errorf(
			"quarantine item %q disagrees with this run's notice: %w",
			itemID, domain.ErrParentKeyMismatch))
	}
	want.CreatedAt = current.CreatedAt
	if !sameProductionQuarantineNotice(current, want) {
		return errors.Join(conflict, fmt.Errorf(
			"quarantine item %q disagrees with this run's notice: %w",
			itemID, domain.ErrParentKeyMismatch))
	}
	return nil
}

func productionQuarantineNoticeFor(prefix, reason string) bool {
	if prefix == launchMemoryRefusedPrefix {
		return reason != ""
	}
	if prefix == admissionConfigurationChangedPrefix {
		return reason != ""
	}
	if prefix == hostSlotsQuarantinedPrefix {
		return reason != ""
	}
	if prefix == uncordonedCheckRefusedPrefix {
		return reason != ""
	}
	if prefix == productionScopeQuarantinePrefix {
		return reason == productionQuarantineScopeConflict
	}
	if prefix == productionTaskQuarantinePrefix {
		return reason == productionQuarantineUnreadableTask
	}
	if prefix == productionTaskMarkerQuarantinePrefix {
		return reason == productionQuarantineTaskMarker
	}
	if prefix == specificationMarkerQuarantinePrefix {
		return reason == specificationQuarantineUnreadable
	}
	if prefix == specificationUnconfiguredPrefix {
		return reason == specificationUnconfiguredReason
	}
	if prefix == remediationMarkerQuarantinePrefix {
		return reason == remediationQuarantineUnreadable
	}
	if prefix == operatorFeedbackMarkerQuarantinePrefix {
		return reason == operatorFeedbackQuarantineUnreadable
	}
	return reason == productionQuarantineUnsupportedVersion ||
		reason == productionQuarantineUnreadable
}

func readProductionQuarantineItem(
	ctx context.Context, st *store.Store, itemID domain.ItemID,
) (domain.AttentionItem, bool, error) {
	var item domain.AttentionItem
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItemRecord(ctx, itemID)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return domain.AttentionItem{}, false, nil
	}
	if err != nil {
		return domain.AttentionItem{}, false, err
	}
	return item, true, nil
}

func supersedeEarlierAttemptFailures(
	ctx context.Context,
	tx *store.WriteTx,
	campaignID domain.CampaignID,
	attemptNumber int,
	reason string,
) (int, error) {
	var runIDs []domain.RunID
	for n := 1; n < attemptNumber; n++ {
		earlier, err := tx.GetProductionAttempt(ctx, campaignID, n)
		if err != nil {
			return 0, fmt.Errorf("load earlier attempt %s/%d: %w", campaignID, n, err)
		}
		for _, runID := range []domain.RunID{earlier.SpecificationRunID, earlier.ImplementationRunID} {
			if !slices.Contains(runIDs, runID) {
				runIDs = append(runIDs, runID)
			}
		}
	}
	slices.Sort(runIDs)
	supersededCount := 0
	for _, runID := range runIDs {
		items, err := tx.ListOpenAttentionItemRecordsForRun(ctx, runID)
		if err != nil {
			return 0, fmt.Errorf("list open items for earlier-attempt run %q: %w", runID, err)
		}
		for _, item := range items {
			if item.Type != domain.AttentionExecutionFailure ||
				!domain.HasExecutionFailureItemPrefix(item.ID) {
				continue
			}
			superseded := fmt.Sprintf(
				"Superseded by attempt %d of this campaign (reattempt reason: %s); no recovery choice is needed.",
				attemptNumber, reason,
			)
			item.Reason += " " + superseded
			item.ItemVersion++
			item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, time.Now().UTC(),
				fmt.Sprintf("Superseded by attempt %d of this campaign; no recovery choice is needed.", attemptNumber), nil)
			if err != nil {
				return 0, fmt.Errorf("supersede earlier-attempt failure card %q: %w", item.ID, err)
			}
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return 0, fmt.Errorf("supersede earlier-attempt failure card %q: %w", item.ID, err)
			}
			supersededCount++
		}
	}
	return supersededCount, nil
}

func releaseProductionQuarantine(
	ctx context.Context,
	st *store.Store,
	attention attentionService,
	prefix string,
	runID domain.RunID,
) error {
	for occurrence := 1; ; occurrence++ {
		itemID := productionQuarantineOccurrenceID(prefix, runID, occurrence)
		item, found, err := readProductionQuarantineItem(ctx, st, itemID)
		if err != nil {
			return fmt.Errorf("read quarantine item for run %q: %w", runID, err)
		}
		if !found {
			return nil
		}
		if item.Status != domain.StatusOpen {
			continue
		}
		if item.Type != domain.AttentionExecutionFailure ||
			item.Subject.Type != domain.SubjectRun ||
			item.Subject.ID != domain.SubjectID(runID) ||
			!productionQuarantineNoticeFor(prefix, item.Reason) {
			return nil
		}
		item.ItemVersion++
		item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, time.Now().UTC(),
			"Superseded when the hold this notice reported on ended.", nil)
		if err != nil {
			return fmt.Errorf("retire quarantine item for run %q: %w", runID, err)
		}
		if err := attention.PutItem(ctx, item); err != nil {
			if errors.Is(err, store.ErrTaskWorkflowClosed) {
				return nil
			}
			if !errors.Is(err, store.ErrStaleWrite) && !errors.Is(err, store.ErrImmutableConflict) {
				return fmt.Errorf("retire quarantine item for run %q: %w", runID, err)
			}
			return confirmProductionQuarantineRelease(ctx, st, itemID, runID, err)
		}
		return nil
	}
}

func confirmProductionQuarantineRelease(
	ctx context.Context,
	st *store.Store,
	itemID domain.ItemID,
	runID domain.RunID,
	conflict error,
) error {
	current, found, err := readProductionQuarantineItem(ctx, st, itemID)
	if err != nil {
		return errors.Join(conflict, err)
	}
	if !found || current.Status == domain.StatusOpen {
		return fmt.Errorf("retire quarantine item for run %q: %w", runID, conflict)
	}
	return nil
}

func (e *Engine) quarantinePendingProductionMarker(
	ctx context.Context, runID domain.RunID, cause error,
) (bool, error) {
	var run domain.Run
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(ctx, runID)
		return err
	}); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return quarantineProductionMarker(ctx, e.store, e.signet, run.ID, run.ProjectID, cause)
}

func findProductionStage(run domain.Run) (domain.Stage, bool) {
	for _, stage := range run.Stages {
		if stage.ID == productionStageID(run.ID) && stage.Name == productionStageName {
			return stage, true
		}
	}
	return domain.Stage{}, false
}
