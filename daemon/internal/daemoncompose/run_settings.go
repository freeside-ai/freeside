package daemoncompose

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type RunSettings struct {
	Instance            domain.InstanceSettings
	InstanceRevision    int
	ProjectID           domain.ProjectID
	Project             domain.ProjectSettings
	ProjectRevision     int
	WriterStopTimeout   time.Duration
	WriterStallInterval time.Duration
}

func LoadRunSettings(ctx context.Context, st *store.Store, project domain.ProjectID) (RunSettings, error) {
	var settings RunSettings
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		instance, err := readInstanceRunSettings(ctx, tx)
		if err != nil {
			return err
		}
		settings, err = readProjectRunSettings(ctx, tx, instance, project)
		return err
	})
	if err != nil {
		return RunSettings{}, fmt.Errorf("load run settings: %w", err)
	}
	return settings, nil
}

func readInstanceRunSettings(ctx context.Context, tx *store.ReadTx) (RunSettings, error) {
	record, err := tx.InstanceSettingsRecord(ctx)
	if err != nil {
		return RunSettings{}, err
	}
	return checkInstanceRecord(record)
}

func readProjectRunSettings(
	ctx context.Context, tx *store.ReadTx, instance RunSettings, project domain.ProjectID,
) (RunSettings, error) {
	record, err := tx.ProjectSettingsRecord(ctx, project)
	if err != nil {
		return RunSettings{}, err
	}
	checked, err := checkProjectRecord(record)
	if err != nil {
		return RunSettings{}, err
	}
	if err := tx.CheckProjectRepositoryBinding(ctx, project, checked.Repository.RepositoryID); err != nil {
		return RunSettings{}, err
	}
	settings := instance
	settings.ProjectID, settings.Project, settings.ProjectRevision = record.ProjectID, checked, record.Revision
	return settings, nil
}

func (s RunSettings) revisions() *domain.SettingsRevisions {
	if s.InstanceRevision == 0 && s.ProjectRevision == 0 {
		return nil
	}
	return &domain.SettingsRevisions{Instance: s.InstanceRevision, Project: s.ProjectRevision}
}

func checkInstanceRecord(record domain.InstanceSettingsRecord) (RunSettings, error) {
	instance, err := record.Settings()
	if err != nil {
		return RunSettings{}, err
	}
	if err := CheckInstanceSettings(instance); err != nil {
		return RunSettings{}, fmt.Errorf("instance settings: %w", err)
	}
	stop, stall, err := instance.Timeouts.Durations()
	if err != nil {
		return RunSettings{}, fmt.Errorf("instance settings: %w", err)
	}
	return RunSettings{
		Instance: instance, InstanceRevision: record.Revision,
		WriterStopTimeout: stop, WriterStallInterval: stall,
	}, nil
}

func checkProjectRecord(record domain.ProjectSettingsRecord) (domain.ProjectSettings, error) {
	project, err := record.Settings()
	if err != nil {
		return domain.ProjectSettings{}, err
	}
	if err := CheckProjectSettings(project); err != nil {
		return domain.ProjectSettings{}, fmt.Errorf("project %q settings: %w", record.ProjectID, err)
	}
	return project, nil
}

type RunLaunch struct {
	StateDir              string
	RigTokenFile          string
	AppStateDir           string
	AppCredentialsDir     string
	ListenPort            int
	JudgmentDigest        string
	ProviderEndpoints     []string
	ReviewWorkspaceSizeMB int64
	RunConformance        bool
	OperatingMode         domain.OperatingMode
	Served                []ServedProject
	Build                 string
	LauncherBuild         string
}

