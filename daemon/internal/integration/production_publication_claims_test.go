package integration_test

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestImageCheckRefusesBeforeAnUnreadableAdmittedProfileBlocks(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	staleAdmittedTrustProfile(t, p)
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(p.ctx, "production-rebuild-image/"+string(p.runID)+"/"+p.replay.HeadSHA,
			"production_rebuild_intent", []byte(`{}`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	result, err := p.reconcileLanes()
	if !errors.Is(err, domain.ErrParentKeyMismatch) || result.BlockedItemsCreated != 0 {
		t.Fatalf("a forged rebuild row beside an unreadable profile = %#v, %v; want the image refusal, not a trust block",
			result, err)
	}
	if _, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("blocked item = %v, want none", err)
	}
}
