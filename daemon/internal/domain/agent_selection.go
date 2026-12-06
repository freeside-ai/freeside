package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const AgentSelectionEncodingVersion = 1

const maxLaunchOptionBytes = 256

type AgentSelection struct {
	EncodingVersion int                `json:"encoding_version"`
	EnrollmentID    ClientEnrollmentID `json:"enrollment_id"`
	ModelID         string             `json:"model_id"`
	Effort          string             `json:"effort"`
	AdapterDigest   Digest             `json:"adapter_digest"`
	Digest          Digest             `json:"digest"`
}

type canonicalAgentSelection struct {
	EncodingVersion int                `json:"encoding_version"`
	EnrollmentID    ClientEnrollmentID `json:"enrollment_id"`
	ModelID         string             `json:"model_id"`
	Effort          string             `json:"effort"`
	AdapterDigest   Digest             `json:"adapter_digest"`
}

func (s AgentSelection) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(canonicalAgentSelection{
		EncodingVersion: s.EncodingVersion, EnrollmentID: s.EnrollmentID,
		ModelID: s.ModelID, Effort: s.Effort, AdapterDigest: s.AdapterDigest,
	})
	if err != nil {
		return "", fmt.Errorf("agent selection canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (s AgentSelection) Validate() error {
	if s.EncodingVersion != AgentSelectionEncodingVersion {
		return fmt.Errorf("agent selection encoding_version %d: %w", s.EncodingVersion, ErrAgentEncodingVersion)
	}
	if s.EnrollmentID == "" {
		return fmt.Errorf("agent selection enrollment_id: %w", ErrEmptyID)
	}
	if s.ModelID == "" {
		return fmt.Errorf("agent selection model_id: %w", ErrEmptyField)
	}
	if s.Effort == "" {
		return fmt.Errorf("agent selection effort: %w", ErrEmptyField)
	}
	if !contentaddr.Valid(string(s.AdapterDigest)) {
		return fmt.Errorf("agent selection adapter_digest %q: %w", s.AdapterDigest, ErrInvalidDigest)
	}
	if !contentaddr.Valid(string(s.Digest)) {
		return fmt.Errorf("agent selection digest %q: %w", s.Digest, ErrInvalidDigest)
	}
	computed, err := s.ComputeDigest()
	if err != nil {
		return err
	}
	if s.Digest != computed {
		return fmt.Errorf("agent selection digest %q, content resolves to %q: %w",
			s.Digest, computed, ErrAgentDigestMismatch)
	}
	return nil
}

func (s AgentSelection) LaunchValues(client HarnessClientKind) (model, nativeEffort string) {
	model = s.ModelID
	if client == HarnessClientClaudeCode {
		model = ClaudeCodeLaunchModel(s.ModelID)
	}
	if s.Effort != string(EffortHarnessDefault) {
		nativeEffort = s.Effort
	}
	return model, nativeEffort
}

func sealAgentSelection(s AgentSelection) (AgentSelection, error) {
	digest, err := s.ComputeDigest()
	if err != nil {
		return AgentSelection{}, err
	}
	s.Digest = digest
	if err := s.Validate(); err != nil {
		return AgentSelection{}, err
	}
	return s, nil
}

type AgentSelectionNames struct {
	Enrollment string
	Model      string
	Effort     string
}

func (n AgentSelectionNames) Validate() error {
	for field, value := range map[string]string{
		"enrollment": n.Enrollment, "model": n.Model, "effort": n.Effort,
	} {
		if value == "" {
			return fmt.Errorf("agent selection %s: %w", field, ErrEmptyField)
		}
	}
	return nil
}

func ValidLaunchOptionValue(value string) bool {
	return len(value) <= maxLaunchOptionBytes && !strings.HasPrefix(value, "-") && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) })
}

type AgentSelectionInput struct {
	Names      AgentSelectionNames
	Identity   AuthIdentity
	Enrollment ClientEnrollment
	Adapter    AdapterFragment
	Catalog    *DiscoveredModelCatalog
	Models     *RouteModelList
}

