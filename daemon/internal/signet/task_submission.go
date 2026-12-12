package signet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type TaskSubmitter interface {
	SubmitTask(ctx context.Context, tx *store.WriteTx, in TaskSubmissionInput) (TaskSubmissionResult, error)
}

type TaskSubmissionInput struct {
	CommandID     string
	Origin        domain.TaskSubmissionOrigin
	RequestDigest domain.Digest
	ProjectID     domain.ProjectID
	Source        []byte
	SourceDigest  domain.Digest
	OperatorName  string
	TaskLines     []domain.TaskLineChoice
	Attachments   []domain.TaskAttachment

	RefuseUnfinishedDuplicate bool
}

type UnfinishedDuplicateError struct {
	TaskID domain.TaskID
}

func (e *UnfinishedDuplicateError) Error() string {
	return fmt.Sprintf("unfinished task %s in this project already holds the same source", e.TaskID)
}

type TaskSubmissionResult struct {
	TaskID             domain.TaskID
	SpecificationRunID domain.RunID
	Name               domain.DisplayName
}

func (s *Service) submitTask(ctx context.Context, in ClientCommand) (CommandResult, error) {
	p := in.SubmitTask
	if p.ProjectID == "" || p.Source == "" {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrInvalidSubmitTaskPayload)
	}
	if in.ExpectedEntityVersion != 0 {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrInvalidSubmitTaskPayload)
	}
	if s.blobs == nil || s.taskSubmitter == nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrTaskSubmissionUnavailable)
	}
	lines, err := canonicalTaskLines(p.TaskLines)
	if err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w: %w", in.CommandID, ErrInvalidSubmitTaskPayload, err)
	}
	requestedLines := p.TaskLines
	p.TaskLines = lines
	if p.Attachments != nil && len(p.Attachments) == 0 {
		return CommandResult{}, fmt.Errorf("submit command %q: %w: %w", in.CommandID, ErrInvalidSubmitTaskPayload, errEmptyAttachments)
	}
	attachments, err := ResolveTaskAttachments(s.blobs, p.Attachments)
	if err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, err)
	}
	source := []byte(p.Source)
	digest := domain.Digest(contentaddr.Sum(source))
	requestBytes, err := json.Marshal(struct {
		Device  domain.DeviceID
		Payload SubmitTaskPayload
	}{in.DeviceID, p})
	if err != nil {
		return CommandResult{}, err
	}
	requestDigest := domain.Digest(contentaddr.Sum(requestBytes))
	if _, err := s.blobs.Put(digest, bytes.NewReader(source)); err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q store source: %w", in.CommandID, err)
	}
	var result CommandResult
	err = s.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := gateSubmitTaskScope(ctx, tx, in.DeviceID, p); err != nil {
			return fmt.Errorf("submit command %q: %w", in.CommandID, err)
		}
		if recorded, snap, getErr := tx.GetTaskSubmissionSnapshot(ctx, in.CommandID); getErr == nil {
			original, err := tx.TaskSubmissionRequestDigest(ctx, in.CommandID)
			if err != nil {
				return err
			}
			if recorded.Origin != domain.TaskSubmissionOriginDevice || recorded.DeviceID == nil ||
				*recorded.DeviceID != in.DeviceID || recorded.ProjectID != p.ProjectID ||
				recorded.SourceDigest != digest || (original != "" && original != requestDigest) ||
				(original == "" && (len(p.TaskLines) != 0 || len(p.Attachments) != 0 || p.RefuseUnfinishedDuplicate)) {
				return fmt.Errorf("submit command %q: %w", in.CommandID, store.ErrImmutableConflict)
			}
			record := recorded
			result = CommandResult{Submission: &record, Revision: snap.AsOfRevision}
			return errReplay
		} else if !errors.Is(getErr, store.ErrNotFound) {
			return getErr
		}
		if err := gateActiveCommandSender(ctx, tx, in.DeviceID, domain.CommandKindSubmitTask); err != nil {
			return err
		}
		if err := validateLineSelections(ctx, &tx.ReadTx, requestedLines); err != nil {
			return fmt.Errorf("submit command %q: %w", in.CommandID, err)
		}
		outcome, err := s.taskSubmitter.SubmitTask(ctx, tx, TaskSubmissionInput{
			CommandID: in.CommandID, Origin: domain.TaskSubmissionOriginDevice, RequestDigest: requestDigest,
			ProjectID: p.ProjectID, Source: source, SourceDigest: digest, OperatorName: p.Name,
			TaskLines: p.TaskLines, Attachments: attachments,
			RefuseUnfinishedDuplicate: p.RefuseUnfinishedDuplicate,
		})
		if err != nil {
			return err
		}
		submission := domain.TaskSubmission{
			CommandID: in.CommandID, Origin: domain.TaskSubmissionOriginDevice,
			DeviceID: &in.DeviceID, ProjectID: p.ProjectID,
			SourceDigest: digest, TaskID: outcome.TaskID, SpecificationRunID: outcome.SpecificationRunID,
			Name: outcome.Name, TaskLines: p.TaskLines,
		}
		if err := tx.PutTaskSubmissionRequest(ctx, submission, requestDigest); err != nil {
			return err
		}
		recorded, snap, err := tx.GetTaskSubmissionSnapshot(ctx, in.CommandID)
		if err != nil {
			return err
		}
		result = CommandResult{Submission: &recorded, Revision: snap.AsOfRevision}
		return nil
	})
	if err != nil && !errors.Is(err, errReplay) {
		return CommandResult{}, err
	}
	return result, nil
}

