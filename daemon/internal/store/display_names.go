package store

import (
	"context"
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *ReadTx) ProjectDisplayName(
	ctx context.Context,
	projectID domain.ProjectID,
) (domain.DisplayName, error) {
	if name, ok := tx.projectNames[projectID]; ok {
		return name, ctx.Err()
	}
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
	if tx.projectNames != nil {
		tx.projectNames[projectID] = name
	}
	return name, nil
}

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
