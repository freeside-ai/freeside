package daemoncompose

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/intake"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	DefaultIntakeInterval = 15 * time.Minute

	intakeForgeResearchHost = "https://api.github.com"
)

var errIntakeRepositoryRebound = errors.New(
	"initiator repository name resolves to a different repository id")

var errIntakeForgeHostNotAllowed = errors.New(
	"initiator research allowlist does not admit the forge host")

var errIntakeDeferDepartureRetire = errors.New(
	"deferring departure retire until the decided start launches")

type IntakeInitiator struct {
	Repo              string
	RepositoryID      int64
	Label             string
	ProjectID         domain.ProjectID
	PolicyKeys        []domain.PolicyKey
	CommitAuthor      engine.ProductionCommitAuthor
	ExpectedCostUnits int
	ComponentCount    int
}

func (i IntakeInitiator) validate() error {
	switch {
	case i.Repo == "":
		return errors.New("intake initiator repo is required")
	case i.RepositoryID <= 0:
		return fmt.Errorf("intake initiator repository_id %d must be positive", i.RepositoryID)
	case i.Label == "":
		return errors.New("intake initiator label is required")
	case i.ProjectID == "":
		return errors.New("intake initiator project is required")
	case len(i.PolicyKeys) == 0:
		return errors.New("intake initiator policy keys are required")
	}
	return nil
}

type intakeReconciler struct {
	store        *store.Store
	blobs        *signet.BlobStore
	engine       *engine.Engine
	attention    *signet.Service
	observeLabel labelIssueObserver
	observeIssue issueObserver
	evictLabel   func(repo, label string)
	initiators   []IntakeInitiator
	gate         engine.ProjectReadinessGate
	checkClaim   func(ctx context.Context, issue domain.IssueSubjectRef) error
	now          func() time.Time
	repos        keyedrun.Group[string]
}

func (r *intakeReconciler) Run(ctx context.Context, interval time.Duration, logger *slog.Logger) error {
	if interval <= 0 {
		return fmt.Errorf("intake reconcile interval %s must be positive", interval)
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	logger = logger.With("subsystem", "label-intake")
	logger.Info("label-intake reconciler started", "interval", interval, "initiators", len(r.initiators))
	var passes sync.WaitGroup
	defer passes.Wait()
	passes.Go(func() { r.reconcile(ctx, logger) })
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			logger.Info("label-intake reconciler stopped")
			return nil
		case <-timer.C:
		}
		passes.Go(func() { r.reconcile(ctx, logger) })
		timer.Reset(interval)
	}
}

func (r *intakeReconciler) reconcile(ctx context.Context, logger *slog.Logger) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	parts := keyedrun.Partition(r.initiators, func(init IntakeInitiator) string { return init.Repo })
	_ = keyedrun.Run(&r.repos, parts, func(initiators []IntakeInitiator) error {
		r.reconcileRepo(ctx, initiators, logger)
		return nil
	})
}

func (r *intakeReconciler) reconcileRepo(ctx context.Context, initiators []IntakeInitiator, logger *slog.Logger) {
	for _, init := range initiators {
		if ctx.Err() != nil {
			return
		}
		if err := r.reconcileInitiator(ctx, init, logger); err != nil {
			if ctx.Err() != nil {
				return
			}
			if r.evictLabel != nil {
				r.evictLabel(init.Repo, init.Label)
			}
			logger.Error("label-intake initiator pass failed",
				"repo", init.Repo, "label", init.Label, "error", err)
		}
	}
}

func (r *intakeReconciler) reconcileInitiator(ctx context.Context, init IntakeInitiator, logger *slog.Logger) error {
	if err := init.validate(); err != nil {
		return err
	}
	obs, err := r.observeLabel(ctx, init.Repo, init.Label)
	if err != nil {
		return fmt.Errorf("observe labeled issues: %w", err)
	}
	if obs.RepositoryID != init.RepositoryID {
		return fmt.Errorf(
			"label scan for %s observed repository id %d, configured %d (repository rebound?): %w",
			init.Repo, obs.RepositoryID, init.RepositoryID, errIntakeRepositoryRebound)
	}
	labeledOpen := make(map[int]bool, len(obs.Issues))
	numbers := make([]int, 0, len(obs.Issues))
	for _, issue := range obs.Issues {
		if !issue.HasLabel || !strings.EqualFold(issue.State, "open") {
			continue
		}
		if !labeledOpen[issue.Number] {
			labeledOpen[issue.Number] = true
			numbers = append(numbers, issue.Number)
		}
	}
	slices.Sort(numbers)
	for _, number := range numbers {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := r.reconcilePresent(ctx, init, number); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, domain.ErrProjectNotReady) ||
				errors.Is(err, signet.ErrIssueClaimed) || errors.Is(err, signet.ErrIssueClaimUnchecked) {
				logger.Info("label-intake occurrence deferred",
					"repo", init.Repo, "label", init.Label, "issue", number, "error", err)
				continue
			}
			logger.Error("label-intake occurrence pass failed",
				"repo", init.Repo, "label", init.Label, "issue", number, "error", err)
		}
	}
	return r.reconcileDepartures(ctx, init, labeledOpen, logger)
}

