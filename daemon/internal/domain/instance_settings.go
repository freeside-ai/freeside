package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type InstanceSettingsSection string

const (
	InstanceSectionHostTools              InstanceSettingsSection = "host_tools"
	InstanceSectionImages                 InstanceSettingsSection = "images"
	InstanceSectionSeedRoot               InstanceSettingsSection = "seed_root"
	InstanceSectionPrompts                InstanceSettingsSection = "prompts"
	InstanceSectionAgentTree              InstanceSettingsSection = "agent_tree"
	InstanceSectionReview                 InstanceSettingsSection = "review"
	InstanceSectionJudgment               InstanceSettingsSection = "judgment"
	InstanceSectionTimeouts               InstanceSettingsSection = "timeouts"
	InstanceSectionManualSubmissionConfig InstanceSettingsSection = "manual_submission_config"
	InstanceSectionBuild                  InstanceSettingsSection = "build"
	InstanceSectionMacosVerification      InstanceSettingsSection = "macos_verification"
	InstanceSectionExecutionPause         InstanceSettingsSection = "execution_pause"
	InstanceSectionCordonedLaunches       InstanceSettingsSection = "cordoned_launches"
	InstanceSectionExecution              InstanceSettingsSection = "execution"
	InstanceSectionImageBuilds            InstanceSettingsSection = "image_builds"
	InstanceSectionAgentBase              InstanceSettingsSection = "agent_base"
	InstanceSectionCordon                 InstanceSettingsSection = "cordon"
	InstanceSectionExecutionHostLauncher  InstanceSettingsSection = "execution_host_launcher"
)

var AllInstanceSettingsSections = []InstanceSettingsSection{
	InstanceSectionHostTools, InstanceSectionImages, InstanceSectionSeedRoot, InstanceSectionPrompts,
	InstanceSectionAgentTree, InstanceSectionReview, InstanceSectionJudgment, InstanceSectionTimeouts,
	InstanceSectionManualSubmissionConfig, InstanceSectionBuild, InstanceSectionMacosVerification,
	InstanceSectionExecutionPause, InstanceSectionCordonedLaunches, InstanceSectionExecution,
	InstanceSectionImageBuilds, InstanceSectionAgentBase, InstanceSectionCordon,
	InstanceSectionExecutionHostLauncher,
}

func (s InstanceSettingsSection) valid() bool {
	switch s {
	case InstanceSectionHostTools, InstanceSectionImages, InstanceSectionSeedRoot, InstanceSectionPrompts,
		InstanceSectionAgentTree, InstanceSectionReview, InstanceSectionJudgment, InstanceSectionTimeouts,
		InstanceSectionManualSubmissionConfig, InstanceSectionBuild, InstanceSectionMacosVerification,
		InstanceSectionExecutionPause, InstanceSectionCordonedLaunches, InstanceSectionExecution,
		InstanceSectionImageBuilds, InstanceSectionAgentBase, InstanceSectionCordon,
		InstanceSectionExecutionHostLauncher:
		return true
	default:
		return false
	}
}

func ParseInstanceSettingsSection(name string) (InstanceSettingsSection, error) {
	if s := InstanceSettingsSection(name); s.valid() {
		return s, nil
	}
	return "", fmt.Errorf("instance settings section %q: %w", name, ErrUnknownSettingsSection)
}

func (s InstanceSettingsSection) Optional() bool {
	switch s {
	case InstanceSectionJudgment, InstanceSectionManualSubmissionConfig, InstanceSectionMacosVerification,
		InstanceSectionExecutionPause, InstanceSectionCordonedLaunches, InstanceSectionExecution,
		InstanceSectionImageBuilds, InstanceSectionAgentBase, InstanceSectionCordon,
		InstanceSectionExecutionHostLauncher:
		return true
	case InstanceSectionHostTools, InstanceSectionImages, InstanceSectionSeedRoot, InstanceSectionPrompts,
		InstanceSectionAgentTree, InstanceSectionReview, InstanceSectionTimeouts, InstanceSectionBuild:
		return false
	}
	return false
}

type HostToolsSettings struct {
	Container string `json:"container"`
}

