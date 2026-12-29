package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type AuthorityMode string

const (
	AuthorityAnnotate AuthorityMode = "annotate"
	AuthorityPropose  AuthorityMode = "propose"
	AuthorityExplain  AuthorityMode = "explain"
	AuthorityChoose   AuthorityMode = "choose"
)

var AllAuthorityModes = []AuthorityMode{AuthorityAnnotate, AuthorityPropose, AuthorityExplain, AuthorityChoose}

func (m AuthorityMode) valid() bool {
	switch m {
	case AuthorityAnnotate, AuthorityPropose, AuthorityExplain, AuthorityChoose:
		return true
	default:
		return false
	}
}

type Sensitivity string

const (
	SensitivityPublic      Sensitivity = "public"
	SensitivityRepository  Sensitivity = "repository"
	SensitivityOperational Sensitivity = "operational"
)

var AllSensitivities = []Sensitivity{SensitivityPublic, SensitivityRepository, SensitivityOperational}

func (s Sensitivity) valid() bool {
	switch s {
	case SensitivityPublic, SensitivityRepository, SensitivityOperational:
		return true
	default:
		return false
	}
}

type Secret string

func (s Secret) Reveal() string { return string(s) }
func (Secret) String() string   { return "[REDACTED]" }
func (Secret) GoString() string { return "[REDACTED]" }
func (Secret) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "[REDACTED]")
}
func (Secret) MarshalText() ([]byte, error) { return []byte("[REDACTED]"), nil }

type Limits struct {
	Calls          int64         `json:"calls"`
	ComputeUnits   int64         `json:"compute_units"`
	AttentionItems int64         `json:"attention_items"`
	Starvation     time.Duration `json:"starvation"`
}

type Budget struct {
	Window               time.Duration
	Site                 Limits
	Project              Limits
	Global               Limits
	MaxCallsPerRoot      int64
	MaxStarvationPerRoot time.Duration
}

type FieldPolicy struct {
	Name        string
	Sensitivity Sensitivity
}

type AnnotationOutput struct {
	Materiality string
	Confidence  string
}

type SeverityMapping struct {
	Source     string
	Native     string
	Normalized string
}

type SeverityCeiling struct {
	NormalizedSeverity string
	MinimumHandling    string
}

type SecondAdjudicationRule struct {
	NormalizedSeverity string
	ConfidenceBelow    string
	Fallback           string
}

type AnnotationContract struct {
	Materiality                []string
	Confidence                 []string
	ReducesWork                []AnnotationOutput
	SeverityMappings           []SeverityMapping
	UnknownSeverityFallback    string
	NormalizedSeverityCeilings []SeverityCeiling
	SecondAdjudicationRules    []SecondAdjudicationRule
}

type AdjudicationContract struct {
	GoalRelationships          []string
	ProposedCompatibilities    []string
	Routes                     []string
	Rows                       []AdjudicationRow
	Confidence                 []string
	ReducesWork                []string
	SeverityMappings           []SeverityMapping
	UnknownSeverityFallback    string
	NormalizedSeverityCeilings []SeverityCeiling
	SecondAdjudicationRules    []SecondAdjudicationRule
}

type AdjudicationRow struct {
	GoalRelationship        string
	ProposedCompatibility   *string
	Route                   string
	UsesEngineCompatibility bool
}

type DriftAuditContract struct {
	Verdicts                   []string
	Confidence                 []string
	ReducesWork                []string
	SeverityMappings           []SeverityMapping
	UnknownSeverityFallback    string
	NormalizedSeverityCeilings []SeverityCeiling
	SecondAdjudicationRules    []SecondAdjudicationRule
}

type Site struct {
	ID              string
	Authority       AuthorityMode
	Instruction     string
	OutputContract  string
	Fields          []FieldPolicy
	FailSafe        string
	Retention       time.Duration
	Timeout         time.Duration
	MaxInputBytes   int
	MaxOutputBytes  int
	MaxComputeUnits int64
	Budget          Budget
	AuditEvery      int64
	Annotation      *AnnotationContract
	Adjudication    *AdjudicationContract
	DriftAudit      *DriftAuditContract
	ValidateOutput  func([]byte) error
}

