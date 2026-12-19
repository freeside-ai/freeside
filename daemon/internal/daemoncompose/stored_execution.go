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

type StoredExecution struct {
	Launch               RunLaunch
	CompositionFailure   error
	MintHolds            *JanitorMintHoldsError
	MissingContainerCLI  *MissingContainerCLIError
	ReadManualSubmission func(path string) (map[domain.ProjectID]engine.ManualInitiator, error)
}

type StoredCompositionError struct {
	Err error
}

func (e *StoredCompositionError) Error() string {
	return "compose the driver from the stored settings: " + e.Err.Error()
}

func (e *StoredCompositionError) Unwrap() error { return e.Err }

type storedSwitches struct {
	executionOn      bool
	executionRefused error
	enabled          []domain.ProjectID
	refused          []LeftOutProject
	recipes          map[domain.Digest]bool
}

func readStoredSwitches(ctx context.Context, dbPath string, opts store.Options, logger *slog.Logger) (storedSwitches, error) {
	st, _, err := topicstore.Open(ctx, dbPath, opts)
	if err != nil {
		return storedSwitches{}, err
	}
	var switches storedSwitches
	err = st.Read(ctx, func(tx *store.ReadTx) error {
		switches, err = readSwitchesIn(ctx, tx, logger)
		return err
	})
	return switches, errors.Join(err, st.Close())
}

func readSwitchesIn(ctx context.Context, tx *store.ReadTx, logger *slog.Logger) (storedSwitches, error) {
	switches := storedSwitches{recipes: map[domain.Digest]bool{}}
	instance, err := tx.InstanceSettingsRecord(ctx)
	if err != nil {
		return storedSwitches{}, err
	}
	switches.executionOn, switches.executionRefused = instance.ExecutionEnabled()
	projects, err := tx.SettingsProjects(ctx)
	if err != nil {
		return storedSwitches{}, err
	}
	for _, project := range projects {
		record, err := tx.ProjectSettingsRecord(ctx, project)
		if err != nil {
			return storedSwitches{}, err
		}
		switches.add(record, logger)
	}
	return switches, nil
}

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
	retained, err := record.RetainedRecipes()
	if err != nil {
		logger.Warn("project's retained recipes do not read; the store will not approve them",
			"project", string(project), "error", err)
	}
	for _, recipe := range retained {
		s.recipes[recipe] = true
	}
}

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

type storedDecision struct {
	state    ExecutionState
	detail   string
	projects []RunSettings
	leftOut  []LeftOutProject
}

func decideStoredExecution(
	ctx context.Context, st *store.Store, switches storedSwitches, execution StoredExecution,
) (storedDecision, error) {
	stop := func(state ExecutionState, detail string) (storedDecision, error) {
		return storedDecision{state: state, detail: detail}, nil
	}
	switch failure := execution.CompositionFailure; {
	case execution.MintHolds != nil:
		return stop(ExecutionJanitorMintHeld, janitorMintHoldDetail(execution.MintHolds))
	case execution.MissingContainerCLI != nil:
		missing := execution.MissingContainerCLI
		return stop(ExecutionContainerCLIMissing, containerCLICheckError(missing.Path, missing).Error())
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
			served := settings.servedProject()
			if first, ok := repositories[served.RepositoryID]; ok {
				if !sameRepositoryCheckout(first, served) {
					leftOut = append(leftOut, leftOutForRepository(served, first))
					continue
				}
				if first.hasImage() != served.hasImage() {
					leftOut = append(leftOut, leftOutForRecipeSource(served, first))
					continue
				}
			} else {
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

func ManualInitiatorLookup(
	projects map[domain.ProjectID]engine.ManualInitiator,
) func(domain.ProjectID) (engine.ManualInitiator, bool) {
	return func(projectID domain.ProjectID) (engine.ManualInitiator, bool) {
		project, ok := projects[projectID]
		project.PolicyKeys = slices.Clone(project.PolicyKeys)
		return project, ok
	}
}

func storedRunConfig(projects []RunSettings, launch RunLaunch) ClaudeDriverConfig {
	launch.Served = make([]ServedProject, 0, len(projects))
	for _, project := range projects {
		launch.Served = append(launch.Served, project.servedProject())
	}
	return NewClaudeDriverConfig(projects[0], launch)
}

func storedDriverConfig(projects []RunSettings, launch RunLaunch) (ClaudeDriverConfig, error) {
	cfg := storedRunConfig(projects, launch)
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
