package domain_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func routeFragment(t *testing.T) domain.RouteFragment {
	t.Helper()
	f := domain.RouteFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		ServiceOperator: "openai", Protocol: "chatgpt_backend",
		InferenceAuthorities: []string{"chatgpt.com"},
		BillingMode:          "subscription", FallbackPolicy: "fail_closed",
		TermsBasisDate: "2026-08-22",
	}
	digest, err := f.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	f.Digest = digest
	return f
}

func adapterFragment(t *testing.T) domain.AdapterFragment {
	t.Helper()
	f := domain.AdapterFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		AdapterBuild:    "codex_proto_v1@build-7", HarnessBuild: "codex-cli 0.29.0",
		ClientKind: domain.HarnessClientCodexCLI, Vendor: domain.AgentVendorCodex,
		LaunchCapabilities: domain.NewLaunchCapabilitySet(
			domain.LaunchCapReadTools, domain.LaunchCapMutationTools,
			domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput,
			domain.LaunchCapContextSeverance, domain.LaunchCapRouteStoreContract,
		),
		SendableEfforts: []domain.EffortLevel{domain.EffortMedium, domain.EffortHigh, domain.EffortMax},
	}
	digest, err := f.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	f.Digest = digest
	return f
}

func TestRouteFragmentValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*domain.RouteFragment)
		wantErr error
	}{
		{"valid", func(*domain.RouteFragment) {}, nil},
		{"wrong encoding version", func(f *domain.RouteFragment) { f.EncodingVersion = 2 }, domain.ErrAgentEncodingVersion},
		{"no operator", func(f *domain.RouteFragment) { f.ServiceOperator = "" }, domain.ErrEmptyField},
		{"no protocol", func(f *domain.RouteFragment) { f.Protocol = "" }, domain.ErrEmptyField},
		{"no authorities", func(f *domain.RouteFragment) { f.InferenceAuthorities = nil }, domain.ErrEmptyField},
		{"empty authority", func(f *domain.RouteFragment) { f.InferenceAuthorities = []string{""} }, domain.ErrEmptyField},
		{"no billing mode", func(f *domain.RouteFragment) { f.BillingMode = "" }, domain.ErrEmptyField},
		{"no fallback policy", func(f *domain.RouteFragment) { f.FallbackPolicy = "" }, domain.ErrEmptyField},
		{"undated terms basis", func(f *domain.RouteFragment) { f.TermsBasisDate = "recently" }, domain.ErrMissingTimestamp},
		{"digest is a name", func(f *domain.RouteFragment) { f.Digest = "openai_chatgpt_codex" }, domain.ErrInvalidDigest},
		{
			"digest of different content",
			func(f *domain.RouteFragment) { f.Protocol = "responses_api" },
			domain.ErrAgentDigestMismatch,
		},
		{"terms edit keeps the old digest", func(f *domain.RouteFragment) { f.TermsBasisDate = "2026-09-01" }, domain.ErrAgentDigestMismatch},
		{
			"endpoint edit keeps the old digest",
			func(f *domain.RouteFragment) { f.InferenceAuthorities = []string{"api.openai.com"} },
			domain.ErrAgentDigestMismatch,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := routeFragment(t)
			tc.mutate(&f)
			if err := f.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestAdapterFragmentValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*domain.AdapterFragment)
		wantErr error
	}{
		{"valid", func(*domain.AdapterFragment) {}, nil},
		{"no adapter build", func(f *domain.AdapterFragment) { f.AdapterBuild = "" }, domain.ErrEmptyField},
		{"no harness build", func(f *domain.AdapterFragment) { f.HarnessBuild = "" }, domain.ErrEmptyField},
		{"unknown client kind", func(f *domain.AdapterFragment) { f.ClientKind = "netscape" }, domain.ErrInvalidHarnessClientKind},
		{"unknown vendor", func(f *domain.AdapterFragment) { f.Vendor = "acme" }, domain.ErrInvalidAgentVendor},
		{"unknown capability", func(f *domain.AdapterFragment) {
			f.LaunchCapabilities = domain.LaunchCapabilitySet{"telepathy"}
		}, domain.ErrInvalidLaunchCapability},
		{"non-canonical capability order", func(f *domain.AdapterFragment) {
			f.LaunchCapabilities = domain.LaunchCapabilitySet{
				domain.LaunchCapReadTools, domain.LaunchCapMutationTools,
			}
		}, domain.ErrKeysNotCanonical},
		{"no sendable efforts", func(f *domain.AdapterFragment) { f.SendableEfforts = nil }, domain.ErrEmptyField},
		{"unknown sendable effort", func(f *domain.AdapterFragment) {
			f.SendableEfforts = []domain.EffortLevel{"ultra"}
		}, domain.ErrInvalidEffortLevel},
		{"duplicate sendable effort", func(f *domain.AdapterFragment) {
			f.SendableEfforts = []domain.EffortLevel{domain.EffortMax, domain.EffortMax}
		}, domain.ErrDuplicate},
		{
			"digest of different content",
			func(f *domain.AdapterFragment) { f.HarnessBuild = "codex-cli 0.30.0" },
			domain.ErrAgentDigestMismatch,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := adapterFragment(t)
			tc.mutate(&f)
			if err := f.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestFragmentRoundTrips(t *testing.T) {
	route := routeFragment(t)
	routeBody, err := route.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := domain.DecodeRouteFragment(routeBody); err != nil || decoded.Digest != route.Digest {
		t.Fatalf("route round-trip = %+v, %v", decoded, err)
	}
	adapter := adapterFragment(t)
	adapterBody, err := adapter.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := domain.DecodeAdapterFragment(adapterBody); err != nil || decoded.Digest != adapter.Digest {
		t.Fatalf("adapter round-trip = %+v, %v", decoded, err)
	}
	if _, err := domain.DecodeRouteFragment(append(routeBody, "trailing"...)); err == nil {
		t.Fatal("trailing data decoded")
	}
}

func TestFragmentDecodeRefusals(t *testing.T) {
	route := routeFragment(t)
	body, err := route.Encode()
	if err != nil {
		t.Fatal(err)
	}
	oversized := routeFragment(t)
	oversized.InferenceAuthorities = []string{strings.Repeat("a", 64<<10)}
	if oversized.Digest, err = oversized.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	oversizedBody, err := json.Marshal(oversized)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body []byte
		want error
	}{
		{"oversized", oversizedBody, strictjson.ErrLimitExceeded},
		{"invalid UTF-8", bytes.Replace(body, []byte(`"openai"`), []byte("\"\xff\""), 1), strictjson.ErrInvalidUTF8},
		{"tampered content", bytes.Replace(body, []byte(`"chatgpt_backend"`), []byte(`"responses_api"`), 1), domain.ErrAgentDigestMismatch},
	} {
		if _, err := domain.DecodeRouteFragment(tc.body); !errors.Is(err, tc.want) {
			t.Errorf("%s: DecodeRouteFragment = %v, want %v", tc.name, err, tc.want)
		}
	}
	unknownField := append(bytes.TrimSuffix(body, []byte("}")), []byte(`,"trusted":true}`)...)
	if _, err := domain.DecodeRouteFragment(unknownField); err == nil {
		t.Error("unknown field decoded")
	}
	route.Protocol = ""
	if _, err := route.Encode(); !errors.Is(err, domain.ErrEmptyField) {
		t.Errorf("Encode of an invalid fragment = %v, want %v", err, domain.ErrEmptyField)
	}
}

func TestAdapterFragmentDigestCanonicalizesCapabilities(t *testing.T) {
	canonical := adapterFragment(t)
	scrambled := canonical
	scrambled.LaunchCapabilities = slices.Clone(canonical.LaunchCapabilities)
	slices.Reverse(scrambled.LaunchCapabilities)
	scrambled.LaunchCapabilities = append(scrambled.LaunchCapabilities, domain.LaunchCapReadTools)
	got, err := scrambled.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	if got != canonical.Digest {
		t.Fatalf("scrambled capability digest = %q, canonical %q", got, canonical.Digest)
	}
}

func TestLaunchCapabilitySetBoundaries(t *testing.T) {
	duplicate := domain.LaunchCapabilitySet{domain.LaunchCapReadTools, domain.LaunchCapReadTools}
	if err := duplicate.Validate(); !errors.Is(err, domain.ErrKeysNotCanonical) {
		t.Errorf("duplicate member Validate = %v, want %v", err, domain.ErrKeysNotCanonical)
	}
	input := []domain.LaunchCapability{domain.LaunchCapReadTools, domain.LaunchCapExactResume}
	set := domain.NewLaunchCapabilitySet(input...)
	input[0] = domain.LaunchCapMutationTools
	want := domain.LaunchCapabilitySet{domain.LaunchCapExactResume, domain.LaunchCapReadTools}
	if !slices.Equal(set, want) {
		t.Errorf("set after the caller reused its array = %v, want %v", set, want)
	}
	if err := domain.NewLaunchCapabilitySet("telepathy").Validate(); !errors.Is(err, domain.ErrInvalidLaunchCapability) {
		t.Errorf("unknown member Validate = %v, want %v", err, domain.ErrInvalidLaunchCapability)
	}
	declared := domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools)
	missing := domain.MissingLaunchCapabilities(declared, []domain.LaunchCapability{
		domain.LaunchCapStructuredOutput, domain.LaunchCapMutationTools,
		domain.LaunchCapReadTools, domain.LaunchCapMutationTools,
	})
	wantMissing := []domain.LaunchCapability{domain.LaunchCapMutationTools, domain.LaunchCapStructuredOutput}
	if !slices.Equal(missing, wantMissing) {
		t.Errorf("MissingLaunchCapabilities = %v, want %v", missing, wantMissing)
	}
	if covered := domain.MissingLaunchCapabilities(declared, []domain.LaunchCapability{domain.LaunchCapReadTools}); covered != nil {
		t.Errorf("covered MissingLaunchCapabilities = %#v, want nil", covered)
	}
}

