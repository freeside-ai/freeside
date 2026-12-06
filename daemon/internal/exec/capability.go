package exec

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type Capability = domain.RunnerCapability

const (
	CapDetachableWorkspace    = domain.CapDetachableWorkspace
	CapPostExitExport         = domain.CapPostExitExport
	CapReadOnlyRemount        = domain.CapReadOnlyRemount
	CapCredentialVolumeDetach = domain.CapCredentialVolumeDetach
	CapWorkspaceSnapshot      = domain.CapWorkspaceSnapshot
	CapNetworklessExport      = domain.CapNetworklessExport
	CapEnforcedProviderEgress = domain.CapEnforcedProviderEgress

	CapCredentialFreeHostVerification = domain.CapCredentialFreeHostVerification

	CapCordonedSecretDenial     = domain.CapCordonedSecretDenial
	CapCordonedLaunchDenial     = domain.CapCordonedLaunchDenial
	CapCordonedDaemonProtection = domain.CapCordonedDaemonProtection
	CapCordonedRunEndProof      = domain.CapCordonedRunEndProof

	CapCordonedLaunchDenialOutsideSimulator = domain.CapCordonedLaunchDenialOutsideSimulator
)

var AllCapabilities = domain.AllRunnerCapabilities

type CapabilitySet map[Capability]struct{}

func NewCapabilitySet(caps ...Capability) CapabilitySet {
	s := make(CapabilitySet, len(caps))
	for _, c := range caps {
		s[c] = struct{}{}
	}
	return s
}

func (s CapabilitySet) Has(c Capability) bool {
	_, ok := s[c]
	return ok
}

func (s CapabilitySet) Snapshot() domain.CapabilitySnapshot {
	if len(s) == 0 {
		return nil
	}
	return domain.NewCapabilitySnapshot(slices.Collect(maps.Keys(s))...)
}

func (s CapabilitySet) Clone() CapabilitySet { return maps.Clone(s) }

type RunnerBackend interface {
	Name() string
	Capabilities() CapabilitySet
}

type ConfigurationBoundBackend interface {
	RunnerBackend
	ConfigurationDigest() domain.Digest
}

type ImageBoundBackend interface {
	ConfigurationBoundBackend
	ConformanceFor(image string) (digest domain.Digest, declared CapabilitySet, proved bool)
}

var ErrCapabilityRefused = errors.New("backend capabilities below policy minimum")

type CapabilityRefusal struct {
	Backend string
	Missing []Capability
}

func (e *CapabilityRefusal) Error() string {
	missing := make([]string, len(e.Missing))
	for i, c := range e.Missing {
		missing[i] = string(c)
	}
	return fmt.Sprintf("backend %q missing required capabilities: %s",
		e.Backend, strings.Join(missing, ", "))
}

func (e *CapabilityRefusal) Unwrap() error { return ErrCapabilityRefused }

type Admission struct {
	Backend  string
	Declared CapabilitySet
}

func CheckCapabilities(backend RunnerBackend, minimum []Capability) (Admission, error) {
	return CheckDeclaredCapabilities(backend.Name(), backend.Capabilities(), minimum)
}

func CheckDeclaredCapabilities(backend string, declared CapabilitySet, minimum []Capability) (Admission, error) {
	if missing := domain.MissingCapabilities(declared.Snapshot(), minimum); len(missing) > 0 {
		return Admission{}, &CapabilityRefusal{Backend: backend, Missing: missing}
	}
	return Admission{Backend: backend, Declared: declared.Clone()}, nil
}
