package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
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

const repositoryTakeEffect = nextGateTakeEffect + "; the tip watch and readiness follow within a minute"

const enabledTakeEffect = "within a minute on a daemon that executes; " +
	"a project that names a project image stays left out"

const recipeTakeEffect = nextGateTakeEffect + "; readiness follows at the daemon's next start"

const retainedRecipesTakeEffect = "at once for stored evidence a newly retained recipe approves; " +
	"a recipe dropped from the list stays approved until the daemon's next start"

func settingsSetTakesEffect(project domain.ProjectID, section string) string {
	if project == "" {
		switch section {
		case string(domain.InstanceSectionCordonedLaunches), string(domain.InstanceSectionBuild),
			string(domain.InstanceSectionImageBuilds), string(domain.InstanceSectionAgentBase):
			return retiredTakeEffect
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
	run := func() error { return runSettingsCommand(ctx, args, os.Stdout, os.Stderr) }
	if len(args) != 0 && args[0] == "refresh-cordon" {
		run = func() error {
			return runSettingsRefreshCordonCommand(ctx, args, runAccountPinSources, os.Stdin, os.Stdout, os.Stderr)
		}
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "freesided settings:", err)
		os.Exit(1)
	}
}

func runSettingsCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: freesided settings show|set|import|refresh-cordon [flags]")
	}
	switch args[0] {
	case "show":
		return runSettingsShowCommand(ctx, args, stdout, stderr)
	case "set":
		return runSettingsSetCommand(ctx, args, stdout, stderr)
	case "import":
		return runSettingsImportCommand(ctx, args, stdout, stderr)
	case "refresh-cordon":
		return errors.New("settings refresh-cordon runs only from the freesided command line")
	}
	return errors.New("unknown settings command (want show, set, import, or refresh-cordon)")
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
	if err := checkImportedRecipeSource(ctx, tx, run.ProjectID); err != nil {
		return 0, 0, changed, err
	}
	return instanceRevision, projectRevision, changed, nil
}

func checkImportedRecipeSource(ctx context.Context, tx *store.WriteTx, project domain.ProjectID) error {
	record, err := tx.ProjectSettingsRecord(ctx, project)
	if err != nil {
		return err
	}
	binding, err := record.RecipeBinding()
	if err != nil {
		return err
	}
	_, hasImage, err := record.AgentImage()
	if err != nil {
		return err
	}
	if binding == nil && !hasImage {
		return nil
	}
	settings, err := record.Settings()
	if err != nil {
		return err
	}
	if err := daemoncompose.CheckProjectSettings(settings); err != nil {
		return fmt.Errorf("project %q settings: %w", project, err)
	}
	return nil
}

const cordonRefreshRoute = "/settings/refresh-cordon"

const cordonRefreshRecovery = "the saved pins stay saved; once prod runs without execution " +
	"(freesided execution status -db %s shows it), run freesided execution resume -db %s to restart it " +
	"with execution and prove them"

type cordonRefreshPhase string

const (
	cordonRefreshDiscover cordonRefreshPhase = "discover"
	cordonRefreshSave     cordonRefreshPhase = "save"
)

type cordonRefreshRequest struct {
	DBPath   string                 `json:"db_path"`
	Phase    cordonRefreshPhase     `json:"phase"`
	Proposal *cordonRefreshProposal `json:"proposal,omitempty"`
}

type cordonRefreshProposal struct {
	SourceRevision int                            `json:"source_revision"`
	Saved          cordon.Pins                    `json:"saved"`
	Installed      cordon.Pins                    `json:"installed"`
	Running        *daemoncompose.CordonPinStatus `json:"running,omitempty"`
	Executes       bool                           `json:"executes"`
	Restart        bool                           `json:"restart"`
}

func (p cordonRefreshProposal) changed() bool { return p.Saved != p.Installed }

func (p cordonRefreshProposal) changesClaude() bool {
	return p.Installed.AgentCLI != p.Saved.AgentCLI || p.Installed.AgentCLISHA256 != p.Saved.AgentCLISHA256
}

