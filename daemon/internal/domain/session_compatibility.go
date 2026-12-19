package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const SessionCompatibilityEncodingVersion = 1

const maxSessionIDBytes = 128

type SessionFact string

const (
	SessionFactRoute      SessionFact = "route"
	SessionFactModel      SessionFact = "model"
	SessionFactEffort     SessionFact = "effort"
	SessionFactIdentity   SessionFact = "identity"
	SessionFactCredential SessionFact = "credential"
)

var AllSessionFacts = []SessionFact{
	SessionFactRoute, SessionFactModel, SessionFactEffort, SessionFactIdentity, SessionFactCredential,
}

func (f SessionFact) valid() bool {
	switch f {
	case SessionFactRoute, SessionFactModel, SessionFactEffort, SessionFactIdentity, SessionFactCredential:
		return true
	default:
		return false
	}
}

type SessionState string

const (
	SessionStateValid   SessionState = "valid"
	SessionStateMissing SessionState = "missing"
	SessionStateCorrupt SessionState = "corrupt"
)

var AllSessionStates = []SessionState{SessionStateValid, SessionStateMissing, SessionStateCorrupt}

func (s SessionState) valid() bool {
	switch s {
	case SessionStateValid, SessionStateMissing, SessionStateCorrupt:
		return true
	default:
		return false
	}
}

type SessionOutcome string

const (
	SessionResumeCompatible        SessionOutcome = "resume_compatible"
	SessionFreshInvocationRequired SessionOutcome = "fresh_invocation_required"
	SessionInvalidMissingState     SessionOutcome = "invalid_missing_state"
	SessionInvalidCorruptState     SessionOutcome = "invalid_corrupt_state"
)

var AllSessionOutcomes = []SessionOutcome{
	SessionResumeCompatible, SessionFreshInvocationRequired,
	SessionInvalidMissingState, SessionInvalidCorruptState,
}

func (o SessionOutcome) valid() bool {
	switch o {
	case SessionResumeCompatible, SessionFreshInvocationRequired,
		SessionInvalidMissingState, SessionInvalidCorruptState:
		return true
	default:
		return false
	}
}

type SessionReason string

const (
	SessionReasonProvenMatch          SessionReason = "proven_match"
	SessionReasonAdapterDiffers       SessionReason = "adapter_differs"
	SessionReasonBoundEvidenceMissing SessionReason = "bound_evidence_missing"
	SessionReasonSessionFormatDiffers SessionReason = "session_format_differs"
	SessionReasonLaunchDiffers        SessionReason = "launch_differs"
	SessionReasonRouteDiffers         SessionReason = "route_differs"
	SessionReasonModelDiffers         SessionReason = "model_differs"
	SessionReasonEffortDiffers        SessionReason = "effort_differs"
	SessionReasonIdentityDiffers      SessionReason = "identity_differs"
	SessionReasonCredentialDiffers    SessionReason = "credential_differs" //nolint:gosec // G101: a reason name, not a credential
	SessionReasonAdapterProofMissing  SessionReason = "adapter_proof_missing"
	SessionReasonPredecessorMissing   SessionReason = "predecessor_state_missing"
	SessionReasonPredecessorCorrupt   SessionReason = "predecessor_state_corrupt"
)

var AllSessionReasons = []SessionReason{
	SessionReasonProvenMatch, SessionReasonAdapterDiffers, SessionReasonBoundEvidenceMissing,
	SessionReasonSessionFormatDiffers, SessionReasonLaunchDiffers, SessionReasonRouteDiffers,
	SessionReasonModelDiffers, SessionReasonEffortDiffers, SessionReasonIdentityDiffers,
	SessionReasonCredentialDiffers, SessionReasonAdapterProofMissing,
	SessionReasonPredecessorMissing, SessionReasonPredecessorCorrupt,
}

