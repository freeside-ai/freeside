package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type ProjectSettingsSection string

const (
	ProjectSectionRepository       ProjectSettingsSection = "repository"
	ProjectSectionAllowedPaths     ProjectSettingsSection = "allowed_paths"
	ProjectSectionApprovedRecipe   ProjectSettingsSection = "approved_recipe"
	ProjectSectionRetainedRecipes  ProjectSettingsSection = "retained_recipes"
	ProjectSectionAgentImage       ProjectSettingsSection = "agent_image"
	ProjectSectionRecipeBinding    ProjectSettingsSection = "recipe_binding"
	ProjectSectionHandBackLabel    ProjectSettingsSection = "hand_back_label"
	ProjectSectionExecutionMode    ProjectSettingsSection = "execution_mode"
	ProjectSectionEnabled          ProjectSettingsSection = "enabled"
	ProjectSectionSimulator        ProjectSettingsSection = "simulator"
	ProjectSectionDesktopControl   ProjectSettingsSection = "desktop_control"
	ProjectSectionSlotVerification ProjectSettingsSection = "slot_verification"
)

var AllProjectSettingsSections = []ProjectSettingsSection{
	ProjectSectionRepository, ProjectSectionAllowedPaths, ProjectSectionApprovedRecipe, ProjectSectionRetainedRecipes,
	ProjectSectionAgentImage, ProjectSectionRecipeBinding, ProjectSectionHandBackLabel, ProjectSectionExecutionMode,
	ProjectSectionEnabled, ProjectSectionSimulator, ProjectSectionDesktopControl, ProjectSectionSlotVerification,
}

func (s ProjectSettingsSection) valid() bool {
	switch s {
	case ProjectSectionRepository, ProjectSectionAllowedPaths, ProjectSectionApprovedRecipe, ProjectSectionRetainedRecipes,
		ProjectSectionAgentImage, ProjectSectionRecipeBinding, ProjectSectionHandBackLabel, ProjectSectionExecutionMode,
		ProjectSectionEnabled, ProjectSectionSimulator, ProjectSectionDesktopControl, ProjectSectionSlotVerification:
		return true
	default:
		return false
	}
}

func ParseProjectSettingsSection(name string) (ProjectSettingsSection, error) {
	if s := ProjectSettingsSection(name); s.valid() {
		return s, nil
	}
	return "", fmt.Errorf("project settings section %q: %w", name, ErrUnknownSettingsSection)
}

func (s ProjectSettingsSection) Optional() bool {
	switch s {
	case ProjectSectionRetainedRecipes, ProjectSectionAgentImage, ProjectSectionRecipeBinding, ProjectSectionHandBackLabel,
		ProjectSectionExecutionMode, ProjectSectionEnabled, ProjectSectionSimulator, ProjectSectionDesktopControl,
		ProjectSectionSlotVerification:
		return true
	case ProjectSectionRepository, ProjectSectionAllowedPaths, ProjectSectionApprovedRecipe:
		return false
	}
	return false
}

type ProjectRepositorySettings struct {
	Repo         string `json:"repo"`
	RepositoryID int64  `json:"repository_id"`
	BaseRef      string `json:"base_ref"`
}

type ProjectSettings struct {
	Repository       ProjectRepositorySettings `json:"repository"`
	AllowedPaths     []string                  `json:"allowed_paths"`
	ApprovedRecipe   Digest                    `json:"approved_recipe"`
	RetainedRecipes  []Digest                  `json:"retained_recipes"`
	AgentImage       *ImageRef                 `json:"agent_image"`
	RecipeBinding    *RecipeBinding            `json:"recipe_binding"`
	HandBackLabel    *string                   `json:"hand_back_label"`
	ExecutionMode    *ExecutionMode            `json:"execution_mode"`
	Enabled          *EnabledSettings          `json:"enabled"`
	Simulator        *EnabledSettings          `json:"simulator"`
	DesktopControl   *EnabledSettings          `json:"desktop_control"`
	SlotVerification *EnabledSettings          `json:"slot_verification"`
}

