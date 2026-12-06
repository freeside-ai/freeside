package store

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestInitialAttemptSourceRefusesAPublicationTheDispatchDoesNotName(t *testing.T) {
	t.Parallel()
	for publication, want := range map[domain.Digest]error{
		"sha256:other-publication": domain.ErrParentKeyMismatch,
		"sha256:publication":       nil,
	} {
		t.Run(string(publication), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st, attempt := initialAuthorityFixture(t, false)
			attempt.PublicationDigest = publication
			if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutProductionAttempt(ctx, attempt) }); err != nil {
				t.Fatal(err)
			}
			err := st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetProductionAttempt(ctx, attempt.CampaignID, 1)
				return err
			})
			if !errors.Is(err, want) || (want == nil) != (err == nil) {
				t.Fatalf("read an attempt publishing %s = %v, want %v", publication, err, want)
			}
		})
	}
}