func (r SessionReason) valid() bool {
	switch r {
	case SessionReasonProvenMatch, SessionReasonAdapterDiffers, SessionReasonBoundEvidenceMissing,
		SessionReasonSessionFormatDiffers, SessionReasonLaunchDiffers, SessionReasonRouteDiffers,
		SessionReasonModelDiffers, SessionReasonEffortDiffers, SessionReasonIdentityDiffers,
		SessionReasonCredentialDiffers, SessionReasonAdapterProofMissing,
		SessionReasonPredecessorMissing, SessionReasonPredecessorCorrupt:
		return true
	default:
		return false
	}
}

func (r SessionReason) fitsDigests(predecessor, successor *Digest) bool {
	both := predecessor != nil && successor != nil
	switch r {
	case SessionReasonProvenMatch, SessionReasonAdapterProofMissing,
		SessionReasonPredecessorMissing, SessionReasonPredecessorCorrupt:
		return both && *predecessor == *successor
	case SessionReasonSessionFormatDiffers, SessionReasonLaunchDiffers, SessionReasonRouteDiffers,
		SessionReasonModelDiffers, SessionReasonEffortDiffers, SessionReasonIdentityDiffers,
		SessionReasonCredentialDiffers:
		return both && *predecessor != *successor
	case SessionReasonBoundEvidenceMissing:
		return !both
	case SessionReasonAdapterDiffers:
		return predecessor == nil
	}
	return false
}

func (r SessionReason) impliesAnotherSelection() bool {
	switch r {
	case SessionReasonAdapterDiffers, SessionReasonModelDiffers, SessionReasonEffortDiffers:
		return true
	default:
		return false
	}
}

func (f SessionFact) differsReason() SessionReason {
	switch f {
	case SessionFactRoute:
		return SessionReasonRouteDiffers
	case SessionFactModel:
		return SessionReasonModelDiffers
	case SessionFactEffort:
		return SessionReasonEffortDiffers
	case SessionFactIdentity:
		return SessionReasonIdentityDiffers
	case SessionFactCredential:
		return SessionReasonCredentialDiffers
	}
	return ""
}

type SessionContract struct {
	Format string
	Bound  []SessionFact
}

func (c SessionContract) Validate() error {
	if c.Format == "" || !ValidLaunchOptionValue(c.Format) {
		return fmt.Errorf("session format %q: %w", c.Format, ErrInvalidSessionContract)
	}
	for _, fact := range c.Bound {
		if !fact.valid() {
			return fmt.Errorf("session-bound fact %q: %w", fact, ErrInvalidSessionContract)
		}
	}
	return nil
}

type SessionSide struct {
	Admission ExecutionAdmission
	Selection AgentSelection
	Adapter   AdapterFragment
	Launch    LaunchSpec
	Route     *RouteFragment
}

func (s SessionSide) Validate() error {
	for _, part := range []interface{ Validate() error }{s.Admission, s.Selection, s.Adapter, s.Launch} {
		if err := part.Validate(); err != nil {
			return fmt.Errorf("session process: %w", err)
		}
	}
	fail := func(detail string) error {
		return fmt.Errorf("session process of invocation %s: %s: %w",
			s.Admission.InvocationID, detail, ErrAdmissionDerivationMismatch)
	}
	binding := s.Admission.AgentBinding
	switch {
	case binding == nil || !binding.SelectionAdmitted():
		return fail("the admission names no selection")
	case binding.SelectionDigest != s.Selection.Digest:
		return fail("the selection isn't the admitted one")
	case binding.EnrollmentID != s.Selection.EnrollmentID:
		return fail("the selection's enrollment isn't the admitted one")
	case s.Selection.AdapterDigest != s.Adapter.Digest:
		return fail("the adapter isn't the selection's")
	case binding.HarnessClient != s.Adapter.ClientKind:
		return fail("the adapter's client isn't the admitted one")
	case binding.LaunchDigest != s.Launch.Digest:
		return fail("the launch isn't the admitted one")
	}
	if s.Route == nil {
		return nil
	}
	if err := s.Route.Validate(); err != nil {
		return fmt.Errorf("session process: %w", err)
	}
	treatment, err := SelectionTreatmentDigest(*s.Route, s.Adapter, s.Launch.Digest, s.Selection)
	if err != nil {
		return err
	}
	if binding.TreatmentDigest != treatment {
		return fail("the route isn't the admitted one")
	}
	return nil
}

