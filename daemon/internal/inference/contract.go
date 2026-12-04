// Package inference owns daemon-side model calls made at explicit judgment
// sites. It is separate from execution drivers: requests carry no tool,
// workspace, or ward capability.
//
// A Driver performs one structured completion without tools or a workspace.
// It must stop provider work and return when its context is canceled; Client
// also keeps a non-conforming driver from accumulating more than one orphaned
// call per site. A driver may name why a call failed by returning a
// *DriverFailure, directly or wrapped, and Client keeps that cause only when
// it is one of AllDriverFailureCauses. Any other error is a plain driver
// failure, and Client classifies a deadline from its own context too.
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

// AuthorityMode is the exhaustive terminal sink of one judgment site.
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

// Sensitivity classifies outbound model input before any call is attempted.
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

// Secret is credential material whose implicit renderings are always redacted.
type Secret string

func (s Secret) Reveal() string { return string(s) }
func (Secret) String() string   { return "[REDACTED]" }
func (Secret) GoString() string { return "[REDACTED]" }
func (Secret) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "[REDACTED]")
}
func (Secret) MarshalText() ([]byte, error) { return []byte("[REDACTED]"), nil }

// Limits are cumulative maxima inside one window. Zero disables a sink.
type Limits struct {
	Calls          int64         `json:"calls"`
	ComputeUnits   int64         `json:"compute_units"`
	AttentionItems int64         `json:"attention_items"`
	Starvation     time.Duration `json:"starvation"`
}

// Budget declares compositional site, project, global, and lineage bounds.
type Budget struct {
	Window               time.Duration
	Site                 Limits
	Project              Limits
	Global               Limits
	MaxCallsPerRoot      int64
	MaxStarvationPerRoot time.Duration
}

// FieldPolicy is one explicit outbound field permission.
type FieldPolicy struct {
	Name        string
	Sensitivity Sensitivity
}

// AnnotationOutput is one lattice cell with a declared downstream effect.
type AnnotationOutput struct {
	Materiality string
	Confidence  string
}

// SeverityMapping makes one producer-native scale mapping inspectable.
type SeverityMapping struct {
	Source     string
	Native     string
	Normalized string
}

// SeverityCeiling declares minimum daemon handling for one normalized severity.
type SeverityCeiling struct {
	NormalizedSeverity string
	MinimumHandling    string
}

// SecondAdjudicationRule declares when output must reach a distinct
// adjudicator or durable attention rather than disappear silently.
type SecondAdjudicationRule struct {
	NormalizedSeverity string
	ConfidenceBelow    string
	Fallback           string
}

// AnnotationContract is the inspectable lattice and ceilings for a
// ceiling-bounded annotation site.
type AnnotationContract struct {
	Materiality                []string
	Confidence                 []string
	ReducesWork                []AnnotationOutput
	SeverityMappings           []SeverityMapping
	UnknownSeverityFallback    string
	NormalizedSeverityCeilings []SeverityCeiling
	SecondAdjudicationRules    []SecondAdjudicationRule
}

// AdjudicationContract is the inspectable behavioral lattice and ceilings for
// the finding-adjudicator annotation site. ProposedCompatibilities deliberately
// excludes the engine-only `allowed` value.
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

// AdjudicationRow is one valid goal/compatibility/route cell in the
// adjudicator's allowed-free proposal lattice. UsesEngineCompatibility marks
// the pre-composition required row whose compatibility and route are supplied
// by the engine after the model response; it adds no ninth domain row.
type AdjudicationRow struct {
	GoalRelationship        string
	ProposedCompatibility   *string
	Route                   string
	UsesEngineCompatibility bool
}

// DriftAuditContract is the inspectable behavioral lattice and ceilings for
// the drift-auditor annotation site (plan §7 Review Drift). The lattice is the
// verdict and the auditor's confidence in it; the reversal list is not a third
// axis, because the verdict fixes its cardinality. The severity ceilings are
// the classifier's, unchanged (plan §5.13); plan §7 applies them to a reversal
// that names a critical or high finding.
type DriftAuditContract struct {
	Verdicts                   []string
	Confidence                 []string
	ReducesWork                []string
	SeverityMappings           []SeverityMapping
	UnknownSeverityFallback    string
	NormalizedSeverityCeilings []SeverityCeiling
	SecondAdjudicationRules    []SecondAdjudicationRule
}