type InstanceImageSettings struct {
	Exporter  ImageRef  `json:"exporter"`
	Review    ImageRef  `json:"review"`
	AgentBase *ImageRef `json:"agent_base,omitempty"`
}

type PromptSettings struct {
	PromptPackage              string `json:"prompt_package"`
	SpecificationPromptPackage string `json:"specification_prompt_package"`
	RemediationPromptPackage   string `json:"remediation_prompt_package"`
	VendorInstructions         string `json:"vendor_instructions"`
}

type AgentTreeSettings struct {
	Checkout string `json:"checkout"`
	Commit   string `json:"commit"`
}

type InstanceReviewSettings struct {
	InputRoot    string `json:"input_root"`
	AuthMode     string `json:"auth_mode"`
	AuthSnapshot string `json:"auth_snapshot"`
	Instructions string `json:"instructions"`
}

type JudgmentSettings struct {
	ClaudeBin               string `json:"claude_bin"`
	ClaudeSHA256            string `json:"claude_sha256"`
	PublicationAuthorPrompt string `json:"publication_author_prompt"`
}

type TimeoutSettings struct {
	WriterStop  string `json:"writer_stop"`
	WriterStall string `json:"writer_stall"`
}

func (t TimeoutSettings) Durations() (writerStop, writerStall time.Duration, err error) {
	if writerStop, err = nonNegativeDuration(t.WriterStop); err != nil {
		return 0, 0, fmt.Errorf("timeouts.writer_stop: %w", err)
	}
	if writerStall, err = nonNegativeDuration(t.WriterStall); err != nil {
		return 0, 0, fmt.Errorf("timeouts.writer_stall: %w", err)
	}
	return writerStop, writerStall, nil
}

type BuildSettings struct {
	Proxy        string   `json:"proxy"`
	BaseBuildRef string   `json:"base_build_ref"`
	DNS          []string `json:"dns"`
}

type MacosVerificationSettings struct {
	Root       string   `json:"root"`
	Slots      []string `json:"slots"`
	XcodeBuild string   `json:"xcode_build"`
	Swift      string   `json:"swift"`
	PortBase   int      `json:"port_base,omitempty"`
}

func (m MacosVerificationSettings) Validate() error {
	if !filepath.IsAbs(m.Root) {
		return errors.New("macos_verification.root must be an absolute path")
	}
	if filepath.Clean(m.Root) != m.Root {
		return errors.New("macos_verification.root must be a clean path")
	}
	if len(m.Slots) == 0 {
		return errors.New("macos_verification.slots is empty")
	}
	for i, slot := range m.Slots {
		if slot == "" {
			return errors.New("macos_verification.slots holds an empty name")
		}
		if slices.Contains(m.Slots[:i], slot) {
			return fmt.Errorf("macos_verification.slots names %q twice", slot)
		}
	}
	if m.XcodeBuild == "" {
		return errors.New("macos_verification.xcode_build is required")
	}
	if m.Swift == "" {
		return errors.New("macos_verification.swift is required")
	}
	return nil
}

type CordonSettings struct {
	AgentCLI       string   `json:"agent_cli"`
	AgentCLISHA256 string   `json:"agent_cli_sha256"`
	Projects       string   `json:"projects"`
	ProtectedRoots []string `json:"protected_roots,omitempty"`
	CodexCLI       string   `json:"codex_cli,omitempty"`
	CodexCLISHA256 string   `json:"codex_cli_sha256,omitempty"`

	AdoptVendorUpdates []AgentVendor `json:"adopt_vendor_updates,omitempty"`
}

var cordonSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (c CordonSettings) Validate() error {
	if err := requireCleanAbsolutePath("cordon.agent_cli", c.AgentCLI); err != nil {
		return err
	}
	if !cordonSHA256.MatchString(c.AgentCLISHA256) {
		return errors.New("cordon.agent_cli_sha256 must be 64 lowercase hex digits")
	}
	if err := requireCleanAbsolutePath("cordon.projects", c.Projects); err != nil {
		return err
	}
	for i, root := range c.ProtectedRoots {
		if err := requireCleanAbsolutePath("cordon.protected_roots", root); err != nil {
			return err
		}
		if slices.Contains(c.ProtectedRoots[:i], root) {
			return fmt.Errorf("cordon.protected_roots names %q twice", root)
		}
	}
	if c.CodexCLI != "" || c.CodexCLISHA256 != "" {
		if err := requireCleanAbsolutePath("cordon.codex_cli", c.CodexCLI); err != nil {
			return err
		}
		if !cordonSHA256.MatchString(c.CodexCLISHA256) {
			return errors.New("cordon.codex_cli_sha256 must be 64 lowercase hex digits")
		}
	}
	for i, vendor := range c.AdoptVendorUpdates {
		if c.Pin(vendor) == (CordonPin{}) {
			return fmt.Errorf("cordon.adopt_vendor_updates names %q, which the cordon has no CLI for", vendor)
		}
		if slices.Contains(c.AdoptVendorUpdates[:i], vendor) {
			return fmt.Errorf("cordon.adopt_vendor_updates names %q twice", vendor)
		}
	}
	return nil
}

type ExecutionHostLauncherSettings struct {
	Socket string `json:"socket"`
}

func (e ExecutionHostLauncherSettings) Validate() error {
	return requireCleanAbsolutePath("execution_host_launcher.socket", e.Socket)
}

type ExecutionPauseState string

const (
	ExecutionPauseRequested ExecutionPauseState = "requested"
	ExecutionPauseReleased  ExecutionPauseState = "released"
)

var AllExecutionPauseStates = []ExecutionPauseState{ExecutionPauseRequested, ExecutionPauseReleased}

func (s ExecutionPauseState) valid() bool {
	switch s {
	case ExecutionPauseRequested, ExecutionPauseReleased:
		return true
	default:
		return false
	}
}

type ExecutionPauseSettings struct {
	State ExecutionPauseState `json:"state"`
}

type CordonedLaunchSettings struct {
	MaxConcurrent int `json:"max_concurrent"`
}

type ImageBuildSettings struct {
	MaxConcurrent int `json:"max_concurrent"`
}

func (s InstanceSettings) ImageBuildLimit() int {
	if s.ImageBuilds == nil {
		return 1
	}
	return s.ImageBuilds.MaxConcurrent
}

type EnabledSettings struct {
	Enabled bool `json:"enabled"`
}

type AgentBaseSettings struct {
	RepositoryID int64  `json:"repository_id"`
	Repository   string `json:"repository"`
}

type InstanceSettings struct {
	HostTools              HostToolsSettings              `json:"host_tools"`
	Images                 InstanceImageSettings          `json:"images"`
	SeedRoot               string                         `json:"seed_root"`
	Prompts                PromptSettings                 `json:"prompts"`
	AgentTree              AgentTreeSettings              `json:"agent_tree"`
	Review                 InstanceReviewSettings         `json:"review"`
	Judgment               *JudgmentSettings              `json:"judgment"`
	Timeouts               TimeoutSettings                `json:"timeouts"`
	ManualSubmissionConfig *string                        `json:"manual_submission_config"`
	Build                  BuildSettings                  `json:"build"`
	MacosVerification      *MacosVerificationSettings     `json:"macos_verification"`
	ExecutionPause         *ExecutionPauseSettings        `json:"execution_pause"`
	CordonedLaunches       *CordonedLaunchSettings        `json:"cordoned_launches"`
	Execution              *EnabledSettings               `json:"execution"`
	ImageBuilds            *ImageBuildSettings            `json:"image_builds"`
	AgentBase              *AgentBaseSettings             `json:"agent_base"`
	Cordon                 *CordonSettings                `json:"cordon"`
	ExecutionHostLauncher  *ExecutionHostLauncherSettings `json:"execution_host_launcher"`
}

func (s InstanceSettings) Validate() error {
	for _, section := range AllInstanceSettingsSections {
		if section.Optional() && s.unset(section) {
			continue
		}
		if err := s.ValidateSection(section); err != nil {
			return err
		}
	}
	return nil
}