func (s SessionSide) SharesSessionAdapter(other SessionSide) bool {
	return s.Adapter.ClientKind == other.Adapter.ClientKind &&
		s.Adapter.Vendor == other.Adapter.Vendor &&
		s.Adapter.AdapterBuild == other.Adapter.AdapterBuild
}

func (s SessionSide) factEvidence(fact SessionFact) []string {
	switch fact {
	case SessionFactRoute:
		if s.Route == nil {
			return nil
		}
		return append([]string{s.Route.ServiceOperator, s.Route.Protocol, s.Route.FallbackPolicy},
			slices.Sorted(slices.Values(s.Route.InferenceAuthorities))...)
	case SessionFactModel:
		return []string{s.Selection.ModelID}
	case SessionFactEffort:
		return []string{s.Selection.Effort}
	case SessionFactIdentity:
		if s.Admission.AuthIdentityID == nil {
			return nil
		}
		return []string{string(*s.Admission.AuthIdentityID)}
	case SessionFactCredential:
		binding := s.Admission.AgentBinding
		return []string{string(binding.EnrollmentID), strconv.Itoa(binding.EnrollmentGeneration)}
	}
	return nil
}

type canonicalSessionBinding struct {
	Fact     SessionFact `json:"fact"`
	Evidence []string    `json:"evidence"`
}

type canonicalSessionProcess struct {
	EncodingVersion int                       `json:"encoding_version"`
	ClientKind      HarnessClientKind         `json:"client_kind"`
	Vendor          AgentVendor               `json:"vendor"`
	AdapterBuild    string                    `json:"adapter_build"`
	SessionFormat   string                    `json:"session_format"`
	LaunchDigest    Digest                    `json:"launch_digest"`
	Bound           []canonicalSessionBinding `json:"bound"`
}

func (s SessionSide) process(contract SessionContract) (canonicalSessionProcess, error) {
	if err := contract.Validate(); err != nil {
		return canonicalSessionProcess{}, err
	}
	p := canonicalSessionProcess{
		EncodingVersion: SessionCompatibilityEncodingVersion,
		ClientKind:      s.Adapter.ClientKind, Vendor: s.Adapter.Vendor, AdapterBuild: s.Adapter.AdapterBuild,
		SessionFormat: contract.Format, LaunchDigest: s.Launch.Digest,
		Bound: []canonicalSessionBinding{},
	}
	for _, fact := range AllSessionFacts {
		if slices.Contains(contract.Bound, fact) {
			p.Bound = append(p.Bound, canonicalSessionBinding{Fact: fact, Evidence: s.factEvidence(fact)})
		}
	}
	return p, nil
}

func (p canonicalSessionProcess) digest() (*Digest, error) {
	for _, binding := range p.Bound {
		if binding.Evidence == nil {
			return nil, nil
		}
	}
	body, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("session process canonical encoding: %w", err)
	}
	digest := Digest(contentaddr.Sum(body))
	return &digest, nil
}

func (p canonicalSessionProcess) boundFacts() []SessionFact {
	facts := make([]SessionFact, 0, len(p.Bound))
	for _, binding := range p.Bound {
		facts = append(facts, binding.Fact)
	}
	return facts
}

func (p canonicalSessionProcess) firstDifference(other canonicalSessionProcess) SessionReason {
	if p.SessionFormat != other.SessionFormat || !slices.Equal(p.boundFacts(), other.boundFacts()) {
		return SessionReasonSessionFormatDiffers
	}
	if p.LaunchDigest != other.LaunchDigest {
		return SessionReasonLaunchDiffers
	}
	for i, binding := range p.Bound {
		if !slices.Equal(binding.Evidence, other.Bound[i].Evidence) {
			return binding.Fact.differsReason()
		}
	}
	return ""
}