func (s *Service) SubmitImageRepairTask(
	ctx context.Context, projectID domain.ProjectID, refusalID domain.Digest,
) (domain.TaskSubmission, error) {
	if s.blobs == nil || s.taskSubmitter == nil {
		return domain.TaskSubmission{}, fmt.Errorf("submit image repair task: %w", ErrTaskSubmissionUnavailable)
	}
	var refusal domain.ImageUpkeepRefusal
	if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		refusal, err = tx.GetImageUpkeepRefusal(ctx, refusalID)
		return err
	}); err != nil {
		return domain.TaskSubmission{}, fmt.Errorf("submit image repair task: %w", err)
	}
	if refusal.Class != domain.ImageUpkeepRefusalRepair {
		return domain.TaskSubmission{}, fmt.Errorf("submit image repair task for refusal %s of class %q: %w",
			refusal.ID, refusal.Class, store.ErrDaemonSubmissionUnsourced)
	}
	source, err := refusal.Preimage()
	if err != nil {
		return domain.TaskSubmission{}, err
	}
	commandID := domain.ImageUpkeepSubmissionIdentity(refusal.ID)
	requestBytes, err := json.Marshal(struct {
		Origin    domain.TaskSubmissionOrigin
		ProjectID domain.ProjectID
		RefusalID domain.Digest
	}{domain.TaskSubmissionOriginDaemon, projectID, refusal.ID})
	if err != nil {
		return domain.TaskSubmission{}, err
	}
	requestDigest := domain.Digest(contentaddr.Sum(requestBytes))
	if _, err := s.blobs.Put(refusal.ID, bytes.NewReader(source)); err != nil {
		return domain.TaskSubmission{}, fmt.Errorf("submit image repair task store source: %w", err)
	}
	var submission domain.TaskSubmission
	err = s.store.Write(ctx, func(tx *store.WriteTx) error {
		if recorded, getErr := tx.GetTaskSubmission(ctx, commandID); getErr == nil {
			original, err := tx.TaskSubmissionRequestDigest(ctx, commandID)
			if err != nil {
				return err
			}
			if recorded.Origin != domain.TaskSubmissionOriginDaemon || recorded.ProjectID != projectID ||
				recorded.SourceDigest != refusal.ID || original != requestDigest {
				return fmt.Errorf("submit image repair task %q: %w", commandID, store.ErrImmutableConflict)
			}
			submission = recorded
			return errReplay
		} else if !errors.Is(getErr, store.ErrNotFound) {
			return getErr
		}
		open, found, err := OpenImageRepairTask(ctx, &tx.ReadTx, refusal)
		if err != nil {
			return err
		}
		if found {
			submission, err = tx.GetTaskSubmission(ctx, domain.ImageUpkeepSubmissionIdentity(open.RefusalID))
			if err != nil {
				return err
			}
			return errReplay
		}
		outcome, err := s.taskSubmitter.SubmitTask(ctx, tx, TaskSubmissionInput{
			CommandID: commandID, Origin: domain.TaskSubmissionOriginDaemon, RequestDigest: requestDigest,
			ProjectID: projectID, Source: source, SourceDigest: refusal.ID,
			OperatorName: "Repair the project image at " + refusal.TipSHA[:12],
		})
		if err != nil {
			return err
		}
		submission = domain.TaskSubmission{
			CommandID: commandID, Origin: domain.TaskSubmissionOriginDaemon, ProjectID: projectID,
			SourceDigest: refusal.ID, TaskID: outcome.TaskID, SpecificationRunID: outcome.SpecificationRunID,
			Name: outcome.Name,
		}
		return tx.PutTaskSubmissionRequest(ctx, submission, requestDigest)
	})
	if err != nil && !errors.Is(err, errReplay) {
		return domain.TaskSubmission{}, err
	}
	return submission, nil
}

