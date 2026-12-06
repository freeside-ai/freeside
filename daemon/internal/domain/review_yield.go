package domain

import (
	"fmt"
	"slices"
)

type ReviewRoundDiffMetrics struct {
	Cumulative DiffStats `json:"cumulative"`
	Round      DiffStats `json:"round"`
}

func (m ReviewRoundDiffMetrics) Validate() error {
	if err := m.Cumulative.Validate(); err != nil {
		return fmt.Errorf("review round diff metrics cumulative: %w: %w",
			err, ErrReviewYieldHistoryInconsistent)
	}
	if err := m.Round.Validate(); err != nil {
		return fmt.Errorf("review round diff metrics round: %w: %w",
			err, ErrReviewYieldHistoryInconsistent)
	}
	if m.Cumulative.HeadSHA != m.Round.HeadSHA {
		return fmt.Errorf("review round diff metrics heads %q and %q: %w",
			m.Cumulative.HeadSHA, m.Round.HeadSHA, ErrReviewYieldHistoryInconsistent)
	}
	if m.Cumulative.BaseSHA == m.Round.BaseSHA && m.Cumulative != m.Round {
		return fmt.Errorf("review round diff metrics disagree over %q..%q: %w",
			m.Round.BaseSHA, m.Round.HeadSHA, ErrReviewYieldHistoryInconsistent)
	}
	return nil
}

type ReviewYieldRound struct {
	Round             int                     `json:"round"`
	FindingsIngested  int                     `json:"findings_ingested"`
	NewFindings       int                     `json:"new_findings"`
	RecurringFindings int                     `json:"recurring_findings"`
	Fixed             int                     `json:"fixed"`
	Declined          int                     `json:"declined"`
	Deferred          int                     `json:"deferred"`
	Outcome           ReviewOutcome           `json:"outcome"`
	DiffMetrics       *ReviewRoundDiffMetrics `json:"diff_metrics,omitempty"`
	DriftVerdict      *DriftVerdict           `json:"drift_verdict,omitempty"`
}

type ReviewYieldHistory struct {
	Rounds          []ReviewYieldRound `json:"rounds"`
	TerminalOutcome ReviewOutcome      `json:"terminal_outcome"`
}

func cloneReviewYieldRounds(rounds []ReviewYieldRound) []ReviewYieldRound {
	cloned := slices.Clone(rounds)
	for index := range cloned {
		if metrics := cloned[index].DiffMetrics; metrics != nil {
			detached := *metrics
			cloned[index].DiffMetrics = &detached
		}
		if verdict := cloned[index].DriftVerdict; verdict != nil {
			detached := *verdict
			cloned[index].DriftVerdict = &detached
		}
	}
	return cloned
}

func NewReviewYieldHistory(history ReviewYieldHistory) (ReviewYieldHistory, error) {
	history.Rounds = cloneReviewYieldRounds(history.Rounds)
	if err := history.Validate(); err != nil {
		return ReviewYieldHistory{}, err
	}
	return history, nil
}

func (h ReviewYieldHistory) Validate() error {
	if len(h.Rounds) == 0 {
		return fmt.Errorf("review yield rounds: %w", ErrReviewYieldHistoryInconsistent)
	}
	previousRound := 0
	for idx, round := range h.Rounds {
		if round.Round < 1 || round.Round <= previousRound {
			return fmt.Errorf("review yield round %d position %d: %w",
				round.Round, idx, ErrReviewYieldHistoryInconsistent)
		}
		if round.FindingsIngested < 0 || round.NewFindings < 0 ||
			round.RecurringFindings < 0 || round.Fixed < 0 ||
			round.Declined < 0 || round.Deferred < 0 {
			return fmt.Errorf("review yield round %d counts: %w",
				round.Round, ErrReviewYieldHistoryInconsistent)
		}
		if round.NewFindings+round.RecurringFindings != round.FindingsIngested ||
			round.Fixed+round.Declined+round.Deferred > round.FindingsIngested ||
			(round.Round == 1 && round.RecurringFindings != 0) {
			return fmt.Errorf("review yield round %d totals: %w",
				round.Round, ErrReviewYieldHistoryInconsistent)
		}
		if !round.Outcome.valid() ||
			(round.Outcome == ReviewClean) != (round.FindingsIngested == 0) {
			return fmt.Errorf("review yield round %d outcome %q: %w",
				round.Round, round.Outcome, ErrReviewYieldHistoryInconsistent)
		}
		if round.DiffMetrics != nil {
			if err := round.DiffMetrics.Validate(); err != nil {
				return fmt.Errorf("review yield round %d: %w", round.Round, err)
			}
		}
		if round.DriftVerdict != nil {
			if !round.DriftVerdict.valid() {
				return fmt.Errorf("review yield round %d drift verdict %q: %w",
					round.Round, *round.DriftVerdict, ErrReviewYieldHistoryInconsistent)
			}
			if idx == len(h.Rounds)-1 {
				return fmt.Errorf("review yield last round %d carries a drift verdict: %w",
					round.Round, ErrReviewYieldHistoryInconsistent)
			}
		}
		previousRound = round.Round
	}
	if !h.TerminalOutcome.valid() || h.TerminalOutcome != h.Rounds[len(h.Rounds)-1].Outcome {
		return fmt.Errorf("review yield terminal outcome %q: %w",
			h.TerminalOutcome, ErrReviewYieldHistoryInconsistent)
	}
	return nil
}
