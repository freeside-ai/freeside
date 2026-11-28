package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
)

// StoredExecution is how the installed daemon, prod started with no
// -driver, composes its driver from the stored settings (#2083): the launch
// inputs its environment tier fixes, which the settings records do not
// hold. Start reads the records, opens the store under the policy they
// name, and composes the driver when execution is on, an enabled project can
// run, and prod's gated order lets it. An enabled project that can't run is
// left out with its own card (LeftOutProject). Anything else that fails
// serves driverless with a card, never an exit: prod runs under KeepAlive.
type StoredExecution struct {
	// Launch is the launch half of the driver configuration; Start fills in
	// the judgment digest from the stored judgment section.
	Launch RunLaunch
	// CompositionFailure is why this process's earlier start could not
	// compose the driver from the settings (StoredCompositionError). Set,
	// the start composes none and raises the card that names it: a
	// HostCheckError's check and fix, or the error's text.
	CompositionFailure error
	// ReadManualSubmission reads and validates the client-task policy file
	// the stored manual_submission_config section names, as the deputy reads
	// the one its settings file names. The installed daemon takes no
	// -manual-submission-config, so this is its only client policy.
	ReadManualSubmission func(path string) (map[domain.ProjectID]engine.ManualInitiator, error)
}

// StoredCompositionError is a start that chose to compose the driver from
// the stored settings and failed to. The caller starts again with the
// failure in StoredExecution.CompositionFailure, so the daemon serves
// driverless with a card instead of exiting.
type StoredCompositionError struct {
	Err error
}

func (e *StoredCompositionError) Error() string {
	return "compose the driver from the stored settings: " + e.Err.Error()
}

func (e *StoredCompositionError) Unwrap() error { return e.Err }

// storedSwitches is what the policy-free read finds: the switches and the
// recipes the store's policy approves. A switch that does not read is a card
// rather than an exit: executionRefused is the instance's and stops the
// start, and refused is the projects', each left out.
type storedSwitches struct {
	executionOn      bool
	executionRefused error
	enabled          []domain.ProjectID
	refused          []LeftOutProject
	recipes          map[domain.Digest]bool
}

// readStoredSwitches opens the store under the caller's options, reads the
// switches and every project's approved recipe, and closes it. The store's
// open-time policy cannot come from records the store has to be open to
// read, so this read touches only the settings records, which carry no
// admission or evidence the policy gates.
func readStoredSwitches(ctx context.Context, dbPath string, opts store.Options, logger *slog.Logger) (storedSwitches, error) {
	st, _, err := topicstore.Open(ctx, dbPath, opts)
	if err != nil {
		return storedSwitches{}, err
	}
	switches := storedSwitches{recipes: map[domain.Digest]bool{}}
	err = st.Read(ctx, func(tx *store.ReadTx) error {
		instance, err := tx.InstanceSettingsRecord(ctx)
		if err != nil {
			return err
		}
		switches.executionOn, switches.executionRefused = instance.ExecutionEnabled()
		projects, err := tx.SettingsProjects(ctx)
		if err != nil {
			return err
		}
		for _, project := range projects {
			record, err := tx.ProjectSettingsRecord(ctx, project)
			if err != nil {
				return err
			}
			switches.add(record, logger)
		}
		return nil
	})
	return switches, errors.Join(err, st.Close())
}

// add reads one project's switch and approved recipe. Its recipe joins
// whether or not it is enabled, so evidence a project recorded stays readable
// after the operator turns it off: disabling a project is not revoking its
// recipe.
func (s *storedSwitches) add(record domain.ProjectSettingsRecord, logger *slog.Logger) {
	project := record.ProjectID
	on, err := record.Enabled()
	switch {
	case err != nil:
		s.refused = append(s.refused, leftOutForSettings(project, err))
	case on:
		s.enabled = append(s.enabled, project)
	}
	recipe, ok, err := record.ApprovedRecipe()
	switch {
	case err != nil:
		logger.Warn("project's approved recipe does not read; the store will not approve it",
			"project", string(project), "error", err)
	case ok:
		s.recipes[recipe] = true
	}
}