func (p cordonRefreshProposal) changesCodex() bool {
	return p.Installed.CodexCLI != "" &&
		(p.Installed.CodexCLI != p.Saved.CodexCLI || p.Installed.CodexCLISHA256 != p.Saved.CodexCLISHA256)
}

type cordonRefreshSaved struct {
	Revision   int  `json:"revision,omitempty"`
	OwnedPause int  `json:"owned_pause,omitempty"`
	Restart    bool `json:"restart"`
}

type cordonRefreshReport struct {
	SavedRevision int                            `json:"saved_revision,omitempty"`
	Pins          cordon.Pins                    `json:"pins"`
	Restarted     bool                           `json:"restarted"`
	Executes      bool                           `json:"executes"`
	Running       *daemoncompose.CordonPinStatus `json:"running,omitempty"`
	Proof         string                         `json:"proof"`
	Next          string                         `json:"next,omitempty"`
}

type cordonPinSources func(codex bool) (cordon.PinSource, *cordon.PinSource, error)

func runAccountPinSources(codex bool) (cordon.PinSource, *cordon.PinSource, error) {
	account, err := user.Current()
	if err != nil {
		return cordon.PinSource{}, nil, fmt.Errorf("current account: %w", err)
	}
	home, err := filepath.EvalSymlinks(account.HomeDir)
	if err != nil {
		return cordon.PinSource{}, nil, fmt.Errorf("current account home: %w", err)
	}
	if !codex {
		return cordon.ClaudePinSource(home), nil, nil
	}
	source := cordon.CodexPinSource()
	return cordon.ClaudePinSource(home), &source, nil
}

func discoverCordonPins(sources cordonPinSources, codex bool) (cordon.PinDiscovery, error) {
	claude, codexSource, err := sources(codex)
	if err != nil {
		return cordon.PinDiscovery{}, err
	}
	return cordon.DiscoverPins(claude, codexSource)
}

func cordonSection(record domain.InstanceSettingsRecord) (domain.CordonSettings, error) {
	for _, revision := range record.Sections {
		if revision.Section != domain.InstanceSectionCordon || revision.Cleared() {
			continue
		}
		settings, _, err := domain.DecodeInstanceSection(revision.Section, revision.Value)
		if err != nil {
			return domain.CordonSettings{}, err
		}
		return *settings.Cordon, nil
	}
	return domain.CordonSettings{}, errors.New("no cordon section is saved; refresh-cordon updates the pins " +
		"of a configured cordon and enrolls nothing: set the section with freesided settings set -section cordon")
}

func cordonSectionProposed(
	ctx context.Context, tx *store.ReadTx, proposal cordonRefreshProposal,
) (domain.CordonSettings, error) {
	record, err := tx.InstanceSettingsRecord(ctx)
	if err != nil {
		return domain.CordonSettings{}, err
	}
	if record.Revision != proposal.SourceRevision {
		return domain.CordonSettings{}, fmt.Errorf("the instance settings moved from revision %d to %d after the refresh read them; "+
			"run the refresh again", proposal.SourceRevision, record.Revision)
	}
	current, err := cordonSection(record)
	if err != nil {
		return domain.CordonSettings{}, err
	}
	if cordonPinsOf(current) != proposal.Saved {
		return domain.CordonSettings{}, errors.New("the proposed pins do not match the saved cordon settings")
	}
	return current, nil
}

func cordonPinsOf(settings domain.CordonSettings) cordon.Pins {
	return cordon.Pins{
		AgentCLI: settings.AgentCLI, AgentCLISHA256: settings.AgentCLISHA256,
		CodexCLI: settings.CodexCLI, CodexCLISHA256: settings.CodexCLISHA256,
	}
}

