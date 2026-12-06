package domain

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type TaskLineChangeEncoding string

const (
	TaskLineChangeEncodingV1 TaskLineChangeEncoding = "freeside.task_line_change/v1"
	TaskLineChangeEncodingV2 TaskLineChangeEncoding = "freeside.task_line_change/v2"
)

var AllTaskLineChangeEncodings = []TaskLineChangeEncoding{TaskLineChangeEncodingV1, TaskLineChangeEncodingV2}

func (e TaskLineChangeEncoding) valid() bool {
	switch e {
	case TaskLineChangeEncodingV1, TaskLineChangeEncodingV2:
		return true
	default:
		return false
	}
}

type TaskLineChange struct {
	ID         Digest
	Encoding   TaskLineChangeEncoding
	TaskID     TaskID
	Role       RoleName
	Agent      string
	Selection  *TaskLineSelection
	Cleared    bool
	ReplacesID *Digest
	RecordedAt time.Time
}

func NewTaskLineChange(
	taskID TaskID, role RoleName, selection *TaskLineSelection, replaces *Digest, recordedAt time.Time,
) (TaskLineChange, error) {
	change := TaskLineChange{
		Encoding: TaskLineChangeEncodingV2, TaskID: taskID, Role: role,
		Selection: clonePtr(selection), Cleared: selection == nil,
		ReplacesID: clonePtr(replaces), RecordedAt: recordedAt.UTC(),
	}
	id, err := change.ComputeID()
	if err != nil {
		return TaskLineChange{}, err
	}
	change.ID = id
	if err := change.Validate(); err != nil {
		return TaskLineChange{}, err
	}
	return change, nil
}

type canonicalTaskLineChangeV1 struct {
	Version    TaskLineChangeEncoding `json:"version"`
	TaskID     TaskID                 `json:"task_id"`
	Role       RoleName               `json:"role"`
	Agent      string                 `json:"agent"`
	Cleared    bool                   `json:"cleared"`
	ReplacesID *Digest                `json:"replaces_id"`
	RecordedAt time.Time              `json:"recorded_at"`
}

type canonicalTaskLineChangeV2 struct {
	Version    TaskLineChangeEncoding `json:"version"`
	TaskID     TaskID                 `json:"task_id"`
	Role       RoleName               `json:"role"`
	Selection  *TaskLineSelection     `json:"selection"`
	Cleared    bool                   `json:"cleared"`
	ReplacesID *Digest                `json:"replaces_id"`
	RecordedAt time.Time              `json:"recorded_at"`
}