// Site is the complete authority and resource contract for one call site.
type Site struct {
	ID        string
	Authority AuthorityMode
	// Instruction is the fixed text that tells the model what this site asks
	// for and what shape its answer takes. The daemon owns it and a driver
	// composes its prompt from it; it is not refinable, which is what sets
	// it apart from the role prompt a lineup line names. A site whose driver
	// instruction is not written yet has none, and a driver refuses it.
	Instruction string
	// OutputContract names the version of the answer shape ValidateOutput
	// accepts. Bump it when that validator accepts or refuses something it
	// did not before, so the site-contract digest moves with it.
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

// MaxSiteOutputBytes returns the largest MaxOutputBytes among sites. The
// client stores a sampled call's whole output as its audit sample, so an
// advisory store that records samples for these sites needs at least this
// per-entry body bound; a smaller bound refuses a large accepted answer, but
// only on its sampled calls (#2482).
func MaxSiteOutputBytes(sites []Site) int {
	largest := 0
	for _, site := range sites {
		largest = max(largest, site.MaxOutputBytes)
	}
	return largest
}

// siteContractEncodingVersion tags the canonical encoding ContractDigest
// hashes.
const siteContractEncodingVersion = 1

// ContractDigest is the content digest of what the site asks for: its id,
// its instruction, and its output-contract version. A call record carries it
// beside the prompt digest, so a comparison across calls sees a change to
// the site's own text that the role, treatment, and prompt digests do not
// (plan §8).
func (s Site) ContractDigest() domain.Digest {
	// A struct of three strings and an int always marshals.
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
	// The lattice is the domain's, as the adjudicator's rows are: a site
	// cannot declare a verdict or confidence the artifact would refuse.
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

// InputField carries a value and the sensitivity the caller assigned it.
type InputField struct {
	Value       string
	Sensitivity Sensitivity
}

// Request is the complete driver input. It intentionally has no workspace,
// tool, environment, or executable field.
type Request struct {
	SiteID          string            `json:"site_id"`
	InputDigest     string            `json:"input_digest"`
	Fields          map[string]string `json:"fields"`
	MaxOutput       int               `json:"max_output_bytes"`
	MaxComputeUnits int64             `json:"max_compute_units"`
	// RolePrompt is the admitted role's refinable prompt and RolePromptDigest
	// its content digest, the one the call record carries. A driver sends
	// these bytes and no other role prompt; they are empty for a role whose
	// whole instruction is its site contract. Neither is part of the task
	// data a driver serializes.
	RolePrompt       []byte        `json:"-"`
	RolePromptDigest domain.Digest `json:"-"`
	// Model and NativeEffort are what the admitted line's launch passes
	// (domain.AgentLaunchSelection). Model is never empty: admission
	// refuses a line that names no model. An empty NativeEffort means
	// the launch sends no effort. Like the role prompt, they come from the
	// admission and are no part of the task data.
	Model        string `json:"-"`
	NativeEffort string `json:"-"`
}

// ValidLaunchValue reports whether a launch can pass a model or a native
// effort as one option value: graphic characters with no whitespace, no
// leading dash a CLI would parse as another option, and no more bytes than
// an observed identifier may have, since the model comes back as one. Empty
// is valid, because an empty effort is a launch that sends none; a model
// must also be non-empty, which its callers check themselves. The
// client holds an admitted agent to this so a bad offer is an unbound role
// with a health item, and a driver holds its request to it before it starts
// a process.
func ValidLaunchValue(value string) bool {
	return len(value) <= maxObservedIDBytes && !strings.HasPrefix(value, "-") && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) })
}

// Observed is what a driver saw answer, as opposed to what the admitted
// agent asked for. Every field is the driver's claim about an external
// service: the call record stores it as an observation and nothing decides
// on it. A zero field is a fact the driver does not have.
type Observed struct {
	ModelID         string
	ServingOperator string
	OutputTokens    int64
}

// maxObservedIDBytes bounds each observed identifier a driver reports.
const maxObservedIDBytes = 256

func (o Observed) valid() bool {
	for _, id := range []string{o.ModelID, o.ServingOperator} {
		// Graphic characters only: no control and no format character
		// (a bidirectional override, a zero-width joiner) reaches the record.
		if len(id) > maxObservedIDBytes || !utf8.ValidString(id) ||
			strings.ContainsFunc(id, func(r rune) bool { return !unicode.IsGraphic(r) }) {
			return false
		}
	}
	return o.OutputTokens >= 0
}

// Response is untrusted driver output plus its measured compute proxy and
// what the driver observed.
type Response struct {
	Output       []byte
	ComputeUnits int64
	Observed     Observed
}

type Driver interface {
	Complete(context.Context, Request, Secret) (Response, error)
}

// CredentialSource says where the bytes a call authenticated with came from.
// A record carries it beside the admitted enrollment generation so it never
// claims a credential the call did not use.
type CredentialSource string

const (
	// CredentialSourceInterimFlag is the setup-token snapshot the removed
	// -judgment-auth-snapshot flag named. The admitted enrollment generation
	// was the line's; the bytes were the flag's. No call records it since
	// #1426; it stays valid for the records written before.
	CredentialSourceInterimFlag CredentialSource = "interim_flag"
	// CredentialSourceEnrollment is the token read from the credential
	// volume of the admitted enrollment generation, so the record's
	// generation is also where its bytes came from.
	CredentialSourceEnrollment CredentialSource = "enrollment"
)

// AllCredentialSources lists every valid CredentialSource. A value stays
// listed for as long as a retained call record can carry it: the ledger
// refuses a record whose source it does not know.
var AllCredentialSources = []CredentialSource{CredentialSourceInterimFlag, CredentialSourceEnrollment}

func (s CredentialSource) valid() bool {
	switch s {
	case CredentialSourceInterimFlag, CredentialSourceEnrollment:
		return true
	default:
		return false
	}
}

