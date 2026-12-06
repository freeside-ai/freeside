package store

import (
	"errors"
	"testing"
)

func TestShadowReviewConfigurationApprovalReadUnderAnotherDigestIsRefused(t *testing.T) {
	t.Parallel()
	ctx, st, approval := seededInternalShadowConfigurationApproval(t)
	moved := internalShadowConfigurationDigest("f")
	st.db.SetMaxOpenConns(1)
	if _, err := st.db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE shadow_review_configuration_approvals SET approval_digest = ?
		WHERE approval_digest = ?`, moved, approval.ApprovalDigest); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetShadowReviewConfigurationApproval(ctx, moved)
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("valid approval body read under %s = %v, want errRowInconsistent", moved, err)
	}
}
