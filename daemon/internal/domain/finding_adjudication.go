package domain

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	FindingAdjudicationEncodingVersion       = 2
	MaxFindingAdjudicationBytes              = 512 << 10
	FindingAdjudicationEnvelopeHeadroomBytes = 128 << 10
	MaxFindingAdjudicationProposalBytes      = MaxFindingAdjudicationBytes - FindingAdjudicationEnvelopeHeadroomBytes
)

type FindingAdjudicationEntry struct {
	FindingID           FindingID               `json:"finding_id"`
	Producer            AdjudicationProducer    `json:"producer"`
	GoalRelationship    GoalRelationship        `json:"goal_relationship"`
	Compatibility       *WorkUnitCompatibility  `json:"compatibility"`
	Route               AdjudicationRoute       `json:"route"`
	Rationale           string                  `json:"rationale"`
	Evidence            []string                `json:"evidence"`
	CitedRules          []string                `json:"cited_rules"`
	Assumptions         []string                `json:"assumptions"`
	Alternatives        []string                `json:"alternatives"`
	OpenQuestions       []string                `json:"open_questions"`
	Confidence          *AdjudicationConfidence `json:"confidence"`
	ProposedRoute       *AdjudicationRoute      `json:"proposed_route,omitempty"`
	OfferedAlternatives []OfferedAlternative    `json:"offered_alternatives"`
}

func deriveOfferedAlternatives(goal GoalRelationship, route AdjudicationRoute) []OfferedAlternative {
	if goal != GoalContradictory {
		return nil
	}
	if route == RouteDecline {
		return []OfferedAlternative{{
			Route:       RouteDispute,
			Consequence: "Park the run: nothing is declined, fixed, or published.",
		}}
	}
	return []OfferedAlternative{{
		Route:       RouteDecline,
		Consequence: "Record the finding as declined: it isn't fixed in this PR.",
	}}
}

func AdjudicationRouteLabel(route AdjudicationRoute) string {
	switch route {
	case RouteRemediate:
		return "Fix in this PR"
	case RouteParkRevision:
		return "Park: revise the work unit"
	case RouteParkSeparateWork:
		return "Park: needs separate work"
	case RouteAttentionHumanDecision:
		return "Park: needs a human decision"
	case RouteParkUnknown:
		return "Park: can't tell where it belongs"
	case RouteDefer:
		return "Defer to later work"
	case RouteDecline:
		return "Decline the finding"
	case RouteDispute:
		return "Park: dispute the finding"
	case RouteAttentionUnclear:
		return "Park: unclear if the goal needs it"
	}
	return ""
}

func (r AdjudicationRoute) ParksRun() bool {
	switch r {
	case RouteRemediate, RouteDefer, RouteDecline:
		return false
	case RouteParkRevision, RouteParkSeparateWork, RouteAttentionHumanDecision,
		RouteParkUnknown, RouteDispute, RouteAttentionUnclear:
		return true
	}
	return true
}

type FindingAdjudicationAcceptance struct {
	ParksRun   bool
	Halted     bool
	Remediates bool
}

func AcceptFindingAdjudication(entries []FindingAdjudicationEntry) FindingAdjudicationAcceptance {
	var outcome FindingAdjudicationAcceptance
	parks := false
	for _, entry := range entries {
		switch {
		case entry.Route == RouteDispute:
			outcome.Halted = true
		case entry.Route == RouteRemediate:
			outcome.Remediates = true
		case entry.Route.ParksRun():
			parks = true
		}
	}
	if outcome.Halted {
		return FindingAdjudicationAcceptance{ParksRun: true, Halted: true}
	}
	outcome.ParksRun = parks
	if parks {
		outcome.Remediates = false
	}
	return outcome
}

func adjudicationRouteNeed(route AdjudicationRoute) string {
	switch route {
	case RouteParkRevision:
		return "needs a revised work unit"
	case RouteParkSeparateWork:
		return "needs separate work"
	case RouteAttentionHumanDecision:
		return "needs a human decision on where to fix it"
	case RouteParkUnknown:
		return "may not belong in this work unit"
	case RouteDispute:
		return "is disputed and needs your decision"
	case RouteAttentionUnclear:
		return "may not be needed by the work unit's goal"
	case RouteRemediate, RouteDefer, RouteDecline:
	}
	return ""
}

func NewEngineAdjudicationEntry(
	findingID FindingID,
	goal GoalRelationship,
	compat *WorkUnitCompatibility,
	route AdjudicationRoute,
	rationale string,
	evidence, citedRules, assumptions, alternatives, openQuestions []string,
) (FindingAdjudicationEntry, error) {
	entry := FindingAdjudicationEntry{
		FindingID: findingID, Producer: AdjudicationProducerEngine,
		GoalRelationship: goal, Compatibility: compat, Route: route,
		Rationale: rationale, Evidence: evidence, CitedRules: citedRules,
		Assumptions: assumptions, Alternatives: alternatives, OpenQuestions: openQuestions,
		OfferedAlternatives: deriveOfferedAlternatives(goal, route),
	}
	if err := entry.Validate(); err != nil {
		return FindingAdjudicationEntry{}, err
	}
	return entry, nil
}