func (s InstanceSettings) unset(section InstanceSettingsSection) bool {
	switch section {
	case InstanceSectionJudgment:
		return s.Judgment == nil
	case InstanceSectionManualSubmissionConfig:
		return s.ManualSubmissionConfig == nil
	case InstanceSectionMacosVerification:
		return s.MacosVerification == nil
	case InstanceSectionExecutionPause:
		return s.ExecutionPause == nil
	case InstanceSectionCordonedLaunches:
		return s.CordonedLaunches == nil
	case InstanceSectionExecution:
		return s.Execution == nil
	case InstanceSectionImageBuilds:
		return s.ImageBuilds == nil
	case InstanceSectionAgentBase:
		return s.AgentBase == nil
	case InstanceSectionCordon:
		return s.Cordon == nil
	case InstanceSectionExecutionHostLauncher:
		return s.ExecutionHostLauncher == nil
	case InstanceSectionHostTools, InstanceSectionImages, InstanceSectionSeedRoot, InstanceSectionPrompts,
		InstanceSectionAgentTree, InstanceSectionReview, InstanceSectionTimeouts, InstanceSectionBuild:
		return false
	}
	return false
}

func (s InstanceSettings) ValidateSection(section InstanceSettingsSection) error {
	switch section {
	case InstanceSectionHostTools:
		return requireCleanAbsolutePath("host_tools.container", s.HostTools.Container)
	case InstanceSectionImages:
		if s.Images.Exporter.Validate() != nil {
			return errors.New("images.exporter is not a digest-pinned image reference")
		}
		if s.Images.Review.Validate() != nil {
			return errors.New("images.review is not a digest-pinned image reference")
		}
		if s.Images.AgentBase != nil && s.Images.AgentBase.Validate() != nil {
			return errors.New("images.agent_base is not a digest-pinned image reference")
		}
		return nil
	case InstanceSectionSeedRoot:
		return requireCleanAbsolutePath("seed_root", s.SeedRoot)
	case InstanceSectionPrompts:
		return validatePromptSettings(s.Prompts)
	case InstanceSectionAgentTree:
		if err := requireCleanAbsolutePath("agent_tree.checkout", s.AgentTree.Checkout); err != nil {
			return err
		}
		if s.AgentTree.Commit == "" {
			return errors.New("agent_tree.commit is required")
		}
		return nil
	case InstanceSectionReview:
		return validateReviewSettings(s.Review)
	case InstanceSectionJudgment:
		return validateJudgmentSettings(s.Judgment)
	case InstanceSectionTimeouts:
		_, _, err := s.Timeouts.Durations()
		return err
	case InstanceSectionManualSubmissionConfig:
		if s.ManualSubmissionConfig == nil {
			return errors.New("manual_submission_config is required")
		}
		return requireCleanAbsolutePath("manual_submission_config", *s.ManualSubmissionConfig)
	case InstanceSectionBuild:
		if s.Build.BaseBuildRef == "" && len(s.Build.DNS) != 0 {
			return errors.New("build.dns requires build.base_build_ref")
		}
		return nil
	case InstanceSectionMacosVerification:
		if s.MacosVerification == nil {
			return errors.New("macos_verification is required")
		}
		return s.MacosVerification.Validate()
	case InstanceSectionExecutionPause:
		if s.ExecutionPause == nil {
			return errors.New("execution_pause is required")
		}
		if !s.ExecutionPause.State.valid() {
			return fmt.Errorf("execution_pause.state %q is not requested or released", s.ExecutionPause.State)
		}
		return nil
	case InstanceSectionCordonedLaunches:
		if s.CordonedLaunches == nil {
			return errors.New("cordoned_launches is required")
		}
		if s.CordonedLaunches.MaxConcurrent < 1 {
			return fmt.Errorf("cordoned_launches.max_concurrent %d must be at least 1", s.CordonedLaunches.MaxConcurrent)
		}
		return nil
	case InstanceSectionExecution:
		if s.Execution == nil {
			return errors.New("execution is required")
		}
		return nil
	case InstanceSectionImageBuilds:
		if s.ImageBuilds == nil {
			return errors.New("image_builds is required")
		}
		if s.ImageBuilds.MaxConcurrent < 1 {
			return fmt.Errorf("image_builds.max_concurrent %d must be at least 1", s.ImageBuilds.MaxConcurrent)
		}
		return nil
	case InstanceSectionAgentBase:
		if s.AgentBase == nil {
			return errors.New("agent_base is required")
		}
		if err := validAgentBaseSource(s.AgentBase.RepositoryID, s.AgentBase.Repository); err != nil {
			return fmt.Errorf("agent_base: %w", err)
		}
		return nil
	case InstanceSectionCordon:
		if s.Cordon == nil {
			return errors.New("cordon is required")
		}
		return s.Cordon.Validate()
	case InstanceSectionExecutionHostLauncher:
		if s.ExecutionHostLauncher == nil {
			return errors.New("execution_host_launcher is required")
		}
		return s.ExecutionHostLauncher.Validate()
	}
	return fmt.Errorf("instance settings section %q: %w", section, ErrUnknownSettingsSection)
}

