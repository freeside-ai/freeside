package cordon

import (
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type HostFacts struct {
	ScreenRecording bool
	Accessibility   bool
	DesktopSession  bool
	Console         bool
	Covered         bool
}

func (f HostFacts) DesktopControl() bool {
	return f.ScreenRecording && f.Accessibility && f.Console
}

var hostFactsReader = readHostFacts

const CheckApprovals = "launcher approvals"

func (b *Backend) HostFacts() (HostFacts, error) {
	facts, err := b.facts()
	if err != nil {
		return HostFacts{}, err
	}
	facts.Covered = b.covers(facts)
	return facts, nil
}

func (b *Backend) approvalRefusal(class domain.RunnerBackendClass) error {
	facts, err := b.HostFacts()
	if err != nil {
		return failure(CheckApprovals, "read the approvals the program that starts runs holds: %v", err)
	}
	return facts.Refusal(class)
}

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

func (f HostFacts) PassUsesDesktop(class domain.RunnerBackendClass) bool {
	return class.NeedsDesktopControl() ||
		class == domain.BackendCordonedHostProcess && f.approvals() != (heldApprovals{})
}
