package domain

import (
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type RunnerBackendClass string

const BackendFreshVMReadOnlyVolumeHandoff RunnerBackendClass = "fresh_vm_read_only_volume_handoff"

const BackendCredentialFreeHostVerification RunnerBackendClass = "credential_free_host_verification" //nolint:gosec // G101: a backend class name, not a credential

const BackendCordonedHostProcess RunnerBackendClass = "cordoned_host_process"

const (
	BackendUncordonedSimulatorHostProcess        RunnerBackendClass = "uncordoned_simulator_host_process"
	BackendUncordonedDesktopHostProcess          RunnerBackendClass = "uncordoned_desktop_host_process"
	BackendUncordonedSimulatorDesktopHostProcess RunnerBackendClass = "uncordoned_simulator_desktop_host_process"
)

var AllRunnerBackendClasses = []RunnerBackendClass{
	BackendFreshVMReadOnlyVolumeHandoff,
	BackendCredentialFreeHostVerification,
	BackendCordonedHostProcess,
	BackendUncordonedSimulatorHostProcess,
	BackendUncordonedDesktopHostProcess,
	BackendUncordonedSimulatorDesktopHostProcess,
}

func (c RunnerBackendClass) valid() bool {
	switch c {
	case BackendFreshVMReadOnlyVolumeHandoff, BackendCredentialFreeHostVerification,
		BackendCordonedHostProcess, BackendUncordonedSimulatorHostProcess,
		BackendUncordonedDesktopHostProcess, BackendUncordonedSimulatorDesktopHostProcess:
		return true
	default:
		return false
	}
}

func ProvableCapabilities(class RunnerBackendClass) (CapabilitySnapshot, bool) {
	switch class {
	case BackendFreshVMReadOnlyVolumeHandoff:
		return NewCapabilitySnapshot(
			CapDetachableWorkspace,
			CapPostExitExport,
			CapReadOnlyRemount,
			CapNetworklessExport,
			CapEnforcedProviderEgress,
		), true
	case BackendCredentialFreeHostVerification:
		return NewCapabilitySnapshot(CapCredentialFreeHostVerification), true
	case BackendCordonedHostProcess:
		return CordonedCapabilities(), true
	case BackendUncordonedSimulatorHostProcess, BackendUncordonedDesktopHostProcess,
		BackendUncordonedSimulatorDesktopHostProcess:
		return UncordonedCapabilities(class), true
	}
	return nil, false
}

func CordonedCapabilities() CapabilitySnapshot {
	return NewCapabilitySnapshot(
		CapCordonedSecretDenial,
		CapCordonedLaunchDenial,
		CapCordonedDaemonProtection,
		CapCordonedRunEndProof,
	)
}

type ConformanceOutcome string

const (
	ConformancePassed     ConformanceOutcome = "passed"
	ConformanceFailed     ConformanceOutcome = "failed"
	ConformanceSuperseded ConformanceOutcome = "superseded"
)

var AllConformanceOutcomes = []ConformanceOutcome{
	ConformancePassed, ConformanceFailed, ConformanceSuperseded,
}

func (o ConformanceOutcome) valid() bool {
	switch o {
	case ConformancePassed, ConformanceFailed, ConformanceSuperseded:
		return true
	default:
		return false
	}
}

type BackendConformance struct {
	Backend             RunnerBackendClass `json:"backend"`
	Outcome             ConformanceOutcome `json:"outcome"`
	ConfigurationDigest Digest             `json:"configuration_digest"`
	Capabilities        CapabilitySnapshot `json:"capabilities"`
	Host                ExecutionHostID    `json:"host"`
	Generation          uint64             `json:"generation"`
	ProvedAt            time.Time          `json:"proved_at"`
}

type BackendConformanceInput struct {
	Backend             RunnerBackendClass
	Outcome             ConformanceOutcome
	ConfigurationDigest Digest
	Capabilities        CapabilitySnapshot
	ProvedAt            time.Time
}

const UnboundBackendConfigurationDigest Digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

func NewBackendConformance(in BackendConformanceInput) (BackendConformance, error) {
	c := BackendConformance{
		Backend:             in.Backend,
		Outcome:             in.Outcome,
		ConfigurationDigest: in.ConfigurationDigest,
		Capabilities:        NewCapabilitySnapshot(in.Capabilities...),
		ProvedAt:            in.ProvedAt.UTC(),
	}
	if err := c.Validate(); err != nil {
		return BackendConformance{}, err
	}
	if !c.ConfigurationBound() {
		return BackendConformance{}, fmt.Errorf(
			"backend conformance configuration: %w", ErrConformanceConfigurationUnbound)
	}
	return c, nil
}

func (c BackendConformance) ConfigurationBound() bool {
	return c.ConfigurationDigest != "" &&
		c.ConfigurationDigest != UnboundBackendConfigurationDigest
}

func (c BackendConformance) Validate() error {
	if !c.Backend.valid() {
		return fmt.Errorf("backend conformance class %q: %w", c.Backend, ErrInvalidRunnerBackendClass)
	}
	if c.Host != "" && !singleLine(string(c.Host)) {
		return fmt.Errorf("backend conformance host %q: %w", c.Host, ErrInvalidExecutionHost)
	}
	if !c.Outcome.valid() {
		return fmt.Errorf("backend conformance outcome %q: %w", c.Outcome, ErrInvalidConformanceOutcome)
	}
	if !contentaddr.Valid(string(c.ConfigurationDigest)) {
		return fmt.Errorf("backend conformance configuration digest %q: %w",
			c.ConfigurationDigest, ErrConformanceConfigurationUnbound)
	}
	if err := c.Capabilities.Validate(); err != nil {
		return fmt.Errorf("backend conformance capabilities: %w", err)
	}
	if c.Outcome != ConformancePassed && c.Capabilities != nil {
		return fmt.Errorf("backend conformance for %q: %w", c.Backend, ErrConformanceCapabilitiesWithoutPass)
	}
	ceiling, ok := ProvableCapabilities(c.Backend)
	if !ok {
		return fmt.Errorf("backend conformance class %q has no registered ceiling: %w",
			c.Backend, ErrInvalidRunnerBackendClass)
	}
	if excess := ExcessCapabilities(c.Capabilities, ceiling); len(excess) > 0 {
		return fmt.Errorf("backend conformance for %q claims %v beyond the class ceiling: %w",
			c.Backend, excess, ErrConformanceOverclaim)
	}
	if c.ProvedAt.IsZero() {
		return fmt.Errorf("backend conformance proved_at: %w", ErrMissingTimestamp)
	}
	return nil
}

func ExcessCapabilities(claimed CapabilitySnapshot, allowed CapabilitySnapshot) []RunnerCapability {
	var excess []RunnerCapability
	for _, c := range claimed {
		if !c.valid() || !allowed.Has(c) {
			excess = append(excess, c)
		}
	}
	return NewCapabilitySnapshot(excess...)
}