func (s ProjectSettings) Uncordoned() (simulator, desktopControl bool) {
	return s.Simulator != nil && s.Simulator.Enabled, s.DesktopControl != nil && s.DesktopControl.Enabled
}

func (s ProjectSettings) VerifiesInSlots() bool {
	return s.SlotVerification != nil && s.SlotVerification.Enabled
}

func (s ProjectSettings) Validate() error {
	for _, section := range AllProjectSettingsSections {
		if s.unset(section) {
			continue
		}
		if err := s.ValidateSection(section); err != nil {
			return err
		}
	}
	if s.AgentImage == nil && s.RecipeBinding == nil {
		return fmt.Errorf("%s or %s: %w", ProjectSectionAgentImage, ProjectSectionRecipeBinding,
			ErrSettingsSectionMissing)
	}
	return checkRecipeSource(s.AgentImage != nil, s.RecipeBinding != nil, s.ExecutionMode, s.VerifiesInSlots())
}

func checkRecipeSource(hasImage, hasBinding bool, mode *ExecutionMode, slots bool) error {
	if hasImage && hasBinding {
		return fmt.Errorf("%s and %s: %w", ProjectSectionAgentImage, ProjectSectionRecipeBinding,
			ErrProjectRecipeSourceAmbiguous)
	}
	if hasBinding && mode != nil && *mode == ExecutionModeWard {
		return fmt.Errorf("%s %q: %w", ProjectSectionExecutionMode, *mode, ErrWardModeWithoutProjectImage)
	}
	if hasBinding && slots {
		return fmt.Errorf("%s: %w", ProjectSectionSlotVerification, ErrSlotVerificationWithoutProjectImage)
	}
	return nil
}

func (s ProjectSettings) ValidateSection(section ProjectSettingsSection) error {
	switch section {
	case ProjectSectionRepository:
		return validateProjectRepositorySettings(s.Repository)
	case ProjectSectionAllowedPaths:
		if len(s.AllowedPaths) == 0 {
			return errors.New("allowed_paths is empty")
		}
		for _, path := range s.AllowedPaths {
			if strings.TrimSpace(path) == "" || strings.Contains(path, ",") {
				return errors.New("allowed_paths holds an empty entry or a comma")
			}
		}
		return nil
	case ProjectSectionApprovedRecipe:
		if !contentaddr.Valid(string(s.ApprovedRecipe)) {
			return errors.New("approved_recipe is not a sha256 digest")
		}
		return nil
	case ProjectSectionRetainedRecipes:
		return validateRetainedRecipes(s.RetainedRecipes)
	case ProjectSectionAgentImage:
		if s.AgentImage == nil {
			return errors.New("agent_image is required")
		}
		if s.AgentImage.Validate() != nil {
			return errors.New("agent_image is not a digest-pinned image reference")
		}
		return nil
	case ProjectSectionRecipeBinding:
		if s.RecipeBinding == nil {
			return errors.New("recipe_binding is required")
		}
		if err := s.RecipeBinding.Validate(); err != nil {
			return fmt.Errorf("recipe_binding: %w", err)
		}
		return nil
	case ProjectSectionHandBackLabel:
		if s.HandBackLabel == nil || *s.HandBackLabel == "" {
			return errors.New("hand_back_label is required")
		}
		return nil
	case ProjectSectionExecutionMode:
		if s.ExecutionMode == nil {
			return errors.New("execution_mode is required")
		}
		if !s.ExecutionMode.valid() {
			return fmt.Errorf("execution_mode %q is not %s or %s",
				*s.ExecutionMode, ExecutionModeCordoned, ExecutionModeWard)
		}
		return nil
	case ProjectSectionEnabled:
		if s.Enabled == nil {
			return errors.New("enabled is required")
		}
		return nil
	case ProjectSectionSimulator:
		if s.Simulator == nil {
			return errors.New("simulator is required")
		}
		return nil
	case ProjectSectionDesktopControl:
		if s.DesktopControl == nil {
			return errors.New("desktop_control is required")
		}
		return nil
	case ProjectSectionSlotVerification:
		if s.SlotVerification == nil {
			return errors.New("slot_verification is required")
		}
		return nil
	}
	return fmt.Errorf("project settings section %q: %w", section, ErrUnknownSettingsSection)
}

