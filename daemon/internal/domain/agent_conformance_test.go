package domain_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestNewAdapterConformanceCanonicalizesItsInput(t *testing.T) {
	adapter := adapterFragment(t)
	capabilities := domain.LaunchCapabilitySet{
		domain.LaunchCapStructuredOutput, domain.LaunchCapReadTools, domain.LaunchCapReadTools,
	}
	local := time.FixedZone("UTC+2", 2*60*60)
	record, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest:      adapter.Digest,
		RunnerClass:        domain.BackendFreshVMReadOnlyVolumeHandoff,
		Outcome:            domain.ConformancePassed,
		ProvedCapabilities: capabilities,
		ProvedAt:           time.Date(2026, 1, 2, 5, 4, 5, 0, local),
	})
	if err != nil {
		t.Fatal(err)
	}
	capabilities[0] = domain.LaunchCapMutationTools
	want := domain.LaunchCapabilitySet{domain.LaunchCapReadTools, domain.LaunchCapStructuredOutput}
	if !slices.Equal(record.ProvedCapabilities, want) {
		t.Errorf("ProvedCapabilities = %v, want %v", record.ProvedCapabilities, want)
	}
	if record.ProvedAt.Location() != time.UTC || !record.ProvedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("ProvedAt = %v, want 2026-01-02T03:04:05Z", record.ProvedAt)
	}
}

func TestAdapterLaunchCoverageRefusalNamesTheMissingCapabilities(t *testing.T) {
	narrow := adapterConformanceRecord(t)
	narrow.ProvedCapabilities = domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools)
	launch := launchSpec(t)
	missing := domain.MissingLaunchCapabilities(narrow.ProvedCapabilities, launch.RequiredCapabilities())
	if len(missing) == 0 {
		t.Fatal("fixture launch requires nothing beyond read_tools")
	}
	err := domain.ValidateAdapterLaunchCoverage(
		narrow, narrow.AdapterDigest, domain.BackendFreshVMReadOnlyVolumeHandoff, launch)
	if !errors.Is(err, domain.ErrLaunchCapabilityUnproved) {
		t.Fatalf("uncovered launch = %v, want %v", err, domain.ErrLaunchCapabilityUnproved)
	}
	for _, capability := range missing {
		if !strings.Contains(err.Error(), string(capability)) {
			t.Errorf("refusal %q does not name %q", err, capability)
		}
	}
}
