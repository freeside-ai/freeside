package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const projectModesVersion = "freeside-project-modes-v1"

type projectModes struct {
	Version      string                `json:"version"`
	AsOfRevision int64                 `json:"as_of_revision"`
	Projects     []projectModesProject `json:"projects"`
	HeldLaunches []heldLaunch          `json:"held_launches,omitempty"`
}

type heldLaunch struct {
	Vendor      domain.AgentVendor        `json:"vendor"`
	RunnerClass domain.RunnerBackendClass `json:"runner_class"`
	Launch      domain.StageName          `json:"launch"`
	ClassWide   bool                      `json:"class_wide"`
	Reason      string                    `json:"reason"`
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
	holds, err := daemoncompose.ClaudeLaunchHolds(ctx, tx, daemoncompose.ClaudeAdapterProofsFor(proofClasses(modes.Projects)))
	if err != nil {
		return projectModes{}, err
	}
	for _, hold := range holds {
		modes.HeldLaunches = append(modes.HeldLaunches, heldLaunch{
			Vendor: domain.AgentVendorClaude, RunnerClass: hold.RunnerClass, Launch: hold.Launch,
			ClassWide: hold.ClassWide, Reason: hold.Reason,
		})
	}
	return modes, nil
}

func proofClasses(projects []projectModesProject) []domain.RunnerBackendClass {
	var classes []domain.RunnerBackendClass
	for _, project := range projects {
		if project.Mode == nil {
			continue
		}
		for _, class := range projectProofClasses(*project.Mode, project.MovedAt != nil) {
			if !slices.Contains(classes, class) {
				classes = append(classes, class)
			}
		}
	}
	return classes
}

func projectProofClasses(mode domain.ExecutionMode, moved bool) []domain.RunnerBackendClass {
	var classes []domain.RunnerBackendClass
	if class, ok := mode.WriterBackend().AdapterProofClass(); ok {
		classes = append(classes, class)
	}
	if mode == domain.ExecutionModeCordoned && !moved {
		classes = append(classes, domain.ExecutionModeWard.WriterBackend())
	}
	return classes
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
