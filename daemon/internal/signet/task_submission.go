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