func (r *intakeReconciler) reconcilePresent(ctx context.Context, init IntakeInitiator, issueNumber int) error {
	var occurrence domain.IntakeOccurrence
	if err := r.store.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		occurrence, _, err = tx.AllocateNextIntakeOccurrence(
			ctx, init.Repo, init.RepositoryID, issueNumber, init.Label, r.now())
		return err
	}); err != nil {
		return fmt.Errorf("allocate occurrence: %w", err)
	}
	return r.unlessReleased(ctx, occurrence, r.advancePresent(ctx, init, occurrence))
}

func (r *intakeReconciler) advancePresent(
	ctx context.Context, init IntakeInitiator, occurrence domain.IntakeOccurrence,
) error {
	if occurrence.Admission == nil {
		var err error
		occurrence, err = r.admit(ctx, init, occurrence)
		if err != nil {
			return fmt.Errorf("admit occurrence: %w", err)
		}
	}
	return r.decide(ctx, init, occurrence)
}

func (r *intakeReconciler) unlessReleased(
	ctx context.Context, occurrence domain.IntakeOccurrence, passErr error,
) error {
	if passErr == nil {
		return nil
	}
	released := false
	if err := r.store.Read(ctx, func(tx *store.ReadTx) error {
		current, err := tx.GetIntakeOccurrence(ctx,
			occurrence.RepositoryID, occurrence.IssueNumber, occurrence.Label, occurrence.Ordinal)
		released = err == nil && current.State == domain.IntakeOccurrenceReleased
		return err
	}); err != nil {
		return errors.Join(passErr, err)
	}
	if released {
		return nil
	}
	return passErr
}