// storedStoreOptions is the policy a store-composed prod opens its store
// under, whether or not the driver ends up running: the unattended
// admission floor and the contained credential mode a Claude-mode store
// configures, and the recipes the settings approve beside the caller's.
// A driverless start on a root that has executed therefore still reads its
// admissions and evidence.
func storedStoreOptions(opts store.Options, recipes map[domain.Digest]bool) store.Options {
	opts.AdmissionFloors = map[domain.OperatingMode]domain.CapabilitySnapshot{
		domain.ModeUnattended: AdmissionCapabilitySnapshot(domain.ModeUnattended),
	}
	opts.ApprovedCredentialModes = []domain.CredentialMode{domain.CredentialSubscriptionContained}
	approved := maps.Clone(opts.ApprovedRecipes)
	if approved == nil {
		approved = map[domain.Digest]bool{}
	}
	maps.Copy(approved, recipes)
	opts.ApprovedRecipes = approved
	return opts
}

// storedDecision is what the stored half of the start order decided. state
// is the driverless state it stops at, with the detail its card names, or ""
// when the gated order may run and the driver serves projects, which then is
// not empty. leftOut are the enabled projects it can't serve.
type storedDecision struct {
	state    ExecutionState
	detail   string
	projects []RunSettings
	leftOut  []LeftOutProject
}

// decideStoredExecution is the stored half of the start order, before prod's
// gated order: the first of these that applies stops the start at a
// driverless state with the detail its card names. A project that can't run
// stops only itself, and the start when no enabled project can run.
func decideStoredExecution(
	ctx context.Context, st *store.Store, switches storedSwitches, failure error,
) (storedDecision, error) {
	stop := func(state ExecutionState, detail string) (storedDecision, error) {
		return storedDecision{state: state, detail: detail}, nil
	}
	switch {
	case failure != nil:
		if named := namedCompositionFailure(failure); named != nil {
			return stop(ExecutionHostCheckFailed, named.Error())
		}
		return stop(ExecutionCompositionFailed, failure.Error())
	case switches.executionRefused != nil:
		return stop(ExecutionSettingsRefused, switches.executionRefused.Error())
	case !switches.executionOn:
		return stop(ExecutionNotConfigured, "")
	case len(switches.enabled) == 0 && len(switches.refused) == 0:
		return stop(ExecutionNoEnabledProject, "")
	}
	projects, leftOut, err := loadEnabledProjects(ctx, st, switches.enabled)
	// A read the context cut short says nothing about a project's settings,
	// whether it failed the load or only left a project out.
	if ctx.Err() != nil {
		return storedDecision{}, ctx.Err()
	}
	if err != nil {
		return stop(ExecutionSettingsRefused, err.Error())
	}
	leftOut = append(slices.Clone(switches.refused), leftOut...)
	if len(projects) == 0 {
		state, details := ExecutionHostCheckFailed, make([]string, 0, len(leftOut))
		for _, project := range leftOut {
			var named *HostCheckError
			if !errors.As(project.Err, &named) {
				state = ExecutionSettingsRefused
			}
			details = append(details, project.Err.Error())
		}
		return storedDecision{state: state, detail: strings.Join(details, "; "), leftOut: leftOut}, nil
	}
	return storedDecision{projects: projects, leftOut: leftOut}, nil
}