func NewModelAdjudicationEntry(
	findingID FindingID,
	goal GoalRelationship,
	compat *ProposedCompatibility,
	route AdjudicationRoute,
	confidence AdjudicationConfidence,
	rationale string,
	evidence, citedRules, assumptions, alternatives, openQuestions []string,
) (FindingAdjudicationEntry, error) {
	var widened *WorkUnitCompatibility
	if compat != nil {
		if !compat.valid() {
			return FindingAdjudicationEntry{}, fmt.Errorf(
				"model adjudication entry %q compatibility %q: %w",
				findingID, *compat, ErrInvalidProposedCompatibility)
		}
		w := compat.compatibility()
		widened = &w
	}
	c := confidence
	entry := FindingAdjudicationEntry{
		FindingID: findingID, Producer: AdjudicationProducerModel,
		GoalRelationship: goal, Compatibility: widened, Route: route,
		Confidence: &c,
		Rationale:  rationale, Evidence: evidence, CitedRules: citedRules,
		Assumptions: assumptions, Alternatives: alternatives, OpenQuestions: openQuestions,
		OfferedAlternatives: deriveOfferedAlternatives(goal, route),
	}
	if err := entry.Validate(); err != nil {
		return FindingAdjudicationEntry{}, err
	}
	return entry, nil
}

func NewDemotedModelAdjudicationEntry(entry FindingAdjudicationEntry) (FindingAdjudicationEntry, error) {
	if entry.GoalRelationship != GoalRequired || entry.Confidence == nil {
		return FindingAdjudicationEntry{}, fmt.Errorf("demote adjudication entry %q: %w",
			entry.FindingID, ErrProposedRouteMisplaced)
	}
	unknown := ProposedUnknown
	demoted, err := NewModelAdjudicationEntry(entry.FindingID, entry.GoalRelationship,
		&unknown, RouteParkUnknown, *entry.Confidence, entry.Rationale, entry.Evidence,
		entry.CitedRules, entry.Assumptions, entry.Alternatives, entry.OpenQuestions)
	if err != nil {
		return FindingAdjudicationEntry{}, err
	}
	if entry.Route != RouteParkUnknown {
		proposed := entry.Route
		demoted.ProposedRoute = &proposed
		if err := demoted.Validate(); err != nil {
			return FindingAdjudicationEntry{}, err
		}
	}
	return demoted, nil
}

func NewEngineModelAdjudicationEntry(
	findingID FindingID,
	goal GoalRelationship,
	confidence AdjudicationConfidence,
	rationale string,
	evidence, citedRules, assumptions, alternatives, openQuestions []string,
) (FindingAdjudicationEntry, error) {
	allowed := CompatibilityAllowed
	c := confidence
	entry := FindingAdjudicationEntry{
		FindingID: findingID, Producer: AdjudicationProducerEngineModel,
		GoalRelationship: goal, Compatibility: &allowed, Route: RouteRemediate,
		Confidence: &c,
		Rationale:  rationale, Evidence: evidence, CitedRules: citedRules,
		Assumptions: assumptions, Alternatives: alternatives, OpenQuestions: openQuestions,
		OfferedAlternatives: deriveOfferedAlternatives(goal, RouteRemediate),
	}
	if err := entry.Validate(); err != nil {
		return FindingAdjudicationEntry{}, err
	}
	return entry, nil
}

