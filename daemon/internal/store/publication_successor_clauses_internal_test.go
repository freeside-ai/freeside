package store

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestPublicationRefusalSentinelsKeepTheTransitionRefusalContract(t *testing.T) {
	t.Parallel()
	for name, sentinel := range map[string]error{
		"completed":           ErrPublicationCompleted,
		"no published target": ErrNoPublishedContinuationTarget,
	} {
		if !errors.Is(sentinel, domain.ErrImmutableTransition) {
			t.Errorf("%s refusal is not an immutable transition", name)
		}
	}
}

func TestHandoffConflictAuthorityReadRegatesItsBackingRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, change := range map[string]func(handoffConflictFixture) error{
		"merge proved": func(f handoffConflictFixture) error {
			merge := domain.HandoffMerge{MergeSHA: "merge-1", VerificationProofDigest: f.proof.Digest}
			return f.st.WriteInternal(ctx, func(tx *InternalTx) error {
				return tx.ProveHandoffMerge(ctx, f.check.RunID, f.check.PublicationID, merge, handoffConflictAt)
			})
		},
		"tip audit unnamed": func(f handoffConflictFixture) error {
			_, err := f.st.db.ExecContext(ctx, `UPDATE publication_handoff_checks SET workflow_audit_id = NULL
				WHERE run_id = ? AND publication_id = ?`, f.check.RunID, f.check.PublicationID)
			return err
		},
	} {
		f := seedHandoffConflict(t, nil)
		if err := f.record(f.authority); err != nil {
			t.Fatalf("%s: seal: %v", name, err)
		}
		if err := change(f); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := f.st.Read(ctx, func(tx *ReadTx) error {
			if _, err := tx.sealedPublicationSuccessor(ctx, f.authority.RunID, f.authority.PublicationID()); err != nil {
				t.Errorf("%s: sealed read = %v, want the record without a gate", name, err)
			}
			_, err := tx.GetPublicationSuccessor(ctx, f.authority.RunID, f.authority.PublicationID())
			return err
		}); err == nil {
			t.Errorf("%s: the authority still read after its backing record changed", name)
		}
	}
}

func TestSealedPublicationSuccessorRefusesARecordStoredUnderAnotherKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedHandoffConflict(t, nil)
	if err := f.record(f.authority); err != nil {
		t.Fatal(err)
	}
	const moved = domain.InvocationID("publication-elsewhere")
	if _, err := f.st.db.ExecContext(ctx, `UPDATE outbox SET idempotency_key = ? WHERE idempotency_key = ?`,
		"publication-successor/"+string(f.authority.RunID)+"/"+string(moved), f.authority.Key()); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.sealedPublicationSuccessor(ctx, f.authority.RunID, moved)
		return err
	}); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("sealed read of a moved record = %v, want ErrParentKeyMismatch", err)
	}
}
