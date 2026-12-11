package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const settingsRoute = "/settings"

const settingsTakeEffect = "at the daemon's next start"

const nextAdmissionTakeEffect = "at the next admission"

const nextVerificationTakeEffect = "at the next verification"

const retiredTakeEffect = "never: nothing reads this retired section"

const nextGateTakeEffect = "at each task's next gate"

const repositoryTakeEffect = nextGateTakeEffect + "; the tip watch and readiness follow within a minute " +
	"for a project without a project image, and at the daemon's next start otherwise"

const enabledTakeEffect = "within a minute on a daemon that executes, for a project without a project image; " +
	"otherwise at the daemon's next start"

const recipeTakeEffect = nextGateTakeEffect + "; work on an image built from the old recipe blocks at publication, " +
	"and readiness follows at the daemon's next start"

const retainedRecipesTakeEffect = "at once for stored evidence a newly retained recipe approves; " +
	"a recipe dropped from the list stays approved until the daemon's next start"

const nextUpkeepTakeEffect = "at the next image upkeep pass"

func settingsSetTakesEffect(project domain.ProjectID, section string) string {
	if project == "" {
		switch section {
		case string(domain.InstanceSectionCordonedLaunches):
			return retiredTakeEffect
		case string(domain.InstanceSectionAgentBase):
			return nextUpkeepTakeEffect
		}
		return settingsTakeEffect
	}
	return projectSectionTakesEffect(domain.ProjectSettingsSection(section))
}

func projectSectionTakesEffect(section domain.ProjectSettingsSection) string {
	switch section {
	case domain.ProjectSectionAllowedPaths, domain.ProjectSectionHandBackLabel:
		return nextGateTakeEffect
	case domain.ProjectSectionRepository:
		return repositoryTakeEffect
	case domain.ProjectSectionApprovedRecipe:
		return recipeTakeEffect
	case domain.ProjectSectionRetainedRecipes:
		return retainedRecipesTakeEffect
	case domain.ProjectSectionExecutionMode, domain.ProjectSectionSimulator, domain.ProjectSectionDesktopControl:
		return nextAdmissionTakeEffect
	case domain.ProjectSectionSlotVerification:
		return nextVerificationTakeEffect
	case domain.ProjectSectionEnabled:
		return enabledTakeEffect
	case domain.ProjectSectionAgentImage, domain.ProjectSectionRecipeBinding:
		return settingsTakeEffect
	}
	return settingsTakeEffect
}

func runSettingsMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runSettingsCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided settings:", err)
		os.Exit(1)
	}
}

func runSettingsCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: freesided settings show|set|import [flags]")
	}
	switch args[0] {
	case "show":
		return runSettingsShowCommand(ctx, args, stdout, stderr)
	case "set":
		return runSettingsSetCommand(ctx, args, stdout, stderr)
	case "import":
		return runSettingsImportCommand(ctx, args, stdout, stderr)
	}
	return errors.New("unknown settings command (want show, set, or import)")
}

func openSettingsStore(ctx context.Context, dbPath string) (*commandStoreHandle, *controlClient, error) {
	if dbPath == "" {
		return nil, nil, errors.New("-db is required")
	}
	handle, client, err := openCommandStore(ctx, dbPath, store.Options{}, storeExisting)
	if err != nil {
		return nil, nil, fmt.Errorf("open store: %w", err)
	}
	return handle, client, nil
}

func parseSettingsFlags(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	return nil
}

func runSettingsShowCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	flags := flag.NewFlagSet("freesided settings show", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "existing SQLite database path (required)")
	project := flags.String("project", "", "project id whose settings to show; empty shows the instance settings")
	if err := parseSettingsFlags(flags, args); err != nil {
		return err
	}
	handle, client, err := openSettingsStore(ctx, *dbPath)
	if err != nil {
		return err
	}
	if client != nil {
		return callCommand(ctx, client, settingsRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	var output any
	if err := handle.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if *project == "" {
			output, err = tx.InstanceSettingsRecord(ctx)
		} else {
			output, err = tx.ProjectSettingsRecord(ctx, domain.ProjectID(*project))
		}
		return err
	}); err != nil {
		return err
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(output); err != nil {
		return fmt.Errorf("write settings: %w", err)
	}
	return nil
}