func cordonSectionWithPins(current domain.CordonSettings, pins cordon.Pins) (json.RawMessage, error) {
	current.AgentCLI, current.AgentCLISHA256 = pins.AgentCLI, pins.AgentCLISHA256
	current.CodexCLI, current.CodexCLISHA256 = pins.CodexCLI, pins.CodexCLISHA256
	value, err := json.Marshal(current)
	if err != nil {
		return nil, err
	}
	settings, canonical, err := domain.DecodeInstanceSection(domain.InstanceSectionCordon, value)
	if err != nil {
		return nil, err
	}
	if err := daemoncompose.CheckInstanceSettingsSection(settings, domain.InstanceSectionCordon); err != nil {
		return nil, err
	}
	return canonical, nil
}

func cordonRefreshRestarts(status *daemoncompose.ExecutionPauseStatus, changed bool, installed cordon.Pins) bool {
	if status == nil {
		return false
	}
	return changed || status.Cordon == nil || status.Cordon.Pins != installed
}

func proposeCordonRefresh(
	ctx context.Context, st *store.Store, sources cordonPinSources, status *daemoncompose.ExecutionPauseStatus,
) (cordonRefreshProposal, error) {
	var record domain.InstanceSettingsRecord
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.InstanceSettingsRecord(ctx)
		return err
	}); err != nil {
		return cordonRefreshProposal{}, err
	}
	current, err := cordonSection(record)
	if err != nil {
		return cordonRefreshProposal{}, err
	}
	discovery, err := discoverCordonPins(sources, current.CodexCLI != "")
	if err != nil {
		return cordonRefreshProposal{}, err
	}
	installed := discovery.Pins
	if _, err := cordonSectionWithPins(current, installed); err != nil {
		return cordonRefreshProposal{}, err
	}
	proposal := cordonRefreshProposal{SourceRevision: record.Revision, Saved: cordonPinsOf(current), Installed: installed}
	if status != nil {
		proposal.Running = status.Cordon
		proposal.Executes = status.Executes
	}
	proposal.Restart = cordonRefreshRestarts(status, proposal.changed(), installed)
	return proposal, nil
}

func saveCordonRefresh(
	ctx context.Context, st *store.Store, sources cordonPinSources, stateDir string, proposal cordonRefreshProposal,
	status *daemoncompose.ExecutionPauseStatus, setBy string, at time.Time,
) (cordonRefreshSaved, error) {
	discovery, err := discoverCordonPins(sources, proposal.Saved.CodexCLI != "")
	if err != nil {
		return cordonRefreshSaved{}, err
	}
	installed := discovery.Pins
	if installed != proposal.Installed {
		return cordonRefreshSaved{}, errors.New("the installed builds changed after they were shown; run the refresh again")
	}
	if proposal.changesClaude() || proposal.changesCodex() {
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			_, err := cordonSectionProposed(ctx, tx, proposal)
			return err
		}); err != nil {
			return cordonRefreshSaved{}, err
		}
	}
	if proposal.changesClaude() {
		if err := discovery.RetainClaude(stateDir); err != nil {
			return cordonRefreshSaved{}, fmt.Errorf("keep a private copy of the agent CLI before saving its pin: %w", err)
		}
	}
	if proposal.changesCodex() {
		if err := discovery.RetainCodex(stateDir); err != nil {
			return cordonRefreshSaved{}, fmt.Errorf("keep a private copy of the Codex CLI before saving its pin: %w", err)
		}
	}
	var saved cordonRefreshSaved
	err = st.Write(ctx, func(tx *store.WriteTx) error {
		current, err := cordonSectionProposed(ctx, &tx.ReadTx, proposal)
		if err != nil {
			return err
		}
		if err := discovery.Recheck(); err != nil {
			return err
		}
		changed := proposal.changed()
		if changed {
			value, err := cordonSectionWithPins(current, installed)
			if err != nil {
				return err
			}
			revision, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
				Section: domain.InstanceSectionCordon, Value: value, SetBy: setBy,
			}, at)
			if err != nil {
				return err
			}
			saved.Revision = revision.Revision
		}
		saved.Restart = cordonRefreshRestarts(status, changed, installed)
		if changed || saved.Restart {
			if err := tx.SupersedeCordonAdoption(ctx, at); err != nil {
				return err
			}
		}
		if saved.Restart && status.Executes {
			saved.OwnedPause, err = daemoncompose.RequestCordonRefreshPause(ctx, tx, setBy, at)
		} else {
			err = tx.RequireNewWorkOpen(ctx)
		}
		if err != nil {
			return fmt.Errorf("refresh-cordon: %w; run it again once maintenance ends", err)
		}
		return nil
	})
	if err != nil {
		return cordonRefreshSaved{}, err
	}
	return saved, nil
}