func validateRetainedRecipes(recipes []Digest) error {
	if len(recipes) == 0 {
		return errors.New("retained_recipes is empty")
	}
	for i, recipe := range recipes {
		if !contentaddr.Valid(string(recipe)) {
			return fmt.Errorf("retained_recipes entry %q is not a sha256 digest", recipe)
		}
		if slices.Contains(recipes[:i], recipe) {
			return fmt.Errorf("retained_recipes repeats %q", recipe)
		}
	}
	return nil
}

func validateProjectRepositorySettings(r ProjectRepositorySettings) error {
	if !projectRepositoryPattern.MatchString(r.Repo) || strings.Contains(r.Repo, "..") {
		return errors.New("repository.repo is not owner/name")
	}
	if r.RepositoryID <= 0 {
		return errors.New("repository.repository_id must be positive")
	}
	if r.BaseRef == "" {
		return errors.New("repository.base_ref is required")
	}
	return nil
}

func (s *ProjectSettings) field(section ProjectSettingsSection) any {
	switch section {
	case ProjectSectionRepository:
		return &s.Repository
	case ProjectSectionAllowedPaths:
		return &s.AllowedPaths
	case ProjectSectionApprovedRecipe:
		return &s.ApprovedRecipe
	case ProjectSectionRetainedRecipes:
		return &s.RetainedRecipes
	case ProjectSectionAgentImage:
		return &s.AgentImage
	case ProjectSectionRecipeBinding:
		return &s.RecipeBinding
	case ProjectSectionHandBackLabel:
		return &s.HandBackLabel
	case ProjectSectionExecutionMode:
		return &s.ExecutionMode
	case ProjectSectionEnabled:
		return &s.Enabled
	case ProjectSectionSimulator:
		return &s.Simulator
	case ProjectSectionDesktopControl:
		return &s.DesktopControl
	case ProjectSectionSlotVerification:
		return &s.SlotVerification
	}
	return nil
}

func (s ProjectSettings) SectionValue(section ProjectSettingsSection) (json.RawMessage, error) {
	if !section.valid() {
		return nil, fmt.Errorf("project settings section %q: %w", section, ErrUnknownSettingsSection)
	}
	if s.unset(section) {
		return nil, nil
	}
	return json.Marshal(s.field(section))
}

func (s ProjectSettings) unset(section ProjectSettingsSection) bool {
	switch section {
	case ProjectSectionRetainedRecipes:
		return s.RetainedRecipes == nil
	case ProjectSectionAgentImage:
		return s.AgentImage == nil
	case ProjectSectionRecipeBinding:
		return s.RecipeBinding == nil
	case ProjectSectionHandBackLabel:
		return s.HandBackLabel == nil
	case ProjectSectionExecutionMode:
		return s.ExecutionMode == nil
	case ProjectSectionEnabled:
		return s.Enabled == nil
	case ProjectSectionSimulator:
		return s.Simulator == nil
	case ProjectSectionDesktopControl:
		return s.DesktopControl == nil
	case ProjectSectionSlotVerification:
		return s.SlotVerification == nil
	case ProjectSectionRepository, ProjectSectionAllowedPaths, ProjectSectionApprovedRecipe:
	}
	return false
}

func DecodeProjectSection(section ProjectSettingsSection, raw json.RawMessage) (ProjectSettings, json.RawMessage, error) {
	var s ProjectSettings
	if !section.valid() {
		return ProjectSettings{}, nil, fmt.Errorf("project settings section %q: %w", section, ErrUnknownSettingsSection)
	}
	if err := decodeSettingsValue(raw, s.field(section)); err != nil {
		return ProjectSettings{}, nil, fmt.Errorf("%s: %w", section, err)
	}
	if err := s.ValidateSection(section); err != nil {
		return ProjectSettings{}, nil, err
	}
	canonical, err := json.Marshal(s.field(section))
	if err != nil {
		return ProjectSettings{}, nil, fmt.Errorf("%s: %w", section, err)
	}
	return s, canonical, nil
}

