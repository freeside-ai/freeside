package cordon

import (
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const SimulatorPrefixVariable = "FREESIDE_SIMULATOR_DEVICE_PREFIX"

const simulatorInstructions = `# iOS Simulator

You can use the iOS Simulator on this Mac with ` + "`xcrun simctl` and `xcodebuild`" + `. It is shared with the Mac's owner, so:

- Create your own device. Don't use, change, shut down, or delete a device that was there before you started.
- Start the name of every device you create with the value of $` + SimulatorPrefixVariable + `, for example: xcrun simctl create "${` + SimulatorPrefixVariable + `}phone" <device type> <runtime>
- Choose a device by its identifier, never by its name. With xcodebuild, pass -destination 'platform=iOS Simulator,id=<identifier>' and -parallel-testing-enabled NO, which keeps it from cloning devices.
- Devices whose names start with the prefix are deleted when you finish. Shut down any other device you booted before then, because your work is held for as long as one is running.
`

const (
	instructionsFile = "CLAUDE.md"
	cliInstructions  = "--append-system-prompt-file"
)

func setsSystemPrompt(arg string) bool {
	return strings.HasPrefix(arg, "--append-system-prompt") || strings.HasPrefix(arg, "--system-prompt")
}

func (b *Backend) giveInstructions(l layout, host runnerio.VendorInstructions) (string, error) {
	body, err := runnerio.ComposeClaudeInstructions(l.worktree, host)
	if err != nil {
		return "", fmt.Errorf("cordon: compose the instructions: %w", err)
	}
	if b.class.NeedsSimulator() {
		body = append(append(body, '\n'), simulatorInstructions...)
	}
	return stageInstructions(l, body)
}

func stageInstructions(l layout, body []byte) (string, error) {
	if err := writeExclusive(l.instructions, body); err != nil {
		return "", err
	}
	return l.instructions, nil
}