func (p *pairingControl) registerCordonRefreshRoute(
	mux *http.ServeMux, st *store.Store, control *daemoncompose.ExecutionPauseControl,
) {
	p.handle(mux, cordonRefreshRoute, func(ctx context.Context, body json.RawMessage) (any, error) {
		request, err := decodeControlPayload[cordonRefreshRequest](body)
		if err != nil {
			return nil, err
		}
		return cordonRefreshInDaemon(ctx, st, control, runAccountPinSources, p.stateDir, request)
	})
}

func cordonRefreshInDaemon(
	ctx context.Context, st *store.Store, control *daemoncompose.ExecutionPauseControl,
	sources cordonPinSources, stateDir string, request cordonRefreshRequest,
) (any, error) {
	var status *daemoncompose.ExecutionPauseStatus
	if control != nil {
		current, err := control.Status(ctx)
		if err != nil {
			return nil, err
		}
		if current.Checking {
			return nil, errors.New("settings refresh-cordon: prod's start checks are running; run the refresh again once they finish")
		}
		status = &current
	}
	switch request.Phase {
	case cordonRefreshDiscover:
		return proposeCordonRefresh(ctx, st, sources, status)
	case cordonRefreshSave:
		if request.Proposal == nil {
			return nil, errors.New("settings refresh-cordon: save needs the proposal it confirms")
		}
		setBy, err := settingsSetBy()
		if err != nil {
			return nil, err
		}
		return saveCordonRefresh(ctx, st, sources, stateDir, *request.Proposal, status, setBy, time.Now().UTC())
	}
	return nil, fmt.Errorf("settings refresh-cordon: unknown phase %q", request.Phase)
}

func runSettingsRefreshCordonCommand(
	ctx context.Context, args []string, sources cordonPinSources, stdin io.Reader, stdout, stderr io.Writer,
) (err error) {
	flags := flag.NewFlagSet("freesided settings refresh-cordon", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "existing SQLite database path (required)")
	yes := flags.Bool("yes", false, "save the installed builds without asking")
	if err := parseSettingsFlags(flags, args); err != nil {
		return err
	}
	if *dbPath == "" {
		return errors.New("-db is required")
	}
	database, err := canonicalDatabasePath(*dbPath)
	if err != nil {
		return err
	}
	handle, client, err := openSettingsStore(ctx, database)
	if err != nil {
		return err
	}
	if client == nil {
		defer func() { err = errors.Join(err, handle.Close()) }()
		return refreshCordonOffline(ctx, handle.store, sources, filepath.Dir(database), *yes, stdin, stdout, stderr)
	}
	daemonDB := client.dbPath
	var proposal cordonRefreshProposal
	callErr := client.call(ctx, cordonRefreshRoute,
		cordonRefreshRequest{DBPath: daemonDB, Phase: cordonRefreshDiscover}, &proposal)
	if callErr == nil {
		callErr = confirmCordonRefresh(ctx, proposal, *yes, stdin, stderr)
	}
	var saved cordonRefreshSaved
	if callErr == nil && (proposal.changed() || proposal.Restart) {
		callErr = client.call(ctx, cordonRefreshRoute,
			cordonRefreshRequest{DBPath: daemonDB, Phase: cordonRefreshSave, Proposal: &proposal}, &saved)
	}
	client.Close()
	if callErr != nil {
		return callErr
	}
	report := cordonRefreshReport{
		SavedRevision: saved.Revision, Pins: proposal.Installed, Running: proposal.Running, Executes: proposal.Executes,
	}
	if !saved.Restart {
		report.Proof, report.Next = cordonRefreshUnrestarted(proposal)
		return writeCordonRefreshReport(stdout, report)
	}
	follower := cordonRefreshFollower{
		call: callExecutionPause, dbPath: daemonDB, interval: executionPausePollInterval, stderr: stderr,
	}
	report, err = follower.follow(ctx, saved, report)
	if err != nil {
		return err
	}
	return writeCordonRefreshReport(stdout, report)
}

