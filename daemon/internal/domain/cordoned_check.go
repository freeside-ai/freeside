package domain

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

// ErrInvalidCordonedCheck refuses a check admission or a verification
// command record that isn't consistent.
var ErrInvalidCordonedCheck = errors.New("invalid cordoned check record")

// CordonedCheckAdmission is a verification's admission to run its recipe
// commands as check launches (docs/plan.md §5.7, Cordoned Verification).
// A verification asks once, before any command runs, and the admission
// holds one place in its host's cordoned count from AdmittedAt until
// EndedAt, which is set only once every check it ran has a proven end.
// Its class is the cordoned one, or the uncordoned class of a candidate an
// uncordoned run helped write, whose checks never run on the daemon's host
// (docs/plan.md §5.7, Uncordoned Simulator and Desktop Control).
type CordonedCheckAdmission struct {
	// InvocationID is the verification's own invocation.
	InvocationID               InvocationID
	RunID                      RunID
	IsolationClass             RunnerBackendClass
	ExecutionHostID            ExecutionHostID
	BackendConfigurationDigest Digest
	OperatingMode              OperatingMode
	// Commands is the number of commands in the verification's recipe. Each
	// check is named by its command's ordinal, so a release finds every
	// check the verification can have started.
	Commands   int
	AdmittedAt time.Time
	// EndedAt is nil while the admission holds its place.
	EndedAt *time.Time
}

// Validate reports whether the admission names its verification, run,
// a class that runs under the cordon, a host that class may run on, a bound
// configuration digest, a known mode, and at least one command, with UTC times
// and an end no earlier than its admission.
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

// VerificationCommand is where one recipe command of a verification ran:
// the room its recipe named and, for a command that ran in a placed room,
// the class and host of that room. It is derived from the verifier's
// report when the report is stored, never written by hand. Ordinal is the
// command's index in the recipe.
type VerificationCommand struct {
	InvocationID InvocationID
	RunID        RunID
	Ordinal      int
	Room         string
	// IsolationClass and ExecutionHostID are set together, or both nil for
	// a command that didn't run or ran in a room that records no placement.
	IsolationClass  *RunnerBackendClass
	ExecutionHostID *ExecutionHostID
}

// Validate reports whether the record names its verification, a
// run, a non-negative ordinal, a room, and a whole, known placement or none.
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
