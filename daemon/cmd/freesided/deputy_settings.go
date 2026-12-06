package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	deputySettingsVersion  = "freeside-deputy-settings-v1"
	maxDeputySettingsBytes = 1 << 20
)

type deputySettings struct {
	Version  string `json:"version"`
	Listen   string `json:"listen"`
	SeedRoot string `json:"seed_root"`
	Images   struct {
		Agent     string  `json:"agent"`
		Exporter  string  `json:"exporter"`
		Review    string  `json:"review"`
		AgentBase *string `json:"agent_base,omitempty"`
	} `json:"images"`
	ApprovedRecipe  domain.Digest   `json:"approved_recipe"`
	RetainedRecipes []domain.Digest `json:"retained_recipes,omitempty"`
	Repository      struct {
		Repo          string                    `json:"repo"`
		RepositoryID  int64                     `json:"repository_id"`
		BaseRef       string                    `json:"base_ref"`
		BaseSHA       string                    `json:"base_sha"`
		AllowedPaths  []string                  `json:"allowed_paths"`
		Checkout      string                    `json:"checkout"`
		Project       domain.ProjectID          `json:"project"`
		HandBackLabel string                    `json:"hand_back_label,omitempty"`
		WriterClass   domain.RunnerBackendClass `json:"writer_class,omitempty"`
	} `json:"repository"`
	Prompts struct {
		PromptPackage              string `json:"prompt_package"`
		SpecificationPromptPackage string `json:"specification_prompt_package"`
		RemediationPromptPackage   string `json:"remediation_prompt_package"`
		VendorInstructions         string `json:"vendor_instructions"`
	} `json:"prompts"`
	AgentTree struct {
		Checkout           string                   `json:"checkout"`
		Commit             string                   `json:"commit"`
		AuthIdentity       string                   `json:"auth_identity"`
		ReviewAuthIdentity string                   `json:"review_auth_identity"`
		CostOwner          string                   `json:"cost_owner"`
		ReviewCostOwner    string                   `json:"review_cost_owner"`
		ClaudeAccount      string                   `json:"claude_account"`
		TermsBasisDate     string                   `json:"terms_basis_date"`
		PricingRevision    string                   `json:"pricing_revision"`
		OfferNotAfter      string                   `json:"offer_not_after"`
		AuthVolume         string                   `json:"auth_volume"`
		ReviewHarness      domain.HarnessClientKind `json:"review_harness,omitempty"`
		SecondWriter       *deputySecondWriter      `json:"second_writer,omitempty"`
	} `json:"agent_tree"`
	Review struct {
		InputRoot    string             `json:"input_root"`
		AuthMode     ward.CodexAuthMode `json:"auth_mode"`
		AuthSnapshot string             `json:"auth_snapshot"`
		Instructions string             `json:"instructions"`
		Model        string             `json:"model"`
		Effort       domain.EffortLevel `json:"effort"`
	} `json:"review"`
	Writers struct {
		Specifier          deputyWriterSelection  `json:"specifier"`
		Implementer        deputyWriterSelection  `json:"implementer"`
		Remediator         deputyWriterSelection  `json:"remediator"`
		SpecifierEscalated *deputyWriterSelection `json:"specifier_escalated,omitempty"`
	} `json:"writers"`
	Judgment struct {
		ClaudeBin               string             `json:"claude_bin"`
		ClaudeSHA256            string             `json:"claude_sha256"`
		Model                   string             `json:"model"`
		Effort                  domain.EffortLevel `json:"effort"`
		PublicationAuthorPrompt string             `json:"publication_author_prompt"`
	} `json:"judgment"`
	Prod struct {
		AppStateDir       string `json:"app_state_dir"`
		AppCredentialsDir string `json:"app_credentials_dir"`
		InstalledDaemon   string `json:"installed_daemon"`
	} `json:"prod"`
	Timeouts struct {
		WriterStop  string `json:"writer_stop"`
		WriterStall string `json:"writer_stall"`
	} `json:"timeouts"`
	ManualSubmissionConfig string `json:"manual_submission_config"`
	MemoryBudgetMiB        int    `json:"memory_budget_mib"`
	Build                  struct {
		Proxy        string   `json:"proxy"`
		BaseBuildRef string   `json:"base_build_ref"`
		DNS          []string `json:"dns"`
	} `json:"build"`
	MacosVerification     *deputyMacverify                      `json:"macos_verification,omitempty"`
	Cordon                *domain.CordonSettings                `json:"cordon,omitempty"`
	ExecutionHostLauncher *domain.ExecutionHostLauncherSettings `json:"execution_host_launcher,omitempty"`
}