func validatePromptSettings(p PromptSettings) error {
	for _, path := range []struct{ name, value string }{
		{"prompts.prompt_package", p.PromptPackage},
		{"prompts.specification_prompt_package", p.SpecificationPromptPackage},
		{"prompts.remediation_prompt_package", p.RemediationPromptPackage},
		{"prompts.vendor_instructions", p.VendorInstructions},
	} {
		if err := requireCleanAbsolutePath(path.name, path.value); err != nil {
			return err
		}
	}
	if p.VendorInstructions == string(filepath.Separator) {
		return errors.New("prompts.vendor_instructions must not be the root directory")
	}
	return nil
}

func validateReviewSettings(r InstanceReviewSettings) error {
	for _, path := range []struct{ name, value string }{
		{"review.input_root", r.InputRoot},
		{"review.auth_snapshot", r.AuthSnapshot},
		{"review.instructions", r.Instructions},
	} {
		if err := requireCleanAbsolutePath(path.name, path.value); err != nil {
			return err
		}
	}
	if r.AuthMode == "" {
		return errors.New("review.auth_mode is required")
	}
	return nil
}

func validateJudgmentSettings(j *JudgmentSettings) error {
	if j == nil {
		return errors.New("judgment is required")
	}
	if err := requireCleanAbsolutePath("judgment.claude_bin", j.ClaudeBin); err != nil {
		return err
	}
	if j.ClaudeSHA256 == "" {
		return errors.New("judgment.claude_sha256 is required")
	}
	return requireCleanAbsolutePath("judgment.publication_author_prompt", j.PublicationAuthorPrompt)
}

func (s *InstanceSettings) field(section InstanceSettingsSection) any {
	switch section {
	case InstanceSectionHostTools:
		return &s.HostTools
	case InstanceSectionImages:
		return &s.Images
	case InstanceSectionSeedRoot:
		return &s.SeedRoot
	case InstanceSectionPrompts:
		return &s.Prompts
	case InstanceSectionAgentTree:
		return &s.AgentTree
	case InstanceSectionReview:
		return &s.Review
	case InstanceSectionJudgment:
		return &s.Judgment
	case InstanceSectionTimeouts:
		return &s.Timeouts
	case InstanceSectionManualSubmissionConfig:
		return &s.ManualSubmissionConfig
	case InstanceSectionBuild:
		return &s.Build
	case InstanceSectionMacosVerification:
		return &s.MacosVerification
	case InstanceSectionExecutionPause:
		return &s.ExecutionPause
	case InstanceSectionCordonedLaunches:
		return &s.CordonedLaunches
	case InstanceSectionExecution:
		return &s.Execution
	case InstanceSectionImageBuilds:
		return &s.ImageBuilds
	case InstanceSectionAgentBase:
		return &s.AgentBase
	case InstanceSectionCordon:
		return &s.Cordon
	case InstanceSectionExecutionHostLauncher:
		return &s.ExecutionHostLauncher
	}
	return nil
}

func (s InstanceSettings) SectionValue(section InstanceSettingsSection) (json.RawMessage, error) {
	if !section.valid() {
		return nil, fmt.Errorf("instance settings section %q: %w", section, ErrUnknownSettingsSection)
	}
	if section.Optional() && s.unset(section) {
		return nil, nil
	}
	return json.Marshal(s.field(section))
}

