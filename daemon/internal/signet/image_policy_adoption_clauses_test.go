package signet_test

import (
	"context"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestApprovingAnAdoptionCardWakesUpkeepOnlyOnceTheAdoptionIsCommitted(t *testing.T) {
	t.Parallel()
	f := newAdoptionFixture(t)
	ctx := context.Background()
	var wakes, sawAdoption int
	f.service = signet.NewService(f.store,
		signet.WithClock(func() time.Time { return *f.now }),
		signet.WithImageUpkeepWake(func() {
			wakes++
			if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
				_, found, err := tx.ImagePolicyAdoptionForInstance(ctx, f.instance.ID)
				if found {
					sawAdoption++
				}
				return err
			}); err != nil {
				t.Errorf("read from the wake: %v", err)
			}
		}))
	if err := f.submit(domain.ActionApprove); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if wakes != 1 || sawAdoption != 1 {
		t.Fatalf("wakes = %d, wakes that read the adoption = %d; want one wake that sees the committed adoption",
			wakes, sawAdoption)
	}
}