func cordonRefreshUnrestarted(proposal cordonRefreshProposal) (proof, next string) {
	if !proposal.changed() && proposal.Running != nil && proposal.Running.Pins == proposal.Installed {
		if proposal.Running.Proof != "" {
			return string(proposal.Running.Proof), "nothing to save: prod already runs the installed builds"
		}
		return "pending", "nothing to save: prod already runs the installed builds"
	}
	return "pending", "the pins take effect, and are proved, at prod's next start with execution"
}

func refreshCordonOffline(
	ctx context.Context, st *store.Store, sources cordonPinSources, stateDir string, yes bool,
	stdin io.Reader, stdout, stderr io.Writer,
) error {
	proposal, err := proposeCordonRefresh(ctx, st, sources, nil)
	if err != nil {
		return err
	}
	if err := confirmCordonRefresh(ctx, proposal, yes, stdin, stderr); err != nil {
		return err
	}
	report := cordonRefreshReport{
		Pins: proposal.Installed, Proof: "pending",
		Next: "the pins take effect, and are proved, at prod's next start with execution",
	}
	if !proposal.changed() {
		report.Next = "nothing to save: the saved pins name the installed builds; " + report.Next
		return writeCordonRefreshReport(stdout, report)
	}
	setBy, err := settingsSetBy()
	if err != nil {
		return err
	}
	saved, err := saveCordonRefresh(ctx, st, sources, stateDir, proposal, nil, setBy, time.Now().UTC())
	if err != nil {
		return err
	}
	report.SavedRevision = saved.Revision
	return writeCordonRefreshReport(stdout, report)
}

func confirmCordonRefresh(ctx context.Context, proposal cordonRefreshProposal, yes bool, stdin io.Reader, stderr io.Writer) error {
	describe := func(name, path, digest, savedPath, savedDigest string) {
		if path == savedPath && digest == savedDigest {
			_, _ = fmt.Fprintf(stderr, "  %s: %q (sha256 %s), as saved\n", name, path, digest)
			return
		}
		_, _ = fmt.Fprintf(stderr, "  %s: %q (sha256 %s), saved %q (sha256 %s)\n", name, path, digest, savedPath, savedDigest)
	}
	_, _ = fmt.Fprintln(stderr, "settings refresh-cordon: installed builds")
	describe("agent CLI", proposal.Installed.AgentCLI, proposal.Installed.AgentCLISHA256,
		proposal.Saved.AgentCLI, proposal.Saved.AgentCLISHA256)
	if proposal.Installed.CodexCLI != "" {
		describe("Codex CLI", proposal.Installed.CodexCLI, proposal.Installed.CodexCLISHA256,
			proposal.Saved.CodexCLI, proposal.Saved.CodexCLISHA256)
	}
	if !proposal.changed() && !proposal.Restart {
		return nil
	}
	if yes {
		return nil
	}
	file, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return errors.New("standard input is not a terminal; check the builds above and rerun with -yes to save them")
	}
	question := "Save these pins"
	if proposal.Restart {
		question += " and restart prod to prove them once its running work finishes"
	}
	_, _ = fmt.Fprintf(stderr, "%s? [y/N] ", question)
	type response struct {
		answer string
		err    error
	}
	result := make(chan response, 1)
	go func() {
		answer, err := bufio.NewReader(file).ReadString('\n')
		result <- response{answer, err}
	}()
	var reply response
	select {
	case <-ctx.Done():
		return ctx.Err()
	case reply = <-result:
	}
	answer, err := reply.answer, reply.err
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read the answer: %w", err)
	}
	if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
		return errors.New("not saved: the owner did not confirm")
	}
	return nil
}

