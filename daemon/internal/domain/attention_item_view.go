package domain

import (
	"fmt"
	"time"
)

type AttentionItemView struct {
	ItemID                ItemID
	DecisionSurfaceDigest Digest
	FirstOpenedAt         time.Time
}

func (v AttentionItemView) Validate() error {
	if v.ItemID == "" {
		return fmt.Errorf("attention item view item_id: %w", ErrEmptyID)
	}
	if !isSHA256Digest(string(v.DecisionSurfaceDigest)) {
		return fmt.Errorf("attention item view %s decision_surface_digest %q: %w",
			v.ItemID, v.DecisionSurfaceDigest, ErrInvalidDigest)
	}
	return requireUTC(v.FirstOpenedAt, fmt.Sprintf("attention item view %s first_opened_at", v.ItemID))
}
