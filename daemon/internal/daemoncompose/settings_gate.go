package daemoncompose

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func CheckInstanceSettingsSection(settings domain.InstanceSettings, section domain.InstanceSettingsSection) error {
	if err := settings.ValidateSection(section); err != nil {
		return err
	}
	switch section {
	case domain.InstanceSectionReview:
		if !slices.Contains(ReviewAuthModes, runnerio.CodexAuthMode(settings.Review.AuthMode)) {
			return fmt.Errorf("review.auth_mode %q is not one of %v", settings.Review.AuthMode, ReviewAuthModes)
		}
	case domain.InstanceSectionBuild:
		return checkBuildSettings(settings.Build)
	case domain.InstanceSectionAgentBase:
		if err := publish.ValidateRepository(settings.AgentBase.Repository); err != nil {
			return fmt.Errorf("agent_base.repository: %w", err)
		}
	case domain.InstanceSectionHostTools, domain.InstanceSectionImages, domain.InstanceSectionSeedRoot,
		domain.InstanceSectionPrompts, domain.InstanceSectionAgentTree, domain.InstanceSectionJudgment,
		domain.InstanceSectionTimeouts, domain.InstanceSectionManualSubmissionConfig,
		domain.InstanceSectionMacosVerification, domain.InstanceSectionExecutionPause,
		domain.InstanceSectionCordonedLaunches, domain.InstanceSectionExecution,
		domain.InstanceSectionImageBuilds, domain.InstanceSectionCordon,
		domain.InstanceSectionExecutionHostLauncher:
	}
	return nil
}

func checkBuildSettings(build domain.BuildSettings) error {
	if build.BaseBuildRef != "" && !imageTagShaped(build.BaseBuildRef) {
		return errors.New("build.base_build_ref is not a local image tag")
	}
	if build.BaseBuildRef != "" && slices.ContainsFunc(build.DNS, func(server string) bool {
		return server == "" || strings.HasPrefix(server, "-") || strings.ContainsAny(server, " \t\r\n")
	}) {
		return errors.New("build.dns has an entry that is not a DNS server address")
	}
	if build.Proxy != "" && !credentialFreeHTTPProxy(build.Proxy) {
		return errors.New("build.proxy is not an http:// address without credentials, a path, or a query")
	}
	return nil
}

func imageTagShaped(ref string) bool {
	return !strings.HasPrefix(ref, "-") && !strings.ContainsAny(ref, " \t\r\n@") && !strings.Contains(ref, "://")
}

func credentialFreeHTTPProxy(raw string) bool {
	proxy, err := url.Parse(raw)
	return err == nil && proxy.Scheme == "http" && proxy.Host != "" && proxy.User == nil &&
		(proxy.Path == "" || proxy.Path == "/") && proxy.RawQuery == "" && proxy.Fragment == ""
}

func CheckProjectSettingsSection(settings domain.ProjectSettings, section domain.ProjectSettingsSection) error {
	if err := settings.ValidateSection(section); err != nil {
		return err
	}
	switch section {
	case domain.ProjectSectionRepository:
		if publish.ValidateRepository(settings.Repository.Repo) != nil {
			return errors.New("repository.repo is not owner/name")
		}
		if strings.HasPrefix(settings.Repository.BaseRef, "refs/") ||
			publish.ValidateBranchName(settings.Repository.BaseRef) != nil {
			return errors.New("repository.base_ref is not a branch name")
		}
	case domain.ProjectSectionAllowedPaths:
		if !engine.ExplicitAllowedPaths(settings.AllowedPaths) {
			return errors.New("allowed_paths must name explicit declared paths, such as src/**, not a match-everything or malformed pattern")
		}
	case domain.ProjectSectionApprovedRecipe:
		if !contentaddr.Valid(string(settings.ApprovedRecipe)) {
			return errors.New("approved_recipe is not a sha256 digest")
		}
	case domain.ProjectSectionHandBackLabel:
		if publish.ValidateLabelName(*settings.HandBackLabel) != nil {
			return errors.New("hand_back_label is not a label name")
		}
	case domain.ProjectSectionRecipeBinding:
		if publish.ValidateRepository(settings.RecipeBinding.Repository) != nil {
			return errors.New("recipe_binding.repository is not owner/name")
		}
	case domain.ProjectSectionRetainedRecipes, domain.ProjectSectionAgentImage, domain.ProjectSectionExecutionMode,
		domain.ProjectSectionEnabled,
		domain.ProjectSectionSimulator, domain.ProjectSectionDesktopControl, domain.ProjectSectionSlotVerification:
	}
	return nil
}

func CheckInstanceSettings(settings domain.InstanceSettings) error {
	for _, section := range domain.AllInstanceSettingsSections {
		value, err := settings.SectionValue(section)
		if err != nil {
			return err
		}
		if value == nil {
			continue
		}
		if err := CheckInstanceSettingsSection(settings, section); err != nil {
			return err
		}
	}
	return nil
}

func CheckProjectSettings(settings domain.ProjectSettings) error {
	for _, section := range domain.AllProjectSettingsSections {
		value, err := settings.SectionValue(section)
		if err != nil {
			return err
		}
		if value == nil {
			continue
		}
		if err := CheckProjectSettingsSection(settings, section); err != nil {
			return err
		}
	}
	if err := settings.Validate(); err != nil {
		return err
	}
	if binding := settings.RecipeBinding; binding != nil {
		if binding.Repository != settings.Repository.Repo || binding.RepositoryID != settings.Repository.RepositoryID {
			return fmt.Errorf("recipe_binding names repository %s (%d), not the project's %s (%d)",
				binding.Repository, binding.RepositoryID, settings.Repository.Repo, settings.Repository.RepositoryID)
		}
		if binding.RecipeDigest != settings.ApprovedRecipe {
			return fmt.Errorf("recipe_binding binds recipe %s, which is not the approved_recipe %s",
				binding.RecipeDigest, settings.ApprovedRecipe)
		}
	}
	return nil
}