func (r *intakeReconciler) admit(
	ctx context.Context, init IntakeInitiator, occurrence domain.IntakeOccurrence,
) (domain.IntakeOccurrence, error) {
	if r.gate != nil {
		if err := r.store.Read(ctx, func(tx *store.ReadTx) error {
			return r.gate(ctx, tx, init.ProjectID)
		}); err != nil {
			return domain.IntakeOccurrence{}, fmt.Errorf("defer occurrence: %w", err)
		}
	}
	if r.checkClaim != nil {
		if err := r.checkClaim(ctx, domain.IssueSubjectRef{
			Repo: occurrence.Repo, RepositoryID: occurrence.RepositoryID, IssueNumber: occurrence.IssueNumber,
		}); err != nil {
			return domain.IntakeOccurrence{}, fmt.Errorf("defer occurrence: %w", err)
		}
	}
	implementationRunID := intakeImplementationRunID(occurrence)
	specificationRunID, err := engine.SpecificationRunIDForImplementation(implementationRunID)
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	campaignID, err := engine.ProductionCampaignIDForImplementation(implementationRunID)
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	if err := requireForgeResearchHost(init.PolicyKeys); err != nil {
		return domain.IntakeOccurrence{}, err
	}
	policyKeys, err := r.intakePolicyKeys(ctx, init, specificationRunID)
	if err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf("resolve workflow policy: %w", err)
	}
	resolvedPolicy, err := domain.NewResolvedPolicy(specificationRunID, policyKeys)
	if err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf("resolve policy: %w", err)
	}
	if egressErr := engine.SubmittedEgressPolicy(resolvedPolicy); egressErr != nil {
		recovered := false
		if err := r.store.Read(ctx, func(tx *store.ReadTx) error {
			stored, err := tx.GetResolvedPolicy(ctx, specificationRunID)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			recovered = reflect.DeepEqual(stored, resolvedPolicy)
			return nil
		}); err != nil {
			return domain.IntakeOccurrence{}, err
		}
		if !recovered {
			return domain.IntakeOccurrence{}, egressErr
		}
	}
	workItemBody := intakeWorkItemDocument(occurrence)
	workItem, err := engine.SubmissionArtifact(domain.ArtifactKindSpecification,
		domain.Digest(contentaddr.Sum(workItemBody)), domain.EvidenceMediaTextMarkdown, int64(len(workItemBody)))
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	policyBody, err := json.Marshal(resolvedPolicy.Keys)
	if err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf("encode policy keys: %w", err)
	}
	policyArtifact, err := engine.SubmissionArtifact(domain.ArtifactKindPolicy,
		resolvedPolicy.Digest, domain.EvidenceMediaApplicationJSON, int64(len(policyBody)))
	if err != nil {
		return domain.IntakeOccurrence{}, err
	}
	publicationBody, err := json.Marshal(intakePublication(init, occurrence))
	if err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf("encode publication: %w", err)
	}
	publicationDigest := domain.Digest(contentaddr.Sum(publicationBody))
	project, err := domain.NewProject(init.ProjectID, init.Repo, init.RepositoryID)
	if err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf("project authority: %w", err)
	}
	if _, err := r.blobs.Put(workItem.Digest, bytes.NewReader(workItemBody)); err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf("store work-item bytes: %w", err)
	}
	if _, err := r.blobs.Put(policyArtifact.Digest, bytes.NewReader(policyBody)); err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf("store policy bytes: %w", err)
	}
	reservedRun := engine.NewReservedSpecificationRun(
		specificationRunID, init.ProjectID, workItem.Digest, resolvedPolicy.Digest)
	reservedRun.CampaignID = campaignID
	reservedRun.AttemptNumber = 1
	if err := r.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := engine.RegisterSubmissionArtifact(ctx, tx, workItem); err != nil {
			return err
		}
		if err := engine.RegisterSubmissionArtifact(ctx, tx, policyArtifact); err != nil {
			return err
		}
		attempt := domain.ProductionAttempt{
			CampaignID: campaignID, AttemptNumber: 1, Kind: domain.ProductionAttemptInitial,
			SourceDigest: workItem.Digest, PublicationDigest: publicationDigest, Publication: publicationBody, SpecificationRunID: specificationRunID,
			ImplementationRunID: implementationRunID,
		}
		if stored, err := tx.GetProductionAttempt(ctx, campaignID, 1); err == nil {
			attempt.Publication, attempt.PublicationDigest = stored.Publication, stored.PublicationDigest
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := tx.PutProductionAttempt(ctx, attempt); err != nil {
			return err
		}
		taskSource := domain.SpecificationSource{
			Kind:         domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{Repo: occurrence.Repo, RepositoryID: occurrence.RepositoryID, IssueNumber: occurrence.IssueNumber},
		}
		if err := tx.AssignTask(ctx, &reservedRun, &taskSource); err != nil {
			return err
		}
		if err := tx.PutRun(ctx, reservedRun); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, resolvedPolicy); err != nil {
			return err
		}
		if err := tx.RegisterProject(ctx, project); err != nil {
			return err
		}
		_, err := tx.MintIntakeDeclaration(ctx,
			occurrence.RepositoryID, occurrence.IssueNumber, occurrence.Label, occurrence.Ordinal, specificationRunID)
		return err
	}); err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf("reserve run and mint declaration: %w", err)
	}
	declaredPaths := domain.CanonicalDeclaredPaths(resolvedPolicy)
	admission, err := r.engine.AdmitProposal(ctx, engine.ProposalAdmission{
		ProjectID:       init.ProjectID,
		ProposalBatchID: intakeProposalBatchID(occurrence),
		AdmissionKey:    occurrence.ProposalAdmissionKey(),
		Kind:            domain.EffectTaskProposal,
		Parameters: domain.TaskProposalParameters{
			SubjectHandle:     domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(specificationRunID)),
			Intent:            domain.TaskProposalIntentImplement,
			ExpectedCostUnits: init.ExpectedCostUnits,
			Scope: domain.TaskProposalScope{
				ComponentCount:    max(init.ComponentCount, 1),
				DeclaredPathCount: len(declaredPaths),
			},
		},
		RequestedDecision: []domain.Action{
			domain.ActionStart, domain.ActionDecline, domain.ActionSnooze,
		},
	})
	if err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf("admit proposal: %w", err)
	}
	var bound domain.IntakeOccurrence
	if err := r.store.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		bound, err = tx.BindIntakeAdmission(ctx,
			occurrence.RepositoryID, occurrence.IssueNumber, occurrence.Label, occurrence.Ordinal,
			admission.Instance.ID, policyArtifact.ID)
		return err
	}); err != nil {
		return domain.IntakeOccurrence{}, fmt.Errorf("bind admission: %w", err)
	}
	return bound, nil
}