func NewClaudeDriverConfig(settings RunSettings, launch RunLaunch) ClaudeDriverConfig {
	instance, project := settings.Instance, settings.Project
	var handBackLabel string
	if project.HandBackLabel != nil {
		handBackLabel = *project.HandBackLabel
	}
	var agentImage domain.ImageRef
	if project.AgentImage != nil {
		agentImage = *project.AgentImage
	}
	var recipeBinding *domain.RecipeBinding
	if project.RecipeBinding != nil {
		binding := *project.RecipeBinding
		recipeBinding = &binding
	}
	var agentBaseImage domain.ImageRef
	if instance.Images.AgentBase != nil {
		agentBaseImage = *instance.Images.AgentBase
	}
	return ClaudeDriverConfig{
		AgentImage: agentImage, AgentBaseImage: agentBaseImage, ExporterImage: string(instance.Images.Exporter),
		RecipeBinding: recipeBinding,
		ContainerBin:  instance.HostTools.Container, SeedRoot: instance.SeedRoot,
		WriterStopTimeout: settings.WriterStopTimeout, WriterStallInterval: settings.WriterStallInterval,
		Rebuild: RebuildInputs(instance.Build), ImageBuildLimit: instance.ImageBuildLimit(),
		StateDir: launch.StateDir, RigTokenFile: launch.RigTokenFile,
		Judgments:                      newJudgmentConfig(instance.Judgment, launch.JudgmentDigest),
		ProviderEndpoints:              launch.ProviderEndpoints,
		PromptPackageFile:              instance.Prompts.PromptPackage,
		SpecificationPromptPackageFile: instance.Prompts.SpecificationPromptPackage,
		RemediationPromptPackageFile:   instance.Prompts.RemediationPromptPackage,
		VendorInstructions:             instance.Prompts.VendorInstructions,
		Repo:                           project.Repository.Repo, RepositoryID: project.Repository.RepositoryID,
		BaseRef:           project.Repository.BaseRef,
		HandBackLabel:     handBackLabel,
		AgentTreeCheckout: instance.AgentTree.Checkout, AgentTreeCommit: instance.AgentTree.Commit,
		AllowedPaths:   project.AllowedPaths,
		RunConformance: launch.RunConformance,
		StateRoot:      launch.AppStateDir, CredentialsDir: launch.AppCredentialsDir,
		OperatingMode: launch.OperatingMode,
		ReviewImage:   string(instance.Images.Review), ReviewInputRoot: instance.Review.InputRoot,
		ReviewAuthMode:     runnerio.CodexAuthMode(instance.Review.AuthMode),
		ReviewAuthSnapshot: instance.Review.AuthSnapshot, ReviewInstructions: instance.Review.Instructions,
		ReviewWorkspaceSizeMB: launch.ReviewWorkspaceSizeMB,
		HostVerification:      NewMacverifyExecutorConfig(instance.MacosVerification, launch.ListenPort),
		SettingsRevisions:     settings.revisions(),
		ProjectID:             settings.ProjectID,
		ApprovedRecipe:        project.ApprovedRecipe,
		ExecutionMode:         project.ExecutionMode,
		Served:                launch.Served,
		Cordon:                newCordonBackendConfig(instance.Cordon),
		ExecutionHosts:        newExecutionHostsConfig(instance.ExecutionHostLauncher, launch.LauncherBuild),
	}
}

func newCordonBackendConfig(section *domain.CordonSettings) cordon.BackendConfig {
	if section == nil {
		return cordon.BackendConfig{}
	}
	return cordon.BackendConfig{
		AgentCLI: section.AgentCLI, AgentCLISHA256: section.AgentCLISHA256, Projects: section.Projects,
		CodexCLI: section.CodexCLI, CodexCLISHA256: section.CodexCLISHA256,
		ProtectedRoots: slices.Clone(section.ProtectedRoots),
		StallLimit:     cordon.DefaultStallLimit, EndGrace: cordon.DefaultEndGrace, EndProofTimeout: cordon.DefaultEndProofTimeout,
	}
}

func newExecutionHostsConfig(section *domain.ExecutionHostLauncherSettings, launcherBuild string) ExecutionHostsConfig {
	if section == nil {
		return ExecutionHostsConfig{}
	}
	return ExecutionHostsConfig{LauncherSocket: section.Socket, LauncherBuild: launcherBuild}
}

func newJudgmentConfig(judgment *domain.JudgmentSettings, expectedDigest string) JudgmentConfig {
	if judgment == nil {
		return JudgmentConfig{}
	}
	return JudgmentConfig{
		CLI:                     claudeinference.Config{Binary: judgment.ClaudeBin, SHA256: judgment.ClaudeSHA256},
		PublicationAuthorPrompt: judgment.PublicationAuthorPrompt,
		ExpectedDigest:          expectedDigest,
	}
}

func NewMacverifyExecutorConfig(section *domain.MacosVerificationSettings, listenPort int) MacverifyExecutorConfig {
	if section == nil {
		return MacverifyExecutorConfig{}
	}
	portBase := section.PortBase
	if portBase == 0 {
		portBase = macverify.DefaultPortBase
	}
	return MacverifyExecutorConfig{
		Root: section.Root, Slots: slices.Clone(section.Slots), XcodeBuild: section.XcodeBuild, Swift: section.Swift,
		PortBase: portBase, ListenPort: listenPort,
	}
}
