package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const taskLineColumns = `task_id, role, version, id, encoding, agent, enrollment_id, model_id, effort, ` +
	`predecessor_id, source, set_by, set_at, provenance, cleared`

func (tx *WriteTx) AppendTaskLine(ctx context.Context, in domain.TaskLineInput, setAt time.Time) (domain.TaskLine, error) {
	chain, err := tx.queryTaskLines(ctx, `SELECT `+taskLineColumns+` FROM task_lines
		WHERE task_id = ? AND role = ? ORDER BY version`, in.TaskID, in.Role)
	if err == nil {
		err = validateTaskLineChains(chain)
	}
	if err != nil {
		return domain.TaskLine{}, fmt.Errorf("append task line %q %q: %w", in.TaskID, in.Role, err)
	}
	version := 1
	var predecessor *domain.Digest
	if len(chain) > 0 {
		last := chain[len(chain)-1]
		version = last.Version + 1
		predecessor = &last.ID
	}
	line, err := domain.NewTaskLine(in, version, predecessor, setAt)
	if err != nil {
		return domain.TaskLine{}, fmt.Errorf("append task line %q %q: %w", in.TaskID, in.Role, err)
	}
	var agent, enrollmentID, modelID, effort, predecessorID, provenance any
	if line.Agent != "" {
		agent = line.Agent
	}
	if line.Selection != nil {
		enrollmentID, modelID, effort = string(line.Selection.EnrollmentID), line.Selection.ModelID, line.Selection.Effort
	}
	if line.PredecessorID != nil {
		predecessorID = string(*line.PredecessorID)
	}
	if line.Provenance != nil {
		body, err := json.Marshal(line.Provenance)
		if err != nil {
			return domain.TaskLine{}, fmt.Errorf("append task line %q %q provenance: %w", in.TaskID, in.Role, err)
		}
		provenance = string(body)
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO task_lines (`+taskLineColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		line.TaskID, line.Role, line.Version, line.ID, line.Encoding, agent, enrollmentID, modelID, effort,
		predecessorID, line.Source, line.SetBy, formatTime(line.SetAt), provenance, line.Cleared); err != nil {
		return domain.TaskLine{}, fmt.Errorf("append task line %q %q: %w", in.TaskID, in.Role, err)
	}
	return line, nil
}

func (tx *WriteTx) RecordTaskLineChange(
	ctx context.Context, change domain.TaskLineChange, source domain.TaskLineSource,
) (domain.TaskLine, error) {
	if !source.IsLineChange() {
		return domain.TaskLine{}, fmt.Errorf("record task line change %q source %q: %w",
			change.TaskID, source, domain.ErrInvalidTaskLineSource)
	}
	if err := change.Validate(); err != nil {
		return domain.TaskLine{}, fmt.Errorf("record task line change %q: %w", change.TaskID, err)
	}
	if change.Encoding != domain.TaskLineChangeEncodingV2 {
		return domain.TaskLine{}, fmt.Errorf("record task line change %q: %w", change.TaskID, domain.ErrInvalidTaskLineEncoding)
	}
	body, err := json.Marshal(change)
	if err != nil {
		return domain.TaskLine{}, fmt.Errorf("record task line change %q: %w", change.TaskID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO task_line_changes (id, task_id, role, recorded_at, body)
		VALUES (?, ?, ?, ?, ?)`, change.ID, change.TaskID, change.Role, formatTime(change.RecordedAt), string(body)); err != nil {
		return domain.TaskLine{}, fmt.Errorf("record task line change %q: %w", change.TaskID, err)
	}
	line, err := tx.AppendTaskLine(ctx, domain.TaskLineInput{
		TaskID: change.TaskID, Role: change.Role, Selection: change.Selection, Cleared: change.Cleared,
		Source: source, SetBy: string(change.ID),
	}, change.RecordedAt)
	if err != nil {
		return domain.TaskLine{}, err
	}
	if !change.Replaces(line.PredecessorID) {
		return domain.TaskLine{}, fmt.Errorf("record task line change %q %s: the role's newest version is not the one it replaces: %w",
			change.TaskID, change.Role, domain.ErrTaskLineInconsistent)
	}
	task, err := tx.GetTask(ctx, change.TaskID)
	if err != nil {
		return domain.TaskLine{}, fmt.Errorf("record task line change %q: %w", change.TaskID, err)
	}
	if err := tx.updateTask(ctx, task); err != nil {
		return domain.TaskLine{}, fmt.Errorf("record task line change %q: %w", change.TaskID, err)
	}
	return line, nil
}

func (tx *WriteTx) RecordRouterTaskLines(
	ctx context.Context, taskID domain.TaskID, inputs []domain.TaskLineInput, setAt time.Time,
) ([]domain.TaskLine, error) {
	if len(inputs) == 0 {
		return nil, fmt.Errorf("record router task lines %q: no lines: %w", taskID, domain.ErrTaskLineInconsistent)
	}
	lines := make([]domain.TaskLine, 0, len(inputs))
	for _, in := range inputs {
		if in.Source != domain.TaskLineSourceRouter || in.TaskID != taskID {
			return nil, fmt.Errorf("record router task lines %q: a %s line of task %q: %w",
				taskID, in.Source, in.TaskID, domain.ErrTaskLineInconsistent)
		}
		line, err := tx.AppendTaskLine(ctx, in, setAt)
		if err != nil {
			return nil, err
		}
		if line.Version != 1 {
			overTriage, err := tx.routesOverTriage(ctx, line)
			if err != nil {
				return nil, fmt.Errorf("record router task lines %q %s: %w", taskID, in.Role, err)
			}
			if !overTriage {
				return nil, fmt.Errorf("record router task lines %q %s: the role already has a line: %w",
					taskID, in.Role, domain.ErrTaskLineInconsistent)
			}
		}
		lines = append(lines, line)
	}
	task, err := tx.GetTask(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("record router task lines %q: %w", taskID, err)
	}
	if err := tx.updateTask(ctx, task); err != nil {
		return nil, fmt.Errorf("record router task lines %q: %w", taskID, err)
	}
	return lines, nil
}

func (tx *WriteTx) routesOverTriage(ctx context.Context, line domain.TaskLine) (bool, error) {
	if line.Role != domain.RoleSpecifier || line.Version != 2 || line.PredecessorID == nil {
		return false, nil
	}
	predecessor, err := tx.GetTaskLine(ctx, *line.PredecessorID)
	if err != nil {
		return false, err
	}
	return predecessor.Source == domain.TaskLineSourceTriage, nil
}

func (tx *ReadTx) GetTaskLineChange(ctx context.Context, id domain.Digest) (domain.TaskLineChange, error) {
	var taskID, role, recordedAt, body string
	if err := tx.tx.QueryRowContext(ctx, `SELECT task_id, role, recorded_at, body FROM task_line_changes WHERE id = ?`, id).
		Scan(&taskID, &role, &recordedAt, &body); err != nil {
		return domain.TaskLineChange{}, fmt.Errorf("task line change %q: %w", id, notFoundOr(err))
	}
	var change domain.TaskLineChange
	if err := json.Unmarshal([]byte(body), &change); err != nil {
		return domain.TaskLineChange{}, fmt.Errorf("task line change %q: %w", id, errRowInconsistent)
	}
	if change.Validate() != nil || change.ID != id || string(change.TaskID) != taskID ||
		string(change.Role) != role || formatTime(change.RecordedAt) != recordedAt {
		return domain.TaskLineChange{}, fmt.Errorf("task line change %q: %w", id, errRowInconsistent)
	}
	return change, nil
}

func (tx *ReadTx) TaskLines(ctx context.Context, taskID domain.TaskID) ([]domain.TaskLine, error) {
	lines, err := tx.queryTaskLines(ctx, `SELECT `+taskLineColumns+` FROM task_lines
		WHERE task_id = ? ORDER BY role, version`, taskID)
	if err != nil {
		return nil, fmt.Errorf("task lines %q: %w", taskID, err)
	}
	if err := validateTaskLineChains(lines); err != nil {
		return nil, fmt.Errorf("task lines %q: %w", taskID, err)
	}
	return lines, nil
}

func (tx *ReadTx) TaskLineHeads(ctx context.Context, taskID domain.TaskID) (map[domain.RoleName]domain.TaskLine, error) {
	lines, err := tx.TaskLines(ctx, taskID)
	if err != nil {
		return nil, err
	}
	heads := make(map[domain.RoleName]domain.TaskLine, len(domain.TaskLineRoles))
	for _, line := range lines {
		heads[line.Role] = line
	}
	return heads, nil
}

func (tx *ReadTx) CurrentTaskLines(ctx context.Context, taskID domain.TaskID) (map[domain.RoleName]domain.TaskLine, error) {
	current, err := tx.TaskLineHeads(ctx, taskID)
	if err != nil {
		return nil, err
	}
	for role, line := range current {
		if line.Cleared {
			delete(current, role)
		}
	}
	return current, nil
}

func (tx *ReadTx) GetTaskLine(ctx context.Context, id domain.Digest) (domain.TaskLine, error) {
	var (
		taskID domain.TaskID
		role   domain.RoleName
	)
	if err := tx.tx.QueryRowContext(ctx, `SELECT task_id, role FROM task_lines WHERE id = ?`, id).
		Scan(&taskID, &role); err != nil {
		return domain.TaskLine{}, fmt.Errorf("task line %q: %w", id, notFoundOr(err))
	}
	chain, err := tx.queryTaskLines(ctx, `SELECT `+taskLineColumns+` FROM task_lines
		WHERE task_id = ? AND role = ? ORDER BY version`, taskID, role)
	if err == nil {
		err = validateTaskLineChains(chain)
	}
	if err != nil {
		return domain.TaskLine{}, fmt.Errorf("task line %q: %w", id, err)
	}
	for _, line := range chain {
		if line.ID == id {
			return line, nil
		}
	}
	return domain.TaskLine{}, fmt.Errorf("task line %q: %w", id, errRowInconsistent)
}

func (tx *ReadTx) queryTaskLines(ctx context.Context, query string, args ...any) ([]domain.TaskLine, error) {
	return queryAll(ctx, tx.tx, scanTaskLine, query, args...)
}

func scanTaskLine(row scanner) (domain.TaskLine, error) {
	var (
		line                                 domain.TaskLine
		agent, enrollmentID, modelID, effort sql.NullString
		predecessor                          sql.NullString
		setAt                                string
		provenance                           sql.NullString
	)
	if err := row.Scan(&line.TaskID, &line.Role, &line.Version, &line.ID, &line.Encoding, &agent,
		&enrollmentID, &modelID, &effort, &predecessor, &line.Source, &line.SetBy, &setAt, &provenance,
		&line.Cleared); err != nil {
		return domain.TaskLine{}, err
	}
	line.Agent = agent.String
	if enrollmentID.Valid {
		line.Selection = &domain.TaskLineSelection{
			EnrollmentID: domain.ClientEnrollmentID(enrollmentID.String), ModelID: modelID.String, Effort: effort.String,
		}
	}
	if provenance.Valid {
		line.Provenance = new(domain.TaskLineProvenance)
		if err := json.Unmarshal([]byte(provenance.String), line.Provenance); err != nil {
			return domain.TaskLine{}, errRowInconsistent
		}
	}
	if predecessor.Valid {
		id := domain.Digest(predecessor.String)
		line.PredecessorID = &id
	}
	setAtTime, err := parseTime(setAt)
	if err != nil {
		return domain.TaskLine{}, errRowInconsistent
	}
	line.SetAt = setAtTime
	if err := line.Validate(); err != nil {
		return domain.TaskLine{}, errRowInconsistent
	}
	return line, nil
}

func validateTaskLineChains(lines []domain.TaskLine) error {
	for i, line := range lines {
		if i == 0 || lines[i-1].Role != line.Role {
			if line.Version != 1 {
				return errRowInconsistent
			}
			continue
		}
		previous := lines[i-1]
		if line.Version != previous.Version+1 || line.PredecessorID == nil || *line.PredecessorID != previous.ID {
			return errRowInconsistent
		}
	}
	return nil
}