func (r *intakeReconciler) intakePolicyKeys(
	ctx context.Context, init IntakeInitiator, specificationRunID domain.RunID,
) ([]domain.PolicyKey, error) {
	var keys []domain.PolicyKey
	err := r.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		keys, err = engine.ResolveRunWorkflowPolicyKeys(ctx, tx, init.ProjectID, init.PolicyKeys, specificationRunID)
		return err
	})
	return keys, err
}

func (r *intakeReconciler) decide(ctx context.Context, init IntakeInitiator, occurrence domain.IntakeOccurrence) error {
	if occurrence.Admission == nil {
		return nil
	}
	specificationRunID := occurrence.Admission.Subject.SpecificationRunID
	started, err := r.specificationStarted(ctx, specificationRunID)
	if err != nil {
		return err
	}
	if started {
		return nil
	}
	decidedStart, err := r.proposalDecidedStart(ctx, occurrence.Admission.ProposalInstanceID, occurrence.Admission.ProposalDigest)
	if err != nil {
		return err
	}
	if decidedStart {
		return r.launch(ctx, occurrence)
	}
	if occurrence.Refusal != nil {
		stranded := false
		if err := r.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			_, stranded, err = strandedStart(ctx, tx, occurrence)
			return err
		}); err != nil || !stranded {
			return err
		}
		return r.store.Write(ctx, func(tx *store.WriteTx) error {
			return r.releaseStrandedStart(ctx, tx, occurrence)
		})
	}
	var resolved domain.ResolvedPolicy
	if err := r.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		resolved, err = tx.GetResolvedPolicy(ctx, specificationRunID)
		return err
	}); err != nil {
		return err
	}
	policy, err := intake.ParseIntakePolicy(resolved)
	if err != nil {
		return fmt.Errorf("parse intake policy: %w", err)
	}
	switch {
	case policy.Downgraded():
		return r.refuse(ctx, occurrence, domain.IntakeRefusalModeNotAuthorized)
	case !policy.AutoStartAuthorized():
		return nil
	default:
		return r.autoStart(ctx, init, occurrence, policy)
	}
}

func (r *intakeReconciler) autoStart(
	ctx context.Context, init IntakeInitiator, occurrence domain.IntakeOccurrence, policy intake.IntakePolicy,
) error {
	missing, stale, err := r.subjectInputStatus(ctx, occurrence)
	if err != nil {
		return err
	}
	switch {
	case missing:
		return r.refuse(ctx, occurrence, domain.IntakeRefusalSubjectInputMissing)
	case stale:
		return r.refuse(ctx, occurrence, domain.IntakeRefusalSubjectInputStale)
	}
	start := false
	if err := r.store.Write(ctx, func(tx *store.WriteTx) error {
		origin, err := originEvidence(ctx, &tx.ReadTx, occurrence)
		if err != nil {
			return err
		}
		if origin.DemotesAutoStart() {
			if err := r.releaseStrandedStart(ctx, tx, occurrence); err != nil {
				return err
			}
			_, err := tx.RecordIntakeRefusal(ctx,
				occurrence.RepositoryID, occurrence.IssueNumber, occurrence.Label, occurrence.Ordinal,
				domain.IntakeRefusalModeNotAuthorized, r.now())
			return err
		}
		reserved, err := tx.GetRun(ctx, occurrence.Admission.Subject.SpecificationRunID)
		if err != nil {
			return err
		}
		others, err := countProjectWIPTasks(ctx, &tx.ReadTx, occurrence.Admission.Subject.ProjectID, reserved.TaskID)
		if err != nil {
			return err
		}
		if policy.WIPCapExhausted(others) {
			if err := r.releaseStrandedStart(ctx, tx, occurrence); err != nil {
				return err
			}
			_, err := tx.RecordIntakeRefusal(ctx,
				occurrence.RepositoryID, occurrence.IssueNumber, occurrence.Label, occurrence.Ordinal,
				domain.IntakeRefusalWIPCapExhausted, r.now())
			return err
		}
		if err := tx.AdmitTaskStart(ctx, reserved.ID, r.now(), policy.WIPCap); err != nil {
			return err
		}
		start = true
		return nil
	}); err != nil || !start {
		return err
	}
	started, err := r.attention.StartTaskProposalUnattended(ctx,
		domain.ItemID(occurrence.Admission.ProposalInstanceID), intakeStartCommandID(occurrence))
	if err != nil {
		return fmt.Errorf("record auto_start decision: %w", err)
	}
	if !started {
		decidedStart, err := r.proposalDecidedStart(ctx,
			occurrence.Admission.ProposalInstanceID, occurrence.Admission.ProposalDigest)
		if err != nil {
			return err
		}
		if decidedStart {
			return nil
		}
		if err := r.store.Write(ctx, func(tx *store.WriteTx) error {
			reserved, err := tx.GetRun(ctx, occurrence.Admission.Subject.SpecificationRunID)
			if err != nil {
				return err
			}
			_, err = tx.ReleaseTaskStart(ctx, reserved.TaskID, r.now())
			return err
		}); err != nil {
			return fmt.Errorf("release WIP slot after non-start: %w", err)
		}
		return nil
	}
	return r.launch(ctx, occurrence)
}

