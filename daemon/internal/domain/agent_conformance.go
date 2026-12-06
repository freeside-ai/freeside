package domain

import (
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type AdapterConformance struct {
	AdapterDigest      Digest              `json:"adapter_digest"`
	Outcome            ConformanceOutcome  `json:"outcome"`
	ProvedCapabilities LaunchCapabilitySet `json:"proved_capabilities"`
	Generation         uint64              `json:"generation"`
	ProvedAt           time.Time           `json:"proved_at"`
}

type AdapterConformanceInput struct {
	AdapterDigest      Digest
	Outcome            ConformanceOutcome
	ProvedCapabilities LaunchCapabilitySet
	ProvedAt           time.Time
}

func NewAdapterConformance(in AdapterConformanceInput) (AdapterConformance, error) {
	c := AdapterConformance{
		AdapterDigest:      in.AdapterDigest,
		Outcome:            in.Outcome,
		ProvedCapabilities: NewLaunchCapabilitySet(in.ProvedCapabilities...),
		ProvedAt:           in.ProvedAt.UTC(),
	}
	if err := c.Validate(); err != nil {
		return AdapterConformance{}, err
	}
	return c, nil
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
	if c.Outcome != ConformancePassed && c.ProvedCapabilities != nil {
		return fmt.Errorf("adapter conformance for %q: %w", c.AdapterDigest, ErrConformanceCapabilitiesWithoutPass)
	}
	if c.ProvedAt.IsZero() {
		return fmt.Errorf("adapter conformance proved_at: %w", ErrMissingTimestamp)
	}
	return nil
}

func ValidateAdapterLaunchCoverage(record AdapterConformance, adapterDigest Digest, launch LaunchSpec) error {
	if err := record.Validate(); err != nil {
		return err
	}
	if err := launch.Validate(); err != nil {
		return err
	}
	if record.AdapterDigest != adapterDigest {
		return fmt.Errorf("adapter conformance proves build %q, agent runs %q: %w",
			record.AdapterDigest, adapterDigest, ErrLaunchCapabilityUnproved)
	}
	if record.Outcome != ConformancePassed {
		return fmt.Errorf("adapter conformance for %q records outcome %q: %w",
			record.AdapterDigest, record.Outcome, ErrLaunchCapabilityUnproved)
	}
	if missing := MissingLaunchCapabilities(record.ProvedCapabilities, launch.RequiredCapabilities()); len(missing) > 0 {
		return fmt.Errorf("launch for stage %q requires %v beyond the proved set: %w",
			launch.Stage, missing, ErrLaunchCapabilityUnproved)
	}
	return nil
}