type ModelListMode string

const (
	ModelListAllow ModelListMode = "allow"
	ModelListDeny  ModelListMode = "deny"
)

var AllModelListModes = []ModelListMode{ModelListAllow, ModelListDeny}

func (m ModelListMode) valid() bool {
	switch m {
	case ModelListAllow, ModelListDeny:
		return true
	default:
		return false
	}
}

type RouteModelList struct {
	Mode   ModelListMode
	Models []string
}

func (l RouteModelList) Validate() error {
	if !l.Mode.valid() {
		return fmt.Errorf("route model list mode %q: %w", l.Mode, ErrInvalidRouteModelList)
	}
	if len(l.Models) == 0 {
		return fmt.Errorf("route model list models: %w", ErrInvalidRouteModelList)
	}
	seen := make(map[string]struct{}, len(l.Models))
	for _, model := range l.Models {
		if model == "" || !ValidLaunchOptionValue(model) {
			return fmt.Errorf("route model list model %q: %w", model, ErrInvalidRouteModelList)
		}
		if _, dup := seen[model]; dup {
			return fmt.Errorf("route model list model %q repeated: %w", model, ErrInvalidRouteModelList)
		}
		seen[model] = struct{}{}
	}
	return nil
}

func (l RouteModelList) Admits(model string) bool {
	listed := slices.Contains(l.Models, model)
	switch l.Mode {
	case ModelListAllow:
		return listed
	case ModelListDeny:
		return !listed
	}
	return false
}

func ResolveAgentSelection(in AgentSelectionInput) (AgentSelection, error) {
	if err := in.Names.Validate(); err != nil {
		return AgentSelection{}, err
	}
	fail := func(format string, args ...any) (AgentSelection, error) {
		return AgentSelection{}, fmt.Errorf("agent selection %s/%s/%s: %s: %w",
			in.Names.Enrollment, in.Names.Model, in.Names.Effort, fmt.Sprintf(format, args...), ErrAgentJoinInvalid)
	}
	if err := in.Identity.Validate(); err != nil {
		return AgentSelection{}, fmt.Errorf("agent selection identity: %w", err)
	}
	if err := in.Enrollment.Validate(); err != nil {
		return AgentSelection{}, fmt.Errorf("agent selection enrollment: %w", err)
	}
	if err := ValidateEnrollmentIdentityBinding(in.Identity, in.Enrollment); err != nil {
		return AgentSelection{}, fmt.Errorf("agent selection: %w", err)
	}
	if err := in.Adapter.Validate(); err != nil {
		return AgentSelection{}, fmt.Errorf("agent selection adapter: %w", err)
	}
	if !in.Identity.Enabled {
		return fail("identity %s is disabled", in.Identity.ID)
	}
	if string(in.Enrollment.ID) != in.Names.Enrollment {
		return fail("was given enrollment %s", in.Enrollment.ID)
	}
	client := in.Enrollment.HarnessClient
	if client != in.Adapter.ClientKind {
		return fail("enrollment binds client %q, adapter drives %q", client, in.Adapter.ClientKind)
	}
	if !ValidLaunchOptionValue(in.Names.Model) {
		return fail("the model is not a value a launch can pass as one option")
	}
	if !ValidLaunchOptionValue(in.Names.Effort) {
		return fail("the effort is not a value a launch can pass as one option")
	}
	if in.Models != nil {
		if err := in.Models.Validate(); err != nil {
			return AgentSelection{}, fmt.Errorf("agent selection model list: %w", err)
		}
		if !in.Models.Admits(in.Names.Model) {
			return fail("route %s's model list (models/%s) does not admit the model",
				in.Enrollment.Route, in.Enrollment.Route)
		}
	}
	if in.Catalog != nil {
		if err := in.Catalog.Validate(); err != nil {
			return AgentSelection{}, fmt.Errorf("agent selection catalog: %w", err)
		}
		if in.Catalog.EnrollmentID != in.Enrollment.ID {
			return fail("the catalog is enrollment %s's", in.Catalog.EnrollmentID)
		}
	}
	if served := SelectionServed(client, in.Catalog, in.Names.Model, in.Names.Effort); served != nil {
		var refusal error
		switch {
		case errors.Is(served, errNativeDefaultReserved):
			_, refusal = fail("the native-default model id is reserved for claude_code, the enrollment binds %q", client)
		case in.Names.Model == ClaudeCodeNativeDefaultRouteModelID:
			_, refusal = fail("the effort has no claude_code native value")
		case errors.Is(served, errAntigravityUndiscoveredNotGoogle):
			_, refusal = fail("enrollment %s records no catalog, and until one is recorded a %s selection names a Google model",
				in.Enrollment.ID, client)
		case in.Catalog == nil && client == HarnessClientAntigravityCLI:
			_, refusal = fail("enrollment %s records no catalog, and the effort is not the one the model id carries",
				in.Enrollment.ID)
		case in.Catalog == nil:
			_, refusal = fail("enrollment %s records no catalog, and the effort has no %s native value",
				in.Enrollment.ID, client)
		case errors.Is(served, ErrDiscoveredModelUnserved):
			_, refusal = fail("the model is not in enrollment %s's discovered catalog", in.Enrollment.ID)
		default:
			_, refusal = fail("the effort is not one the model reports in enrollment %s's discovered catalog",
				in.Enrollment.ID)
		}
		return AgentSelection{}, servedRefusal{refusal: refusal, served: served}
	}
	return sealAgentSelection(AgentSelection{
		EncodingVersion: AgentSelectionEncodingVersion, EnrollmentID: in.Enrollment.ID,
		ModelID: in.Names.Model, Effort: in.Names.Effort, AdapterDigest: in.Adapter.Digest,
	})
}

