package domain

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

var ErrInvalidCordonedCheck = errors.New("invalid cordoned check record")

const MaxCordonedCheckPlaces = 2

type CordonedCheckAdmission struct {
	InvocationID               InvocationID
	RunID                      RunID
	IsolationClass             RunnerBackendClass
	ExecutionHostID            ExecutionHostID
	BackendConfigurationDigest Digest
	OperatingMode              OperatingMode
	Commands                   int
	Places                     int
	AdmittedAt                 time.Time
	EndedAt                    *time.Time
}

func (a CordonedCheckAdmission) HostCheck() bool { return a.RunID == "" }

func (a CordonedCheckAdmission) Validate() error {
	switch {
	case a.InvocationID == "" || a.ExecutionHostID == "":
		return fmt.Errorf("cordoned check admission names no invocation or host: %w", ErrEmptyID)
	case a.HostCheck() && a.IsolationClass != BackendCordonedHostProcess:
		return fmt.Errorf("host check admission %q class %q: %w", a.InvocationID, a.IsolationClass, ErrInvalidCordonedCheck)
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
	case a.Places < 1 || a.Places > a.maxPlaces():
		return fmt.Errorf("cordoned check admission %q of %d %s commands holds %d places: %w",
			a.InvocationID, a.Commands, a.IsolationClass, a.Places, ErrInvalidCordonedCheck)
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

func (a CordonedCheckAdmission) maxPlaces() int {
	if a.IsolationClass.Uncordoned() || a.HostCheck() {
		return 1
	}
	return min(a.Commands, MaxCordonedCheckPlaces)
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
