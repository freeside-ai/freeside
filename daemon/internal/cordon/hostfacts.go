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
// it holds reaches every cordoned run, which the rule file can't deny
// (#3596 items 4 and 5). A backend therefore refuses every launch while
// either is held, except of a class that takes desktop control, which it
// refuses unless both are held and the session holds the console
// (docs/plan.md §5.7, Execution Hosts, Host states). Its suite's
// preconditions fail the same way.
type HostFacts struct {
	ScreenRecording bool
	Accessibility   bool
	DesktopSession  bool
	Console         bool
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
func (b *Backend) HostFacts() (HostFacts, error) { return b.facts() }

// approvalRefusal is the refusal of a launch of class, or of its pass, on
// the approvals the program that starts runs holds. A class that takes
// desktop control needs both of them and the console; every other one is
// refused while either is held, whether or not the session holds the
// console, because the console is the host's to give back at any moment. A
// reader that fails refuses every class: an approval that can't be read can
// be shown neither absent nor held.
func (b *Backend) approvalRefusal(class domain.RunnerBackendClass) error {
	facts, err := b.facts()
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