func (e FindingAdjudicationEntry) Validate() error {
	if e.FindingID == "" {
		return fmt.Errorf("adjudication entry finding_id: %w", ErrEmptyID)
	}
	if !e.Producer.valid() {
		return fmt.Errorf("adjudication entry %q producer %q: %w", e.FindingID, e.Producer, ErrInvalidAdjudicationProducer)
	}
	if !e.GoalRelationship.valid() {
		return fmt.Errorf("adjudication entry %q goal_relationship %q: %w", e.FindingID, e.GoalRelationship, ErrInvalidGoalRelationship)
	}
	if !e.Route.valid() {
		return fmt.Errorf("adjudication entry %q route %q: %w", e.FindingID, e.Route, ErrInvalidAdjudicationRoute)
	}
	if e.Compatibility != nil && !e.Compatibility.valid() {
		return fmt.Errorf("adjudication entry %q compatibility %q: %w", e.FindingID, *e.Compatibility, ErrInvalidWorkUnitCompatibility)
	}
	if err := validAdjudicationRow(e.GoalRelationship, e.Compatibility, e.Route); err != nil {
		return fmt.Errorf("adjudication entry %q: %w", e.FindingID, err)
	}
	if e.Producer == AdjudicationProducerModel && e.Compatibility != nil && *e.Compatibility == CompatibilityAllowed {
		return fmt.Errorf("adjudication entry %q: %w", e.FindingID, ErrModelEntryMintsAllowed)
	}
	if e.Producer == AdjudicationProducerEngine {
		fastPath := e.GoalRelationship == GoalRequired && e.Compatibility != nil &&
			*e.Compatibility == CompatibilityAllowed
		if !fastPath {
			return fmt.Errorf("adjudication entry %q: %w", e.FindingID, ErrEngineEntryNonDeterministicRow)
		}
	}
	if e.Producer == AdjudicationProducerEngineModel {
		remediation := e.GoalRelationship == GoalRequired && e.Compatibility != nil &&
			*e.Compatibility == CompatibilityAllowed && e.Route == RouteRemediate
		if !remediation {
			return fmt.Errorf("adjudication entry %q: %w", e.FindingID, ErrEngineModelEntryNonRemediationRow)
		}
	}
	switch e.Producer {
	case AdjudicationProducerModel, AdjudicationProducerEngineModel:
		if e.Confidence == nil {
			return fmt.Errorf("adjudication entry %q: %w", e.FindingID, ErrAdjudicationConfidenceMisplaced)
		}
		if !e.Confidence.valid() {
			return fmt.Errorf("adjudication entry %q confidence %q: %w", e.FindingID, *e.Confidence, ErrInvalidAdjudicationConfidence)
		}
	case AdjudicationProducerEngine, AdjudicationProducerHuman:
		if e.Confidence != nil {
			return fmt.Errorf("adjudication entry %q: %w", e.FindingID, ErrAdjudicationConfidenceMisplaced)
		}
	}
	if e.Producer == AdjudicationProducerHuman &&
		(len(e.OfferedAlternatives) != 0 || (e.Route != RouteRemediate && e.Route != RouteDecline && e.Route != RouteDefer)) {
		return ErrFindingAdjudicationInconsistent
	}
	if e.ProposedRoute != nil {
		demoted := e.Producer == AdjudicationProducerModel && e.GoalRelationship == GoalRequired &&
			e.Route == RouteParkUnknown
		switch *e.ProposedRoute {
		case RouteRemediate, RouteParkRevision, RouteParkSeparateWork, RouteAttentionHumanDecision:
		default:
			demoted = false
		}
		if !demoted {
			return fmt.Errorf("adjudication entry %q proposed_route %q: %w",
				e.FindingID, *e.ProposedRoute, ErrProposedRouteMisplaced)
		}
	}
	if strings.TrimSpace(e.Rationale) == "" {
		return fmt.Errorf("adjudication entry %q rationale: %w", e.FindingID, ErrEmptyField)
	}
	if !utf8.ValidString(e.Rationale) {
		return fmt.Errorf("adjudication entry %q rationale: %w", e.FindingID, ErrFindingAdjudicationInconsistent)
	}
	for _, list := range [][]string{e.Evidence, e.CitedRules, e.Assumptions, e.Alternatives, e.OpenQuestions} {
		for _, item := range list {
			if !utf8.ValidString(item) {
				return fmt.Errorf("adjudication entry %q: %w", e.FindingID, ErrFindingAdjudicationInconsistent)
			}
		}
	}
	if err := validateOfferedAlternatives(
		e.FindingID, e.GoalRelationship, e.Compatibility, e.Route, e.OfferedAlternatives,
	); err != nil {
		return err
	}
	return nil
}

func validateOfferedAlternatives(
	findingID FindingID,
	goal GoalRelationship,
	compat *WorkUnitCompatibility,
	recommendation AdjudicationRoute,
	offered []OfferedAlternative,
) error {
	seenRoutes := make(map[AdjudicationRoute]struct{}, len(offered))
	for _, alternative := range offered {
		if !alternative.Route.valid() {
			return fmt.Errorf("adjudication entry %q alternative route %q: %w",
				findingID, alternative.Route, ErrInvalidAdjudicationRoute)
		}
		if err := validAdjudicationRow(goal, compat, alternative.Route); err != nil {
			return fmt.Errorf("adjudication entry %q alternative route %q: %w",
				findingID, alternative.Route, err)
		}
		if alternative.Route == recommendation {
			return fmt.Errorf("adjudication entry %q alternative repeats recommendation: %w",
				findingID, ErrDuplicate)
		}
		if _, duplicate := seenRoutes[alternative.Route]; duplicate {
			return fmt.Errorf("adjudication entry %q alternative route %q: %w",
				findingID, alternative.Route, ErrDuplicate)
		}
		seenRoutes[alternative.Route] = struct{}{}
		if strings.TrimSpace(alternative.Consequence) == "" {
			return fmt.Errorf("adjudication entry %q alternative consequence: %w",
				findingID, ErrEmptyField)
		}
		if !utf8.ValidString(alternative.Consequence) {
			return fmt.Errorf("adjudication entry %q alternative consequence: %w",
				findingID, ErrFindingAdjudicationInconsistent)
		}
	}
	return nil
}