func (s *Service) SubmitAgentBaseBumpTask(
	ctx context.Context, projectID domain.ProjectID, occurrence domain.ScheduleEvent,
) (domain.TaskSubmission, error) {
	if s.blobs == nil || s.taskSubmitter == nil {
		return domain.TaskSubmission{}, fmt.Errorf("submit agent base bump task: %w", ErrTaskSubmissionUnavailable)
	}
	commandID := domain.AgentBaseBumpSubmissionIdentity(
		occurrence.ScheduleID, occurrence.Generation, occurrence.NominalFireAt)
	source := domain.AgentBaseBumpTaskSource()
	sourceDigest := domain.AgentBaseBumpSourceDigest()
	requestBytes, err := json.Marshal(struct {
		Origin    domain.TaskSubmissionOrigin
		ProjectID domain.ProjectID
		CommandID string
	}{domain.TaskSubmissionOriginDaemon, projectID, commandID})
	if err != nil {
		return domain.TaskSubmission{}, err
	}
	requestDigest := domain.Digest(contentaddr.Sum(requestBytes))
	if _, err := s.blobs.Put(sourceDigest, bytes.NewReader(source)); err != nil {
		return domain.TaskSubmission{}, fmt.Errorf("submit agent base bump task store source: %w", err)
	}
	var submission domain.TaskSubmission
	err = s.store.Write(ctx, func(tx *store.WriteTx) error {
		if recorded, getErr := tx.GetTaskSubmission(ctx, commandID); getErr == nil {
			original, err := tx.TaskSubmissionRequestDigest(ctx, commandID)
			if err != nil {
				return err
			}
			if recorded.Origin != domain.TaskSubmissionOriginDaemon || recorded.ProjectID != projectID ||
				original != requestDigest {
				return fmt.Errorf("submit agent base bump task %q: %w", commandID, store.ErrImmutableConflict)
			}
			submission = recorded
			return errReplay
		} else if !errors.Is(getErr, store.ErrNotFound) {
			return getErr
		}
		open, found, err := OpenAgentBaseBumpTask(ctx, &tx.ReadTx, projectID)
		if err != nil {
			return err
		}
		if found {
			submission = open
			return errReplay
		}
		outcome, err := s.taskSubmitter.SubmitTask(ctx, tx, TaskSubmissionInput{
			CommandID: commandID, Origin: domain.TaskSubmissionOriginDaemon, RequestDigest: requestDigest,
			ProjectID: projectID, Source: source, SourceDigest: sourceDigest,
			OperatorName: domain.AgentBaseBumpTaskName,
		})
		if err != nil {
			return err
		}
		submission = domain.TaskSubmission{
			CommandID: commandID, Origin: domain.TaskSubmissionOriginDaemon, ProjectID: projectID,
			SourceDigest: sourceDigest, TaskID: outcome.TaskID, SpecificationRunID: outcome.SpecificationRunID,
			Name: outcome.Name,
		}
		return tx.PutTaskSubmissionRequest(ctx, submission, requestDigest)
	})
	if err != nil && !errors.Is(err, errReplay) {
		return domain.TaskSubmission{}, err
	}
	return submission, nil
}

func OpenAgentBaseBumpTask(
	ctx context.Context, tx *store.ReadTx, projectID domain.ProjectID,
) (domain.TaskSubmission, bool, error) {
	submissions, err := tx.ListAgentBaseBumpSubmissions(ctx, projectID)
	if err != nil {
		return domain.TaskSubmission{}, false, err
	}
	for _, submission := range submissions {
		task, err := visibleTask(ctx, tx, submission.TaskID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return domain.TaskSubmission{}, false, err
		}
		if task.Cancellation == nil && task.DisplayLifecycle(nil) == nil {
			return submission, true, nil
		}
	}
	return domain.TaskSubmission{}, false, nil
}

