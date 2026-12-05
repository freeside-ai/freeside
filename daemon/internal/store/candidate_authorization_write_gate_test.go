package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRecordCandidateAuthorizationRefusesForgedDerivedFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	profile := trustProfileFixture(t)
	honest := authorizationFixture(t, profile, "inv-1")

	forgedBit := honest
	forgedBit.AuthorizesPublication = !honest.AuthorizesPublication
	forgedID := honest
	forgedID.ID = "sha256:forged-authorization-id"

	for name, forged := range map[string]domain.CandidateAuthorization{
		"authorizes_publication": forgedBit,
		"id":                     forgedID,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openStore(t, store.Options{})
			err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				if err := tx.RecordTrustProfile(ctx, profile, honest.CreatedAt); err != nil {
					return err
				}
				return tx.RecordCandidateAuthorization(ctx, forged)
			})
			if !errors.Is(err, domain.ErrAuthorizationInconsistent) {
				t.Fatalf("record forged %s: error = %v, want ErrAuthorizationInconsistent", name, err)
			}
			err = s.Read(ctx, func(tx *store.ReadTx) error {
				listed, err := tx.ListCandidateAuthorizations(ctx, honest.Repo, honest.HeadSHA)
				if err != nil {
					return err
				}
				if len(listed) != 0 {
					t.Errorf("forged %s write left %d rows, want none", name, len(listed))
				}
				return nil
			})
			if err != nil {
				t.Fatalf("read after refused write: %v", err)
			}
		})
	}
}
