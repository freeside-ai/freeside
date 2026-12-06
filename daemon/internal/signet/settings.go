package signet

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type SettingsSnapshot struct {
	AsOfRevision int64                   `json:"as_of_revision"`
	Instance     SettingsRecord          `json:"instance"`
	Projects     []ProjectSettingsRecord `json:"projects"`
}

type SettingsRecord struct {
	Revision int               `json:"revision"`
	Sections []SettingsSection `json:"sections"`
}

type ProjectSettingsRecord struct {
	ProjectID domain.ProjectID  `json:"project_id"`
	Revision  int               `json:"revision"`
	Sections  []SettingsSection `json:"sections"`
}

type SettingsSection struct {
	Section     string           `json:"section"`
	Value       *json.RawMessage `json:"value"`
	SetBy       *string          `json:"set_by"`
	SetAt       *time.Time       `json:"set_at"`
	SetRevision *int             `json:"set_revision"`
}

func (s *Service) Settings(ctx context.Context) (SettingsSnapshot, error) {
	var (
		serverState    store.ServerState
		instance       domain.InstanceSettingsRecord
		projectRecords []domain.ProjectSettingsRecord
	)
	if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if serverState, err = tx.ServerState(ctx); err != nil {
			return err
		}
		if instance, err = tx.InstanceSettingsRecord(ctx); err != nil {
			return err
		}
		projectIDs, err := tx.SettingsProjects(ctx)
		if err != nil {
			return err
		}
		projectRecords = make([]domain.ProjectSettingsRecord, 0, len(projectIDs))
		for _, projectID := range projectIDs {
			record, err := tx.ProjectSettingsRecord(ctx, projectID)
			if err != nil {
				return err
			}
			projectRecords = append(projectRecords, record)
		}
		return nil
	}); err != nil {
		return SettingsSnapshot{}, fmt.Errorf("read settings: %w", err)
	}
	projects := make([]ProjectSettingsRecord, 0, len(projectRecords))
	for _, record := range projectRecords {
		projects = append(projects, renderProjectSettingsRecord(record))
	}
	return SettingsSnapshot{
		AsOfRevision: serverState.Revision,
		Instance:     renderInstanceSettingsRecord(instance),
		Projects:     projects,
	}, nil
}

func setSettingsSection(name string, value json.RawMessage, setBy string, setAt time.Time, revision int) SettingsSection {
	utc := setAt.UTC()
	return SettingsSection{
		Section:     name,
		Value:       &value,
		SetBy:       &setBy,
		SetAt:       &utc,
		SetRevision: &revision,
	}
}

func renderInstanceSettingsRecord(record domain.InstanceSettingsRecord) SettingsRecord {
	bySection := make(map[domain.InstanceSettingsSection]domain.InstanceSettingsRevision, len(record.Sections))
	for _, r := range record.Sections {
		bySection[r.Section] = r
	}
	sections := make([]SettingsSection, 0, len(domain.AllInstanceSettingsSections))
	for _, section := range domain.AllInstanceSettingsSections {
		if r, ok := bySection[section]; ok {
			sections = append(sections, setSettingsSection(string(section), r.Value, r.SetBy, r.SetAt, r.Revision))
		} else {
			sections = append(sections, SettingsSection{Section: string(section)})
		}
	}
	return SettingsRecord{Revision: record.Revision, Sections: sections}
}

func renderProjectSettingsRecord(record domain.ProjectSettingsRecord) ProjectSettingsRecord {
	bySection := make(map[domain.ProjectSettingsSection]domain.ProjectSettingsRevision, len(record.Sections))
	for _, r := range record.Sections {
		bySection[r.Section] = r
	}
	sections := make([]SettingsSection, 0, len(domain.AllProjectSettingsSections))
	for _, section := range domain.AllProjectSettingsSections {
		if r, ok := bySection[section]; ok {
			sections = append(sections, setSettingsSection(string(section), r.Value, r.SetBy, r.SetAt, r.Revision))
		} else {
			sections = append(sections, SettingsSection{Section: string(section)})
		}
	}
	return ProjectSettingsRecord{ProjectID: record.ProjectID, Revision: record.Revision, Sections: sections}
}

func (h httpHandler) getSettings(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	snapshot, err := h.service.Settings(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}