func DecodeInstanceSection(section InstanceSettingsSection, raw json.RawMessage) (InstanceSettings, json.RawMessage, error) {
	var s InstanceSettings
	if !section.valid() {
		return InstanceSettings{}, nil, fmt.Errorf("instance settings section %q: %w", section, ErrUnknownSettingsSection)
	}
	if err := decodeSettingsValue(raw, s.field(section)); err != nil {
		return InstanceSettings{}, nil, fmt.Errorf("%s: %w", section, err)
	}
	if err := s.ValidateSection(section); err != nil {
		return InstanceSettings{}, nil, err
	}
	canonical, err := json.Marshal(s.field(section))
	if err != nil {
		return InstanceSettings{}, nil, fmt.Errorf("%s: %w", section, err)
	}
	return s, canonical, nil
}

type InstanceSettingsInput struct {
	Section InstanceSettingsSection
	Value   json.RawMessage
	SetBy   string
}

type InstanceSettingsRevision struct {
	Revision int                     `json:"revision"`
	Section  InstanceSettingsSection `json:"section"`
	Value    json.RawMessage         `json:"value"`
	SetBy    string                  `json:"set_by"`
	SetAt    time.Time               `json:"set_at"`
}

func NewInstanceSettingsRevision(in InstanceSettingsInput, revision int, setAt time.Time) (InstanceSettingsRevision, error) {
	r := InstanceSettingsRevision{Revision: revision, Section: in.Section, SetBy: in.SetBy, SetAt: setAt.UTC()}
	if !settingsValueCleared(in.Value) && in.Section.valid() {
		_, canonical, err := DecodeInstanceSection(in.Section, in.Value)
		if err != nil {
			return InstanceSettingsRevision{}, fmt.Errorf("instance settings revision %d: %w", revision, err)
		}
		r.Value = canonical
	}
	if err := r.Validate(); err != nil {
		return InstanceSettingsRevision{}, err
	}
	return r, nil
}

func (r InstanceSettingsRevision) Validate() error {
	if r.Revision < 1 {
		return fmt.Errorf("instance settings revision %d: %w", r.Revision, ErrNonPositive)
	}
	if !r.Section.valid() {
		return fmt.Errorf("instance settings revision %d section %q: %w", r.Revision, r.Section, ErrUnknownSettingsSection)
	}
	if r.Cleared() {
		if !r.Section.Optional() {
			return fmt.Errorf("instance settings revision %d: %s: %w", r.Revision, r.Section, ErrRequiredSettingsSectionCleared)
		}
	} else if _, _, err := DecodeInstanceSection(r.Section, r.Value); err != nil {
		return fmt.Errorf("instance settings revision %d: %w", r.Revision, err)
	}
	if err := validateSettingsSetter(r.SetBy, r.SetAt); err != nil {
		return fmt.Errorf("instance settings revision %d %w", r.Revision, err)
	}
	return nil
}

func (r InstanceSettingsRevision) Cleared() bool { return settingsValueCleared(r.Value) }

type InstanceSettingsRecord struct {
	Revision int                        `json:"revision"`
	Sections []InstanceSettingsRevision `json:"sections"`
}

func NewInstanceSettingsRecord(revisions []InstanceSettingsRevision) (InstanceSettingsRecord, error) {
	var record InstanceSettingsRecord
	held := make(map[InstanceSettingsSection]InstanceSettingsRevision)
	for _, r := range revisions {
		if r.Revision != record.Revision+1 {
			return InstanceSettingsRecord{}, fmt.Errorf("instance settings revision %d after %d: %w",
				r.Revision, record.Revision, ErrSettingsRevisionOrder)
		}
		record.Revision = r.Revision
		if r.Cleared() {
			delete(held, r.Section)
		} else {
			held[r.Section] = r
		}
	}
	for _, section := range AllInstanceSettingsSections {
		if r, ok := held[section]; ok {
			record.Sections = append(record.Sections, r)
		}
	}
	return record, nil
}