func validAdjudicationRow(goal GoalRelationship, compat *WorkUnitCompatibility, route AdjudicationRoute) error {
	if (goal == GoalRequired) != (compat != nil) {
		return ErrAdjudicationAxisMismatch
	}
	switch goal {
	case GoalRequired:
		switch *compat {
		case CompatibilityAllowed:
			if route == RouteRemediate {
				return nil
			}
		case CompatibilityWorkUnitRevision:
			if route == RouteParkRevision {
				return nil
			}
		case CompatibilitySeparateWork:
			if route == RouteParkSeparateWork {
				return nil
			}
		case CompatibilityHumanDecision:
			if route == RouteAttentionHumanDecision {
				return nil
			}
		case CompatibilityUnknown:
			if route == RouteParkUnknown {
				return nil
			}
		}
	case GoalAdjacent:
		if route == RouteDefer {
			return nil
		}
	case GoalContradictory:
		if route == RouteDecline || route == RouteDispute {
			return nil
		}
	case GoalUnclear:
		if route == RouteAttentionUnclear {
			return nil
		}
	}
	return ErrAdjudicationAxisMismatch
}

func (e FindingAdjudicationEntry) Accepted(threshold DispatchThreshold) (bool, error) {
	if err := e.Validate(); err != nil {
		return false, err
	}
	if !threshold.valid() {
		return false, fmt.Errorf("adjudication accept threshold %q: %w", threshold, ErrInvalidDispatchThreshold)
	}
	switch e.Producer {
	case AdjudicationProducerEngine, AdjudicationProducerHuman:
		return true, nil
	case AdjudicationProducerModel, AdjudicationProducerEngineModel:
		return e.Confidence.meets(threshold), nil
	}
	return false, fmt.Errorf("adjudication accept producer %q: %w", e.Producer, ErrInvalidAdjudicationProducer)
}

func (e FindingAdjudicationEntry) NotAcceptedRepresentation() *WorkUnitCompatibility {
	if e.GoalRelationship == GoalRequired {
		unknown := CompatibilityUnknown
		return &unknown
	}
	return nil
}

type RemediationSurface struct {
	path    string
	derived bool
}

func DeriveRemediationSurface(
	location *FindingLocation,
	resolve func(path string) (existsInBase, existsInCandidate bool, err error),
) (*RemediationSurface, error) {
	if location == nil {
		return nil, nil
	}
	if !canonicalRepoPath(location.Path) {
		return nil, nil
	}
	inBase, inCandidate, err := resolve(location.Path)
	if err != nil {
		return nil, fmt.Errorf("derive remediation surface %q: %w", location.Path, err)
	}
	if !inBase && !inCandidate {
		return nil, nil
	}
	return &RemediationSurface{path: location.Path, derived: true}, nil
}

func EngineCompatibility(
	surface *RemediationSurface,
	declaredPaths []string,
	match func(declaredPaths []string, path string) bool,
) WorkUnitCompatibility {
	if surface == nil || !surface.derived || !canonicalRepoPath(surface.path) {
		return CompatibilityUnknown
	}
	if match(declaredPaths, surface.path) {
		return CompatibilityAllowed
	}
	return CompatibilityUnknown
}

func HandBackCommentCompatibility(declaredPaths []string) WorkUnitCompatibility {
	if len(declaredPaths) == 0 {
		return CompatibilityUnknown
	}
	return CompatibilityAllowed
}