func MaxSiteOutputBytes(sites []Site) int {
	largest := 0
	for _, site := range sites {
		largest = max(largest, site.MaxOutputBytes)
	}
	return largest
}

const siteContractEncodingVersion = 1

func (s Site) ContractDigest() domain.Digest {
	body, _ := json.Marshal(struct {
		EncodingVersion int    `json:"encoding_version"`
		SiteID          string `json:"site_id"`
		Instruction     string `json:"instruction"`
		OutputContract  string `json:"output_contract"`
	}{siteContractEncodingVersion, s.ID, s.Instruction, s.OutputContract})
	return domain.Digest(contentaddr.Sum(body))
}

func (s Site) validate() error {
	if s.ID == "" || s.OutputContract == "" || !s.Authority.valid() || s.FailSafe == "" || s.Retention <= 0 || s.Timeout <= 0 ||
		s.MaxInputBytes < 1 || s.MaxOutputBytes < 1 || s.Budget.Window <= 0 ||
		s.MaxComputeUnits < 1 || s.Budget.MaxCallsPerRoot < 1 || s.Budget.MaxStarvationPerRoot <= 0 ||
		s.AuditEvery < 1 || s.ValidateOutput == nil || len(s.Fields) == 0 {
		return errors.New("invalid inference site")
	}
	names := make(map[string]bool, len(s.Fields))
	for _, field := range s.Fields {
		if field.Name == "" || !field.Sensitivity.valid() || names[field.Name] {
			return errors.New("invalid inference field policy")
		}
		names[field.Name] = true
	}
	for _, limits := range []Limits{s.Budget.Site, s.Budget.Project, s.Budget.Global} {
		if limits.Calls < 1 || limits.ComputeUnits < 1 || limits.AttentionItems < 0 || limits.Starvation <= 0 {
			return errors.New("invalid inference budget limits")
		}
	}
	if s.Authority == AuthorityAnnotate {
		contracts := 0
		if s.Annotation != nil {
			contracts++
			if err := s.Annotation.validate(); err != nil {
				return err
			}
		}
		if s.Adjudication != nil {
			contracts++
			if err := s.Adjudication.validate(); err != nil {
				return err
			}
		}
		if s.DriftAudit != nil {
			contracts++
			if err := s.DriftAudit.validate(); err != nil {
				return err
			}
		}
		if contracts != 1 {
			return errors.New("annotation site must carry exactly one authority contract")
		}
	} else if s.Annotation != nil || s.Adjudication != nil || s.DriftAudit != nil {
		return errors.New("non-annotation site carries annotation authority contract")
	}
	return nil
}

func (c *AnnotationContract) validate() error {
	if c == nil || len(c.Materiality) == 0 || len(c.Confidence) == 0 || len(c.ReducesWork) == 0 ||
		len(c.SeverityMappings) == 0 || c.UnknownSeverityFallback == "" ||
		len(c.NormalizedSeverityCeilings) == 0 || len(c.SecondAdjudicationRules) == 0 {
		return errors.New("invalid annotation contract")
	}
	materiality := make(map[string]bool, len(c.Materiality))
	confidence := make(map[string]bool, len(c.Confidence))
	for _, value := range c.Materiality {
		if value == "" || materiality[value] {
			return errors.New("invalid annotation materiality lattice")
		}
		materiality[value] = true
	}
	for _, value := range c.Confidence {
		if value == "" || confidence[value] {
			return errors.New("invalid annotation confidence lattice")
		}
		confidence[value] = true
	}
	for _, output := range c.ReducesWork {
		if !materiality[output.Materiality] || !confidence[output.Confidence] {
			return errors.New("work-reducing output is outside annotation lattice")
		}
	}
	normalizedSeverities := map[string]bool{"critical": true, "high": true, "medium": true, "low": true}
	if !normalizedSeverities[c.UnknownSeverityFallback] {
		return errors.New("invalid unknown-severity fallback")
	}
	mappings := make(map[string]bool, len(c.SeverityMappings))
	for _, mapping := range c.SeverityMappings {
		key := mapping.Source + "\x00" + mapping.Native
		if mapping.Source == "" || mapping.Native == "" || !normalizedSeverities[mapping.Normalized] || mappings[key] {
			return errors.New("invalid severity mapping")
		}
		mappings[key] = true
	}
	for _, ceiling := range c.NormalizedSeverityCeilings {
		if !normalizedSeverities[ceiling.NormalizedSeverity] || ceiling.MinimumHandling == "" {
			return errors.New("invalid raw-severity ceiling")
		}
	}
	for _, rule := range c.SecondAdjudicationRules {
		if !normalizedSeverities[rule.NormalizedSeverity] || !confidence[rule.ConfidenceBelow] || rule.Fallback == "" {
			return errors.New("invalid second-adjudication rule")
		}
	}
	return nil
}

