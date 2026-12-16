package cordon

import (
	"errors"
	"io/fs"
)

const (
	CheckAgentCLIPin = "agent CLI pin"
	CheckCodexCLIPin = "Codex CLI pin"
)

const pinRemedy = "if its vendor updated it, freesided settings refresh-cordon pins the installed build and proves it again"

func (b *Backend) pinRefusal() error {
	c := b.cfg
	if c.agentUnresolved {
		if err := c.resolvedAgentCLI(); err != nil {
			return failure(CheckAgentCLIPin, "%v; %s", err, pinRemedy)
		}
	}
	digest, err := hashFile(c.AgentCLI, maxCLISize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return failure(CheckAgentCLIPin, "%s is gone; %s", c.AgentCLI, pinRemedy)
	case err != nil:
		return failure(CheckAgentCLIPin, "read %s: %v; %s", c.AgentCLI, err, pinRemedy)
	case digest != c.AgentCLISHA256:
		return failure(CheckAgentCLIPin, "%s is %s, not the pinned %s; %s", c.AgentCLI, digest, c.AgentCLISHA256, pinRemedy)
	}
	if c.CodexCLI != "" {
		if err := c.checkCodexPin(); err != nil {
			return failure(CheckCodexCLIPin, "%v; %s", err, pinRemedy)
		}
	}
	return nil
}