func canonicalRepoPath(p string) bool {
	if p == "" || !utf8.ValidString(p) {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

type FindingAdjudication struct {
	EncodingVersion           int                        `json:"encoding_version"`
	RunID                     RunID                      `json:"run_id"`
	Round                     int                        `json:"round"`
	Revision                  int                        `json:"revision"`
	PredecessorDigest         *Digest                    `json:"predecessor_digest"`
	Feedback                  *AdjudicationFeedback      `json:"feedback"`
	Decision                  *AdjudicationDecision      `json:"decision,omitempty"`
	FindingBatchDigest        Digest                     `json:"finding_batch_digest"`
	ApprovedSpecDigest        Digest                     `json:"approved_spec_digest"`
	InstructionSnapshotDigest Digest                     `json:"instruction_snapshot_digest"`
	ResolvedPolicyDigest      Digest                     `json:"resolved_policy_digest"`
	DecisionSurfaceDigest     Digest                     `json:"decision_surface_digest,omitempty"`
	Entries                   []FindingAdjudicationEntry `json:"entries"`
	CreatedAt                 time.Time                  `json:"created_at"`
	Digest                    Digest                     `json:"digest"`
}

type AdjudicationDecision struct {
	CommandID   string `json:"command_id"`
	ItemID      ItemID `json:"item_id"`
	ItemVersion int    `json:"item_version"`
}

func (d AdjudicationDecision) Validate() error {
	if d.CommandID == "" || d.ItemID == "" || d.ItemVersion < 1 {
		return ErrFindingAdjudicationInconsistent
	}
	return nil
}

type AdjudicationFeedback struct {
	InvocationID    InvocationID   `json:"invocation_id"`
	ConversationID  ConversationID `json:"conversation_id"`
	ThroughSequence int            `json:"through_sequence"`
	PrefixDigest    Digest         `json:"prefix_digest"`
}

func (f AdjudicationFeedback) Validate() error {
	if f.InvocationID == "" {
		return fmt.Errorf("adjudication feedback invocation_id: %w", ErrEmptyID)
	}
	if f.ConversationID == "" {
		return fmt.Errorf("adjudication feedback conversation_id: %w", ErrEmptyID)
	}
	if f.ThroughSequence < 1 {
		return fmt.Errorf("adjudication feedback through_sequence %d: %w", f.ThroughSequence, ErrNonPositiveSeq)
	}
	if !contentaddr.Valid(string(f.PrefixDigest)) {
		return fmt.Errorf("adjudication feedback prefix_digest %q: %w", f.PrefixDigest, ErrFindingAdjudicationInconsistent)
	}
	return nil
}

type canonicalFindingAdjudication struct {
	EncodingVersion           int                        `json:"encoding_version"`
	RunID                     RunID                      `json:"run_id"`
	Round                     int                        `json:"round"`
	FindingBatchDigest        Digest                     `json:"finding_batch_digest"`
	ApprovedSpecDigest        Digest                     `json:"approved_spec_digest"`
	InstructionSnapshotDigest Digest                     `json:"instruction_snapshot_digest"`
	ResolvedPolicyDigest      Digest                     `json:"resolved_policy_digest"`
	DecisionSurfaceDigest     Digest                     `json:"decision_surface_digest,omitempty"`
	Entries                   []FindingAdjudicationEntry `json:"entries"`
	CreatedAt                 time.Time                  `json:"created_at"`
}

type canonicalSuccessorFindingAdjudication struct {
	EncodingVersion           int                        `json:"encoding_version"`
	RunID                     RunID                      `json:"run_id"`
	Round                     int                        `json:"round"`
	Revision                  int                        `json:"revision"`
	PredecessorDigest         *Digest                    `json:"predecessor_digest"`
	Feedback                  *AdjudicationFeedback      `json:"feedback"`
	Decision                  *AdjudicationDecision      `json:"decision,omitempty"`
	FindingBatchDigest        Digest                     `json:"finding_batch_digest"`
	ApprovedSpecDigest        Digest                     `json:"approved_spec_digest"`
	InstructionSnapshotDigest Digest                     `json:"instruction_snapshot_digest"`
	ResolvedPolicyDigest      Digest                     `json:"resolved_policy_digest"`
	DecisionSurfaceDigest     Digest                     `json:"decision_surface_digest,omitempty"`
	Entries                   []FindingAdjudicationEntry `json:"entries"`
	CreatedAt                 time.Time                  `json:"created_at"`
}

type encodedFindingAdjudication struct {
	EncodingVersion           int                        `json:"encoding_version"`
	RunID                     RunID                      `json:"run_id"`
	Round                     int                        `json:"round"`
	FindingBatchDigest        Digest                     `json:"finding_batch_digest"`
	ApprovedSpecDigest        Digest                     `json:"approved_spec_digest"`
	InstructionSnapshotDigest Digest                     `json:"instruction_snapshot_digest"`
	ResolvedPolicyDigest      Digest                     `json:"resolved_policy_digest"`
	DecisionSurfaceDigest     Digest                     `json:"decision_surface_digest,omitempty"`
	Entries                   []FindingAdjudicationEntry `json:"entries"`
	CreatedAt                 time.Time                  `json:"created_at"`
	Digest                    Digest                     `json:"digest"`
}

type encodedSuccessorFindingAdjudication struct {
	EncodingVersion           int                        `json:"encoding_version"`
	RunID                     RunID                      `json:"run_id"`
	Round                     int                        `json:"round"`
	Revision                  int                        `json:"revision"`
	PredecessorDigest         *Digest                    `json:"predecessor_digest"`
	Feedback                  *AdjudicationFeedback      `json:"feedback"`
	Decision                  *AdjudicationDecision      `json:"decision,omitempty"`
	FindingBatchDigest        Digest                     `json:"finding_batch_digest"`
	ApprovedSpecDigest        Digest                     `json:"approved_spec_digest"`
	InstructionSnapshotDigest Digest                     `json:"instruction_snapshot_digest"`
	ResolvedPolicyDigest      Digest                     `json:"resolved_policy_digest"`
	DecisionSurfaceDigest     Digest                     `json:"decision_surface_digest,omitempty"`
	Entries                   []FindingAdjudicationEntry `json:"entries"`
	CreatedAt                 time.Time                  `json:"created_at"`
	Digest                    Digest                     `json:"digest"`
}

func NewFindingAdjudication(
	runID RunID,
	round int,
	approvedSpecDigest, instructionSnapshotDigest, resolvedPolicyDigest Digest,
	entries []FindingAdjudicationEntry,
	decisionSurfaceDigest Digest,
	createdAt time.Time,
) (FindingAdjudication, error) {
	return newFindingAdjudication(runID, round, approvedSpecDigest, instructionSnapshotDigest,
		resolvedPolicyDigest, entries, decisionSurfaceDigest, nil, createdAt)
}

func newFindingAdjudication(
	runID RunID, round int, approvedSpecDigest, instructionSnapshotDigest, resolvedPolicyDigest Digest,
	entries []FindingAdjudicationEntry, decisionSurfaceDigest Digest, decision *AdjudicationDecision, createdAt time.Time,
) (FindingAdjudication, error) {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b FindingAdjudicationEntry) int {
		return strings.Compare(string(a.FindingID), string(b.FindingID))
	})
	batchDigest, err := computeFindingBatchDigest(sorted)
	if err != nil {
		return FindingAdjudication{}, err
	}
	artifact := FindingAdjudication{
		EncodingVersion:           FindingAdjudicationEncodingVersion,
		RunID:                     runID,
		Round:                     round,
		Revision:                  1,
		Decision:                  decision,
		FindingBatchDigest:        batchDigest,
		ApprovedSpecDigest:        approvedSpecDigest,
		InstructionSnapshotDigest: instructionSnapshotDigest,
		ResolvedPolicyDigest:      resolvedPolicyDigest,
		DecisionSurfaceDigest:     decisionSurfaceDigest,
		Entries:                   sorted,
		CreatedAt:                 createdAt,
	}
	digest, err := artifact.ComputeDigest()
	if err != nil {
		return FindingAdjudication{}, err
	}
	artifact.Digest = digest
	if err := artifact.Validate(); err != nil {
		return FindingAdjudication{}, err
	}
	return artifact, nil
}