func (c *AdjudicationContract) validate() error {
	if c == nil || len(c.GoalRelationships) == 0 || len(c.ProposedCompatibilities) == 0 ||
		len(c.Routes) == 0 || len(c.Rows) == 0 || len(c.Confidence) == 0 || len(c.ReducesWork) == 0 ||
		len(c.SeverityMappings) == 0 || c.UnknownSeverityFallback == "" ||
		len(c.NormalizedSeverityCeilings) == 0 || len(c.SecondAdjudicationRules) == 0 {
		return errors.New("invalid adjudication contract")
	}
	for name, values := range map[string][]string{
		"goal relationship":      c.GoalRelationships,
		"proposed compatibility": c.ProposedCompatibilities,
		"route":                  c.Routes,
		"confidence":             c.Confidence,
	} {
		seen := make(map[string]bool, len(values))
		for _, value := range values {
			if value == "" || seen[value] {
				return fmt.Errorf("invalid adjudication %s lattice", name)
			}
			seen[value] = true
		}
	}
	routes := make(map[string]bool, len(c.Routes))
	for _, route := range c.Routes {
		routes[route] = true
	}
	for _, route := range c.ReducesWork {
		if !routes[route] {
			return errors.New("work-reducing output is outside adjudication lattice")
		}
	}
	if slices.Contains(c.ProposedCompatibilities, "allowed") {
		return errors.New("adjudication proposal lattice includes engine-only allowed compatibility")
	}
	if !equalAdjudicationRows(c.Rows, adjudicatorRows()) {
		return errors.New("adjudication rows diverge from allowed-free domain lattice")
	}
	classifier := ClassifierSite(Budget{}).Annotation
	if !slices.Equal(c.SeverityMappings, classifier.SeverityMappings) ||
		c.UnknownSeverityFallback != classifier.UnknownSeverityFallback ||
		!slices.Equal(c.NormalizedSeverityCeilings, classifier.NormalizedSeverityCeilings) ||
		!slices.Equal(c.SecondAdjudicationRules, classifier.SecondAdjudicationRules) {
		return errors.New("adjudication severity ceilings diverge from classifier")
	}
	return nil
}

func (c *DriftAuditContract) validate() error {
	if c == nil || len(c.Verdicts) == 0 || len(c.Confidence) == 0 || len(c.ReducesWork) == 0 ||
		len(c.SeverityMappings) == 0 || c.UnknownSeverityFallback == "" ||
		len(c.NormalizedSeverityCeilings) == 0 || len(c.SecondAdjudicationRules) == 0 {
		return errors.New("invalid drift audit contract")
	}
	if !slices.Equal(c.Verdicts, driftAuditVerdicts()) || !slices.Equal(c.Confidence, driftAuditConfidences()) {
		return errors.New("drift audit lattice diverges from domain")
	}
	for _, verdict := range c.ReducesWork {
		if !slices.Contains(c.Verdicts, verdict) {
			return errors.New("work-reducing output is outside drift audit lattice")
		}
	}
	classifier := ClassifierSite(Budget{}).Annotation
	if !slices.Equal(c.SeverityMappings, classifier.SeverityMappings) ||
		c.UnknownSeverityFallback != classifier.UnknownSeverityFallback ||
		!slices.Equal(c.NormalizedSeverityCeilings, classifier.NormalizedSeverityCeilings) ||
		!slices.Equal(c.SecondAdjudicationRules, classifier.SecondAdjudicationRules) {
		return errors.New("drift audit severity ceilings diverge from classifier")
	}
	return nil
}

