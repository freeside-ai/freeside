package store

import (
	"context"
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// ProjectDisplayName derives the presentation label for one project: its bound
// repository name with source name, or its id with source identifier when no
// binding exists. Other store failures stay loud.
func (tx *ReadTx) ProjectDisplayName(
	ctx context.Context,
	projectID domain.ProjectID,
) (domain.DisplayName, error) {
	name := domain.DisplayName{
		Text: string(projectID), Source: domain.DisplayNameSourceIdentifier,
	}
	project, err := tx.GetProject(ctx, projectID)
	if err == nil {
		name = domain.DisplayName{
			Text: project.Repo, Source: domain.DisplayNameSourceName,
		}
	} else if !errors.Is(err, ErrNotFound) {
		return domain.DisplayName{}, err
	}
	if err := name.Validate(); err != nil {
		return domain.DisplayName{}, err
	}
	return name, nil
}

// DisplayNamesFor derives the presentation labels shared by run projections
// and attention-item producers. Missing naming records fall back to stable
// identifiers, while other store failures stay loud.
func (tx *ReadTx) DisplayNamesFor(
	ctx context.Context,
	projectID domain.ProjectID,
	subject domain.Subject,
) (*domain.DisplayNames, error) {
	projectName, err := tx.ProjectDisplayName(ctx, projectID)
	if err != nil {
		return nil, err
	}
	names := &domain.DisplayNames{
		Project: projectName,
		Task: domain.DisplayName{
			Text: string(subject.ID), Source: domain.DisplayNameSourceIdentifier,
		},
	}
	id, err := tx.subjectTask(ctx, projectID, subject)
	if err != nil {
		return nil, err
	}
	if id != nil {
		task, err := tx.GetTask(ctx, *id)
		if err != nil {
			return nil, err
		}
		names.Task = task.Name
	}
	if err := names.Validate(); err != nil {
		return nil, err
	}
	return names, nil
}
