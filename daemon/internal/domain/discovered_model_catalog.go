package domain

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

var ErrNoDiscoveredModels = errors.New("discovered model catalog lists no model")

var (
	ErrDiscoveredModelUnserved  = errors.New("the discovered catalog lists no such model")
	ErrDiscoveredEffortUnserved = errors.New("the discovered catalog lists no such effort for the model")
)

type DiscoveredModelCatalog struct {
	EnrollmentID ClientEnrollmentID `json:"enrollment_id"`
	HarnessBuild string             `json:"harness_build"`
	ObservedAt   time.Time          `json:"observed_at"`
	Models       []DiscoveredModel  `json:"models"`
}

type DiscoveredModel struct {
	ID            string   `json:"id"`
	ResolvedModel *string  `json:"resolved_model"`
	DisplayName   string   `json:"display_name"`
	EffortLevels  []string `json:"effort_levels"`
}

func (m DiscoveredModel) Validate() error {
	if m.ID == "" {
		return fmt.Errorf("discovered model id: %w", ErrEmptyField)
	}
	if m.ResolvedModel != nil && *m.ResolvedModel == "" {
		return fmt.Errorf("discovered model resolved_model: %w", ErrEmptyField)
	}
	if m.DisplayName == "" {
		return fmt.Errorf("discovered model display_name: %w", ErrEmptyField)
	}
	if m.EffortLevels == nil {
		return fmt.Errorf("discovered model effort_levels: %w", ErrEmptyField)
	}
	seen := make(map[string]bool, len(m.EffortLevels))
	for i, level := range m.EffortLevels {
		if level == "" {
			return fmt.Errorf("discovered model effort level %d: %w", i, ErrEmptyField)
		}
		if seen[level] {
			return fmt.Errorf("discovered model effort level %d: %w", i, ErrDuplicate)
		}
		seen[level] = true
	}
	return nil
}

func (c DiscoveredModelCatalog) Validate() error {
	if c.EnrollmentID == "" {
		return fmt.Errorf("discovered model catalog enrollment_id: %w", ErrEmptyID)
	}
	if c.HarnessBuild == "" {
		return fmt.Errorf("discovered model catalog %s harness_build: %w", c.EnrollmentID, ErrEmptyField)
	}
	if err := validateObservationTime("discovered model catalog "+string(c.EnrollmentID)+" observed_at", c.ObservedAt); err != nil {
		return err
	}
	if err := ValidateDiscoveredModels(c.Models); err != nil {
		return fmt.Errorf("discovered model catalog %s: %w", c.EnrollmentID, err)
	}
	return nil
}

func ValidateDiscoveredModels(models []DiscoveredModel) error {
	if len(models) == 0 {
		return ErrNoDiscoveredModels
	}
	seen := make(map[string]bool, len(models))
	for i, model := range models {
		if err := model.Validate(); err != nil {
			return fmt.Errorf("model %d: %w", i, err)
		}
		if seen[model.ID] {
			return fmt.Errorf("model %d id: %w", i, ErrDuplicate)
		}
		seen[model.ID] = true
	}
	return nil
}

func (c DiscoveredModelCatalog) Serves(model, effort string) error {
	entries := catalogEntries(c, model)
	if len(entries) == 0 {
		return ErrDiscoveredModelUnserved
	}
	if effort != string(EffortHarnessDefault) &&
		!slices.ContainsFunc(entries, func(m DiscoveredModel) bool { return slices.Contains(m.EffortLevels, effort) }) {
		return ErrDiscoveredEffortUnserved
	}
	return nil
}