type settingsSetResult struct {
	Revision    any    `json:"revision"`
	TakesEffect string `json:"takes_effect"`
}

func runSettingsSetCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	flags := flag.NewFlagSet("freesided settings set", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "existing SQLite database path (required)")
	project := flags.String("project", "", "project id whose settings to set; empty sets the instance settings")
	sectionName := flags.String("section", "", "section to set (required)")
	value := flags.String("value", "", "the section's new value as JSON")
	clear := flags.Bool("clear", false, "clear an optional section instead of setting it")
	if err := parseSettingsFlags(flags, args); err != nil {
		return err
	}
	if *sectionName == "" {
		return errors.New("-section is required")
	}
	if (*value == "") == !*clear {
		return errors.New("pass exactly one of -value and -clear")
	}
	var raw json.RawMessage
	if !*clear {
		raw = json.RawMessage(*value)
	}
	write, err := settingsSetWrite(domain.ProjectID(*project), *sectionName, raw)
	if err != nil {
		return err
	}
	handle, client, err := openSettingsStore(ctx, *dbPath)
	if err != nil {
		return err
	}
	if client != nil {
		return callCommand(ctx, client, settingsRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	setBy, err := settingsSetBy()
	if err != nil {
		return err
	}
	var revision any
	if err := handle.store.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		revision, err = write(ctx, tx, setBy, time.Now().UTC())
		return err
	}); err != nil {
		return err
	}
	result := settingsSetResult{Revision: revision, TakesEffect: settingsSetTakesEffect(domain.ProjectID(*project), *sectionName)}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write settings revision: %w", err)
	}
	return nil
}

type settingsWrite func(ctx context.Context, tx *store.WriteTx, setBy string, at time.Time) (any, error)

func settingsSetWrite(project domain.ProjectID, name string, value json.RawMessage) (settingsWrite, error) {
	cleared := value == nil
	if project == "" {
		section, err := domain.ParseInstanceSettingsSection(name)
		if err != nil {
			return nil, err
		}
		if section == domain.InstanceSectionExecutionPause {
			return nil, errors.New("settings set does not write execution_pause; " +
				"use freesided execution pause and freesided execution resume")
		}
		if section == domain.InstanceSectionCordonedLaunches && !cleared {
			return nil, errors.New("settings set no longer writes cordoned_launches, which nothing reads; " +
				"set a host's cordoned count with freesided execution-host-count set -host <id> -count <n>")
		}
		if !cleared {
			settings, _, err := domain.DecodeInstanceSection(section, value)
			if err != nil {
				return nil, err
			}
			if err := daemoncompose.CheckInstanceSettingsSection(settings, section); err != nil {
				return nil, err
			}
		}
		return func(ctx context.Context, tx *store.WriteTx, setBy string, at time.Time) (any, error) {
			return tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
				Section: section, Value: value, SetBy: setBy,
			}, at)
		}, nil
	}
	section, err := domain.ParseProjectSettingsSection(name)
	if err != nil {
		return nil, err
	}
	if !cleared {
		settings, _, err := domain.DecodeProjectSection(section, value)
		if err != nil {
			return nil, err
		}
		if err := daemoncompose.CheckProjectSettingsSection(settings, section); err != nil {
			return nil, err
		}
	}
	return func(ctx context.Context, tx *store.WriteTx, setBy string, at time.Time) (any, error) {
		return tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: project, Section: section, Value: value, SetBy: setBy,
		}, at)
	}, nil
}

func settingsSetBy() (string, error) {
	account, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("current account: %w", err)
	}
	return "cli:" + account.Username, nil
}

type settingsImportResult struct {
	InstanceRevision int                   `json:"instance_revision"`
	Project          domain.ProjectID      `json:"project"`
	ProjectRevision  int                   `json:"project_revision"`
	Changed          settingsImportChanged `json:"changed"`
	NotImported      []string              `json:"not_imported"`
	TakesEffect      settingsImportEffects `json:"takes_effect"`
}

type settingsImportChanged struct {
	Instance []domain.InstanceSettingsSection `json:"instance"`
	Project  []domain.ProjectSettingsSection  `json:"project"`
}

type settingsImportEffects struct {
	Instance string                  `json:"instance"`
	Project  []settingsSectionEffect `json:"project"`
}

