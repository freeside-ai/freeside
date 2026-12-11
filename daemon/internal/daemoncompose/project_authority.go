package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func StoredProjectAuthority(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) (engine.ProjectAuthority, error) {
	record, err := tx.ProjectSettingsRecord(ctx, project)
	if err != nil {
		return engine.ProjectAuthority{}, err
	}
	settings, err := checkProjectRecord(record)
	if err != nil {
		return engine.ProjectAuthority{}, errors.Join(engine.ErrProjectSettingsRefused, err)
	}
	if err := tx.CheckProjectRepositoryBinding(ctx, project, settings.Repository.RepositoryID); err != nil {
		if errors.Is(err, store.ErrProjectRepositoryMismatch) {
			return engine.ProjectAuthority{}, errors.Join(engine.ErrProjectSettingsRefused, err)
		}
		return engine.ProjectAuthority{}, err
	}
	authority := engine.ProjectAuthority{
		ProjectID:        project,
		SettingsRevision: record.Revision,
		Repo:             settings.Repository.Repo,
		RepositoryID:     settings.Repository.RepositoryID,
		BaseRef:          settings.Repository.BaseRef,
		AllowedPaths:     slices.Clone(settings.AllowedPaths),
		ApprovedRecipe:   settings.ApprovedRecipe,
		ExecutionMode:    settings.ExecutionMode,
		RecipeBinding:    settings.RecipeBinding,
	}
	if settings.HandBackLabel != nil {
		authority.HandBackLabel = *settings.HandBackLabel
	}
	authority.Simulator, authority.DesktopControl = settings.Uncordoned()
	authority.SlotVerification = settings.VerifiesInSlots()
	mode, found, err := tx.ProjectCordonedMode(ctx, project)
	if err != nil {
		return engine.ProjectAuthority{}, err
	}
	if found && mode.Moved() {
		authority.MovedToCordoned, authority.MovedAt = true, *mode.MovedAt
	}
	return authority, nil
}

func projectAuthoritySource(cfg ClaudeDriverConfig) engine.ProjectAuthoritySource {
	if cfg.SettingsRevisions != nil {
		return servingProjectAuthority(cfg)
	}
	return engine.FixedProjectAuthority(fixedProjectAuthority(cfg))
}

var ErrNoImageServedBeside = errors.New("a project with no project image is served only alone")

func servingProjectAuthority(cfg ClaudeDriverConfig) engine.ProjectAuthoritySource {
	alone := cfg.noProjectImage()
	return func(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) (engine.ProjectAuthority, error) {
		authority, err := StoredProjectAuthority(ctx, tx, project)
		if err != nil || authority.RecipeBinding == nil || (alone && project == cfg.ProjectID) {
			return authority, err
		}
		return engine.ProjectAuthority{}, errors.Join(engine.ErrProjectSettingsRefused,
			fmt.Errorf("project %q has no project image, and this start serves other projects: %w",
				project, ErrNoImageServedBeside))
	}
}

func fixedProjectAuthority(cfg ClaudeDriverConfig) engine.ProjectAuthority {
	var binding *domain.RecipeBinding
	if cfg.RecipeBinding != nil {
		copied := *cfg.RecipeBinding
		binding = &copied
	}
	return engine.ProjectAuthority{
		ProjectID:      cfg.ProjectID,
		Repo:           cfg.Repo,
		RepositoryID:   cfg.RepositoryID,
		BaseRef:        cfg.BaseRef,
		AllowedPaths:   slices.Clone(cfg.AllowedPaths),
		ApprovedRecipe: cfg.ApprovedRecipe,
		HandBackLabel:  cfg.HandBackLabel,
		ExecutionMode:  cfg.ExecutionMode,
		RecipeBinding:  binding,
	}
}

func handBackLabelLookup(source engine.ProjectAuthoritySource) publish.HandBackLabelLookup {
	return func(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) (string, error) {
		authority, err := source(ctx, tx, project)
		if errors.Is(err, engine.ErrProjectSettingsRefused) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return authority.HandBackLabel, nil
	}
}