func originEvidence(
	ctx context.Context, tx *store.ReadTx, occurrence domain.IntakeOccurrence,
) (intake.OriginEvidence, error) {
	mayHaveFilings, err := tx.FollowUpFilingMayHaveCreated(ctx, occurrence.RepositoryID)
	if err != nil {
		return intake.OriginEvidence{}, fmt.Errorf("intake origin evidence: %w", err)
	}
	filed, err := tx.FiledFollowUpIssue(ctx, occurrence.RepositoryID, occurrence.IssueNumber)
	if err != nil {
		return intake.OriginEvidence{}, fmt.Errorf("intake origin evidence: %w", err)
	}
	return intake.OriginEvidence{FiledByDaemon: filed != nil, RepositoryMayHaveFilings: mayHaveFilings}, nil
}

func countProjectWIPTasks(
	ctx context.Context, tx *store.ReadTx, projectID domain.ProjectID, exclude domain.TaskID,
) (int, error) {
	return tx.CountProjectWIPTasks(ctx, projectID, exclude)
}

func (r *intakeReconciler) launch(ctx context.Context, occurrence domain.IntakeOccurrence) error {
	spec, err := r.startSpec(ctx, occurrence)
	if err != nil {
		return err
	}
	if _, err := engine.SubmitSpecificationRun(ctx, r.store, spec); err != nil {
		return fmt.Errorf("submit specification run: %w", err)
	}
	return nil
}