func NewSuccessorFindingAdjudication(
	prior FindingAdjudication,
	feedback AdjudicationFeedback,
	entries []FindingAdjudicationEntry,
	decisionSurfaceDigest Digest,
	createdAt time.Time,
) (FindingAdjudication, error) {
	if err := prior.Validate(); err != nil {
		return FindingAdjudication{}, fmt.Errorf("finding adjudication predecessor: %w", err)
	}
	if prior.Revision == math.MaxInt {
		return FindingAdjudication{}, fmt.Errorf("finding adjudication revision overflow: %w", ErrFindingAdjudicationInconsistent)
	}
	if err := feedback.Validate(); err != nil {
		return FindingAdjudication{}, err
	}
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b FindingAdjudicationEntry) int {
		return strings.Compare(string(a.FindingID), string(b.FindingID))
	})
	batchDigest, err := computeFindingBatchDigest(sorted)
	if err != nil {
		return FindingAdjudication{}, err
	}
	if batchDigest != prior.FindingBatchDigest {
		return FindingAdjudication{}, fmt.Errorf("finding adjudication successor batch %q, predecessor has %q: %w",
			batchDigest, prior.FindingBatchDigest, ErrFindingAdjudicationInconsistent)
	}
	predecessor := prior.Digest
	artifact := FindingAdjudication{
		EncodingVersion:           FindingAdjudicationEncodingVersion,
		RunID:                     prior.RunID,
		Round:                     prior.Round,
		Revision:                  prior.Revision + 1,
		PredecessorDigest:         &predecessor,
		Feedback:                  &feedback,
		FindingBatchDigest:        batchDigest,
		ApprovedSpecDigest:        prior.ApprovedSpecDigest,
		InstructionSnapshotDigest: prior.InstructionSnapshotDigest,
		ResolvedPolicyDigest:      prior.ResolvedPolicyDigest,
		DecisionSurfaceDigest:     decisionSurfaceDigest,
		Entries:                   sorted,
		CreatedAt:                 createdAt,
	}
	digest, err := artifact.ComputeDigest()
	if err != nil {
		return FindingAdjudication{}, err
	}
	artifact.Digest = digest
	if err := artifact.Validate(); err != nil {
		return FindingAdjudication{}, err
	}
	return artifact, nil
}

