package fake

import (
	"crypto/sha256"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

var (
	_ exec.RunnerBackend             = RunnerBackend{}
	_ exec.ConfigurationBoundBackend = RunnerBackend{}
)

type RunnerBackend struct {
	BackendName string
	Caps        exec.CapabilitySet
}

func (b RunnerBackend) Name() string { return b.BackendName }

func (b RunnerBackend) Capabilities() exec.CapabilitySet { return b.Caps.Clone() }

func (b RunnerBackend) ConfigurationDigest() domain.Digest {
	sum := sha256.Sum256([]byte(b.BackendName + "\x00" +
		strings.Join(capabilityNames(b.Caps.Snapshot()), "\x00")))
	return domain.Digest(contentaddr.Format(sum[:]))
}

func capabilityNames(capabilities domain.CapabilitySnapshot) []string {
	names := make([]string, len(capabilities))
	for i, capability := range capabilities {
		names[i] = string(capability)
	}
	return names
}