func TestLaunchCapabilitySet(t *testing.T) {
	set := domain.NewLaunchCapabilitySet(
		domain.LaunchCapReadTools, domain.LaunchCapReadTools, domain.LaunchCapExactResume,
	)
	want := domain.LaunchCapabilitySet{domain.LaunchCapExactResume, domain.LaunchCapReadTools}
	if !slices.Equal(set, want) {
		t.Fatalf("NewLaunchCapabilitySet = %v, want %v", set, want)
	}
	if !set.Has(domain.LaunchCapReadTools) || set.Has(domain.LaunchCapMutationTools) {
		t.Fatal("Has misreports membership")
	}
	if domain.NewLaunchCapabilitySet() != nil {
		t.Fatal("empty set is not nil")
	}
	missing := domain.MissingLaunchCapabilities(set, []domain.LaunchCapability{
		domain.LaunchCapReadTools, domain.LaunchCapMutationTools, domain.LaunchCapStructuredOutput,
	})
	wantMissing := []domain.LaunchCapability{domain.LaunchCapMutationTools, domain.LaunchCapStructuredOutput}
	if !slices.Equal(missing, wantMissing) {
		t.Fatalf("MissingLaunchCapabilities = %v, want %v", missing, wantMissing)
	}
	for _, capability := range domain.AllLaunchCapabilities {
		if err := domain.NewLaunchCapabilitySet(capability).Validate(); err != nil {
			t.Fatalf("capability %q: %v", capability, err)
		}
	}
	for _, effort := range domain.AllEffortLevels {
		f := adapterFragment(t)
		f.SendableEfforts = []domain.EffortLevel{effort}
		digest, err := f.ComputeDigest()
		if err != nil {
			t.Fatal(err)
		}
		f.Digest = digest
		if err := f.Validate(); err != nil {
			t.Fatalf("effort %q: %v", effort, err)
		}
	}
}