func (r *intakeReconciler) startSpec(
	ctx context.Context, occurrence domain.IntakeOccurrence,
) (engine.SpecificationRunSpec, error) {
	specificationRunID := occurrence.Admission.Subject.SpecificationRunID
	implementationRunID := intakeImplementationRunID(occurrence)
	campaignID, err := engine.ProductionCampaignIDForImplementation(implementationRunID)
	if err != nil {
		return engine.SpecificationRunSpec{}, err
	}
	var resolved domain.ResolvedPolicy
	if err := r.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		resolved, err = tx.GetResolvedPolicy(ctx, specificationRunID)
		return err
	}); err != nil {
		return engine.SpecificationRunSpec{}, err
	}
	workItemDoc := intakeWorkItemDocument(occurrence)
	workItem, err := engine.SubmissionArtifact(domain.ArtifactKindSpecification,
		domain.Digest(contentaddr.Sum(workItemDoc)), domain.EvidenceMediaTextMarkdown, int64(len(workItemDoc)))
	if err != nil {
		return engine.SpecificationRunSpec{}, err
	}
	issue := occurrence.IssueNumber
	var attempt domain.ProductionAttempt
	if err := r.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		attempt, err = tx.GetProductionAttempt(ctx, campaignID, 1)
		return err
	}); err != nil {
		return engine.SpecificationRunSpec{}, fmt.Errorf("read admitted production attempt: %w", err)
	}
	var publication engine.ProductionPublication
	if err := json.Unmarshal(attempt.Publication, &publication); err != nil {
		return engine.SpecificationRunSpec{}, fmt.Errorf("decode admitted publication: %w", err)
	}
	if attempt.PublicationDigest == "" || domain.Digest(contentaddr.Sum(attempt.Publication)) != attempt.PublicationDigest {
		return engine.SpecificationRunSpec{}, fmt.Errorf("admitted publication disagrees with attempt: %w", domain.ErrParentKeyMismatch)
	}
	publicationDigest, publicationBytes := attempt.PublicationDigest, attempt.Publication
	if err := publication.Validate(); err != nil {
		return engine.SpecificationRunSpec{}, fmt.Errorf("validate publication: %w", err)
	}
	return engine.SpecificationRunSpec{
		SpecificationRunID:  specificationRunID,
		ImplementationRunID: implementationRunID,
		CampaignID:          campaignID,
		AttemptNumber:       1,
		ProjectID:           occurrence.Admission.Subject.ProjectID,
		SourceArtifactID:    workItem.ID,
		PolicyArtifactID:    occurrence.Admission.Subject.PolicyArtifactID,
		ResolvedPolicy:      resolved,
		Publication:         publication,
		PublicationDigest:   publicationDigest,
		PublicationBytes:    publicationBytes,
		WorkUnit: &domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged,
			BoundIssue:          &issue,
			DeclaredPaths:       domain.CanonicalDeclaredPaths(resolved),
		},
		Source: domain.SpecificationSource{
			Kind: domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{
				Repo: occurrence.Repo, RepositoryID: occurrence.RepositoryID, IssueNumber: occurrence.IssueNumber,
			},
		},
	}, nil
}

func (r *intakeReconciler) refuse(
	ctx context.Context, occurrence domain.IntakeOccurrence, reason domain.IntakeStartRefusalReason,
) error {
	return r.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := r.releaseStrandedStart(ctx, tx, occurrence); err != nil {
			return err
		}
		_, err := tx.RecordIntakeRefusal(ctx,
			occurrence.RepositoryID, occurrence.IssueNumber, occurrence.Label, occurrence.Ordinal,
			reason, r.now())
		return err
	})
}

func strandedStart(
	ctx context.Context, tx *store.ReadTx, occurrence domain.IntakeOccurrence,
) (domain.TaskID, bool, error) {
	if occurrence.Admission == nil {
		return "", false, nil
	}
	specificationRunID := occurrence.Admission.Subject.SpecificationRunID
	reserved, err := tx.GetRun(ctx, specificationRunID)
	if err != nil {
		return "", false, err
	}
	if reserved.TaskID == "" {
		return "", false, nil
	}
	task, err := tx.GetTask(ctx, reserved.TaskID)
	if err != nil {
		return "", false, err
	}
	if start := task.CurrentStart(); start == nil || start.RunID != specificationRunID || !domain.TaskWIP(task) {
		return "", false, nil
	}
	if _, err := tx.GetOutbox(ctx, engine.SpecificationDispatchMarkerKey(specificationRunID)); err == nil {
		return "", false, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", false, err
	}
	decided, err := tx.AuthenticateStartDecision(ctx,
		occurrence.Admission.ProposalInstanceID, occurrence.Admission.ProposalDigest)
	if err != nil || decided {
		return "", false, err
	}
	return task.ID, true, nil
}

func (r *intakeReconciler) releaseStrandedStart(
	ctx context.Context, tx *store.WriteTx, occurrence domain.IntakeOccurrence,
) error {
	taskID, stranded, err := strandedStart(ctx, &tx.ReadTx, occurrence)
	if err != nil || !stranded {
		return err
	}
	if _, err := tx.ReleaseTaskStart(ctx, taskID, r.now()); err != nil {
		return fmt.Errorf("release stranded start: %w", err)
	}
	return nil
}

func (r *intakeReconciler) specificationStarted(ctx context.Context, specificationRunID domain.RunID) (bool, error) {
	present, err := engine.HasSpecificationDispatchMarker(ctx, r.store, specificationRunID)
	if err != nil {
		return false, fmt.Errorf("inspect specification start: %w", err)
	}
	return present, nil
}

func (r *intakeReconciler) proposalDecidedStart(
	ctx context.Context, instanceID domain.ProposalInstanceID, admittedDigest domain.Digest,
) (bool, error) {
	decided := false
	err := r.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		decided, err = tx.AuthenticateStartDecision(ctx, instanceID, admittedDigest)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("inspect proposal decision: %w", err)
	}
	return decided, nil
}