// loadEnabledProjects loads every enabled project's run settings in one read
// through the gate LoadRunSettings applies to one, in ProjectID order, and
// leaves out each project the daemon can't serve: one whose settings the
// gate refuses, one with no project image, and one on a repository an
// earlier project is already on under another name or branch, since a
// repository's loops and base reads follow one branch. An error is the
// instance settings' or the store's, and stops every project.
func loadEnabledProjects(
	ctx context.Context, st *store.Store, enabled []domain.ProjectID,
) (projects []RunSettings, leftOut []LeftOutProject, _ error) {
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		instance, err := readInstanceRunSettings(ctx, tx)
		if err != nil || len(enabled) == 0 {
			return err
		}
		repositories := map[int64]ServedProject{}
		for _, project := range slices.Sorted(slices.Values(enabled)) {
			settings, err := readProjectRunSettings(ctx, tx, instance, project)
			if err != nil {
				leftOut = append(leftOut, leftOutForSettings(project, fmt.Errorf("load run settings: %w", err)))
				continue
			}
			if settings.Project.AgentImage == nil {
				leftOut = append(leftOut, leftOutForNoImage(project))
				continue
			}
			served := settings.servedProject()
			if first, ok := repositories[served.RepositoryID]; ok && !sameRepositoryCheckout(first, served) {
				leftOut = append(leftOut, leftOutForRepository(served, first))
				continue
			} else if !ok {
				repositories[served.RepositoryID] = served
			}
			projects = append(projects, settings)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("load run settings: %w", err)
	}
	return projects, leftOut, nil
}

// storedManualProjects reads the client-task policy file the loaded instance
// settings name, or none when the section is unset. A file that does not read is a
// named composition failure, so the daemon serves driverless with a card
// rather than composing a driver whose clients it would refuse.
func storedManualProjects(
	instance domain.InstanceSettings, read func(string) (map[domain.ProjectID]engine.ManualInitiator, error),
) (map[domain.ProjectID]engine.ManualInitiator, error) {
	path := instance.ManualSubmissionConfig
	if path == nil {
		return nil, nil
	}
	projects, err := read(*path)
	if err != nil {
		return nil, &HostCheckError{
			Check: "manual_submission_config", Evidence: err.Error(),
			Fix: "fix the file, or name another with freesided settings set -section manual_submission_config",
			Err: err,
		}
	}
	return projects, nil
}

// ManualInitiatorLookup resolves a client submission's policy from the
// projects a manual-submission file configures.
func ManualInitiatorLookup(
	projects map[domain.ProjectID]engine.ManualInitiator,
) func(domain.ProjectID) (engine.ManualInitiator, bool) {
	return func(projectID domain.ProjectID) (engine.ManualInitiator, bool) {
		project, ok := projects[projectID]
		// Callers receive their own slice, never the startup snapshot's storage.
		project.PolicyKeys = slices.Clone(project.PolicyKeys)
		return project, ok
	}
}

// ErrNoProjectImage leaves out a project with no project image (#3620): its
// settings bind a recipe_binding, whose candidates no room can verify until
// #3627 gives it one. The composition itself is ready
// (ClaudeDriverConfig.RecipeBinding).
var ErrNoProjectImage = errors.New("the project has no project image, and the daemon can't run a project without one yet")

// storedDriverConfig composes the driver configuration that serves projects,
// which is not empty and shares one instance's settings, under the launch. It
// binds the digest of the stored judgment configuration as the deputy's
// preflight does for its manifest.
func storedDriverConfig(projects []RunSettings, launch RunLaunch) (ClaudeDriverConfig, error) {
	launch.Served = make([]ServedProject, 0, len(projects))
	for _, project := range projects {
		launch.Served = append(launch.Served, project.servedProject())
	}
	cfg := NewClaudeDriverConfig(projects[0], launch)
	if cfg.Judgments == (JudgmentConfig{}) {
		return cfg, nil
	}
	_, digest, err := ComposeJudgments(cfg.Judgments)
	if err != nil {
		return ClaudeDriverConfig{}, &HostCheckError{
			Check: "judgment_configuration", Evidence: err.Error(),
			Fix: "verify the exact native CLI pin and the publication-author prompt file, set with " +
				"freesided settings set -section judgment",
			Err: err,
		}
	}
	cfg.Judgments.ExpectedDigest = digest
	return cfg, nil
}