type SessionComparisonInput struct {
	Predecessor         SessionSide
	Successor           SessionSide
	PredecessorContract *SessionContract
	SuccessorContract   SessionContract
	ResumeProof         *AdapterConformance
}

type SessionComparison struct {
	evidence SessionContinuation
	blocker  SessionReason
}

func CompareSessions(in SessionComparisonInput) (SessionComparison, error) {
	if err := in.Predecessor.Validate(); err != nil {
		return SessionComparison{}, fmt.Errorf("predecessor %w", err)
	}
	if err := in.Successor.Validate(); err != nil {
		return SessionComparison{}, fmt.Errorf("successor %w", err)
	}
	successor, err := in.Successor.process(in.SuccessorContract)
	if err != nil {
		return SessionComparison{}, fmt.Errorf("successor: %w", err)
	}
	c := SessionComparison{evidence: SessionContinuation{
		EncodingVersion:            SessionCompatibilityEncodingVersion,
		InvocationID:               in.Successor.Admission.InvocationID,
		SelectionDigest:            in.Successor.Selection.Digest,
		PredecessorInvocationID:    in.Predecessor.Admission.InvocationID,
		PredecessorSelectionDigest: in.Predecessor.Selection.Digest,
	}}
	if c.evidence.SuccessorDigest, err = successor.digest(); err != nil {
		return SessionComparison{}, err
	}
	if !in.Predecessor.SharesSessionAdapter(in.Successor) {
		c.blocker = SessionReasonAdapterDiffers
		return c, nil
	}
	if in.PredecessorContract == nil {
		return SessionComparison{}, fmt.Errorf("predecessor contract is absent: %w", ErrInvalidSessionContract)
	}
	predecessor, err := in.Predecessor.process(*in.PredecessorContract)
	if err != nil {
		return SessionComparison{}, fmt.Errorf("predecessor: %w", err)
	}
	if c.evidence.PredecessorDigest, err = predecessor.digest(); err != nil {
		return SessionComparison{}, err
	}
	if c.evidence.PredecessorDigest == nil || c.evidence.SuccessorDigest == nil {
		c.blocker = SessionReasonBoundEvidenceMissing
		return c, nil
	}
	if c.blocker = predecessor.firstDifference(successor); c.blocker != "" {
		return c, nil
	}
	proved, err := in.Successor.provesExactResume(in.ResumeProof)
	if err != nil {
		return SessionComparison{}, err
	}
	if !proved {
		c.blocker = SessionReasonAdapterProofMissing
	}
	return c, nil
}

func (s SessionSide) provesExactResume(proof *AdapterConformance) (bool, error) {
	if proof == nil || !s.Adapter.LaunchCapabilities.Has(LaunchCapExactResume) {
		return false, nil
	}
	err := ValidateAdapterLaunchCoverage(
		*proof, s.Adapter.Digest, RunnerBackendClass(s.Admission.Backend), s.Launch)
	if errors.Is(err, ErrLaunchCapabilityUnproved) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return proof.ProvedCapabilities.Has(LaunchCapExactResume), nil
}

func (c SessionComparison) NeedsState() bool { return c.blocker == "" }

func (c SessionComparison) Decide(sessionID string, state SessionState) (SessionContinuation, error) {
	out := c.evidence
	out.SessionID, out.Reason = sessionID, c.blocker
	if c.NeedsState() {
		reason, err := state.reason()
		if err != nil {
			return SessionContinuation{}, err
		}
		out.Reason = reason
	}
	out.Outcome = out.Reason.outcome(out.SameInvocation() && out.SameSelection())
	if err := out.Validate(); err != nil {
		return SessionContinuation{}, err
	}
	return out, nil
}

func (s SessionState) reason() (SessionReason, error) {
	switch s {
	case SessionStateValid:
		return SessionReasonProvenMatch, nil
	case SessionStateMissing:
		return SessionReasonPredecessorMissing, nil
	case SessionStateCorrupt:
		return SessionReasonPredecessorCorrupt, nil
	}
	return "", fmt.Errorf("session state %q: %w", s, ErrInvalidSessionContinuation)
}