func computeFindingBatchDigest(entries []FindingAdjudicationEntry) (Digest, error) {
	ids := make([]FindingID, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.FindingID)
	}
	body, err := json.Marshal(ids)
	if err != nil {
		return "", fmt.Errorf("finding batch digest: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (a FindingAdjudication) Validate() error {
	if a.EncodingVersion != FindingAdjudicationEncodingVersion {
		return fmt.Errorf("finding adjudication encoding_version %d: %w", a.EncodingVersion, ErrFindingAdjudicationInconsistent)
	}
	if a.RunID == "" {
		return fmt.Errorf("finding adjudication run_id: %w", ErrEmptyID)
	}
	if a.Round < 1 {
		return fmt.Errorf("finding adjudication round %d: %w", a.Round, ErrNonPositive)
	}
	if a.Revision < 1 {
		return fmt.Errorf("finding adjudication revision %d: %w", a.Revision, ErrFindingAdjudicationInconsistent)
	}
	if a.Revision == 1 {
		if a.PredecessorDigest != nil || a.Feedback != nil {
			return fmt.Errorf("finding adjudication initial revision provenance: %w", ErrFindingAdjudicationInconsistent)
		}
	} else {
		if a.PredecessorDigest == nil || !contentaddr.Valid(string(*a.PredecessorDigest)) || (a.Feedback == nil) == (a.Decision == nil) {
			return fmt.Errorf("finding adjudication successor revision provenance: %w", ErrFindingAdjudicationInconsistent)
		}
		if a.Feedback != nil {
			if err := a.Feedback.Validate(); err != nil {
				return err
			}
		}
	}
	if a.Decision != nil {
		if err := a.Decision.Validate(); err != nil {
			return err
		}
		if a.Decision.ItemID != ProductionFindingAdjudicationItemID(a.RunID, a.Round, 1) {
			return ErrFindingAdjudicationInconsistent
		}
	}
	for label, digest := range map[string]Digest{
		"approved_spec_digest":        a.ApprovedSpecDigest,
		"instruction_snapshot_digest": a.InstructionSnapshotDigest,
		"resolved_policy_digest":      a.ResolvedPolicyDigest,
	} {
		if !contentaddr.Valid(string(digest)) {
			return fmt.Errorf("finding adjudication %s %q: %w", label, digest, ErrFindingAdjudicationInconsistent)
		}
	}
	if a.DecisionSurfaceDigest != "" && !contentaddr.Valid(string(a.DecisionSurfaceDigest)) {
		return fmt.Errorf("finding adjudication decision_surface_digest %q: %w",
			a.DecisionSurfaceDigest, ErrFindingAdjudicationInconsistent)
	}
	if len(a.Entries) == 0 {
		return fmt.Errorf("finding adjudication entries: %w", ErrFindingAdjudicationInconsistent)
	}
	for i, entry := range a.Entries {
		if entry.Producer == AdjudicationProducerHuman && a.Decision == nil {
			return ErrFindingAdjudicationInconsistent
		}
		if err := entry.Validate(); err != nil {
			return err
		}
		if i > 0 && entry.FindingID <= a.Entries[i-1].FindingID {
			return fmt.Errorf("finding adjudication entry %q order: %w", entry.FindingID, ErrFindingsNotCanonical)
		}
	}
	computedBatch, err := computeFindingBatchDigest(a.Entries)
	if err != nil {
		return err
	}
	if a.FindingBatchDigest != computedBatch {
		return fmt.Errorf("finding adjudication batch digest %q, content resolves to %q: %w",
			a.FindingBatchDigest, computedBatch, ErrFindingAdjudicationInconsistent)
	}
	if a.CreatedAt.IsZero() {
		return fmt.Errorf("finding adjudication created_at: %w", ErrMissingTimestamp)
	}
	if a.CreatedAt.Location() != time.UTC {
		return fmt.Errorf("finding adjudication created_at: %w", ErrTimestampNotUTC)
	}
	if !contentaddr.Valid(string(a.Digest)) {
		return fmt.Errorf("finding adjudication digest %q: %w", a.Digest, ErrFindingAdjudicationDigestMismatch)
	}
	computed, err := a.ComputeDigest()
	if err != nil {
		return err
	}
	if a.Digest != computed {
		return fmt.Errorf("finding adjudication digest %q, content resolves to %q: %w",
			a.Digest, computed, ErrFindingAdjudicationDigestMismatch)
	}
	return nil
}

func (a FindingAdjudication) AuthorizesFinalDisposition(
	findingID FindingID, disposition ReviewDisposition,
) error {
	if err := a.Validate(); err != nil {
		return err
	}
	var route AdjudicationRoute
	switch disposition {
	case ReviewDispositionDeclined:
		route = RouteDecline
	case ReviewDispositionDeferred:
		route = RouteDefer
	case ReviewDispositionFixed:
		return fmt.Errorf("finding %q disposition %q: %w",
			findingID, disposition, ErrInvalidDispositionAdjudication)
	}
	for _, entry := range a.Entries {
		if entry.FindingID != findingID {
			continue
		}
		if err := validAdjudicationRow(entry.GoalRelationship, entry.Compatibility, route); err != nil {
			return fmt.Errorf("finding %q disposition %q: %w",
				findingID, disposition, ErrInvalidDispositionAdjudication)
		}
		return nil
	}
	return fmt.Errorf("finding %q absent from adjudication artifact: %w",
		findingID, ErrInvalidDispositionAdjudication)
}

func (a FindingAdjudication) canonical() any {
	initial := canonicalFindingAdjudication{
		EncodingVersion:           a.EncodingVersion,
		RunID:                     a.RunID,
		Round:                     a.Round,
		FindingBatchDigest:        a.FindingBatchDigest,
		ApprovedSpecDigest:        a.ApprovedSpecDigest,
		InstructionSnapshotDigest: a.InstructionSnapshotDigest,
		ResolvedPolicyDigest:      a.ResolvedPolicyDigest,
		DecisionSurfaceDigest:     a.DecisionSurfaceDigest,
		Entries:                   a.Entries,
		CreatedAt:                 a.CreatedAt,
	}
	if a.Revision == 1 && a.PredecessorDigest == nil && a.Feedback == nil && a.Decision == nil {
		return initial
	}
	return canonicalSuccessorFindingAdjudication{
		EncodingVersion:           a.EncodingVersion,
		RunID:                     a.RunID,
		Round:                     a.Round,
		Revision:                  a.Revision,
		PredecessorDigest:         a.PredecessorDigest,
		Feedback:                  a.Feedback,
		Decision:                  a.Decision,
		FindingBatchDigest:        a.FindingBatchDigest,
		ApprovedSpecDigest:        a.ApprovedSpecDigest,
		InstructionSnapshotDigest: a.InstructionSnapshotDigest,
		ResolvedPolicyDigest:      a.ResolvedPolicyDigest,
		DecisionSurfaceDigest:     a.DecisionSurfaceDigest,
		Entries:                   a.Entries,
		CreatedAt:                 a.CreatedAt,
	}
}

func (a FindingAdjudication) MarshalJSON() ([]byte, error) {
	if a.Revision == 1 && a.PredecessorDigest == nil && a.Feedback == nil && a.Decision == nil {
		return json.Marshal(encodedFindingAdjudication{
			EncodingVersion: a.EncodingVersion, RunID: a.RunID, Round: a.Round,
			FindingBatchDigest: a.FindingBatchDigest, ApprovedSpecDigest: a.ApprovedSpecDigest,
			InstructionSnapshotDigest: a.InstructionSnapshotDigest, ResolvedPolicyDigest: a.ResolvedPolicyDigest,
			DecisionSurfaceDigest: a.DecisionSurfaceDigest,
			Entries:               a.Entries, CreatedAt: a.CreatedAt, Digest: a.Digest,
		})
	}
	return json.Marshal(encodedSuccessorFindingAdjudication(a))
}

func (a *FindingAdjudication) UnmarshalJSON(body []byte) error {
	type wireFindingAdjudication struct {
		EncodingVersion           int                        `json:"encoding_version"`
		RunID                     RunID                      `json:"run_id"`
		Round                     int                        `json:"round"`
		Revision                  json.RawMessage            `json:"revision"`
		PredecessorDigest         json.RawMessage            `json:"predecessor_digest"`
		Feedback                  json.RawMessage            `json:"feedback"`
		Decision                  *AdjudicationDecision      `json:"decision"`
		FindingBatchDigest        Digest                     `json:"finding_batch_digest"`
		ApprovedSpecDigest        Digest                     `json:"approved_spec_digest"`
		InstructionSnapshotDigest Digest                     `json:"instruction_snapshot_digest"`
		ResolvedPolicyDigest      Digest                     `json:"resolved_policy_digest"`
		DecisionSurfaceDigest     Digest                     `json:"decision_surface_digest"`
		Entries                   []FindingAdjudicationEntry `json:"entries"`
		CreatedAt                 time.Time                  `json:"created_at"`
		Digest                    Digest                     `json:"digest"`
	}
	var wire wireFindingAdjudication
	if err := strictjson.Decode(body, &wire, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		return err
	}
	*a = FindingAdjudication{
		Decision:        wire.Decision,
		EncodingVersion: wire.EncodingVersion, RunID: wire.RunID, Round: wire.Round,
		FindingBatchDigest: wire.FindingBatchDigest, ApprovedSpecDigest: wire.ApprovedSpecDigest,
		InstructionSnapshotDigest: wire.InstructionSnapshotDigest, ResolvedPolicyDigest: wire.ResolvedPolicyDigest,
		DecisionSurfaceDigest: wire.DecisionSurfaceDigest,
		Entries:               wire.Entries, CreatedAt: wire.CreatedAt, Digest: wire.Digest,
	}
	if len(wire.Revision) == 0 && len(wire.PredecessorDigest) == 0 && len(wire.Feedback) == 0 && wire.Decision == nil {
		a.Revision = 1
		return nil
	}
	if len(wire.Revision) > 0 {
		if err := json.Unmarshal(wire.Revision, &a.Revision); err != nil {
			return fmt.Errorf("finding adjudication revision: %w", err)
		}
	}
	if len(wire.PredecessorDigest) > 0 {
		if err := json.Unmarshal(wire.PredecessorDigest, &a.PredecessorDigest); err != nil {
			return fmt.Errorf("finding adjudication predecessor_digest: %w", err)
		}
	}
	if len(wire.Feedback) > 0 && (wire.Decision == nil || string(wire.Feedback) != "null") {
		var feedback AdjudicationFeedback
		if err := strictjson.Decode(wire.Feedback, &feedback,
			strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
			return fmt.Errorf("finding adjudication feedback: %w", err)
		}
		a.Feedback = &feedback
	}
	return nil
}

func (a FindingAdjudication) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(a.canonical())
	if err != nil {
		return "", fmt.Errorf("finding adjudication canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (a FindingAdjudication) Encode() ([]byte, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("finding adjudication encode: %w", err)
	}
	if len(body) > MaxFindingAdjudicationBytes {
		return nil, fmt.Errorf("finding adjudication encode: got %d bytes, limit %d: %w",
			len(body), MaxFindingAdjudicationBytes, ErrFindingAdjudicationOversized)
	}
	return body, nil
}

func DecodeFindingAdjudication(body []byte) (FindingAdjudication, error) {
	var artifact FindingAdjudication
	if err := strictjson.Decode(body, &artifact, strictjson.RejectInvalidUTF8, MaxFindingAdjudicationBytes); err != nil {
		return FindingAdjudication{}, fmt.Errorf("finding adjudication decode: %w", err)
	}
	if err := artifact.Validate(); err != nil {
		return FindingAdjudication{}, err
	}
	return artifact, nil
}
