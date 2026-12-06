package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	AgentFragmentEncodingVersion = 1
	MaxAgentFragmentBytes        = 64 << 10
)

type RouteFragment struct {
	EncodingVersion      int      `json:"encoding_version"`
	ServiceOperator      string   `json:"service_operator"`
	Protocol             string   `json:"protocol"`
	InferenceAuthorities []string `json:"inference_authorities"`
	BillingMode          string   `json:"billing_mode"`
	FallbackPolicy       string   `json:"fallback_policy"`
	TermsBasisDate       string   `json:"terms_basis_date"`
	Digest               Digest   `json:"digest"`
}

type canonicalRouteFragment struct {
	EncodingVersion      int      `json:"encoding_version"`
	ServiceOperator      string   `json:"service_operator"`
	Protocol             string   `json:"protocol"`
	InferenceAuthorities []string `json:"inference_authorities"`
	BillingMode          string   `json:"billing_mode"`
	FallbackPolicy       string   `json:"fallback_policy"`
	TermsBasisDate       string   `json:"terms_basis_date"`
}

func (f RouteFragment) canonical() canonicalRouteFragment {
	return canonicalRouteFragment{
		EncodingVersion: f.EncodingVersion, ServiceOperator: f.ServiceOperator,
		Protocol: f.Protocol, InferenceAuthorities: f.InferenceAuthorities,
		BillingMode: f.BillingMode, FallbackPolicy: f.FallbackPolicy,
		TermsBasisDate: f.TermsBasisDate,
	}
}

