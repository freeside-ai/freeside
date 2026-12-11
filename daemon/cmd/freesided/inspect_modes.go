package main

import (
	"context"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const projectModesVersion = "freeside-project-modes-v1"

type projectModes struct {
	Version      string                `json:"version"`
	AsOfRevision int64                 `json:"as_of_revision"`
	Projects     []projectModesProject `json:"projects"`
}

type projectModesProject struct {
	ProjectID domain.ProjectID      `json:"project_id"`
	Mode      *domain.ExecutionMode `json:"mode"`
	ModeError *string               `json:"mode_error"`
	MovedAt   *time.Time            `json:"moved_at"`
	WaitingOn *string               `json:"waiting_on"`
}

func readProjectModesFrom(ctx context.Context, st *store.Store) (projectModes, error) {
	var modes projectModes
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		modes, err = readProjectModes(ctx, tx)
		return err
	})
	return modes, err
}

func readProjectModes(ctx context.Context, tx *store.ReadTx) (projectModes, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return projectModes{}, err
	}
	ids, err := tx.SettingsProjects(ctx)
	if err != nil {
		return projectModes{}, err
	}
	modes := projectModes{
		Version: projectModesVersion, AsOfRevision: state.Revision,
		Projects: make([]projectModesProject, 0, len(ids)),
	}
	for _, id := range ids {
		project, err := readProjectModesProject(ctx, tx, id)
		if err != nil {
			return projectModes{}, fmt.Errorf("project %q: %w", id, err)
		}
		modes.Projects = append(modes.Projects, project)
	}
	return modes, nil
}

func readProjectModesProject(ctx context.Context, tx *store.ReadTx, id domain.ProjectID) (projectModesProject, error) {
	out := projectModesProject{ProjectID: id}
	record, err := tx.ProjectSettingsRecord(ctx, id)
	if err != nil {
		return projectModesProject{}, err
	}
	mode, err := resolvedProjectMode(record)
	if err != nil {
		reason := err.Error()
		out.ModeError = &reason
	} else {
		out.Mode = &mode
	}
	moved, found, err := tx.ProjectCordonedMode(ctx, id)
	if err != nil || !found {
		return out, err
	}
	out.MovedAt = moved.MovedAt
	if moved.WaitingOn != "" && out.Mode != nil && *out.Mode == domain.ExecutionModeCordoned {
		out.WaitingOn = &moved.WaitingOn
	}
	return out, nil
}

func resolvedProjectMode(record domain.ProjectSettingsRecord) (domain.ExecutionMode, error) {
	settings, err := record.Settings()
	if err != nil {
		return "", err
	}
	return domain.ResolveExecutionMode(settings.ExecutionMode, nil, settings.RecipeBinding == nil)
}