// ErrRoleOff is a RoleSource's answer for a role the deployment's
// configuration leaves off: the publication author with no prompt file. Its
// sites return their fail-safe, as they do for an unbound role, but the role
// is not unbound and raises no health item; no lineup line would turn it on.
var ErrRoleOff = errors.New("judgment role is off in this configuration")

// RoleSource resolves what a judgment role's lineup line selects, at the
// moment of a call. It returns the inputs of the wardless admission and
// never its result: Client runs domain.AdmitWardlessRole on what it is
// handed, so no call can run on an admission its source only asserted.
type RoleSource interface {
	ResolveRole(context.Context, domain.RoleName) (RoleCall, error)
}

// RoleCall is a role's line resolved against the agent tree and the store,
// with the means to make the call.
type RoleCall struct {
	Line           domain.LineupSelection
	LineupRevision domain.Digest
	// Selection is the line's selection resolved under Adapter, the call
	// adapter for the enrollment's client, and Route is the route the
	// enrollment is enrolled through. No agent document is in the call.
	Selection    domain.AgentSelection
	Route        domain.RouteFragment
	Adapter      domain.AdapterFragment
	Enrollment   domain.ClientEnrollment
	Generation   domain.EnrollmentGeneration
	ExpiryMargin time.Duration
	// LaunchProof is the deployment's record of the call launch's audit.
	// The source reads it from that record and never builds it from Adapter
	// (domain.WardlessAdmissionInput.LaunchProof).
	LaunchProof *domain.InterimCallLaunchAudit
	// Prompt is the prompt the line's prompt name resolves to. Client holds
	// its bytes to its digest and its name and digest to the line.
	Prompt RolePrompt
	// WriterLineage maps each writing role (domain.WritingRoles) to the
	// lineage group its own line's client and model derive
	// (domain.LineageGroupOf). A role with no resolvable line is absent, and
	// a judging call records it as unknown.
	WriterLineage map[domain.RoleName]string

	Driver           Driver
	Credential       Secret
	CredentialSource CredentialSource

	// UsagePool is the pool the enrollment's identity draws on
	// (domain.AuthIdentity.EffectiveUsagePool), and MaxCallsPerSite that
	// pool's call limit per site as the store holds it now. Client counts
	// the call against them and waits for a place when the limit is reached.
	UsagePool       domain.UsagePoolID
	MaxCallsPerSite int
}

// HealthReporter hears whether a judgment role could be admitted and whether
// the inference ledger is loaded. Client reports on every call that reaches
// admission or the ledger and at its startup check, so an implementation
// keeps the reports idempotent. No method can fail a call: the site's
// fail-safe already carries an unbound role or a disabled ledger, and the
// item only makes the standing fault visible.
type HealthReporter interface {
	// RoleUnbound reports that the role has no usable line or failed its
	// wardless admission, with the reason.
	RoleUnbound(ctx context.Context, role domain.RoleName, reason string)
	// RoleResolved reports that the role is not unbound: a call was
	// admitted, or the configuration leaves the role off.
	RoleResolved(ctx context.Context, role domain.RoleName)
	// LedgerDisabled reports that the inference ledger could not be
	// created, read, decoded, anchored, or persisted, with the cause. Every
	// call returns its site fail-safe until a later start loads the ledger.
	// The cause names the step and the system error, never a path, a
	// record, or a credential, and is the same on every start that fails
	// the same way.
	LedgerDisabled(ctx context.Context, cause string)
	// LedgerLoaded reports that the ledger admitted or refused a call on its
	// merits, so it is loaded. An exhausted budget is the ledger working.
	LedgerLoaded(ctx context.Context)
}

// unboundProducer labels a fail-safe result no agent produced.
const unboundProducer = "unavailable/unbound"

// CallIdentity is what a call ran as: the record that stamps it and the
// digests a comparison keys on (plan §8). A shadow call links to the call
// it shadows by RecordID (#1429).
type CallIdentity struct {
	RecordID           string
	Role               domain.RoleName
	AgentDigest        domain.Digest
	PromptDigest       domain.Digest
	TreatmentDigest    domain.Digest
	SiteContractDigest domain.Digest
}

// CallResult is a schema-validated, producer-labeled output.
type CallResult struct {
	Output []byte
	// Producer names the admitted agent's service operator and route model
	// (`<service_operator>/<route_model_id>`), or unavailable/unbound for a
	// fail-safe returned before any agent was admitted.
	Producer    string
	InputDigest string
	Fallback    bool
	Reason      FallbackReason
	// AuthorOutputRefusalReason is set only for a classified explain-site refusal.
	// It contains fixed field/category text, never a provider or validator error.
	AuthorOutputRefusalReason string
	DriverCause               DriverFailureCause
	// Identity is set once the call has a ledger record, whether it answered
	// or fell back after that point; it is nil for a fail-safe returned
	// before one existed.
	Identity *CallIdentity
}

// ErrUnavailable is the fail-safe inference-down condition.
var ErrUnavailable = errors.New("inference unavailable")

func cloneStrings(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