func (f RouteFragment) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(f.canonical())
	if err != nil {
		return "", fmt.Errorf("route fragment canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (f RouteFragment) Validate() error {
	if f.EncodingVersion != AgentFragmentEncodingVersion {
		return fmt.Errorf("route fragment encoding_version %d: %w", f.EncodingVersion, ErrAgentEncodingVersion)
	}
	if f.ServiceOperator == "" {
		return fmt.Errorf("route fragment service_operator: %w", ErrEmptyField)
	}
	if f.Protocol == "" {
		return fmt.Errorf("route fragment protocol: %w", ErrEmptyField)
	}
	if len(f.InferenceAuthorities) == 0 {
		return fmt.Errorf("route fragment inference_authorities: %w", ErrEmptyField)
	}
	for _, authority := range f.InferenceAuthorities {
		if authority == "" {
			return fmt.Errorf("route fragment inference authority: %w", ErrEmptyField)
		}
	}
	if f.BillingMode == "" {
		return fmt.Errorf("route fragment billing_mode: %w", ErrEmptyField)
	}
	if f.FallbackPolicy == "" {
		return fmt.Errorf("route fragment fallback_policy: %w", ErrEmptyField)
	}
	if _, err := time.Parse(time.DateOnly, f.TermsBasisDate); err != nil {
		return fmt.Errorf("route fragment terms_basis_date %q: %w", f.TermsBasisDate, ErrMissingTimestamp)
	}
	return f.validateDigest()
}

func (f RouteFragment) validateDigest() error {
	if !contentaddr.Valid(string(f.Digest)) {
		return fmt.Errorf("route fragment digest %q: %w", f.Digest, ErrInvalidDigest)
	}
	computed, err := f.ComputeDigest()
	if err != nil {
		return err
	}
	if f.Digest != computed {
		return fmt.Errorf("route fragment digest %q, content resolves to %q: %w",
			f.Digest, computed, ErrAgentDigestMismatch)
	}
	return nil
}

type AdapterFragment struct {
	EncodingVersion    int                 `json:"encoding_version"`
	AdapterBuild       string              `json:"adapter_build"`
	HarnessBuild       string              `json:"harness_build"`
	ClientKind         HarnessClientKind   `json:"client_kind"`
	Vendor             AgentVendor         `json:"vendor"`
	LaunchCapabilities LaunchCapabilitySet `json:"launch_capabilities"`
	SendableEfforts    []EffortLevel       `json:"sendable_efforts"`
	Digest             Digest              `json:"digest"`
}

type canonicalAdapterFragment struct {
	EncodingVersion    int                 `json:"encoding_version"`
	AdapterBuild       string              `json:"adapter_build"`
	HarnessBuild       string              `json:"harness_build"`
	ClientKind         HarnessClientKind   `json:"client_kind"`
	Vendor             AgentVendor         `json:"vendor"`
	LaunchCapabilities LaunchCapabilitySet `json:"launch_capabilities"`
	SendableEfforts    []EffortLevel       `json:"sendable_efforts"`
}

func (f AdapterFragment) canonical() canonicalAdapterFragment {
	return canonicalAdapterFragment{
		EncodingVersion: f.EncodingVersion, AdapterBuild: f.AdapterBuild,
		HarnessBuild: f.HarnessBuild, ClientKind: f.ClientKind, Vendor: f.Vendor,
		LaunchCapabilities: NewLaunchCapabilitySet(f.LaunchCapabilities...),
		SendableEfforts:    f.SendableEfforts,
	}
}

func (f AdapterFragment) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(f.canonical())
	if err != nil {
		return "", fmt.Errorf("adapter fragment canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (f AdapterFragment) Validate() error {
	if f.EncodingVersion != AgentFragmentEncodingVersion {
		return fmt.Errorf("adapter fragment encoding_version %d: %w", f.EncodingVersion, ErrAgentEncodingVersion)
	}
	if f.AdapterBuild == "" {
		return fmt.Errorf("adapter fragment adapter_build: %w", ErrEmptyField)
	}
	if f.HarnessBuild == "" {
		return fmt.Errorf("adapter fragment harness_build: %w", ErrEmptyField)
	}
	if !f.ClientKind.valid() {
		return fmt.Errorf("adapter fragment client_kind %q: %w", f.ClientKind, ErrInvalidHarnessClientKind)
	}
	if !f.Vendor.valid() {
		return fmt.Errorf("adapter fragment vendor %q: %w", f.Vendor, ErrInvalidAgentVendor)
	}
	if err := f.LaunchCapabilities.Validate(); err != nil {
		return fmt.Errorf("adapter fragment: %w", err)
	}
	if len(f.SendableEfforts) == 0 {
		return fmt.Errorf("adapter fragment sendable_efforts: %w", ErrEmptyField)
	}
	if err := validateEffortList("adapter fragment sendable_efforts", f.SendableEfforts); err != nil {
		return err
	}
	return f.validateDigest()
}

func (f AdapterFragment) validateDigest() error {
	if !contentaddr.Valid(string(f.Digest)) {
		return fmt.Errorf("adapter fragment digest %q: %w", f.Digest, ErrInvalidDigest)
	}
	computed, err := f.ComputeDigest()
	if err != nil {
		return err
	}
	if f.Digest != computed {
		return fmt.Errorf("adapter fragment digest %q, content resolves to %q: %w",
			f.Digest, computed, ErrAgentDigestMismatch)
	}
	return nil
}

func validateEffortList(field string, efforts []EffortLevel) error {
	seen := map[EffortLevel]struct{}{}
	for _, effort := range efforts {
		if !effort.valid() {
			return fmt.Errorf("%s %q: %w", field, effort, ErrInvalidEffortLevel)
		}
		if _, dup := seen[effort]; dup {
			return fmt.Errorf("%s %q: %w", field, effort, ErrDuplicate)
		}
		seen[effort] = struct{}{}
	}
	return nil
}

func (f RouteFragment) Encode() ([]byte, error)   { return encodeFragment(f) }
func (f AdapterFragment) Encode() ([]byte, error) { return encodeFragment(f) }

type fragmentValidator interface{ Validate() error }

func encodeFragment[T fragmentValidator](f T) ([]byte, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(f)
	if err != nil {
		return nil, fmt.Errorf("fragment encode: %w", err)
	}
	return body, nil
}

func decodeFragment[T fragmentValidator](body []byte, name string) (T, error) {
	var f T
	if err := strictjson.Decode(body, &f, strictjson.RejectInvalidUTF8, MaxAgentFragmentBytes); err != nil {
		return f, fmt.Errorf("%s decode: %w", name, err)
	}
	if err := f.Validate(); err != nil {
		return f, err
	}
	return f, nil
}

func DecodeRouteFragment(body []byte) (RouteFragment, error) {
	return decodeFragment[RouteFragment](body, "route fragment")
}

func DecodeAdapterFragment(body []byte) (AdapterFragment, error) {
	return decodeFragment[AdapterFragment](body, "adapter fragment")
}

type LaunchCapability string

const (
	LaunchCapReadTools                 LaunchCapability = "read_tools"
	LaunchCapMutationTools             LaunchCapability = "mutation_tools"
	LaunchCapExactResume               LaunchCapability = "exact_resume"
	LaunchCapInstructionDelivery       LaunchCapability = "instruction_delivery"
	LaunchCapStructuredOutput          LaunchCapability = "structured_output"
	LaunchCapContextSeverance          LaunchCapability = "context_severance"
	LaunchCapAuxiliaryInferenceControl LaunchCapability = "auxiliary_inference_control"
	LaunchCapRouteStoreContract        LaunchCapability = "route_store_contract"
)

var AllLaunchCapabilities = []LaunchCapability{
	LaunchCapReadTools,
	LaunchCapMutationTools,
	LaunchCapExactResume,
	LaunchCapInstructionDelivery,
	LaunchCapStructuredOutput,
	LaunchCapContextSeverance,
	LaunchCapAuxiliaryInferenceControl,
	LaunchCapRouteStoreContract,
}

func (c LaunchCapability) valid() bool {
	switch c {
	case LaunchCapReadTools, LaunchCapMutationTools, LaunchCapExactResume,
		LaunchCapInstructionDelivery, LaunchCapStructuredOutput,
		LaunchCapContextSeverance, LaunchCapAuxiliaryInferenceControl,
		LaunchCapRouteStoreContract:
		return true
	default:
		return false
	}
}

type LaunchCapabilitySet []LaunchCapability

func NewLaunchCapabilitySet(caps ...LaunchCapability) LaunchCapabilitySet {
	if len(caps) == 0 {
		return nil
	}
	out := slices.Clone(caps)
	slices.Sort(out)
	return slices.Compact(out)
}

func (s LaunchCapabilitySet) Validate() error {
	for i, c := range s {
		if !c.valid() {
			return fmt.Errorf("launch capability %q: %w", c, ErrInvalidLaunchCapability)
		}
		if i > 0 && s[i-1] >= c {
			return fmt.Errorf("launch capability set at %q: %w", c, ErrKeysNotCanonical)
		}
	}
	return nil
}

func (s LaunchCapabilitySet) Has(c LaunchCapability) bool {
	_, found := slices.BinarySearch(s, c)
	return found
}

func MissingLaunchCapabilities(declared LaunchCapabilitySet, required []LaunchCapability) []LaunchCapability {
	var missing []LaunchCapability
	for _, c := range required {
		if !declared.Has(c) {
			missing = append(missing, c)
		}
	}
	return NewLaunchCapabilitySet(missing...)
}

type EffortLevel string

const (
	EffortHarnessDefault EffortLevel = "harness_default"
	EffortLow            EffortLevel = "low"
	EffortMedium         EffortLevel = "medium"
	EffortHigh           EffortLevel = "high"
	EffortMax            EffortLevel = "max"
)

var AllEffortLevels = []EffortLevel{
	EffortHarnessDefault, EffortLow, EffortMedium, EffortHigh, EffortMax,
}

func (e EffortLevel) valid() bool {
	switch e {
	case EffortHarnessDefault, EffortLow, EffortMedium, EffortHigh, EffortMax:
		return true
	default:
		return false
	}
}