func equalAdjudicationRows(left, right []AdjudicationRow) bool {
	return slices.EqualFunc(left, right, func(a, b AdjudicationRow) bool {
		if a.GoalRelationship != b.GoalRelationship || a.Route != b.Route ||
			a.UsesEngineCompatibility != b.UsesEngineCompatibility {
			return false
		}
		if a.ProposedCompatibility == nil || b.ProposedCompatibility == nil {
			return a.ProposedCompatibility == nil && b.ProposedCompatibility == nil
		}
		return *a.ProposedCompatibility == *b.ProposedCompatibility
	})
}

type InputField struct {
	Value       string
	Sensitivity Sensitivity
}

type Request struct {
	SiteID           string            `json:"site_id"`
	InputDigest      string            `json:"input_digest"`
	Fields           map[string]string `json:"fields"`
	MaxOutput        int               `json:"max_output_bytes"`
	MaxComputeUnits  int64             `json:"max_compute_units"`
	RolePrompt       []byte            `json:"-"`
	RolePromptDigest domain.Digest     `json:"-"`
	Model            string            `json:"-"`
	NativeEffort     string            `json:"-"`
}

func ValidLaunchValue(value string) bool {
	return len(value) <= maxObservedIDBytes && !strings.HasPrefix(value, "-") && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) })
}

type Observed struct {
	ZeroMeasured    bool
	ModelID         string
	ServingOperator string
	OutputTokens    int64
}

const maxObservedIDBytes = 256

func (o Observed) measured() bool {
	return o.valid() && (o.OutputTokens > 0 || o.ZeroMeasured)
}

func (o Observed) valid() bool {
	for _, id := range []string{o.ModelID, o.ServingOperator} {
		if len(id) > maxObservedIDBytes || !utf8.ValidString(id) ||
			strings.ContainsFunc(id, func(r rune) bool { return !unicode.IsGraphic(r) }) {
			return false
		}
	}
	return o.OutputTokens >= 0
}

type Response struct {
	Output       []byte
	ComputeUnits int64
	Observed     Observed
}

type Driver interface {
	Complete(context.Context, Request, Secret) (Response, error)
}

type CredentialSource string

const (
	CredentialSourceInterimFlag CredentialSource = "interim_flag"
	CredentialSourceEnrollment  CredentialSource = "enrollment"
)

var AllCredentialSources = []CredentialSource{CredentialSourceInterimFlag, CredentialSourceEnrollment}

func (s CredentialSource) valid() bool {
	switch s {
	case CredentialSourceInterimFlag, CredentialSourceEnrollment:
		return true
	default:
		return false
	}
}

var ErrRoleOff = errors.New("judgment role is off in this configuration")

type RoleSource interface {
	ResolveRole(context.Context, domain.RoleName) (RoleCall, error)
}

type RoleCall struct {
	Line           domain.LineupSelection
	LineupRevision domain.Digest
	Selection      domain.AgentSelection
	Route          domain.RouteFragment
	Adapter        domain.AdapterFragment
	Enrollment     domain.ClientEnrollment
	Generation     domain.EnrollmentGeneration
	ExpiryMargin   time.Duration
	LaunchProof    *domain.InterimCallLaunchAudit
	Prompt         RolePrompt
	WriterLineage  map[domain.RoleName]string

	Driver           Driver
	Credential       Secret
	CredentialSource CredentialSource

	UsagePool       domain.UsagePoolID
	MaxCallsPerSite int
}

type HealthReporter interface {
	RoleUnbound(ctx context.Context, role domain.RoleName, reason string)
	RoleResolved(ctx context.Context, role domain.RoleName)
	LedgerDisabled(ctx context.Context, cause string)
	LedgerLoaded(ctx context.Context)
}

const unboundProducer = "unavailable/unbound"

type CallIdentity struct {
	RecordID           string
	Role               domain.RoleName
	AgentDigest        domain.Digest
	PromptDigest       domain.Digest
	TreatmentDigest    domain.Digest
	SiteContractDigest domain.Digest
}

type CallResult struct {
	OutputTokens              *int64
	Output                    []byte
	Producer                  string
	InputDigest               string
	Fallback                  bool
	Reason                    FallbackReason
	AuthorOutputRefusalReason string
	DriverCause               DriverFailureCause
	Identity                  *CallIdentity
}

var ErrUnavailable = errors.New("inference unavailable")

func cloneStrings(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
