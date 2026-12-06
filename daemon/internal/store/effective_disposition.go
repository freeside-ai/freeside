package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type EffectiveFindingDisposition struct {
	Stored       domain.ReviewDispositionRecord
	Effective    domain.ReviewDisposition
	Supersession *domain.FindingDispositionSupersession
}

func (tx *ReadTx) EffectiveFindingDispositions(
	ctx context.Context, runID domain.RunID, throughRound int,
) ([]EffectiveFindingDisposition, error) {
	if throughRound < 1 {
		return nil, fmt.Errorf("effective finding dispositions %q through round %d: %w",
			runID, throughRound, domain.ErrNonPositive)
	}
	dispositions, err := tx.ListFindingDispositions(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("effective finding dispositions %q: %w", runID, err)
	}
	supersessions, err := tx.ListFindingDispositionSupersessions(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("effective finding dispositions %q: %w", runID, err)
	}
	return resolveEffectiveDispositions(dispositions, supersessions, throughRound), nil
}

func resolveEffectiveDispositions(
	dispositions []domain.ReviewDispositionRecord,
	supersessions []domain.FindingDispositionSupersession,
	throughRound int,
) []EffectiveFindingDisposition {
	latest := make(map[domain.FindingID]domain.ReviewDispositionRecord)
	for _, disposition := range dispositions {
		if disposition.Round > throughRound {
			continue
		}
		if current, ok := latest[disposition.FindingID]; !ok || disposition.Round > current.Round {
			latest[disposition.FindingID] = disposition
		}
	}
	out := make([]EffectiveFindingDisposition, 0, len(latest))
	for _, stored := range latest {
		effective := EffectiveFindingDisposition{Stored: stored, Effective: stored.Disposition}
		for _, supersession := range supersessions {
			if supersession.FindingID == stored.FindingID && supersession.SupersededRound == stored.Round &&
				supersession.ReversingRound <= throughRound {
				effective.Effective = domain.ReviewDispositionDeclined
				effective.Supersession = &supersession
			}
		}
		out = append(out, effective)
	}
	slices.SortFunc(out, func(a, b EffectiveFindingDisposition) int {
		return strings.Compare(string(a.Stored.FindingID), string(b.Stored.FindingID))
	})
	return out
}