func (r *intakeReconciler) subjectInputStatus(
	ctx context.Context, occurrence domain.IntakeOccurrence,
) (missing, stale bool, err error) {
	specificationRunID := occurrence.Admission.Subject.SpecificationRunID
	workItemDoc := intakeWorkItemDocument(occurrence)
	workItem, err := engine.SubmissionArtifact(domain.ArtifactKindSpecification,
		domain.Digest(contentaddr.Sum(workItemDoc)), domain.EvidenceMediaTextMarkdown, int64(len(workItemDoc)))
	if err != nil {
		return false, false, err
	}
	readErr := r.store.Read(ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(ctx, specificationRunID)
		if err != nil {
			return err
		}
		policyArtifact, err := tx.GetArtifact(ctx, occurrence.Admission.Subject.PolicyArtifactID)
		if errors.Is(err, store.ErrNotFound) {
			missing = true
			return nil
		}
		if err != nil {
			return err
		}
		if policyArtifact.Type != domain.ArtifactKindPolicy ||
			policyArtifact.Digest != occurrence.Admission.Subject.ResolvedPolicyDigest {
			stale = true
			return nil
		}
		source, err := tx.GetArtifact(ctx, workItem.ID)
		if errors.Is(err, store.ErrNotFound) {
			missing = true
			return nil
		}
		if err != nil {
			return err
		}
		if source.Type != domain.ArtifactKindSpecification || source.Digest != run.SpecDigest {
			stale = true
		}
		return nil
	})
	if readErr != nil {
		return false, false, fmt.Errorf("inspect subject input: %w", readErr)
	}
	return missing, stale, nil
}

func (r *intakeReconciler) reconcileDepartures(
	ctx context.Context, init IntakeInitiator, labeledOpen map[int]bool, logger *slog.Logger,
) error {
	var present []domain.IntakeOccurrence
	if err := r.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		present, err = tx.ListPresentIntakeOccurrences(ctx, init.RepositoryID, init.Label)
		return err
	}); err != nil {
		return fmt.Errorf("list present occurrences: %w", err)
	}
	for _, occurrence := range present {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if labeledOpen[occurrence.IssueNumber] {
			continue
		}
		if launched, err := r.launchDecidedDeparture(ctx, init, occurrence); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if r.unlessReleased(ctx, occurrence, err) == nil {
				continue
			}
			logger.Error("label-intake departed start launch failed",
				"repo", init.Repo, "label", init.Label, "issue", occurrence.IssueNumber, "error", err)
			continue
		} else if launched {
			logger.Info("label-intake launched a departed decided start before retiring",
				"repo", init.Repo, "label", init.Label, "issue", occurrence.IssueNumber)
		}
		if err := r.unlessReleased(ctx, occurrence, r.advanceDeparture(ctx, occurrence)); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, errIntakeDeferDepartureRetire) {
				logger.Info("label-intake deferring departure until the decided start launches",
					"repo", init.Repo, "label", init.Label, "issue", occurrence.IssueNumber)
				continue
			}
			logger.Error("label-intake departure failed",
				"repo", init.Repo, "label", init.Label, "issue", occurrence.IssueNumber, "error", err)
		}
	}
	return nil
}

func (r *intakeReconciler) advanceDeparture(ctx context.Context, occurrence domain.IntakeOccurrence) error {
	issueObs, err := r.observeIssue(ctx, occurrence.Repo, occurrence.IssueNumber)
	if err != nil {
		return fmt.Errorf("observe departed issue: %w", err)
	}
	reason := domain.IntakeSupersededLabelRemoved
	state := domain.IntakeOccurrenceAbsent
	if strings.EqualFold(issueObs.State, "closed") {
		reason = domain.IntakeSupersededIssueClosed
		state = domain.IntakeOccurrenceClosed
	}
	return r.store.Write(ctx, func(tx *store.WriteTx) error {
		if occurrence.Admission == nil {
			_, err := tx.RecordIntakeObservation(ctx,
				occurrence.RepositoryID, occurrence.IssueNumber, occurrence.Label, occurrence.Ordinal,
				state, r.now())
			return err
		}
		decided, err := tx.AuthenticateStartDecision(ctx,
			occurrence.Admission.ProposalInstanceID, occurrence.Admission.ProposalDigest)
		if err != nil {
			return err
		}
		if decided {
			if _, err := tx.GetOutbox(ctx,
				engine.SpecificationDispatchMarkerKey(occurrence.Admission.Subject.SpecificationRunID)); errors.Is(err, store.ErrNotFound) {
				return errIntakeDeferDepartureRetire
			} else if err != nil {
				return err
			}
		} else if err := r.releaseStrandedStart(ctx, tx, occurrence); err != nil {
			return err
		}
		_, err = tx.SupersedeIntakeProposal(ctx,
			occurrence.RepositoryID, occurrence.IssueNumber, occurrence.Label, occurrence.Ordinal,
			reason, state, r.now())
		return err
	})
}