type ImageRepairTask struct {
	RefusalID domain.Digest
	TaskID    domain.TaskID
}

func OpenImageRepairTask(
	ctx context.Context, tx *store.ReadTx, refusal domain.ImageUpkeepRefusal,
) (ImageRepairTask, bool, error) {
	if refusal.Class != domain.ImageUpkeepRefusalRepair {
		return ImageRepairTask{}, false, nil
	}
	refusals, err := tx.ListImageUpkeepRefusals(ctx, refusal.RepositoryID)
	if err != nil {
		return ImageRepairTask{}, false, err
	}
	for _, candidate := range refusals {
		if candidate.Class != domain.ImageUpkeepRefusalRepair ||
			candidate.MeasuredFromImageID != refusal.MeasuredFromImageID {
			continue
		}
		submission, err := tx.GetTaskSubmission(ctx, domain.ImageUpkeepSubmissionIdentity(candidate.ID))
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return ImageRepairTask{}, false, err
		}
		if submission.Origin != domain.TaskSubmissionOriginDaemon || submission.SourceDigest != candidate.ID {
			continue
		}
		task, err := visibleTask(ctx, tx, submission.TaskID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return ImageRepairTask{}, false, err
		}
		if task.Cancellation == nil && task.DisplayLifecycle(nil) == nil {
			return ImageRepairTask{RefusalID: candidate.ID, TaskID: task.ID}, true, nil
		}
	}
	return ImageRepairTask{}, false, nil
}

var errEmptyTaskLines = errors.New("task_lines must name at least one role when present")

var errTaskLineSelectionRequired = errors.New("task_lines carry a selection, not an agent name")

func canonicalTaskLines(lines []domain.TaskLineChoice) ([]domain.TaskLineChoice, error) {
	if lines != nil && len(lines) == 0 {
		return nil, errEmptyTaskLines
	}
	for _, line := range lines {
		if line.Selection == nil {
			return nil, errTaskLineSelectionRequired
		}
	}
	return domain.CanonicalTaskLineChoices(lines)
}

var errEmptyAttachments = errors.New("attachments must name at least one file when present")

func ResolveTaskAttachments(blobs *BlobStore, inputs []TaskAttachmentInput) ([]domain.TaskAttachment, error) {
	if inputs == nil {
		return nil, nil
	}
	if err := CheckTaskAttachmentInputs(inputs); err != nil {
		return nil, err
	}
	if blobs == nil {
		return nil, ErrAttachmentsUnavailable
	}
	list := make([]domain.TaskAttachment, len(inputs))
	for i, in := range inputs {
		size, head, err := blobs.Describe(in.Digest)
		if errors.Is(err, ErrBlobNotFound) {
			return nil, fmt.Errorf("attachment %d digest %s: %w", i, in.Digest, ErrAttachmentNotStored)
		}
		if err != nil {
			return nil, fmt.Errorf("attachment %d: %w", i, err)
		}
		list[i] = domain.TaskAttachment{
			Digest: in.Digest, Name: in.Name, MediaType: domain.SniffTaskAttachmentMediaType(head),
			ClaimedMediaType: in.MediaType, SizeBytes: size,
		}
	}
	if err := domain.ValidateTaskAttachments(list); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSubmitTaskPayload, err)
	}
	return list, nil
}

func CheckTaskAttachmentInputs(inputs []TaskAttachmentInput) error {
	if len(inputs) > domain.MaxTaskAttachments {
		return fmt.Errorf("%w: %d attachments, limit %d: %w",
			ErrInvalidSubmitTaskPayload, len(inputs), domain.MaxTaskAttachments, domain.ErrTooManyTaskAttachments)
	}
	for i, in := range inputs {
		if !contentaddr.Valid(string(in.Digest)) {
			return fmt.Errorf("%w: attachment %d digest: %w", ErrInvalidSubmitTaskPayload, i, domain.ErrInvalidTaskAttachmentDigest)
		}
		if err := in.Name.Validate(); err != nil {
			return fmt.Errorf("%w: attachment %d: %w", ErrInvalidSubmitTaskPayload, i, err)
		}
		if err := domain.ValidateTaskAttachmentClaim(in.MediaType); err != nil {
			return fmt.Errorf("%w: attachment %d: %w", ErrInvalidSubmitTaskPayload, i, err)
		}
	}
	return nil
}