type settingsSectionEffect struct {
	Section     domain.ProjectSettingsSection `json:"section"`
	TakesEffect string                        `json:"takes_effect"`
}

func importEffects(project domain.ProjectSettings) (settingsImportEffects, error) {
	effects := settingsImportEffects{Instance: settingsTakeEffect, Project: []settingsSectionEffect{}}
	for _, section := range domain.AllProjectSettingsSections {
		value, err := project.SectionValue(section)
		if err != nil {
			return settingsImportEffects{}, err
		}
		if value != nil {
			effects.Project = append(effects.Project, settingsSectionEffect{
				Section: section, TakesEffect: projectSectionTakesEffect(section),
			})
		}
	}
	return effects, nil
}

func runSettingsImportCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	flags := flag.NewFlagSet("freesided settings import", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "existing SQLite database path (required)")
	settingsPath := flags.String("settings", "", "absolute path of the deputy settings.json to import (required)")
	containerBin := flags.String("container-bin", "",
		"absolute path of the container tool; empty looks up "+deputyContainerBin+" on this command's PATH")
	update := flags.Bool("update", false,
		"append a revision only for each section whose value differs from the file; never clears a section or touches switches")
	if err := parseSettingsFlags(flags, args); err != nil {
		return err
	}
	if !filepath.IsAbs(*settingsPath) {
		return errors.New("-settings must be an absolute path")
	}
	container, err := importContainerBin(*containerBin)
	if err != nil {
		return err
	}
	handle, client, err := openSettingsStore(ctx, *dbPath)
	if err != nil {
		return err
	}
	if client != nil {
		if *containerBin == "" {
			args = append(slices.Clone(args), "-container-bin", container)
		}
		return callCommand(ctx, client, settingsRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	loaded, err := loadDeputySettings(*settingsPath)
	if err != nil {
		return err
	}
	run := loaded.runSettings(container)
	if err := daemoncompose.CheckInstanceSettings(run.Instance); err != nil {
		return fmt.Errorf("instance settings: %w", err)
	}
	if err := daemoncompose.CheckProjectSettings(run.Project); err != nil {
		return fmt.Errorf("project %q settings: %w", run.ProjectID, err)
	}
	setBy, err := settingsSetBy()
	if err != nil {
		return err
	}
	effects, err := importEffects(run.Project)
	if err != nil {
		return err
	}
	result := settingsImportResult{
		Project: run.ProjectID, NotImported: loaded.keysNotImported(), TakesEffect: effects,
	}
	if err := handle.store.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		result.InstanceRevision, result.ProjectRevision, result.Changed, err = importRunSettings(
			ctx, tx, run, *update, setBy, time.Now().UTC(),
		)
		return err
	}); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write settings import: %w", err)
	}
	return nil
}

func importContainerBin(flagValue string) (string, error) {
	path := flagValue
	if path == "" {
		found, err := exec.LookPath(deputyContainerBin)
		if err != nil {
			return "", fmt.Errorf("container tool %q is not on PATH; pass -container-bin <absolute path>", deputyContainerBin)
		}
		path = found
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("container tool %q is not an absolute path; pass -container-bin <absolute path>", path)
	}
	return path, nil
}

func importableInstanceSection(section domain.InstanceSettingsSection) bool {
	switch section {
	case domain.InstanceSectionExecution, domain.InstanceSectionExecutionPause,
		domain.InstanceSectionCordonedLaunches, domain.InstanceSectionImageBuilds:
		return false
	case domain.InstanceSectionHostTools, domain.InstanceSectionImages, domain.InstanceSectionAgentBase,
		domain.InstanceSectionSeedRoot, domain.InstanceSectionPrompts, domain.InstanceSectionAgentTree,
		domain.InstanceSectionReview, domain.InstanceSectionJudgment, domain.InstanceSectionTimeouts,
		domain.InstanceSectionBuild, domain.InstanceSectionManualSubmissionConfig,
		domain.InstanceSectionMacosVerification, domain.InstanceSectionCordon,
		domain.InstanceSectionExecutionHostLauncher:
		return true
	}
	return false
}