func (c TaskLineChange) ComputeID() (Digest, error) {
	var canonical any
	switch c.Encoding {
	case TaskLineChangeEncodingV1:
		canonical = canonicalTaskLineChangeV1{
			Version: c.Encoding, TaskID: c.TaskID, Role: c.Role,
			Agent: c.Agent, Cleared: c.Cleared, ReplacesID: c.ReplacesID, RecordedAt: c.RecordedAt,
		}
	case TaskLineChangeEncodingV2:
		canonical = canonicalTaskLineChangeV2{
			Version: c.Encoding, TaskID: c.TaskID, Role: c.Role,
			Selection: c.Selection, Cleared: c.Cleared, ReplacesID: c.ReplacesID, RecordedAt: c.RecordedAt,
		}
	default:
		return "", fmt.Errorf("task line change id: encoding %q: %w", c.Encoding, ErrInvalidTaskLineEncoding)
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("task line change id: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (c TaskLineChange) Replaces(predecessor *Digest) bool {
	if c.ReplacesID == nil || predecessor == nil {
		return c.ReplacesID == nil && predecessor == nil
	}
	return *c.ReplacesID == *predecessor
}

func (c TaskLineChange) Backs(line TaskLine) bool {
	sameEncoding := (c.Encoding == TaskLineChangeEncodingV1) == (line.Encoding == TaskLineEncodingV1)
	sameSelection := (c.Selection == nil) == (line.Selection == nil) &&
		(c.Selection == nil || *c.Selection == *line.Selection)
	return line.Source.IsLineChange() && line.SetBy == string(c.ID) && sameEncoding &&
		c.TaskID == line.TaskID && c.Role == line.Role && c.Agent == line.Agent && sameSelection &&
		c.Cleared == line.Cleared && c.Replaces(line.PredecessorID) && c.RecordedAt.Equal(line.SetAt)
}

func (c TaskLineChange) Validate() error {
	if c.TaskID == "" {
		return fmt.Errorf("task line change task_id: %w", ErrEmptyID)
	}
	if !c.Encoding.valid() {
		return fmt.Errorf("task line change encoding: %w", ErrInvalidTaskLineEncoding)
	}
	if (c.Encoding == TaskLineChangeEncodingV1 && c.Selection != nil) ||
		(c.Encoding == TaskLineChangeEncodingV2 && c.Agent != "") {
		return fmt.Errorf("task line change %s: %w", c.Encoding, ErrInvalidTaskLineEncoding)
	}
	if c.Cleared {
		switch {
		case !c.Role.TaskLineEligible():
			return fmt.Errorf("task line change role: %w", ErrTaskLineRoleIneligible)
		case c.Agent != "" || c.Selection != nil:
			return fmt.Errorf("task line change %s clear names an agent: %w", c.Role, ErrTaskLineInconsistent)
		case c.ReplacesID == nil:
			return fmt.Errorf("task line change %s clear replaces no line: %w", c.Role, ErrTaskLineInconsistent)
		}
	} else if err := ValidateTaskLineChoices([]TaskLineChoice{{Role: c.Role, Agent: c.Agent, Selection: c.Selection}}); err != nil {
		return err
	}
	if c.Encoding == TaskLineChangeEncodingV2 && !c.Cleared && c.Selection == nil {
		return fmt.Errorf("task line change %s selects nothing: %w", c.Role, ErrInvalidTaskLineSelection)
	}
	if c.ReplacesID != nil && !contentaddr.Valid(string(*c.ReplacesID)) {
		return fmt.Errorf("task line change %s replaces_id: %w", c.Role, ErrInvalidDigest)
	}
	if c.RecordedAt.IsZero() {
		return fmt.Errorf("task line change %s recorded_at: %w", c.Role, ErrMissingTimestamp)
	}
	if c.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("task line change %s recorded_at: %w", c.Role, ErrTimestampNotUTC)
	}
	computed, err := c.ComputeID()
	if err != nil {
		return err
	}
	if c.ID != computed {
		return fmt.Errorf("task line change %s, content resolves to %s: %w", c.ID, computed, ErrTaskLineInconsistent)
	}
	return nil
}

type taskLineChangeV1JSON struct {
	ID         Digest    `json:"id"`
	TaskID     TaskID    `json:"task_id"`
	Role       RoleName  `json:"role"`
	Agent      string    `json:"agent"`
	Cleared    bool      `json:"cleared"`
	ReplacesID *Digest   `json:"replaces_id"`
	RecordedAt time.Time `json:"recorded_at"`
}

type taskLineChangeV2JSON struct {
	ID         Digest                 `json:"id"`
	Encoding   TaskLineChangeEncoding `json:"encoding"`
	TaskID     TaskID                 `json:"task_id"`
	Role       RoleName               `json:"role"`
	Selection  *TaskLineSelection     `json:"selection"`
	Cleared    bool                   `json:"cleared"`
	ReplacesID *Digest                `json:"replaces_id"`
	RecordedAt time.Time              `json:"recorded_at"`
}

func (c TaskLineChange) MarshalJSON() ([]byte, error) {
	switch c.Encoding {
	case TaskLineChangeEncodingV1:
		return json.Marshal(taskLineChangeV1JSON{
			ID: c.ID, TaskID: c.TaskID, Role: c.Role, Agent: c.Agent, Cleared: c.Cleared,
			ReplacesID: c.ReplacesID, RecordedAt: c.RecordedAt,
		})
	case TaskLineChangeEncodingV2:
		return json.Marshal(taskLineChangeV2JSON{
			ID: c.ID, Encoding: c.Encoding, TaskID: c.TaskID, Role: c.Role, Selection: c.Selection,
			Cleared: c.Cleared, ReplacesID: c.ReplacesID, RecordedAt: c.RecordedAt,
		})
	}
	return nil, fmt.Errorf("task line change %s encoding %q: %w", c.ID, c.Encoding, ErrInvalidTaskLineEncoding)
}

func (c *TaskLineChange) UnmarshalJSON(data []byte) error {
	var probe struct {
		Encoding *TaskLineChangeEncoding `json:"encoding"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	if probe.Encoding == nil {
		var v1 taskLineChangeV1JSON
		if err := json.Unmarshal(data, &v1); err != nil {
			return err
		}
		*c = TaskLineChange{
			ID: v1.ID, Encoding: TaskLineChangeEncodingV1, TaskID: v1.TaskID, Role: v1.Role, Agent: v1.Agent,
			Cleared: v1.Cleared, ReplacesID: v1.ReplacesID, RecordedAt: v1.RecordedAt,
		}
		return nil
	}
	if *probe.Encoding != TaskLineChangeEncodingV2 {
		return fmt.Errorf("task line change encoding %q: %w", *probe.Encoding, ErrInvalidTaskLineEncoding)
	}
	var v2 taskLineChangeV2JSON
	if err := json.Unmarshal(data, &v2); err != nil {
		return err
	}
	*c = TaskLineChange{
		ID: v2.ID, Encoding: v2.Encoding, TaskID: v2.TaskID, Role: v2.Role, Selection: v2.Selection,
		Cleared: v2.Cleared, ReplacesID: v2.ReplacesID, RecordedAt: v2.RecordedAt,
	}
	return nil
}
