package domain

import (
	"errors"
	"fmt"
	"time"
)

type ProjectCordonedMode struct {
	ProjectID ProjectID
	MovedAt   *time.Time
	WaitingOn string
}

func (m ProjectCordonedMode) Moved() bool { return m.MovedAt != nil }

func (m ProjectCordonedMode) Validate() error {
	switch {
	case m.ProjectID == "":
		return errors.New("project cordoned mode names no project")
	case m.MovedAt != nil && m.MovedAt.IsZero():
		return fmt.Errorf("project %q cordoned mode has a zero move time", m.ProjectID)
	case m.Moved() && m.WaitingOn != "":
		return fmt.Errorf("project %q has moved to cordoned mode and still waits on %q", m.ProjectID, m.WaitingOn)
	case !m.Moved() && m.WaitingOn == "":
		return fmt.Errorf("project %q has not moved to cordoned mode and names nothing it waits on", m.ProjectID)
	}
	return nil
}