type ProjectSettingsInput struct {
	ProjectID ProjectID
	Section   ProjectSettingsSection
	Value     json.RawMessage
	SetBy     string
}

type ProjectSettingsRevision struct {
	ProjectID ProjectID              `json:"project_id"`
	Revision  int                    `json:"revision"`
	Section   ProjectSettingsSection `json:"section"`
	Value     json.RawMessage        `json:"value"`
	SetBy     string                 `json:"set_by"`
	SetAt     time.Time              `json:"set_at"`
}

func NewProjectSettingsRevision(in ProjectSettingsInput, revision int, setAt time.Time) (ProjectSettingsRevision, error) {
	r := ProjectSettingsRevision{
		ProjectID: in.ProjectID, Revision: revision, Section: in.Section, SetBy: in.SetBy, SetAt: setAt.UTC(),
	}
	if !settingsValueCleared(in.Value) && in.Section.valid() {
		_, canonical, err := DecodeProjectSection(in.Section, in.Value)
		if err != nil {
			return ProjectSettingsRevision{}, fmt.Errorf("project %q settings revision %d: %w", in.ProjectID, revision, err)
		}
		r.Value = canonical
	}
	if err := r.Validate(); err != nil {
		return ProjectSettingsRevision{}, err
	}
	return r, nil
}

func (r ProjectSettingsRevision) Validate() error {
	if r.ProjectID == "" {
		return fmt.Errorf("project settings revision %d project id: %w", r.Revision, ErrEmptyID)
	}
	if r.Revision < 1 {
		return fmt.Errorf("project %q settings revision %d: %w", r.ProjectID, r.Revision, ErrNonPositive)
	}
	if !r.Section.valid() {
		return fmt.Errorf("project %q settings revision %d section %q: %w",
			r.ProjectID, r.Revision, r.Section, ErrUnknownSettingsSection)
	}
	if r.Cleared() {
		if !r.Section.Optional() {
			return fmt.Errorf("project %q settings revision %d: %s: %w",
				r.ProjectID, r.Revision, r.Section, ErrRequiredSettingsSectionCleared)
		}
	} else if _, _, err := DecodeProjectSection(r.Section, r.Value); err != nil {
		return fmt.Errorf("project %q settings revision %d: %w", r.ProjectID, r.Revision, err)
	}
	if err := validateSettingsSetter(r.SetBy, r.SetAt); err != nil {
		return fmt.Errorf("project %q settings revision %d %w", r.ProjectID, r.Revision, err)
	}
	return nil
}

func (r ProjectSettingsRevision) Cleared() bool { return settingsValueCleared(r.Value) }

type ProjectSettingsRecord struct {
	ProjectID ProjectID                 `json:"project_id"`
	Revision  int                       `json:"revision"`
	Sections  []ProjectSettingsRevision `json:"sections"`
}

func NewProjectSettingsRecord(project ProjectID, revisions []ProjectSettingsRevision) (ProjectSettingsRecord, error) {
	record := ProjectSettingsRecord{ProjectID: project}
	held := make(map[ProjectSettingsSection]ProjectSettingsRevision)
	for _, r := range revisions {
		if r.ProjectID != project {
			return ProjectSettingsRecord{}, fmt.Errorf("project %q settings revision %d belongs to project %q: %w",
				project, r.Revision, r.ProjectID, ErrSettingsRevisionOrder)
		}
		if r.Revision != record.Revision+1 {
			return ProjectSettingsRecord{}, fmt.Errorf("project %q settings revision %d after %d: %w",
				project, r.Revision, record.Revision, ErrSettingsRevisionOrder)
		}
		record.Revision = r.Revision
		if r.Cleared() {
			delete(held, r.Section)
		} else {
			held[r.Section] = r
		}
	}
	for _, section := range AllProjectSettingsSections {
		if r, ok := held[section]; ok {
			record.Sections = append(record.Sections, r)
		}
	}
	return record, nil
}

