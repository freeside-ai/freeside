package domain_test

import (
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestMissingCapabilitiesCountsAnUnregisteredFloorNameAsMissingEvenWhenDeclared(t *testing.T) {
	typo := domain.RunnerCapability("supports_time_travel")
	declared := domain.CapabilitySnapshot{typo}

	missing := domain.MissingCapabilities(declared, []domain.RunnerCapability{typo})

	if !slices.Equal(missing, []domain.RunnerCapability{typo}) {
		t.Fatalf("MissingCapabilities = %v, want [%s]: a floor typo must never widen into a pass", missing, typo)
	}
}

func TestMissingCapabilitiesReturnsTheMissingSorted(t *testing.T) {
	floor := []domain.RunnerCapability{domain.CapReadOnlyRemount, domain.CapDetachableWorkspace}

	missing := domain.MissingCapabilities(nil, floor)

	want := []domain.RunnerCapability{domain.CapDetachableWorkspace, domain.CapReadOnlyRemount}
	if !slices.Equal(missing, want) {
		t.Fatalf("MissingCapabilities = %v, want %v", missing, want)
	}
}