type servedRefusal struct {
	refusal, served error
}

func (e servedRefusal) Error() string { return e.refusal.Error() }

func (e servedRefusal) Unwrap() []error { return []error{e.refusal, e.served} }

var errNativeDefaultReserved = fmt.Errorf("the native-default model id is reserved for claude_code: %w",
	ErrDiscoveredModelUnserved)

var errAntigravityUndiscoveredNotGoogle = fmt.Errorf(
	"an antigravity_cli selection with no discovered catalog names only a Google model: %w", ErrDiscoveredModelUnserved)

func antigravityCatalogListingOnly(model string) DiscoveredModelCatalog {
	efforts := []string{}
	if effort, ok := AntigravityModelEffort(model); ok {
		efforts = []string{effort}
	}
	return DiscoveredModelCatalog{Models: []DiscoveredModel{{ID: model, EffortLevels: efforts}}}
}

func SelectionServed(client HarnessClientKind, catalog *DiscoveredModelCatalog, model, effort string) error {
	switch {
	case model == ClaudeCodeNativeDefaultRouteModelID:
		if client != HarnessClientClaudeCode {
			return errNativeDefaultReserved
		}
		if !slices.Contains(nativeEfforts(client), effort) {
			return ErrDiscoveredEffortUnserved
		}
	case catalog == nil && client == HarnessClientAntigravityCLI:
		if LineageGroupOf(client, model) != LineageGroupGoogle {
			return errAntigravityUndiscoveredNotGoogle
		}
		return antigravityCatalogListingOnly(model).Serves(model, effort)
	case catalog == nil:
		if !slices.Contains(nativeEfforts(client), effort) {
			return ErrDiscoveredEffortUnserved
		}
	default:
		return catalog.Serves(model, effort)
	}
	return nil
}

func catalogEntries(catalog DiscoveredModelCatalog, model string) []DiscoveredModel {
	if index := slices.IndexFunc(catalog.Models, func(m DiscoveredModel) bool { return m.ID == model }); index >= 0 {
		return catalog.Models[index : index+1]
	}
	var resolved []DiscoveredModel
	for _, m := range catalog.Models {
		if m.ResolvedModel != nil && *m.ResolvedModel == model {
			resolved = append(resolved, m)
		}
	}
	return resolved
}

