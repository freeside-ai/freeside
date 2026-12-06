package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRequireReviewConfigurationApprovedRefusesAnUnreadableCurrentProfileAndPassesQueryFaults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}
	at := formatTime(time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC))
	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body) VALUES (?, ?, ?, ?)`,
		staleV2ProfileDigest, "freeside-ai/candidate-repo", at, staleV2ProfileBody); err != nil {
		t.Fatalf("insert v2 row: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO trust_profile_activations
		 (repo, profile_digest, workflow_audit_digest, activated_at)
		 VALUES (?, ?, ?, ?)`,
		"freeside-ai/candidate-repo", staleV2ProfileDigest, "sha256:workflow-audit", at); err != nil {
		t.Fatalf("activate v2 row: %v", err)
	}
	err := s.Read(ctx, func(tx *ReadTx) error {
		return tx.RequireReviewConfigurationApproved(ctx, "sha256:review-config")
	})
	if !errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
		t.Fatalf("unreadable current profile error = %v, want ErrReviewConfigurationUnapproved", err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return tx.RequireReviewConfigurationApproved(canceled, "sha256:review-config")
	})
	if !errors.Is(err, context.Canceled) || errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
		t.Fatalf("query fault error = %v, want context.Canceled and not a configuration refusal", err)
	}
}