type loadedDeputySettings struct {
	deputySettings
	Digest   domain.Digest
	stopTime time.Duration
	stallFor time.Duration
}

func loadDeputySettings(path string) (loadedDeputySettings, error) {
	body, err := readOwnerOnlyFile(path)
	if err != nil {
		return loadedDeputySettings{}, err
	}
	if err := ward.RejectDuplicateJSONKeys(body); err != nil {
		return loadedDeputySettings{}, fmt.Errorf("settings: %w", err)
	}
	var settings deputySettings
	if err := strictjson.Decode(body, &settings, strictjson.RejectInvalidUTF8, strictjson.Limit(maxDeputySettingsBytes)); err != nil {
		return loadedDeputySettings{}, fmt.Errorf("settings: %w", err)
	}
	if err := requireEveryKey(body, reflect.TypeOf(settings), ""); err != nil {
		return loadedDeputySettings{}, fmt.Errorf("settings: %w", err)
	}
	loaded := loadedDeputySettings{deputySettings: settings, Digest: domain.Digest(contentaddr.Sum(body))}
	if err := loaded.validate(); err != nil {
		return loadedDeputySettings{}, fmt.Errorf("settings: %w", err)
	}
	return loaded, nil
}

func readOwnerOnlyFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: the operator's own settings file under the root they named
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("settings: %s is not a regular file", path)
	}
	if err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("settings: %s is not a regular file", path)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		return nil, fmt.Errorf("settings: %s has mode %04o; want 0600", path, perm)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Getuid() {
		return nil, fmt.Errorf("settings: %s is not owned by this account", path)
	}
	body, err := io.ReadAll(io.LimitReader(f, maxDeputySettingsBytes+1))
	if err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	if len(body) > maxDeputySettingsBytes {
		return nil, fmt.Errorf("settings: %s exceeds %d bytes", path, maxDeputySettingsBytes)
	}
	return body, nil
}

type deputySecondWriter struct {
	AuthIdentity  string `json:"auth_identity"`
	AuthVolume    string `json:"auth_volume"`
	ClaudeAccount string `json:"claude_account"`
	CostOwner     string `json:"cost_owner"`
}

type deputyWriterSelection struct {
	Model  string             `json:"model"`
	Effort domain.EffortLevel `json:"effort"`
}

func (s *loadedDeputySettings) writerSelections() []struct {
	role      domain.RoleName
	selection deputyWriterSelection
} {
	return []struct {
		role      domain.RoleName
		selection deputyWriterSelection
	}{
		{domain.RoleSpecifier, s.Writers.Specifier},
		{domain.RoleImplementer, s.Writers.Implementer},
		{domain.RoleRemediator, s.Writers.Remediator},
	}
}

