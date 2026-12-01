package cordon

import (
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// HostFacts is what the program that starts runs holds on its host: the
// two TCC approvals macOS charges to it rather than to the tools a run
// uses, whether its session has the window server, and whether that session
// holds the console, the host's screen and input.
//
// macOS charges an approval to a LaunchAgent's program, and every process
// a launch starts inherits that program's responsibility, so an approval
// it holds reaches every run it starts plainly, which the rule file can't
// deny (#3596 items 4 and 5). A backend therefore refuses every launch while
// either is held, with two exceptions (docs/plan.md §5.7, Execution Hosts,
// Host states):
//
//   - A class that takes desktop control, which it refuses unless both are
//     held and the session holds the console.
//   - The cordoned class, where a current pass shows its runs are kept from
//     what is held now (Covered, approvals.go).
type HostFacts struct {
	ScreenRecording bool
	Accessibility   bool
	DesktopSession  bool
	Console         bool
	// Covered says a current pass of the cordoned class shows that the
	// approvals held now don't reach its runs. Backend.HostFacts sets it;
	// nothing reads it from the host.
	Covered bool
}

// DesktopControl says whether a desktop-control run could see and drive its
// host's desktop: both approvals are held and the console is this session's.
func (f HostFacts) DesktopControl() bool {
	return f.ScreenRecording && f.Accessibility && f.Console
}

// hostFactsReader is the reader New gives every backend. Only this
// package's tests replace it, before any backend is built.
var hostFactsReader = readHostFacts

// CheckApprovals names the refusal both a launch and the suite's
// preconditions report.
const CheckApprovals = "launcher approvals"

// HostFacts reads the facts the backend's approval check reads, so what a
// host launcher reports is what its launches are held to.
func (b *Backend) HostFacts() (HostFacts, error) {
	facts, err := b.facts()
	if err != nil {
		return HostFacts{}, err
	}
	facts.Covered = b.covers(facts)
	return facts, nil
}

// approvalRefusal is the refusal of a launch of class on the approvals the
// program that starts runs holds. A class that takes desktop control needs
// both of them and the console; every other one is refused while either is
// held, whether or not the session holds the console, because the console is
// the host's to give back at any moment, unless a pass covers the class. A
// reader that fails refuses every class: an approval that can't be read can
// be shown neither absent nor held.
func (b *Backend) approvalRefusal(class domain.RunnerBackendClass) error {
	facts, err := b.HostFacts()
	if err != nil {
		return failure(CheckApprovals, "read the approvals the program that starts runs holds: %v", err)
	}
	return facts.Refusal(class)
}

// Refusal is approvalRefusal for facts already read, as a hello reports them.
// A launch still reads its own: this only says early what it would say.
func (f HostFacts) Refusal(class domain.RunnerBackendClass) error {
	if class.NeedsDesktopControl() {
		var missing []string
		if !f.ScreenRecording {
			missing = append(missing, "the screen recording approval")
		}
		if !f.Accessibility {
			missing = append(missing, "the accessibility approval")
		}
		if !f.Console {
			missing = append(missing, "the console")
		}
		if len(missing) > 0 {
			return failure(CheckApprovals, "the program that starts runs doesn't hold %s, which desktop control needs",
				strings.Join(missing, " or "))
		}
		return nil
	}
	if class == domain.BackendCordonedHostProcess && f.Covered {
		return nil
	}
	var held []string
	if f.ScreenRecording {
		held = append(held, "screen recording")
	}
	if f.Accessibility {
		held = append(held, "accessibility")
	}
	if len(held) > 0 {
		return failure(CheckApprovals, "the program that starts runs holds the %s approval, which would reach every run",
			strings.Join(held, " and "))
	}
	return nil
}

// PassUsesDesktop says whether class's full pass captures and types into the
// desktop of a host with these facts: a desktop class's does to show its runs
// can, and the cordoned class's, where an approval is held, to show they
// can't.
func (f HostFacts) PassUsesDesktop(class domain.RunnerBackendClass) bool {
	return class.NeedsDesktopControl() ||
		class == domain.BackendCordonedHostProcess && f.approvals() != (heldApprovals{})
}
