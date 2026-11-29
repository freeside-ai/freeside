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

// StoredProjectAuthority is the installed daemon's per-task project
// authority (#3209): it reads the project's current settings record inside
// the gate's transaction and re-checks it against current policy before any
// gate trusts it. It re-checks what LoadRunSettings checks at a start, so a
// gate and a start refuse the same records:
//   - the record folds with every required section (checkProjectRecord);
//   - every section passes the settings gate (CheckProjectSettings);
//   - the repository ID matches the project's binding
//     (CheckProjectRepositoryBinding);
//
// A project with no project image passes with its recipe binding in
// RecipeBinding. Whether a composition may grant its tasks anything is the
// composition's rule (servingProjectAuthority), since this read can't see
// what the start serves.
//
// A failed check is a configuration verdict and comes back joined with
// engine.ErrProjectSettingsRefused, so the gate holds the task until the
// record is corrected. A read or decode error comes back as it is: a bad
// stored row is a bug and fails loudly.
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
		WriterClass:      settings.WriterClass,
		RecipeBinding:    settings.RecipeBinding,
	}
	if settings.HandBackLabel != nil {
		authority.HandBackLabel = *settings.HandBackLabel
	}
	authority.Simulator, authority.DesktopControl = settings.Uncordoned()
	authority.SlotVerification = settings.VerifiesInSlots()
	return authority, nil
}

// projectAuthoritySource picks the source the driver's gates read a task's
// project authority from. A configuration composed from the store (it
// carries settings revisions) reads each project's stored settings per
// task; one composed from a settings file or flags serves its single
// project's fixed values, as it did before the gates read per project.
// The choice lives here, not in a ClaudeDriverConfig field, because the
// config is compared by value.
func projectAuthoritySource(cfg ClaudeDriverConfig) engine.ProjectAuthoritySource {
	if cfg.SettingsRevisions != nil {
		return servingProjectAuthority(cfg)
	}
	return engine.FixedProjectAuthority(fixedProjectAuthority(cfg))
}

// ErrNoImageServedBeside refuses the tasks of a project with no project
// image under a composition that does not serve that project alone. Only
// that composition runs its wards on the agent base and holds its recipe
// binding; one serving other projects runs theirs. Choosing an image per
// served project would lift it.
var ErrNoImageServedBeside = errors.New("a project with no project image is served only alone")

// servingProjectAuthority is StoredProjectAuthority under cfg's composition:
// a project with no project image is granted nothing unless cfg serves it
// alone (ErrNoImageServedBeside). A start leaves such a project out beside
// others (loadEnabledProjects), so its tasks are refused here too rather
// than admitted under another project's driver.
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
		WriterClass:    cfg.WriterClass,
		RecipeBinding:  binding,
	}
}

// handBackLabelLookup adapts source to the hand-back remover and intake. A
// project whose settings grant its tasks nothing names no label: its pull
// requests keep theirs and its hand-backs start nothing, which is the
// refusal; the gates that hold its tasks report why.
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
