package store

import (
	"errors"
	"testing"
)

func TestShadowReviewConfigurationApprovalByDigestRefusesEachCopiedColumn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		update string
		value  any
	}{
		{"repo", `UPDATE shadow_review_configuration_approvals SET repo = ? WHERE approval_digest = ?`, "other/repo"},
		{"repository id", `UPDATE shadow_review_configuration_approvals SET repository_id = ? WHERE approval_digest = ?`, 45},
		{"source", `UPDATE shadow_review_configuration_approvals SET source = ? WHERE approval_digest = ?`, "other"},
		{
			"configuration digest", `UPDATE shadow_review_configuration_approvals SET configuration_digest = ? WHERE approval_digest = ?`,
			internalShadowConfigurationDigest("e"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st, approval := seededInternalShadowConfigurationApproval(t)
			get := func() error {
				return st.Read(ctx, func(tx *ReadTx) error {
					_, err := tx.GetShadowReviewConfigurationApproval(ctx, approval.ApprovalDigest)
					return err
				})
			}
			if err := get(); err != nil {
				t.Fatalf("read the untampered approval: %v", err)
			}
			st.db.SetMaxOpenConns(1)
			if _, err := st.db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
				t.Fatal(err)
			}
			if _, err := st.db.ExecContext(ctx, tc.update, tc.value, approval.ApprovalDigest); err != nil {
				t.Fatal(err)
			}
			if _, err := st.db.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
				t.Fatal(err)
			}
			if err := get(); !errors.Is(err, errRowInconsistent) {
				t.Fatalf("read by digest with a disagreeing %s = %v, want errRowInconsistent", tc.name, err)
			}
		})
	}
}
