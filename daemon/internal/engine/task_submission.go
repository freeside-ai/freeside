package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ManualInitiator struct {
	PolicyKeys   []domain.PolicyKey
	CommitAuthor ProductionCommitAuthor
}

type TaskSubmitter struct {
	blobs     *signet.BlobStore
	initiator func(domain.ProjectID) (ManualInitiator, bool)
	gate      ProjectReadinessGate
}

func NewTaskSubmitter(
	blobs *signet.BlobStore, initiator func(domain.ProjectID) (ManualInitiator, bool), gate ProjectReadinessGate,
) *TaskSubmitter {
	return &TaskSubmitter{blobs: blobs, initiator: initiator, gate: gate}
}

func (t *TaskSubmitter) SubmitTask(ctx context.Context, tx *store.WriteTx, in signet.TaskSubmissionInput) (signet.TaskSubmissionResult, error) {
	return t.submit(ctx, tx, in, clientPublicationRecipeV3)
}

func (t *TaskSubmitter) submit(ctx context.Context, tx *store.WriteTx, in signet.TaskSubmissionInput, recipe string) (signet.TaskSubmissionResult, error) {
	if t.blobs == nil {
		return signet.TaskSubmissionResult{}, errors.New("task submitter has no blob store")
	}
	operatorName := in.OperatorName
	if operatorName != "" {
		var nameErr error
		if operatorName, nameErr = operatorTaskName(operatorName); nameErr != nil {
			return signet.TaskSubmissionResult{}, fmt.Errorf("submit task: %w: %w", signet.ErrInvalidSubmitTaskPayload, nameErr)
		}
	}
	identity, err := submissionIdentity(in.Origin, in.CommandID)
	if err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	sourceArtifact, err := SubmissionArtifact(
		domain.ArtifactKindSpecification, in.SourceDigest, domain.EvidenceMediaTextMarkdown, int64(len(in.Source)))
	if err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	if in.RefuseUnfinishedDuplicate {
		if err := refuseUnfinishedDuplicateSource(ctx, &tx.ReadTx, in.ProjectID, sourceArtifact.ID); err != nil {
			return signet.TaskSubmissionResult{}, err
		}
	}
	if err := RegisterSubmissionArtifact(ctx, tx, sourceArtifact); err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	if t.initiator == nil {
		return signet.TaskSubmissionResult{}, fmt.Errorf("client submission has no configured policy: %w", store.ErrNotFound)
	}
	init, ok := t.initiator(in.ProjectID)
	if !ok {
		return signet.TaskSubmissionResult{}, fmt.Errorf("project %q has no configured submission policy: %w", in.ProjectID, store.ErrNotFound)
	}
	publication := ProductionPublication{
		Recipe:       recipe,
		SourceIssue:  TaskSourceIssue(in.Source),
		CommitAuthor: init.CommitAuthor,
	}
	if err := publication.Validate(); err != nil {
		return signet.TaskSubmissionResult{}, fmt.Errorf("compose submission publication: %w", err)
	}
	publicationBytes, err := json.Marshal(publication)
	if err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	publicationDigest := domain.Digest(contentaddr.Sum(publicationBytes))
	policyKeys, err := ResolveWorkflowPolicyKeys(ctx, &tx.ReadTx, in.ProjectID, init.PolicyKeys)
	if err != nil {
		return signet.TaskSubmissionResult{}, fmt.Errorf("resolve workflow policy: %w", err)
	}
	policyKeysDigest, err := (domain.ResolvedPolicy{Keys: policyKeys}).ComputeDigest()
	if err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	implementationRunID := ManualSubmissionRunID(identity, in.ProjectID, in.SourceDigest, policyKeysDigest, publicationDigest, "")
	specificationRunID, err := SpecificationRunIDForImplementation(implementationRunID)
	if err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	campaignID, err := ProductionCampaignIDForImplementation(implementationRunID)
	if err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	resolvedPolicy, err := domain.NewResolvedPolicy(specificationRunID, policyKeys)
	if err != nil {
		return signet.TaskSubmissionResult{}, fmt.Errorf("resolve submission policy: %w", err)
	}
	if err := SubmittedPathBoundary(resolvedPolicy); err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	if err := SubmittedEgressPolicy(resolvedPolicy); err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	policyBytes, err := json.Marshal(resolvedPolicy.Keys)
	if err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	if _, err := t.blobs.Put(resolvedPolicy.Digest, bytes.NewReader(policyBytes)); err != nil {
		return signet.TaskSubmissionResult{}, fmt.Errorf("store submission policy: %w", err)
	}
	policyArtifact, err := SubmissionArtifact(
		domain.ArtifactKindPolicy, resolvedPolicy.Digest, domain.EvidenceMediaApplicationJSON, int64(len(policyBytes)))
	if err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	if err := RegisterSubmissionArtifact(ctx, tx, policyArtifact); err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	workUnit := &domain.WorkUnitDeclarationInput{
		CompletionCriterion: domain.CompletionBoundPRMerged,
		DependsOnIssues:     in.DependsOnIssues,
		DeclaredPaths:       domain.CanonicalDeclaredPaths(resolvedPolicy),
	}
	submitted, err := SubmitSpecificationRunTx(ctx, tx, SpecificationRunSpec{
		ManualSubmission: &domain.ManualSubmission{
			Identity: identity, ProjectID: in.ProjectID, SourceArtifactID: sourceArtifact.ID,
			SourceDigest: in.SourceDigest, RequestDigest: in.RequestDigest, ImplementationRunID: implementationRunID,
			TaskLines: in.TaskLines,
		},
		SpecificationRunID:  specificationRunID,
		ImplementationRunID: implementationRunID,
		ProjectID:           in.ProjectID,
		SourceArtifactID:    sourceArtifact.ID,
		SourceBytes:         in.Source,
		PolicyArtifactID:    policyArtifact.ID,
		ResolvedPolicy:      resolvedPolicy,
		Publication:         publication,
		PublicationDigest:   publicationDigest,
		WorkUnit:            workUnit,
		CampaignID:          campaignID,
		AttemptNumber:       1,
		OperatorName:        operatorName,
		Source:              domain.SpecificationSource{Kind: domain.SpecificationSourceWorkItemArtifact, WorkItemArtifactID: sourceArtifact.ID},
	}, t.gate)
	if err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	task, err := tx.GetTask(ctx, submitted.Run.TaskID)
	if err != nil {
		return signet.TaskSubmissionResult{}, err
	}
	for _, line := range in.TaskLines {
		if _, err := tx.AppendTaskLine(ctx, domain.TaskLineInput{
			TaskID: task.ID, Role: line.Role, Selection: line.Selection,
			Source: domain.TaskLineSourceSubmitTask, SetBy: in.CommandID,
		}, task.CreatedAt); err != nil {
			return signet.TaskSubmissionResult{}, fmt.Errorf("record task line: %w", err)
		}
	}
	if err := tx.PutTaskAttachments(ctx, task.ID, in.Attachments); err != nil {
		return signet.TaskSubmissionResult{}, fmt.Errorf("record task attachments: %w", err)
	}
	return signet.TaskSubmissionResult{TaskID: task.ID, SpecificationRunID: submitted.Run.ID, Name: task.Name}, nil
}