func importableProjectSection(section domain.ProjectSettingsSection) bool {
	switch section {
	case domain.ProjectSectionEnabled:
		return false
	case domain.ProjectSectionRepository, domain.ProjectSectionAllowedPaths, domain.ProjectSectionApprovedRecipe,
		domain.ProjectSectionRetainedRecipes, domain.ProjectSectionAgentImage, domain.ProjectSectionRecipeBinding,
		domain.ProjectSectionHandBackLabel, domain.ProjectSectionExecutionMode,
		domain.ProjectSectionSimulator, domain.ProjectSectionDesktopControl, domain.ProjectSectionSlotVerification:
		return true
	}
	return false
}

func importRunSettings(
	ctx context.Context, tx *store.WriteTx, run daemoncompose.RunSettings, update bool, setBy string, at time.Time,
) (instanceRevision, projectRevision int, changed settingsImportChanged, err error) {
	changed = settingsImportChanged{
		Instance: []domain.InstanceSettingsSection{},
		Project:  []domain.ProjectSettingsSection{},
	}
	if !update {
		instanceRevisions, err := tx.InstanceSettingsRevisions(ctx)
		if err != nil {
			return 0, 0, changed, err
		}
		for _, revision := range instanceRevisions {
			if importableInstanceSection(revision.Section) {
				return 0, 0, changed, fmt.Errorf("instance settings already have revision %d; set sections with settings set or rerun with -update",
					instanceRevisions[len(instanceRevisions)-1].Revision)
			}
		}
		projectRevisions, err := tx.ProjectSettingsRevisions(ctx, run.ProjectID)
		if err != nil {
			return 0, 0, changed, err
		}
		for _, revision := range projectRevisions {
			if importableProjectSection(revision.Section) {
				return 0, 0, changed, fmt.Errorf("project %q settings already have revision %d; set sections with settings set or rerun with -update",
					run.ProjectID, projectRevisions[len(projectRevisions)-1].Revision)
			}
		}
	}
	currentInstance := map[domain.InstanceSettingsSection]json.RawMessage{}
	currentProject := map[domain.ProjectSettingsSection]json.RawMessage{}
	if update {
		record, err := tx.InstanceSettingsRecord(ctx)
		if err != nil {
			return 0, 0, changed, err
		}
		instanceRevision = record.Revision
		for _, section := range record.Sections {
			currentInstance[section.Section] = section.Value
		}
		projectRecord, err := tx.ProjectSettingsRecord(ctx, run.ProjectID)
		if err != nil {
			return 0, 0, changed, err
		}
		projectRevision = projectRecord.Revision
		for _, section := range projectRecord.Sections {
			currentProject[section.Section] = section.Value
		}
	}
	for _, section := range domain.AllInstanceSettingsSections {
		if !importableInstanceSection(section) {
			continue
		}
		value, err := run.Instance.SectionValue(section)
		if err != nil {
			return 0, 0, changed, err
		}
		if value == nil {
			continue
		}
		decoded, canonical, err := domain.DecodeInstanceSection(section, value)
		if err != nil {
			return 0, 0, changed, err
		}
		if err := daemoncompose.CheckInstanceSettingsSection(decoded, section); err != nil {
			return 0, 0, changed, err
		}
		if update {
			if existing, ok := currentInstance[section]; ok && bytes.Equal(existing, canonical) {
				continue
			}
		}
		revision, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
			Section: section, Value: canonical, SetBy: setBy,
		}, at)
		if err != nil {
			return 0, 0, changed, err
		}
		instanceRevision = revision.Revision
		changed.Instance = append(changed.Instance, section)
	}
	for _, section := range domain.AllProjectSettingsSections {
		if !importableProjectSection(section) {
			continue
		}
		value, err := run.Project.SectionValue(section)
		if err != nil {
			return 0, 0, changed, err
		}
		if value == nil {
			continue
		}
		decoded, canonical, err := domain.DecodeProjectSection(section, value)
		if err != nil {
			return 0, 0, changed, err
		}
		if err := daemoncompose.CheckProjectSettingsSection(decoded, section); err != nil {
			return 0, 0, changed, err
		}
		if update {
			if existing, ok := currentProject[section]; ok && bytes.Equal(existing, canonical) {
				continue
			}
		}
		revision, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: run.ProjectID, Section: section, Value: canonical, SetBy: setBy,
		}, at)
		if err != nil {
			return 0, 0, changed, err
		}
		projectRevision = revision.Revision
		changed.Project = append(changed.Project, section)
	}
	return instanceRevision, projectRevision, changed, nil
}