func (r SessionReason) outcome(resumeInScope bool) SessionOutcome {
	switch r {
	case SessionReasonProvenMatch:
		return SessionResumeCompatible
	case SessionReasonPredecessorMissing:
		if resumeInScope {
			return SessionInvalidMissingState
		}
	case SessionReasonPredecessorCorrupt:
		if resumeInScope {
			return SessionInvalidCorruptState
		}
	case SessionReasonAdapterDiffers, SessionReasonBoundEvidenceMissing,
		SessionReasonSessionFormatDiffers, SessionReasonLaunchDiffers, SessionReasonRouteDiffers,
		SessionReasonModelDiffers, SessionReasonEffortDiffers, SessionReasonIdentityDiffers,
		SessionReasonCredentialDiffers, SessionReasonAdapterProofMissing:
	}
	return SessionFreshInvocationRequired
}

type SessionContinuation struct {
	EncodingVersion            int            `json:"encoding_version"`
	InvocationID               InvocationID   `json:"invocation_id"`
	SelectionDigest            Digest         `json:"selection_digest"`
	PredecessorInvocationID    InvocationID   `json:"predecessor_invocation_id"`
	PredecessorSelectionDigest Digest         `json:"predecessor_selection_digest"`
	SessionID                  string         `json:"session_id"`
	PredecessorDigest          *Digest        `json:"predecessor_digest"`
	SuccessorDigest            *Digest        `json:"successor_digest"`
	Outcome                    SessionOutcome `json:"outcome"`
	Reason                     SessionReason  `json:"reason"`
}

func (c SessionContinuation) SameInvocation() bool {
	return c.InvocationID == c.PredecessorInvocationID
}

func (c SessionContinuation) SameSelection() bool {
	return c.SelectionDigest == c.PredecessorSelectionDigest
}

func (c SessionContinuation) Validate() error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("session continuation of invocation %q: %s: %w",
			c.InvocationID, fmt.Sprintf(format, args...), ErrInvalidSessionContinuation)
	}
	if c.EncodingVersion != SessionCompatibilityEncodingVersion {
		return fail("encoding_version %d", c.EncodingVersion)
	}
	if c.InvocationID == "" || c.PredecessorInvocationID == "" {
		return fail("an invocation is unnamed")
	}
	for _, digest := range []*Digest{
		&c.SelectionDigest, &c.PredecessorSelectionDigest, c.PredecessorDigest, c.SuccessorDigest,
	} {
		if digest != nil && !contentaddr.Valid(string(*digest)) {
			return fail("digest %q is malformed", *digest)
		}
	}
	if c.SessionID != "" && !ValidSessionID(c.SessionID) {
		return fail("the session ID is malformed")
	}
	if !c.Outcome.valid() || !c.Reason.valid() {
		return fail("outcome %q or reason %q is unknown", c.Outcome, c.Reason)
	}
	if want := c.Reason.outcome(c.SameInvocation() && c.SameSelection()); c.Outcome != want {
		return fail("reason %q gives outcome %q, not %q", c.Reason, want, c.Outcome)
	}
	if !c.Reason.fitsDigests(c.PredecessorDigest, c.SuccessorDigest) {
		return fail("the digests don't fit reason %q", c.Reason)
	}
	if c.SameSelection() && c.Reason.impliesAnotherSelection() {
		return fail("one selection can't give reason %q", c.Reason)
	}
	observed := c.Reason == SessionReasonProvenMatch || c.Reason == SessionReasonPredecessorCorrupt
	if observed && c.SessionID == "" {
		return fail("reason %q names no session", c.Reason)
	}
	return nil
}

func ValidSessionID(id string) bool {
	if len(id) > maxSessionIDBytes {
		return false
	}
	for i, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case i > 0 && strings.ContainsRune("-_.:", r):
		default:
			return false
		}
	}
	return id != ""
}