func RefuseUnfinishedDuplicate(
	ctx context.Context, tx *store.ReadTx, project domain.ProjectID, source []byte,
) error {
	artifact, err := SubmissionArtifact(domain.ArtifactKindSpecification,
		domain.Digest(contentaddr.Sum(source)), domain.EvidenceMediaTextMarkdown, int64(len(source)))
	if err != nil {
		return err
	}
	return refuseUnfinishedDuplicateSource(ctx, tx, project, artifact.ID)
}

func refuseUnfinishedDuplicateSource(
	ctx context.Context, tx *store.ReadTx, project domain.ProjectID, source domain.ArtifactID,
) error {
	tasks, err := tx.ListTasks(ctx)
	if err != nil {
		return err
	}
	deleted, err := tx.DeletedTaskIDs(ctx)
	if err != nil {
		return err
	}
	for _, row := range tasks {
		task := row.Value
		if !deleted[task.ID] && task.ProjectID == project && task.Source != nil && task.Source.WorkItemArtifactID == source &&
			task.DisplayLifecycle(nil) == nil {
			return &signet.UnfinishedDuplicateError{TaskID: task.ID}
		}
	}
	return nil
}

func submissionIdentity(origin domain.TaskSubmissionOrigin, commandID string) (string, error) {
	switch origin {
	case domain.TaskSubmissionOriginDevice:
		return "client:" + commandID, nil
	case domain.TaskSubmissionOriginDaemon:
		if !strings.HasPrefix(commandID, "daemon:") {
			return "", fmt.Errorf("daemon submission %q is outside the daemon namespace: %w",
				commandID, domain.ErrTaskSubmissionOriginMismatch)
		}
		return commandID, nil
	}
	return "", fmt.Errorf("submit task origin %q: %w", origin, domain.ErrInvalidTaskSubmissionOrigin)
}
