package domain

import (
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type AdapterConformance struct {
	AdapterDigest      Digest              `json:"adapter_digest"`
	RunnerClass        RunnerBackendClass  `json:"runner_class"`
	Launch             *StageName          `json:"launch"`
	Outcome            ConformanceOutcome  `json:"outcome"`
	ProvedCapabilities LaunchCapabilitySet `json:"proved_capabilities"`
	Generation         uint64              `json:"generation"`
	ProvedAt           time.Time           `json:"proved_at"`
}

type AdapterConformanceInput struct {
	AdapterDigest      Digest
	RunnerClass        RunnerBackendClass
	Launch             *StageName
	Outcome            ConformanceOutcome
	ProvedCapabilities LaunchCapabilitySet
	ProvedAt           time.Time
}

func NewAdapterConformance(in AdapterConformanceInput) (AdapterConformance, error) {
	c := AdapterConformance{
		AdapterDigest:      in.AdapterDigest,
		RunnerClass:        in.RunnerClass,
		Outcome:            in.Outcome,
		ProvedCapabilities: NewLaunchCapabilitySet(in.ProvedCapabilities...),
		ProvedAt:           in.ProvedAt.UTC(),
	}
	if in.Launch != nil {
		launch := *in.Launch
		c.Launch = &launch
	}
	if err := c.Validate(); err != nil {
		return AdapterConformance{}, err
	}
	return c, nil
}

func (c RunnerBackendClass) AdapterProofClass() (RunnerBackendClass, bool) {
	switch c {
	case BackendFreshVMReadOnlyVolumeHandoff:
		return BackendFreshVMReadOnlyVolumeHandoff, true
	case BackendCordonedHostProcess, BackendUncordonedSimulatorHostProcess,
		BackendUncordonedDesktopHostProcess, BackendUncordonedSimulatorDesktopHostProcess:
		return BackendCordonedHostProcess, true
	case BackendCredentialFreeHostVerification:
	}
	return "", false
}

func cordonedLaunchStage(stage StageName) bool {
	switch stage {
	case StageNameSpecification, StageNameImplementation, StageNameReview:
		return true
	case StageNameVerification:
	}
	return false
}

func LaunchCapabilitiesProvableUnder(proofClass RunnerBackendClass, capabilities LaunchCapabilitySet) LaunchCapabilitySet {
	provable := NewLaunchCapabilitySet(capabilities...)
	if proofClass != BackendCordonedHostProcess {
		return provable
	}
	return slices.DeleteFunc(provable, func(capability LaunchCapability) bool {
		return capability == LaunchCapRouteStoreContract
	})
}

func (c AdapterConformance) validateProofShape() error {
	switch c.RunnerClass {
	case BackendFreshVMReadOnlyVolumeHandoff:
		if c.Launch != nil {
			return fmt.Errorf("adapter conformance for %q: a %s record names launch %q: %w",
				c.AdapterDigest, c.RunnerClass, *c.Launch, ErrAdapterConformanceLaunch)
		}
		return nil
	case BackendCordonedHostProcess:
		if c.Launch == nil {
			return fmt.Errorf("adapter conformance for %q: a %s record names no launch: %w",
				c.AdapterDigest, c.RunnerClass, ErrAdapterConformanceLaunch)
		}
		if !cordonedLaunchStage(*c.Launch) {
			return fmt.Errorf("adapter conformance for %q: stage %q has no cordoned launch: %w",
				c.AdapterDigest, *c.Launch, ErrAdapterConformanceLaunch)
		}
		if c.ProvedCapabilities.Has(LaunchCapRouteStoreContract) {
			return fmt.Errorf("adapter conformance for %q: a %s record claims %s: %w",
				c.AdapterDigest, c.RunnerClass, LaunchCapRouteStoreContract, ErrAdapterConformanceLaunch)
		}
		return nil
	case BackendCredentialFreeHostVerification, BackendUncordonedSimulatorHostProcess,
		BackendUncordonedDesktopHostProcess, BackendUncordonedSimulatorDesktopHostProcess:
	}
	return fmt.Errorf("adapter conformance for %q: runner class %q is not a proof class: %w",
		c.AdapterDigest, c.RunnerClass, ErrInvalidRunnerBackendClass)
}

func (c AdapterConformance) Validate() error {
	if !contentaddr.Valid(string(c.AdapterDigest)) {
		return fmt.Errorf("adapter conformance adapter_digest %q: %w", c.AdapterDigest, ErrInvalidDigest)
	}
	if !c.Outcome.valid() {
		return fmt.Errorf("adapter conformance outcome %q: %w", c.Outcome, ErrInvalidConformanceOutcome)
	}
	if err := c.ProvedCapabilities.Validate(); err != nil {
		return fmt.Errorf("adapter conformance: %w", err)
	}
	if err := c.validateProofShape(); err != nil {
		return err
	}
	if c.Outcome != ConformancePassed && c.ProvedCapabilities != nil {
		return fmt.Errorf("adapter conformance for %q: %w", c.AdapterDigest, ErrConformanceCapabilitiesWithoutPass)
	}
	if c.ProvedAt.IsZero() {
		return fmt.Errorf("adapter conformance proved_at: %w", ErrMissingTimestamp)
	}
	return nil
}

func ValidateAdapterLaunchCoverage(
	record AdapterConformance, adapterDigest Digest, class RunnerBackendClass, launch LaunchSpec,
	waived ...LaunchCapability,
) error {
	if err := record.Validate(); err != nil {
		return err
	}
	if err := launch.Validate(); err != nil {
		return err
	}
	proofClass, ok := class.AdapterProofClass()
	if !ok {
		return fmt.Errorf("runner class %q runs no agent launch: %w", class, ErrLaunchCapabilityUnproved)
	}
	if record.AdapterDigest != adapterDigest {
		return fmt.Errorf("adapter conformance proves build %q, agent runs %q: %w",
			record.AdapterDigest, adapterDigest, ErrLaunchCapabilityUnproved)
	}
	if record.Outcome != ConformancePassed {
		return fmt.Errorf("adapter conformance for %q records outcome %q: %w",
			record.AdapterDigest, record.Outcome, ErrLaunchCapabilityUnproved)
	}
	if record.RunnerClass != proofClass {
		return fmt.Errorf("adapter conformance for %q was proved under %q, the launch runs under %q: %w",
			record.AdapterDigest, record.RunnerClass, class, ErrLaunchCapabilityUnproved)
	}
	if record.Launch != nil && *record.Launch != launch.Stage {
		return fmt.Errorf("adapter conformance for %q proves the %q launch, the agent runs %q: %w",
			record.AdapterDigest, *record.Launch, launch.Stage, ErrLaunchCapabilityUnproved)
	}
	required := slices.DeleteFunc(launch.RequiredCapabilitiesUnder(proofClass), func(capability LaunchCapability) bool {
		return slices.Contains(waived, capability)
	})
	if missing := MissingLaunchCapabilities(record.ProvedCapabilities, required); len(missing) > 0 {
		return fmt.Errorf("launch for stage %q requires %v beyond the proved set: %w",
			launch.Stage, missing, ErrLaunchCapabilityUnproved)
	}
	return nil
}