func (r *intakeReconciler) launchDecidedDeparture(
	ctx context.Context, init IntakeInitiator, occurrence domain.IntakeOccurrence,
) (bool, error) {
	if occurrence.Admission == nil {
		return false, nil
	}
	started, err := r.specificationStarted(ctx, occurrence.Admission.Subject.SpecificationRunID)
	if err != nil || started {
		return false, err
	}
	decidedStart, err := r.proposalDecidedStart(ctx, occurrence.Admission.ProposalInstanceID, occurrence.Admission.ProposalDigest)
	if err != nil || !decidedStart {
		return false, err
	}
	if err := r.launch(ctx, occurrence); err != nil {
		return false, err
	}
	return true, nil
}

func intakeImplementationRunID(occurrence domain.IntakeOccurrence) domain.RunID {
	return domain.IntakeImplementationRunID(occurrence)
}

func intakeProposalBatchID(occurrence domain.IntakeOccurrence) domain.ProposalBatchID {
	sum := sha256.Sum256([]byte("freeside.label-intake.batch/v1\x00" + occurrence.UpstreamEventID()))
	return domain.ProposalBatchID("batch-label-intake-" + hex.EncodeToString(sum[:]))
}

func intakeStartCommandID(occurrence domain.IntakeOccurrence) string {
	sum := sha256.Sum256([]byte("freeside.label-intake.start-command/v1\x00" + occurrence.UpstreamEventID()))
	return "cmd-label-intake-start-" + hex.EncodeToString(sum[:])
}

func intakeWorkItemDocument(occurrence domain.IntakeOccurrence) []byte {
	return []byte(fmt.Sprintf(
		"# Freeside label-initiator work item\n\n"+
			"This specification run was initiated by the presence of an initiator label on a\n"+
			"repository issue. It carries only the issue coordinates below. The issue's own\n"+
			"title, body, and comments are not included here and enter specification only as\n"+
			"specifier-fetched research, never as authority.\n\n"+
			"- repository: %s\n"+
			"- repository_id: %d\n"+
			"- issue: %d\n"+
			"- initiator_label: %s\n",
		occurrence.Repo, occurrence.RepositoryID, occurrence.IssueNumber, occurrence.Label))
}

func intakePublication(init IntakeInitiator, occurrence domain.IntakeOccurrence) engine.ProductionPublication {
	publication := intakeLiteralPublication(init, occurrence)
	publication.Recipe = engine.IntakePublicationRecipeV2
	return publication
}

func intakeLiteralPublication(init IntakeInitiator, occurrence domain.IntakeOccurrence) engine.ProductionPublication {
	return engine.ProductionPublication{
		Title: fmt.Sprintf("Address %s#%d", occurrence.Repo, occurrence.IssueNumber),
		Body: fmt.Sprintf(
			"Automated resolution of issue #%d in %s, initiated by a repository label. "+
				"The implementation is derived from the specified specification, not the issue text.",
			occurrence.IssueNumber, occurrence.Repo),
		CommitAuthor: init.CommitAuthor,
	}
}

func requireForgeResearchHost(keys []domain.PolicyKey) error {
	for _, key := range keys {
		if key.Key != specify.PolicyResearchAllowlist {
			continue
		}
		for _, host := range strings.Split(key.Value, ",") {
			if strings.TrimSpace(host) == intakeForgeResearchHost {
				return nil
			}
		}
		return fmt.Errorf("initiator research allowlist omits the forge host %s: %w",
			intakeForgeResearchHost, errIntakeForgeHostNotAllowed)
	}
	return fmt.Errorf("initiator policy has no %s key: %w",
		specify.PolicyResearchAllowlist, errIntakeForgeHostNotAllowed)
}
