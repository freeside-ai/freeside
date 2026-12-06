package domain

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

func ReviewDisputeRoutes(finding Finding, declaredPaths []string, handBackComment bool) []AdjudicationRoute {
	routes := []AdjudicationRoute{RouteDecline, RouteDefer}
	located := finding.Location != nil && canonicalRepoPath(finding.Location.Path) &&
		pathfold.MatchAny(declaredPaths, finding.Location.Path, false)
	wholeScope := handBackComment && finding.Location == nil &&
		HandBackCommentCompatibility(declaredPaths) == CompatibilityAllowed
	if located || wholeScope {
		routes = append([]AdjudicationRoute{RouteRemediate}, routes...)
	}
	return routes
}

func DisputedFindingAdjudicationFor(
	entry *FindingAdjudicationEntry, threshold DispatchThreshold,
) (*DisputedFindingAdjudication, error) {
	if entry == nil || (entry.Producer != AdjudicationProducerModel &&
		entry.Producer != AdjudicationProducerEngineModel) {
		return nil, nil
	}
	accepted, err := entry.Accepted(threshold)
	if err != nil {
		return nil, err
	}
	var lean *AdjudicationRoute
	switch {
	case entry.ProposedRoute != nil:
		value := *entry.ProposedRoute
		lean = &value
	case entry.Route != RouteParkUnknown:
		value := entry.Route
		lean = &value
	}
	return &DisputedFindingAdjudication{
		Lean: lean, Confidence: *entry.Confidence, Rationale: entry.Rationale,
		BelowThreshold: !accepted,
	}, nil
}

func DisputedFindingAdjudicationIn(
	artifact *FindingAdjudication, findingID FindingID, threshold DispatchThreshold,
) (*DisputedFindingAdjudication, error) {
	if artifact == nil {
		return nil, nil
	}
	for index := range artifact.Entries {
		if artifact.Entries[index].FindingID == findingID {
			return DisputedFindingAdjudicationFor(&artifact.Entries[index], threshold)
		}
	}
	return nil, nil
}

func FindingDismissalNeedsPerson(finding Finding) bool {
	if finding.Severity == FindingSeverityP0 || finding.Severity == FindingSeverityP1 {
		return true
	}
	return finding.External != nil &&
		(finding.Severity == "" || ExternalCommentLabeledBlocking(finding.Message))
}

func FindingNeedsPerson(entry FindingAdjudicationEntry, finding Finding, threshold DispatchThreshold) (bool, error) {
	accepted, err := entry.Accepted(threshold)
	if err != nil {
		return false, err
	}
	if !accepted || entry.Route == RouteDispute {
		return true, nil
	}
	if entry.Route == RouteDecline || entry.Route == RouteDefer {
		return FindingDismissalNeedsPerson(finding), nil
	}
	return false, nil
}

func SettledDisputeRouteIn(
	artifact *FindingAdjudication, finding Finding, threshold DispatchThreshold,
) (*AdjudicationRoute, error) {
	if artifact == nil {
		return nil, nil
	}
	index := slices.IndexFunc(artifact.Entries, func(entry FindingAdjudicationEntry) bool {
		return entry.FindingID == finding.ID
	})
	if index < 0 {
		return nil, nil
	}
	entry := artifact.Entries[index]
	needsPerson, err := FindingNeedsPerson(entry, finding, threshold)
	if err != nil || needsPerson || entry.Route.ParksRun() {
		return nil, err
	}
	route := entry.Route
	return &route, nil
}

func ReviewDisputeBindingMatches(stored, derived *ReviewDisputeBinding) bool {
	if stored == nil || derived == nil {
		return stored == derived
	}
	comparable := *derived
	comparable.Findings = slices.Clone(derived.Findings)
	for index := range comparable.Findings {
		if index < len(stored.Findings) && stored.Findings[index].Adjudication == nil {
			comparable.Findings[index].Adjudication = nil
		}
	}
	return reflect.DeepEqual(stored, &comparable)
}

const HumanAdjudicationRationale = "Human decision recorded."

const MaxHumanAdjudicationReasonBytes = 2048

func NewHumanAdjudicationEntry(id FindingID, route AdjudicationRoute, reason string) (FindingAdjudicationEntry, error) {
	entry := FindingAdjudicationEntry{
		FindingID: id, Producer: AdjudicationProducerHuman,
		Route: route, Rationale: HumanAdjudicationRationale,
	}
	switch route {
	case RouteRemediate:
		compatibility := CompatibilityAllowed
		entry.GoalRelationship, entry.Compatibility = GoalRequired, &compatibility
	case RouteDecline:
		entry.GoalRelationship = GoalContradictory
	case RouteDefer:
		entry.GoalRelationship = GoalAdjacent
	default:
		return FindingAdjudicationEntry{}, ErrInvalidAdjudicationRoute
	}
	if reason != "" {
		if route == RouteRemediate || !ValidHumanAdjudicationReason(reason) {
			return FindingAdjudicationEntry{}, ErrInvalidHumanAdjudicationReason
		}
		entry.Rationale = reason
	}
	return entry, entry.Validate()
}

func ValidHumanAdjudicationReason(reason string) bool {
	return reason != "" && strings.TrimSpace(reason) == reason && utf8.ValidString(reason) &&
		len(reason) <= MaxHumanAdjudicationReasonBytes
}

func (e FindingAdjudicationEntry) HumanReason() string {
	if e.Producer != AdjudicationProducerHuman || e.Rationale == HumanAdjudicationRationale {
		return ""
	}
	return e.Rationale
}

func NewHumanFindingAdjudication(runID RunID, round int, spec, instruction, policy Digest,
	entries []FindingAdjudicationEntry, decision AdjudicationDecision, createdAt time.Time,
) (FindingAdjudication, error) {
	return newFindingAdjudication(runID, round, spec, instruction, policy, entries, "", &decision, createdAt)
}

func NewHumanSuccessorFindingAdjudication(prior FindingAdjudication,
	entries []FindingAdjudicationEntry, decision AdjudicationDecision, createdAt time.Time,
) (FindingAdjudication, error) {
	if err := prior.Validate(); err != nil {
		return FindingAdjudication{}, err
	}
	if prior.Revision == math.MaxInt {
		return FindingAdjudication{}, ErrFindingAdjudicationInconsistent
	}
	artifact := prior
	artifact.Revision++
	predecessor := prior.Digest
	artifact.PredecessorDigest, artifact.Feedback, artifact.Decision = &predecessor, nil, &decision
	artifact.CreatedAt, artifact.DecisionSurfaceDigest = createdAt, ""
	artifact.Entries = slices.Clone(entries)
	slices.SortFunc(artifact.Entries, func(a, b FindingAdjudicationEntry) int {
		return strings.Compare(string(a.FindingID), string(b.FindingID))
	})
	batch, err := computeFindingBatchDigest(artifact.Entries)
	if err != nil {
		return FindingAdjudication{}, err
	}
	if batch != prior.FindingBatchDigest {
		return FindingAdjudication{}, ErrFindingAdjudicationInconsistent
	}
	artifact.Digest, err = artifact.ComputeDigest()
	if err != nil {
		return FindingAdjudication{}, err
	}
	return artifact, artifact.Validate()
}