func (r ProjectSettingsRecord) Settings() (ProjectSettings, error) {
	var settings ProjectSettings
	set := make([]ProjectSettingsSection, 0, len(r.Sections))
	for _, revision := range r.Sections {
		if err := decodeSettingsValue(revision.Value, settings.field(revision.Section)); err != nil {
			return ProjectSettings{}, fmt.Errorf("project %q settings revision %d: %s: %w",
				r.ProjectID, revision.Revision, revision.Section, err)
		}
		set = append(set, revision.Section)
	}
	for _, section := range AllProjectSettingsSections {
		if !section.Optional() && !slices.Contains(set, section) {
			return ProjectSettings{}, fmt.Errorf("project %q settings: %s: %w", r.ProjectID, section, ErrSettingsSectionMissing)
		}
	}
	if err := settings.Validate(); err != nil {
		return ProjectSettings{}, fmt.Errorf("project %q settings: %w", r.ProjectID, err)
	}
	return settings, nil
}

func (r ProjectSettingsRecord) Enabled() (bool, error) {
	settings, set, err := r.sectionAlone(ProjectSectionEnabled)
	return set && settings.Enabled.Enabled, err
}

func (r ProjectSettingsRecord) Repository() (_ ProjectRepositorySettings, ok bool, _ error) {
	settings, set, err := r.sectionAlone(ProjectSectionRepository)
	return settings.Repository, set, err
}

func (r ProjectSettingsRecord) ApprovedRecipe() (_ Digest, ok bool, _ error) {
	settings, set, err := r.sectionAlone(ProjectSectionApprovedRecipe)
	return settings.ApprovedRecipe, set, err
}

func (r ProjectSettingsRecord) RetainedRecipes() ([]Digest, error) {
	settings, _, err := r.sectionAlone(ProjectSectionRetainedRecipes)
	return settings.RetainedRecipes, err
}

func (r ProjectSettingsRecord) RecipeBinding() (*RecipeBinding, error) {
	settings, _, err := r.sectionAlone(ProjectSectionRecipeBinding)
	return settings.RecipeBinding, err
}

func (r ProjectSettingsRecord) AgentImage() (_ ImageRef, ok bool, _ error) {
	settings, set, err := r.sectionAlone(ProjectSectionAgentImage)
	if !set || err != nil {
		return "", false, err
	}
	return *settings.AgentImage, true, nil
}

func (r ProjectSettingsRecord) CheckRecipeSource() error {
	_, hasImage, err := r.sectionAlone(ProjectSectionAgentImage)
	if err != nil {
		return err
	}
	_, hasBinding, err := r.sectionAlone(ProjectSectionRecipeBinding)
	if err != nil {
		return err
	}
	mode, _, err := r.sectionAlone(ProjectSectionExecutionMode)
	if err != nil {
		return err
	}
	slots, _, err := r.sectionAlone(ProjectSectionSlotVerification)
	if err != nil {
		return err
	}
	if err := checkRecipeSource(hasImage, hasBinding, mode.ExecutionMode, slots.VerifiesInSlots()); err != nil {
		return fmt.Errorf("project %q settings: %w", r.ProjectID, err)
	}
	return nil
}

func (r ProjectSettingsRecord) sectionAlone(section ProjectSettingsSection) (_ ProjectSettings, set bool, _ error) {
	var settings ProjectSettings
	for _, revision := range r.Sections {
		if revision.Section != section {
			continue
		}
		if err := decodeSettingsValue(revision.Value, settings.field(revision.Section)); err != nil {
			return ProjectSettings{}, false, fmt.Errorf("project %q settings revision %d: %s: %w",
				r.ProjectID, revision.Revision, revision.Section, err)
		}
		if err := settings.ValidateSection(section); err != nil {
			return ProjectSettings{}, false, fmt.Errorf("project %q settings revision %d: %w",
				r.ProjectID, revision.Revision, err)
		}
		return settings, true, nil
	}
	return settings, false, nil
}
