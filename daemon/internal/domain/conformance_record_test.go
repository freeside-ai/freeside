package domain_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const conformanceRecordConfiguration = domain.Digest("sha256:1111111111111111111111111111111111111111111111111111111111111111")

func conformanceRecordInput() domain.BackendConformanceInput {
	return domain.BackendConformanceInput{
		Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
		Outcome:             domain.ConformancePassed,
		ConfigurationDigest: conformanceRecordConfiguration,
		Capabilities:        domain.CapabilitySnapshot{domain.CapNetworklessExport},
		ProvedAt:            time.Date(2026, 7, 27, 12, 0, 0, 0, time.UTC),
	}
}

func TestNewBackendConformanceNormalizesProvedAtToUTC(t *testing.T) {
	in := conformanceRecordInput()
	in.ProvedAt = in.ProvedAt.In(time.FixedZone("UTC+2", 2*60*60))

	c, err := domain.NewBackendConformance(in)
	if err != nil {
		t.Fatalf("NewBackendConformance: %v", err)
	}
	if c.ProvedAt.Location() != time.UTC || !c.ProvedAt.Equal(in.ProvedAt) {
		t.Fatalf("ProvedAt = %v, want the same instant in UTC", c.ProvedAt)
	}
}

func TestNewBackendConformanceCanonicalizesAndDetachesCapabilities(t *testing.T) {
	in := conformanceRecordInput()
	in.Capabilities = domain.CapabilitySnapshot{
		domain.CapNetworklessExport, domain.CapDetachableWorkspace, domain.CapNetworklessExport,
	}

	c, err := domain.NewBackendConformance(in)
	if err != nil {
		t.Fatalf("NewBackendConformance: %v", err)
	}
	in.Capabilities[0] = domain.CapReadOnlyRemount

	want := domain.CapabilitySnapshot{domain.CapDetachableWorkspace, domain.CapNetworklessExport}
	if !slices.Equal(c.Capabilities, want) {
		t.Fatalf("Capabilities = %v, want %v", c.Capabilities, want)
	}
}

func TestNewBackendConformanceRefusesTheUnboundConfiguration(t *testing.T) {
	in := conformanceRecordInput()
	in.ConfigurationDigest = domain.UnboundBackendConfigurationDigest

	if _, err := domain.NewBackendConformance(in); !errors.Is(err, domain.ErrConformanceConfigurationUnbound) {
		t.Fatalf("NewBackendConformance = %v, want %v", err, domain.ErrConformanceConfigurationUnbound)
	}
}

func TestMigratedUnboundConformanceRowStaysReadableButUnbound(t *testing.T) {
	c, err := domain.NewBackendConformance(conformanceRecordInput())
	if err != nil {
		t.Fatalf("NewBackendConformance: %v", err)
	}
	c.ConfigurationDigest = domain.UnboundBackendConfigurationDigest

	if err := c.Validate(); err != nil {
		t.Fatalf("Validate of a migrated unbound row = %v, want nil", err)
	}
	if c.ConfigurationBound() {
		t.Fatal("ConfigurationBound of a migrated unbound row = true, want false")
	}
}

func TestConformanceWithoutAConfigurationDigestIsNotBound(t *testing.T) {
	if (domain.BackendConformance{}).ConfigurationBound() {
		t.Fatal("ConfigurationBound with no digest = true, want false")
	}
}

func TestBackendConformanceRefusesAMultiLineHost(t *testing.T) {
	c, err := domain.NewBackendConformance(conformanceRecordInput())
	if err != nil {
		t.Fatalf("NewBackendConformance: %v", err)
	}
	c.Host = "mac-1\nmac-2"

	if err := c.Validate(); !errors.Is(err, domain.ErrInvalidExecutionHost) {
		t.Fatalf("Validate = %v, want %v", err, domain.ErrInvalidExecutionHost)
	}
}

func TestExcessCapabilitiesSortsAnUnsortedClaim(t *testing.T) {
	claimed := domain.CapabilitySnapshot{domain.CapReadOnlyRemount, domain.CapDetachableWorkspace}

	excess := domain.ExcessCapabilities(claimed, nil)

	want := []domain.RunnerCapability{domain.CapDetachableWorkspace, domain.CapReadOnlyRemount}
	if !slices.Equal(excess, want) {
		t.Fatalf("ExcessCapabilities = %v, want %v", excess, want)
	}
}

func TestCordonedCapabilitiesReturnsASnapshotTheCallerMayKeep(t *testing.T) {
	first := domain.CordonedCapabilities()
	first[0] = domain.CapDetachableWorkspace

	if second := domain.CordonedCapabilities(); second.Has(domain.CapDetachableWorkspace) {
		t.Fatalf("CordonedCapabilities = %v after a caller edited an earlier result", second)
	}
}
