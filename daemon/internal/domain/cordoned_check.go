package domain

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

var ErrInvalidCordonedCheck = errors.New("invalid cordoned check record")

type CordonedCheckAdmission struct {
	InvocationID               InvocationID
	RunID                      RunID
	IsolationClass             RunnerBackendClass
	ExecutionHostID            ExecutionHostID
	BackendConfigurationDigest Digest
	OperatingMode              OperatingMode
	Commands                   int
	AdmittedAt                 time.Time
	EndedAt                    *time.Time
}

func (a CordonedCheckAdmission) Validate() error {
	switch {
	case a.InvocationID == "" || a.RunID == "" || a.ExecutionHostID == "":
		return fmt.Errorf("cordoned check admission names no invocation, run, or host: %w", ErrEmptyID)
	case !a.IsolationClass.RunsUnderCordon():
		return fmt.Errorf("cordoned check admission %q class %q: %w", a.InvocationID, a.IsolationClass, ErrInvalidCordonedCheck)
	case a.IsolationClass.Uncordoned() && a.ExecutionHostID == DaemonHostID:
		return fmt.Errorf("cordoned check admission %q class %q on host %q: %w",
			a.InvocationID, a.IsolationClass, a.ExecutionHostID, ErrUncordonedOnDaemonOwnerHost)
	case !contentaddr.Valid(string(a.BackendConfigurationDigest)):
		return fmt.Errorf("cordoned check admission %q configuration %q: %w",
			a.InvocationID, a.BackendConfigurationDigest, ErrConformanceConfigurationUnbound)
	case !a.OperatingMode.valid():
		return fmt.Errorf("cordoned check admission %q mode %q: %w", a.InvocationID, a.OperatingMode, ErrInvalidOperatingMode)
	case a.Commands <= 0:
		return fmt.Errorf("cordoned check admission %q has %d commands: %w", a.InvocationID, a.Commands, ErrInvalidCordonedCheck)
	}
	if err := requireUTC(a.AdmittedAt, "cordoned check admitted_at"); err != nil {
		return err
	}
	if a.EndedAt != nil {
		if err := requireUTC(*a.EndedAt, "cordoned check ended_at"); err != nil {
			return err
		}
		if a.EndedAt.Before(a.AdmittedAt) {
			return fmt.Errorf("cordoned check admission %q ended before it was admitted: %w", a.InvocationID, ErrInvalidCordonedCheck)
		}
	}
	return nil
}

type VerificationCommand struct {
	InvocationID    InvocationID
	RunID           RunID
	Ordinal         int
	Room            string
	IsolationClass  *RunnerBackendClass
	ExecutionHostID *ExecutionHostID
}

func (c VerificationCommand) Validate() error {
	switch {
	case c.InvocationID == "" || c.RunID == "" || c.Room == "":
		return fmt.Errorf("verification command names no invocation, run, or room: %w", ErrEmptyID)
	case c.Ordinal < 0:
		return fmt.Errorf("verification command %q ordinal %d: %w", c.InvocationID, c.Ordinal, ErrNegativeSize)
	case (c.IsolationClass == nil) != (c.ExecutionHostID == nil):
		return fmt.Errorf("verification command %q %d has half a placement: %w", c.InvocationID, c.Ordinal, ErrInvalidCordonedCheck)
	case c.IsolationClass != nil && (!slices.Contains(AllRunnerBackendClasses, *c.IsolationClass) || *c.ExecutionHostID == ""):
		return fmt.Errorf("verification command %q %d placement %q on %q: %w",
			c.InvocationID, c.Ordinal, *c.IsolationClass, *c.ExecutionHostID, ErrInvalidCordonedCheck)
	}
	return nil
}