func (r InstanceSettingsRecord) Settings() (InstanceSettings, error) {
	var settings InstanceSettings
	set := make([]InstanceSettingsSection, 0, len(r.Sections))
	for _, revision := range r.Sections {
		if err := decodeSettingsValue(revision.Value, settings.field(revision.Section)); err != nil {
			return InstanceSettings{}, fmt.Errorf("instance settings revision %d: %s: %w", revision.Revision, revision.Section, err)
		}
		set = append(set, revision.Section)
	}
	for _, section := range AllInstanceSettingsSections {
		if !section.Optional() && !slices.Contains(set, section) {
			return InstanceSettings{}, fmt.Errorf("instance settings: %s: %w", section, ErrSettingsSectionMissing)
		}
	}
	if err := settings.Validate(); err != nil {
		return InstanceSettings{}, fmt.Errorf("instance settings: %w", err)
	}
	return settings, nil
}

func (r InstanceSettingsRecord) ExecutionPause() (*ExecutionPauseSettings, error) {
	settings, _, err := r.sectionAlone(InstanceSectionExecutionPause)
	return settings.ExecutionPause, err
}

func (r InstanceSettingsRecord) ExecutionEnabled() (bool, error) {
	settings, _, err := r.sectionAlone(InstanceSectionExecution)
	return settings.Execution != nil && settings.Execution.Enabled, err
}

func (r InstanceSettingsRecord) AgentBase() (*AgentBaseSettings, error) {
	settings, _, err := r.sectionAlone(InstanceSectionAgentBase)
	return settings.AgentBase, err
}

func (r InstanceSettingsRecord) Images() (_ InstanceImageSettings, ok bool, _ error) {
	settings, set, err := r.sectionAlone(InstanceSectionImages)
	return settings.Images, set, err
}

func (r InstanceSettingsRecord) sectionAlone(section InstanceSettingsSection) (_ InstanceSettings, set bool, _ error) {
	var settings InstanceSettings
	for _, revision := range r.Sections {
		if revision.Section != section {
			continue
		}
		if err := decodeSettingsValue(revision.Value, settings.field(revision.Section)); err != nil {
			return InstanceSettings{}, false, fmt.Errorf("instance settings revision %d: %s: %w", revision.Revision, revision.Section, err)
		}
		if err := settings.ValidateSection(section); err != nil {
			return InstanceSettings{}, false, fmt.Errorf("instance settings revision %d: %w", revision.Revision, err)
		}
		return settings, true, nil
	}
	return InstanceSettings{}, false, nil
}

const maxSettingsValueBytes = strictjson.Limit(64 << 10)

func decodeSettingsValue(raw json.RawMessage, dst any) error {
	if err := strictjson.Decode(raw, dst, strictjson.RejectInvalidUTF8, maxSettingsValueBytes); err != nil {
		return err
	}
	return requireSettingsKeys(raw, reflect.TypeOf(dst))
}

func requireSettingsKeys(raw json.RawMessage, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	var present map[string]json.RawMessage
	if err := json.Unmarshal(raw, &present); err != nil {
		return err
	}
	for i := range t.NumField() {
		field := t.Field(i)
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" || name == "-" || slices.Contains(strings.Split(options, ","), "omitempty") {
			continue
		}
		if _, ok := present[name]; !ok {
			return fmt.Errorf("%s: %w", name, ErrSettingsKeyMissing)
		}
	}
	return nil
}

func settingsValueCleared(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

func validateSettingsSetter(setBy string, setAt time.Time) error {
	if setBy == "" {
		return fmt.Errorf("set_by: %w", ErrEmptyField)
	}
	if setAt.IsZero() {
		return fmt.Errorf("set_at: %w", ErrMissingTimestamp)
	}
	if setAt.Location() != time.UTC {
		return fmt.Errorf("set_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

func requireCleanAbsolutePath(name, value string) error {
	if !filepath.IsAbs(value) {
		return fmt.Errorf("%s must be an absolute path", name)
	}
	if filepath.Clean(value) != value {
		return fmt.Errorf("%s must be a clean path", name)
	}
	return nil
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