func requireEveryKey(body []byte, t reflect.Type, prefix string) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil {
		return fmt.Errorf("%s: want an object", strings.TrimSuffix(prefix, "."))
	}
	for i := range t.NumField() {
		field := t.Field(i)
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		raw, ok := object[name]
		if !ok && options == "omitempty" {
			continue
		}
		if !ok || string(raw) == "null" {
			return fmt.Errorf("%s%s is required", prefix, name)
		}
		nested := field.Type
		if nested.Kind() == reflect.Pointer {
			nested = nested.Elem()
		}
		if nested.Kind() == reflect.Struct {
			if err := requireEveryKey(raw, nested, prefix+name+"."); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *loadedDeputySettings) validate() error {
	if s.Version != deputySettingsVersion {
		return fmt.Errorf("version %q is not %s", s.Version, deputySettingsVersion)
	}
	if s.Listen == "" {
		return errors.New("listen is required")
	}
	if s.MemoryBudgetMiB <= 0 {
		return errors.New("memory_budget_mib must be positive")
	}
	for _, image := range []struct{ name, ref string }{
		{"images.agent", s.Images.Agent}, {"images.exporter", s.Images.Exporter}, {"images.review", s.Images.Review},
	} {
		if domain.ImageRef(image.ref).Validate() != nil || imageDigestFromRef(image.ref) == "" {
			return fmt.Errorf("%s is not a digest-pinned image reference", image.name)
		}
	}
	if base := s.Images.AgentBase; base != nil && (domain.ImageRef(*base).Validate() != nil || imageDigestFromRef(*base) == "") {
		return errors.New("images.agent_base is not a digest-pinned image reference")
	}
	if !contentaddr.Valid(string(s.ApprovedRecipe)) {
		return errors.New("approved_recipe is not a sha256 digest")
	}
	seen := map[domain.Digest]bool{s.ApprovedRecipe: true}
	for _, recipe := range s.RetainedRecipes {
		if !contentaddr.Valid(string(recipe)) {
			return errors.New("retained_recipes holds a value that is not a sha256 digest")
		}
		if seen[recipe] {
			return fmt.Errorf("retained_recipes repeats %s or approved_recipe", recipe)
		}
		seen[recipe] = true
	}
	if publish.ValidateRepository(s.Repository.Repo) != nil {
		return errors.New("repository.repo is not owner/name")
	}
	if s.Repository.RepositoryID <= 0 {
		return errors.New("repository.repository_id must be positive")
	}
	if publish.ValidateBranchName(s.Repository.BaseRef) != nil {
		return errors.New("repository.base_ref is not a branch name")
	}
	if publish.ValidateCommitSHA(s.Repository.BaseSHA) != nil {
		return errors.New("repository.base_sha is not a full commit SHA")
	}
	if s.Repository.HandBackLabel != "" && publish.ValidateLabelName(s.Repository.HandBackLabel) != nil {
		return errors.New("repository.hand_back_label is not a label name")
	}
	if s.Repository.WriterClass != "" && domain.ValidateWriterClass(s.Repository.WriterClass) != nil {
		return fmt.Errorf("repository.writer_class %q is not %s or %s", s.Repository.WriterClass,
			domain.BackendCordonedHostProcess, domain.BackendFreshVMReadOnlyVolumeHandoff)
	}
	if len(s.Repository.AllowedPaths) == 0 {
		return errors.New("repository.allowed_paths is empty")
	}
	for _, path := range s.Repository.AllowedPaths {
		if strings.TrimSpace(path) == "" || strings.Contains(path, ",") {
			return errors.New("repository.allowed_paths holds an empty entry or a comma")
		}
	}
	if !engine.ExplicitAllowedPaths(s.Repository.AllowedPaths) {
		return errors.New("repository.allowed_paths must name explicit declared paths, such as src/**, not a match-everything or malformed pattern")
	}
	if s.Repository.Project == "" {
		return errors.New("repository.project is required")
	}
	if s.AgentTree.Commit == "" {
		return errors.New("agent_tree.commit is required")
	}
	for _, value := range []struct{ name, value string }{
		{"agent_tree.auth_identity", s.AgentTree.AuthIdentity},
		{"agent_tree.review_auth_identity", s.AgentTree.ReviewAuthIdentity},
		{"agent_tree.cost_owner", s.AgentTree.CostOwner},
		{"agent_tree.review_cost_owner", s.AgentTree.ReviewCostOwner},
		{"agent_tree.claude_account", s.AgentTree.ClaudeAccount},
		{"agent_tree.terms_basis_date", s.AgentTree.TermsBasisDate},
		{"agent_tree.pricing_revision", s.AgentTree.PricingRevision},
		{"agent_tree.offer_not_after", s.AgentTree.OfferNotAfter},
		{"agent_tree.auth_volume", s.AgentTree.AuthVolume},
		{"review.model", s.Review.Model},
	} {
		if value.value == "" {
			return fmt.Errorf("%s is required", value.name)
		}
	}
	if err := validateDeputySecondWriter(s.deputySettings); err != nil {
		return err
	}
	if err := validateDeputyReviewHarness(s.deputySettings); err != nil {
		return err
	}
	if s.Review.Effort == "" {
		return errors.New("review.effort is required")
	}
	for _, writer := range s.writerSelections() {
		if writer.selection.Model == "" || writer.selection.Effort == "" {
			return fmt.Errorf("writers.%s.model and writers.%s.effort are required", writer.role, writer.role)
		}
	}
	if escalated := s.Writers.SpecifierEscalated; escalated != nil {
		if escalated.Model == "" || escalated.Effort == "" {
			return errors.New("writers.specifier_escalated.model and writers.specifier_escalated.effort are required")
		}
		if *escalated == s.Writers.Specifier {
			return errors.New("writers.specifier_escalated equals writers.specifier: escalation would change nothing")
		}
	}
	judgment := []string{
		s.Judgment.ClaudeBin, s.Judgment.ClaudeSHA256, s.Judgment.Model, string(s.Judgment.Effort),
		s.Judgment.PublicationAuthorPrompt,
	}
	set := 0
	for _, value := range judgment {
		if value != "" {
			set++
		}
	}
	if set != 0 && set != len(judgment) {
		return errors.New("judgment fields must be all empty or all set")
	}
	paths := []struct{ name, value string }{
		{"seed_root", s.SeedRoot},
		{"repository.checkout", s.Repository.Checkout},
		{"prompts.prompt_package", s.Prompts.PromptPackage},
		{"prompts.specification_prompt_package", s.Prompts.SpecificationPromptPackage},
		{"prompts.remediation_prompt_package", s.Prompts.RemediationPromptPackage},
		{"prompts.vendor_instructions", s.Prompts.VendorInstructions},
		{"agent_tree.checkout", s.AgentTree.Checkout},
		{"review.input_root", s.Review.InputRoot},
		{"review.auth_snapshot", s.Review.AuthSnapshot},
		{"review.instructions", s.Review.Instructions},
		{"prod.app_state_dir", s.Prod.AppStateDir},
		{"prod.app_credentials_dir", s.Prod.AppCredentialsDir},
		{"prod.installed_daemon", s.Prod.InstalledDaemon},
	}
	if set != 0 {
		paths = append(paths,
			struct{ name, value string }{"judgment.claude_bin", s.Judgment.ClaudeBin},
			struct{ name, value string }{"judgment.publication_author_prompt", s.Judgment.PublicationAuthorPrompt})
	}
	if s.ManualSubmissionConfig != "" {
		paths = append(paths, struct{ name, value string }{"manual_submission_config", s.ManualSubmissionConfig})
	}
	for _, path := range paths {
		if !filepath.IsAbs(path.value) {
			return fmt.Errorf("%s must be an absolute path", path.name)
		}
		if filepath.Clean(path.value) != path.value {
			return fmt.Errorf("%s must be a clean path", path.name)
		}
	}
	if s.Prompts.VendorInstructions == string(filepath.Separator) {
		return errors.New("prompts.vendor_instructions must not be the root directory")
	}
	var err error
	if s.stopTime, err = nonNegativeDuration(s.Timeouts.WriterStop); err != nil {
		return fmt.Errorf("timeouts.writer_stop: %w", err)
	}
	if s.stallFor, err = nonNegativeDuration(s.Timeouts.WriterStall); err != nil {
		return fmt.Errorf("timeouts.writer_stall: %w", err)
	}
	if err := validateDeputyMacverify(s.MacosVerification); err != nil {
		return err
	}
	if s.Cordon != nil {
		if err := s.Cordon.Validate(); err != nil {
			return err
		}
	}
	if s.ExecutionHostLauncher != nil {
		if err := s.ExecutionHostLauncher.Validate(); err != nil {
			return err
		}
	}
	if s.Build.BaseBuildRef == "" {
		if len(s.Build.DNS) != 0 {
			return errors.New("build.dns requires build.base_build_ref")
		}
		if err := projectimage.ValidateBuildProxy(s.Build.Proxy); err != nil {
			return fmt.Errorf("build.proxy: %w", err)
		}
	} else if err := s.rebuildInputs().Validate(); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	return nil
}

func (s *loadedDeputySettings) runSettings(containerBin string) daemoncompose.RunSettings {
	instance := domain.InstanceSettings{
		HostTools: domain.HostToolsSettings{Container: containerBin},
		Images: domain.InstanceImageSettings{
			Exporter: domain.ImageRef(s.Images.Exporter), Review: domain.ImageRef(s.Images.Review),
		},
		SeedRoot: s.SeedRoot,
		Prompts: domain.PromptSettings{
			PromptPackage:              s.Prompts.PromptPackage,
			SpecificationPromptPackage: s.Prompts.SpecificationPromptPackage,
			RemediationPromptPackage:   s.Prompts.RemediationPromptPackage,
			VendorInstructions:         s.Prompts.VendorInstructions,
		},
		AgentTree: domain.AgentTreeSettings{Checkout: s.AgentTree.Checkout, Commit: s.AgentTree.Commit},
		Review: domain.InstanceReviewSettings{
			InputRoot: s.Review.InputRoot, AuthMode: string(s.Review.AuthMode),
			AuthSnapshot: s.Review.AuthSnapshot, Instructions: s.Review.Instructions,
		},
		Timeouts: domain.TimeoutSettings{WriterStop: s.Timeouts.WriterStop, WriterStall: s.Timeouts.WriterStall},
		Build: domain.BuildSettings{
			Proxy: s.Build.Proxy, BaseBuildRef: s.Build.BaseBuildRef, DNS: slices.Clone(s.Build.DNS),
		},
	}
	if s.Judgment.ClaudeBin != "" {
		instance.Judgment = &domain.JudgmentSettings{
			ClaudeBin: s.Judgment.ClaudeBin, ClaudeSHA256: s.Judgment.ClaudeSHA256,
			PublicationAuthorPrompt: s.Judgment.PublicationAuthorPrompt,
		}
	}
	if s.ManualSubmissionConfig != "" {
		instance.ManualSubmissionConfig = new(s.ManualSubmissionConfig)
	}
	if s.Images.AgentBase != nil {
		instance.Images.AgentBase = new(domain.ImageRef(*s.Images.AgentBase))
	}
	if s.MacosVerification != nil {
		section := *s.MacosVerification
		section.Slots = slices.Clone(section.Slots)
		instance.MacosVerification = &section
	}
	if s.Cordon != nil {
		section := *s.Cordon
		section.ProtectedRoots = slices.Clone(section.ProtectedRoots)
		instance.Cordon = &section
	}
	if s.ExecutionHostLauncher != nil {
		section := *s.ExecutionHostLauncher
		instance.ExecutionHostLauncher = &section
	}
	project := domain.ProjectSettings{
		Repository: domain.ProjectRepositorySettings{
			Repo: s.Repository.Repo, RepositoryID: s.Repository.RepositoryID, BaseRef: s.Repository.BaseRef,
		},
		AllowedPaths:   slices.Clone(s.Repository.AllowedPaths),
		ApprovedRecipe: s.ApprovedRecipe,
		AgentImage:     new(domain.ImageRef(s.Images.Agent)),
	}
	if s.Repository.HandBackLabel != "" {
		project.HandBackLabel = new(s.Repository.HandBackLabel)
	}
	if s.Repository.WriterClass != "" {
		project.WriterClass = new(s.Repository.WriterClass)
	}
	return daemoncompose.RunSettings{
		Instance: instance, ProjectID: s.Repository.Project, Project: project,
		WriterStopTimeout: s.stopTime, WriterStallInterval: s.stallFor,
	}
}

func (s *loadedDeputySettings) storeRecipes() map[domain.Digest]bool {
	recipes := map[domain.Digest]bool{s.ApprovedRecipe: true}
	for _, recipe := range s.RetainedRecipes {
		recipes[recipe] = true
	}
	return recipes
}

func (s *loadedDeputySettings) keysNotImported() []string {
	keys := []string{
		"version", "listen", "repository.base_sha", "repository.checkout",
		"agent_tree.auth_identity", "agent_tree.review_auth_identity", "agent_tree.cost_owner",
		"agent_tree.review_cost_owner", "agent_tree.claude_account", "agent_tree.terms_basis_date",
		"agent_tree.pricing_revision", "agent_tree.offer_not_after", "agent_tree.auth_volume",
	}
	if s.AgentTree.ReviewHarness != "" {
		keys = append(keys, "agent_tree.review_harness")
	}
	if s.AgentTree.SecondWriter != nil {
		keys = append(keys, "agent_tree.second_writer")
	}
	if len(s.RetainedRecipes) > 0 {
		keys = append(keys, "retained_recipes")
	}
	keys = append(keys, "writers", "review.model", "review.effort", "judgment.model", "judgment.effort",
		"prod", "memory_budget_mib")
	return keys
}

func (s *loadedDeputySettings) rebuildInputs() projectimage.BuildInputs {
	if s.Build.BaseBuildRef == "" {
		return projectimage.BuildInputs{}
	}
	return projectimage.BuildInputs{BaseBuildRef: s.Build.BaseBuildRef, BuildProxy: s.Build.Proxy, DNS: s.Build.DNS}
}

func nonNegativeDuration(raw string) (time.Duration, error) {
	value, err := time.ParseDuration(raw)
	if err != nil {
		return 0, errors.New("not a duration such as 10m or 0s")
	}
	if value < 0 {
		return 0, errors.New("must not be negative")
	}
	return value, nil
}

func (s deputySettings) reviewHarness() domain.HarnessClientKind {
	if s.AgentTree.ReviewHarness == "" {
		return domain.HarnessClientCodexCLI
	}
	return s.AgentTree.ReviewHarness
}

func validateDeputyReviewHarness(s deputySettings) error {
	sharedIdentity := s.AgentTree.AuthIdentity == s.AgentTree.ReviewAuthIdentity
	switch s.reviewHarness() {
	case domain.HarnessClientCodexCLI:
		if s.Review.AuthMode != ward.CodexAuthSubscription {
			return errors.New("review.auth_mode must be subscription; api_key enrollment is not supported yet (#1677)")
		}
		if sharedIdentity {
			return errors.New("agent_tree.review_auth_identity must differ from agent_tree.auth_identity")
		}
		return nil
	case domain.HarnessClientClaudeCode:
		if s.Review.AuthMode != ward.CodexAuthSetupToken {
			return errors.New("review.auth_mode must be setup_token with agent_tree.review_harness claude_code")
		}
		if sharedIdentity && s.AgentTree.ReviewCostOwner != s.AgentTree.CostOwner {
			return errors.New("agent_tree.review_auth_identity is agent_tree.auth_identity, " +
				"so agent_tree.review_cost_owner must equal agent_tree.cost_owner")
		}
		return nil
	case domain.HarnessClientAntigravityCLI:
	}
	return fmt.Errorf("agent_tree.review_harness %q is not codex_cli or claude_code", s.AgentTree.ReviewHarness)
}

func validateDeputySecondWriter(s deputySettings) error {
	second := s.AgentTree.SecondWriter
	if second == nil {
		return nil
	}
	for _, value := range []struct{ name, value string }{
		{"agent_tree.second_writer.auth_identity", second.AuthIdentity},
		{"agent_tree.second_writer.auth_volume", second.AuthVolume},
		{"agent_tree.second_writer.claude_account", second.ClaudeAccount},
		{"agent_tree.second_writer.cost_owner", second.CostOwner},
	} {
		if value.value == "" {
			return fmt.Errorf("%s is required", value.name)
		}
	}
	switch {
	case second.AuthIdentity == s.AgentTree.AuthIdentity:
		return errors.New("agent_tree.second_writer.auth_identity must differ from agent_tree.auth_identity")
	case second.AuthIdentity == s.AgentTree.ReviewAuthIdentity:
		return errors.New("agent_tree.second_writer.auth_identity must differ from agent_tree.review_auth_identity")
	case second.AuthVolume == s.AgentTree.AuthVolume:
		return errors.New("agent_tree.second_writer.auth_volume must differ from agent_tree.auth_volume")
	case second.ClaudeAccount == s.AgentTree.ClaudeAccount:
		return errors.New("agent_tree.second_writer.claude_account must differ from agent_tree.claude_account")
	}
	return nil
}
