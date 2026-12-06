package comprehension

import (
	"sort"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type DecidedCommand struct {
	Command      domain.Command
	ItemType     domain.AttentionType
	DecidedAt    time.Time
	SubjectRunID domain.RunID
}

var approvingActions = map[domain.Action]bool{
	domain.ActionApprove:                true,
	domain.ActionAcceptRecommendedRoute: true,
	domain.ActionChooseAlternativeRoute: true,
	domain.ActionAdjudicateFindings:     true,
	domain.ActionStart:                  true,
	domain.ActionStartWithChanges:       true,
	domain.ActionFinishNow:              true,
	domain.ActionApplyThenFinish:        true,
	domain.ActionContinueUnderPolicy:    true,
}

var returningActions = map[domain.Action]bool{
	domain.ActionRequestChanges: true,
	domain.ActionReturnToAgent:  true,
	domain.ActionStop:           true,
}

var nonConcludingActions = map[domain.Action]bool{
	domain.ActionOpenPR:              true,
	domain.ActionMarkSeen:            true,
	domain.ActionAcknowledge:         true,
	domain.ActionInspectTrustFailure: true,
	domain.ActionRunDoctor:           true,
	domain.ActionDiscuss:             true,
	domain.ActionSnooze:              true,
	domain.ActionConvertToPolicy:     true,
}

type Measures struct {
	OpenToDecision []OpenToDecisionByType `json:"open_to_decision"`
	Reversal       ReversalRate           `json:"reversal"`
	DrillDown      DrillDownRate          `json:"drill_down"`
	Overrides      []OverrideStratum      `json:"overrides"`
	DefectCount    int                    `json:"defect_count"`
}

type OpenToDecisionByType struct {
	ItemType      domain.AttentionType `json:"item_type"`
	Samples       int                  `json:"samples"`
	MedianSeconds float64              `json:"median_seconds"`
}

type ReversalRate struct {
	Approvals int `json:"approvals"`
	Reversed  int `json:"reversed"`
}

type DrillDownRate struct {
	DecidedItems int `json:"decided_items"`
	DrilledDown  int `json:"drilled_down"`
}

type OverrideStratum struct {
	ItemType           domain.AttentionType        `json:"item_type"`
	Source             domain.RecommendationSource `json:"recommendation_source"`
	Decisions          int                         `json:"decisions"`
	VoluntaryOverrides int                         `json:"voluntary_overrides"`
	ForcedOverrides    int                         `json:"forced_overrides"`
	Unclassified       int                         `json:"unclassified"`
}

func Compute(
	events []domain.ComprehensionEvent,
	surfaces []domain.DecisionActionSurface,
	decided []DecidedCommand,
	defects []domain.ComprehensionDefect,
) Measures {
	return Measures{
		OpenToDecision: openToDecision(events, decided),
		Reversal:       reversalRate(events, decided),
		DrillDown:      drillDownRate(events, decided),
		Overrides:      overrideRates(events, surfaces, decided),
		DefectCount:    len(defects),
	}
}

func earliestByKind(events []domain.ComprehensionEvent, kind domain.ComprehensionEventKind) map[domain.ItemID]time.Time {
	out := map[domain.ItemID]time.Time{}
	for _, e := range events {
		if e.Kind != kind {
			continue
		}
		if prev, ok := out[e.ItemID]; !ok || e.OccurredAt.Before(prev) {
			out[e.ItemID] = e.OccurredAt
		}
	}
	return out
}

func openToDecision(events []domain.ComprehensionEvent, decided []DecidedCommand) []OpenToDecisionByType {
	opened := earliestByKind(events, domain.ComprehensionCardOpened)
	type sample struct {
		itemType  domain.AttentionType
		decidedAt time.Time
	}
	perItem := map[domain.ItemID]sample{}
	for _, d := range decided {
		if d.DecidedAt.IsZero() {
			continue
		}
		if _, ok := perItem[d.Command.ItemID]; !ok {
			perItem[d.Command.ItemID] = sample{itemType: d.ItemType, decidedAt: d.DecidedAt}
		}
	}
	durations := map[domain.AttentionType][]float64{}
	for itemID, s := range perItem {
		openedAt, ok := opened[itemID]
		if !ok || !openedAt.Before(s.decidedAt) {
			continue
		}
		durations[s.itemType] = append(durations[s.itemType], s.decidedAt.Sub(openedAt).Seconds())
	}
	out := make([]OpenToDecisionByType, 0, len(durations))
	for itemType, ds := range durations {
		out = append(out, OpenToDecisionByType{
			ItemType: itemType, Samples: len(ds), MedianSeconds: median(ds),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ItemType < out[j].ItemType })
	return out
}

func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

func reversalRate(events []domain.ComprehensionEvent, decided []DecidedCommand) ReversalRate {
	opened := earliestByKind(events, domain.ComprehensionCardOpened)
	byRun := map[domain.RunID][]DecidedCommand{}
	for _, d := range decided {
		if d.SubjectRunID == "" {
			continue
		}
		byRun[d.SubjectRunID] = append(byRun[d.SubjectRunID], d)
	}
	var rate ReversalRate
	for _, group := range byRun {
		sort.Slice(group, func(i, j int) bool {
			if !group[i].DecidedAt.Equal(group[j].DecidedAt) {
				return group[i].DecidedAt.Before(group[j].DecidedAt)
			}
			return group[i].Command.CommandID < group[j].Command.CommandID
		})
		for i, d := range group {
			if !approvingActions[d.Command.Action] {
				continue
			}
			if _, ok := opened[d.Command.ItemID]; !ok {
				continue
			}
			rate.Approvals++
			for _, later := range group[i+1:] {
				if later.DecidedAt.After(d.DecidedAt) && returningActions[later.Command.Action] {
					rate.Reversed++
					break
				}
			}
		}
	}
	return rate
}

func drillDownRate(events []domain.ComprehensionEvent, decided []DecidedCommand) DrillDownRate {
	opened := earliestByKind(events, domain.ComprehensionCardOpened)
	drill := earliestByKind(events, domain.ComprehensionDrillDownOpened)
	decidedAt := map[domain.ItemID]time.Time{}
	for _, d := range decided {
		if d.DecidedAt.IsZero() {
			continue
		}
		if _, ok := opened[d.Command.ItemID]; !ok {
			continue
		}
		if prev, ok := decidedAt[d.Command.ItemID]; !ok || d.DecidedAt.Before(prev) {
			decidedAt[d.Command.ItemID] = d.DecidedAt
		}
	}
	var rate DrillDownRate
	for itemID, decided := range decidedAt {
		rate.DecidedItems++
		if drilledAt, ok := drill[itemID]; ok && drilledAt.Before(decided) {
			rate.DrilledDown++
		}
	}
	return rate
}

func overrideRates(events []domain.ComprehensionEvent, surfaces []domain.DecisionActionSurface, decided []DecidedCommand) []OverrideStratum {
	opened := earliestByKind(events, domain.ComprehensionCardOpened)
	byDigest := map[domain.Digest]domain.DecisionActionSurface{}
	for _, s := range surfaces {
		byDigest[s.Digest] = s
	}
	type key struct {
		itemType domain.AttentionType
		source   domain.RecommendationSource
	}
	strata := map[key]*OverrideStratum{}
	stratum := func(k key) *OverrideStratum {
		if s, ok := strata[k]; ok {
			return s
		}
		s := &OverrideStratum{ItemType: k.itemType, Source: k.source}
		strata[k] = s
		return s
	}
	for _, d := range decided {
		ev := d.Command.DecisionEvidence
		if ev == nil || ev.RecommendedAction == nil || ev.RecommendationSource == nil {
			continue
		}
		if nonConcludingActions[d.Command.Action] {
			continue
		}
		if _, ok := opened[d.Command.ItemID]; !ok {
			continue
		}
		s := stratum(key{itemType: d.ItemType, source: *ev.RecommendationSource})
		surface, ok := byDigest[ev.ActionSurfaceDigest]
		if ev.ActionSurfaceDigest == "" || !ok ||
			surface.DeviceID != d.Command.DeviceID || !surface.Offers(d.Command.Action) {
			s.Unclassified++
			continue
		}
		s.Decisions++
		if d.Command.Action == *ev.RecommendedAction {
			continue
		}
		if surface.Offers(*ev.RecommendedAction) {
			s.VoluntaryOverrides++
		} else {
			s.ForcedOverrides++
		}
	}
	out := make([]OverrideStratum, 0, len(strata))
	for _, s := range strata {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ItemType != out[j].ItemType {
			return out[i].ItemType < out[j].ItemType
		}
		return out[i].Source < out[j].Source
	})
	return out
}
