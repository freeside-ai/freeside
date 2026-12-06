package store_test

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestEffectiveWorkUnitHeadMovesOnlyOnAProvenRowAtTheLatestReviewsHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := func(t *testing.T, proof func(domain.WorkUnitPRBinding) domain.WorkUnitRebaseProof) (*store.Store, domain.WorkUnitPRBinding, domain.WorkUnitRebaseProof) {
		t.Helper()
		s := openCaptureStore(t)
		decl, binding, _, _ := captureFixture(t)
		p := proof(binding)
		if err := writeInternal(t, s, func(tx *store.InternalTx) error {
			if err := tx.RecordWorkUnitDeclaration(ctx, decl); err != nil {
				return err
			}
			if err := tx.RecordWorkUnitPRBinding(ctx, binding); err != nil {
				return err
			}
			return tx.RecordWorkUnitRebaseProof(ctx, p)
		}); err != nil {
			t.Fatal(err)
		}
		putCleanReview(t, s, 1, p.ReviewedBaseSHA, p.ReviewedHeadSHA)
		return s, binding, p
	}
	effectiveHead := func(t *testing.T, s *store.Store, unit domain.WorkUnitID) string {
		t.Helper()
		var head string
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			effective, err := tx.EffectiveWorkUnitPRBinding(ctx, unit)
			head = effective.HeadSHA
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return head
	}

	t.Run("a refused row naming a head", func(t *testing.T) {
		t.Parallel()
		s, binding, _ := seed(t, func(binding domain.WorkUnitPRBinding) domain.WorkUnitRebaseProof {
			refused := rebaseProofFixture(binding)
			refused.Proven, refused.ReviewedTreeSHA, refused.Detail = false, "", "tree differs"
			return refused
		})
		if got := effectiveHead(t, s, binding.UnitID); got != binding.HeadSHA {
			t.Fatalf("head = %q, want the published %q", got, binding.HeadSHA)
		}
	})

	t.Run("a later review of another head on the same base", func(t *testing.T) {
		t.Parallel()
		s, binding, proof := seed(t, rebaseProofFixture)
		if got := effectiveHead(t, s, binding.UnitID); got != proof.ProvenHeadSHA {
			t.Fatalf("before the later review: head = %q, want the proven %q", got, proof.ProvenHeadSHA)
		}
		putCleanReview(t, s, 2, proof.ReviewedBaseSHA, "0ddba11e")
		if got := effectiveHead(t, s, binding.UnitID); got != binding.HeadSHA {
			t.Fatalf("head = %q, want the published %q", got, binding.HeadSHA)
		}
	})
}
