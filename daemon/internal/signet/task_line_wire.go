package signet

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrTaskLineSelectionUnserved = errors.New("task line selection names what the daemon does not serve")

func validateLineSelection(ctx context.Context, tx *store.ReadTx, selection domain.TaskLineSelection, field string) error {
	if _, err := tx.GetClientEnrollment(ctx, selection.EnrollmentID); errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%s.enrollment_id: no enrollment the daemon holds: %w", field, ErrTaskLineSelectionUnserved)
	} else if err != nil {
		return err
	}
	if selection.ModelID == domain.ClaudeCodeNativeDefaultRouteModelID {
		return nil
	}
	catalog, err := tx.GetDiscoveredModelCatalog(ctx, selection.EnrollmentID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	switch err := catalog.Serves(selection.ModelID, selection.Effort); {
	case errors.Is(err, domain.ErrDiscoveredModelUnserved):
		return fmt.Errorf("%s.model_id: not a model the enrollment's discovered catalog lists: %w",
			field, ErrTaskLineSelectionUnserved)
	case err != nil:
		return fmt.Errorf("%s.effort: not an effort the model's discovered catalog entry lists: %w",
			field, ErrTaskLineSelectionUnserved)
	}
	return nil
}

func validateLineSelections(ctx context.Context, tx *store.ReadTx, lines []domain.TaskLineChoice) error {
	for i, line := range lines {
		if err := validateLineSelection(ctx, tx, *line.Selection, fmt.Sprintf("task_lines[%d].selection", i)); err != nil {
			return err
		}
	}
	return nil
}

type TaskLine struct {
	ID            domain.Digest                  `json:"id"`
	TaskID        domain.TaskID                  `json:"task_id"`
	Role          domain.RoleName                `json:"role"`
	Agent         *string                        `json:"agent"`
	Selection     *domain.TaskLineSelection      `json:"selection"`
	Version       int                            `json:"version"`
	PredecessorID *domain.Digest                 `json:"predecessor_id"`
	Source        domain.TaskLineSource          `json:"source"`
	SetBy         string                         `json:"set_by"`
	SetAt         time.Time                      `json:"set_at"`
	Provenance    *domain.TaskLineProvenanceWire `json:"provenance"`
}

type TaskLineChoice struct {
	Role      domain.RoleName           `json:"role"`
	Agent     *string                   `json:"agent"`
	Selection *domain.TaskLineSelection `json:"selection"`
}

func choiceEncoding(choice domain.TaskLineChoice) (*string, *domain.TaskLineSelection) {
	if choice.Selection != nil {
		selection := *choice.Selection
		return nil, &selection
	}
	if choice.Agent == "" {
		return nil, nil
	}
	agent := choice.Agent
	return &agent, nil
}

func wireTaskLine(line domain.TaskLine) TaskLine {
	agent, selection := choiceEncoding(line.Choice())
	return TaskLine{
		ID: line.ID, TaskID: line.TaskID, Role: line.Role, Agent: agent, Selection: selection,
		Version: line.Version, PredecessorID: line.PredecessorID, Source: line.Source, SetBy: line.SetBy,
		SetAt: line.SetAt, Provenance: line.Provenance.Wire(),
	}
}

func wireTaskLines(lines []domain.TaskLine) []TaskLine {
	if lines == nil {
		return nil
	}
	wire := make([]TaskLine, 0, len(lines))
	for _, line := range lines {
		wire = append(wire, wireTaskLine(line))
	}
	return wire
}

func wireTaskLineChoices(choices []domain.TaskLineChoice) []TaskLineChoice {
	if choices == nil {
		return nil
	}
	wire := make([]TaskLineChoice, 0, len(choices))
	for _, choice := range choices {
		agent, selection := choiceEncoding(choice)
		wire = append(wire, TaskLineChoice{Role: choice.Role, Agent: agent, Selection: selection})
	}
	return wire
}