func nativeEfforts(client HarnessClientKind) []string {
	var efforts []string
	for _, level := range AllEffortLevels {
		if translation, err := TranslateEffort(client, level); err == nil {
			efforts = append(efforts, translation.Effective())
		}
	}
	return efforts
}

func SelectAdapterForLaunch(
	adapters []AdapterFragment, client HarnessClientKind, launch LaunchSpec, effort string,
	waived ...LaunchCapability,
) (AdapterFragment, error) {
	if err := launch.Validate(); err != nil {
		return AdapterFragment{}, err
	}
	var required []LaunchCapability
	for _, capability := range launch.RequiredCapabilities() {
		if !slices.Contains(waived, capability) {
			required = append(required, capability)
		}
	}
	var covering []AdapterFragment
	for _, adapter := range adapters {
		if err := adapter.Validate(); err != nil {
			return AdapterFragment{}, err
		}
		if adapter.ClientKind == client && sendsEffort(adapter, effort) &&
			len(MissingLaunchCapabilities(adapter.LaunchCapabilities, required)) == 0 {
			covering = append(covering, adapter)
		}
	}
	switch len(covering) {
	case 0:
		return AdapterFragment{}, fmt.Errorf("client %s, stage %s, effort %s: %w",
			client, launch.Stage, effort, ErrNoAdapterForLaunch)
	case 1:
		return covering[0], nil
	}
	return AdapterFragment{}, fmt.Errorf("client %s, stage %s, effort %s: %d adapters: %w",
		client, launch.Stage, effort, len(covering), ErrAmbiguousAdapterForLaunch)
}

func SelectAdapterForCall(
	adapters []AdapterFragment, client HarnessClientKind, effort string,
) (AdapterFragment, error) {
	var covering []AdapterFragment
	for _, adapter := range adapters {
		if err := adapter.Validate(); err != nil {
			return AdapterFragment{}, err
		}
		caps := adapter.LaunchCapabilities
		if adapter.ClientKind == client && sendsEffort(adapter, effort) &&
			!caps.Has(LaunchCapReadTools) && !caps.Has(LaunchCapMutationTools) {
			covering = append(covering, adapter)
		}
	}
	switch len(covering) {
	case 0:
		return AdapterFragment{}, fmt.Errorf("client %s call, effort %s: %w", client, effort, ErrNoAdapterForLaunch)
	case 1:
		return covering[0], nil
	}
	return AdapterFragment{}, fmt.Errorf("client %s call, effort %s: %d adapters: %w",
		client, effort, len(covering), ErrAmbiguousAdapterForLaunch)
}

func sendsEffort(adapter AdapterFragment, effort string) bool {
	return slices.ContainsFunc(adapter.SendableEfforts, func(level EffortLevel) bool {
		translation, err := TranslateEffort(adapter.ClientKind, level)
		return err == nil && translation.Effective() == effort
	})
}

const (
	LineageGroupAnthropic = "anthropic"
	LineageGroupOpenAI    = "openai"
	LineageGroupGoogle    = "google"
)

func LineageGroupOf(client HarnessClientKind, model string) string {
	switch client {
	case HarnessClientClaudeCode:
		if strings.HasPrefix(model, "claude-") {
			return LineageGroupAnthropic
		}
	case HarnessClientCodexCLI:
		if strings.HasPrefix(model, "gpt-") || strings.HasPrefix(model, "codex-") {
			return LineageGroupOpenAI
		}
	case HarnessClientAntigravityCLI:
		if strings.HasPrefix(model, "gemini-") {
			return LineageGroupGoogle
		}
	}
	return ""
}

func SelectionTreatmentDigest(
	route RouteFragment, adapter AdapterFragment, launchDigest Digest, selection AgentSelection,
) (Digest, error) {
	_, nativeEffort := selection.LaunchValues(adapter.ClientKind)
	effective := nativeEffort
	if effective == "" {
		effective = string(EffortHarnessDefault)
	}
	return ComputeTreatmentDigest(route, adapter.Digest, launchDigest, selection.ModelID, selection.Effort, effective)
}