func writeCordonRefreshReport(stdout io.Writer, report cordonRefreshReport) error {
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return fmt.Errorf("write the refresh report: %w", err)
	}
	return nil
}

type cordonRefreshFollower struct {
	call     func(context.Context, string, executionPauseCommandConfig) (daemoncompose.ExecutionPauseStatus, error)
	dbPath   string
	interval time.Duration
	stderr   io.Writer
}

func (f cordonRefreshFollower) follow(
	ctx context.Context, saved cordonRefreshSaved, report cordonRefreshReport,
) (cordonRefreshReport, error) {
	recovery := fmt.Sprintf(cordonRefreshRecovery, f.dbPath, f.dbPath)
	if saved.OwnedPause != 0 {
		_, _ = fmt.Fprintln(f.stderr, "settings refresh-cordon: saved; prod starts no new work and restarts once its running work finishes")
		if err := f.awaitRelease(ctx); err != nil {
			return report, fmt.Errorf("%w; %s", err, recovery)
		}
	}
	owned := saved.OwnedPause
	resumed, err := f.call(ctx, f.dbPath, executionPauseCommandConfig{
		DBPath: f.dbPath, Action: executionPauseResume, OwnedPause: &owned,
	})
	if err != nil {
		return report, fmt.Errorf("restart prod: %w; the pins stay saved. Check freesided execution status -db %s before resuming", err, f.dbPath)
	}
	status := resumed
	if resumed.Restarting {
		_, _ = fmt.Fprintln(f.stderr, "settings refresh-cordon: prod restarts with execution and proves the cordon")
		status, err = f.awaitRestart(ctx, resumed.StartedAt)
		if err != nil {
			return report, fmt.Errorf("%w; the restart goes on without this command: freesided execution status -db %s "+
				"reports it, and freesided doctor names a failed proof", err, f.dbPath)
		}
	}
	report.Restarted, report.Executes, report.Running = true, status.Executes, status.Cordon
	switch {
	case status.Cordon == nil:
		report.Proof = "pending"
		report.Next = "prod came back without the cordon; freesided doctor names the start check or setting that keeps it from executing"
	case status.Cordon.Pins != report.Pins:
		return report, errors.New("prod came back running other pins than this refresh saved; " +
			"the settings changed during the refresh: run it again")
	case status.Cordon.Proof == "":
		report.Proof = "pending"
		report.Next = "no proof is recorded yet under the running configuration; freesided doctor reports it"
	default:
		report.Proof = string(status.Cordon.Proof)
		if status.Cordon.Proof != domain.ConformancePassed {
			report.Next = "work that needs the local cordon stays held; the daemon's log and freesided doctor name the check that failed"
		}
	}
	return report, nil
}

func (f cordonRefreshFollower) awaitRelease(ctx context.Context) error {
	for {
		status, err := f.call(ctx, f.dbPath, executionPauseCommandConfig{DBPath: f.dbPath, Action: executionPauseStatus})
		if err == nil {
			if status.Pause == nil {
				return errors.New("the pause this refresh took was cleared before prod released it")
			}
			if executionPauseHandedOver(status) && !status.Checking {
				return nil
			}
		}
		if err := f.wait(ctx); err != nil {
			return errors.New("stopped waiting for prod's running work; prod still finishes the pause")
		}
	}
}

func (f cordonRefreshFollower) awaitRestart(
	ctx context.Context, before time.Time,
) (daemoncompose.ExecutionPauseStatus, error) {
	for {
		status, err := f.call(ctx, f.dbPath, executionPauseCommandConfig{DBPath: f.dbPath, Action: executionPauseStatus})
		if err == nil && !status.StartedAt.Equal(before) && !status.Checking {
			return status, nil
		}
		if err := f.wait(ctx); err != nil {
			return daemoncompose.ExecutionPauseStatus{}, errors.New("stopped waiting for prod's restart")
		}
	}
}

func (f cordonRefreshFollower) wait(ctx context.Context) error {
	timer := time.NewTimer(f.interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
