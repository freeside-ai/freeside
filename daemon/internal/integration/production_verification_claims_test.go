package integration_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestVerificationEvidenceCarriesTheExportTimeSoAReplayConverges(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.workflow = p.newEngine(t, productionCrashSeams{
		afterVerification: func() error { return errors.New("stop after the checkpoint") },
	}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err == nil {
		t.Fatal("verification seam did not interrupt reconciliation")
	}
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	var payload []byte
	if err := raw.QueryRowContext(p.ctx, `SELECT payload FROM inbox WHERE idempotency_key = ?`,
		"production-verification/"+string(p.runID)+"/"+p.replay.HeadSHA).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var checkpoint struct {
		Authorization domain.CandidateAuthorization `json:"authorization"`
		Artifacts     []domain.Artifact             `json:"artifacts"`
	}
	if err := json.Unmarshal(payload, &checkpoint); err != nil {
		t.Fatal(err)
	}
	if len(checkpoint.Artifacts) == 0 {
		t.Fatal("the checkpoint names no evidence")
	}
	for _, artifact := range checkpoint.Artifacts {
		if !artifact.Metadata.CreatedAt.Equal(checkpoint.Authorization.CreatedAt) {
			t.Fatalf("evidence %s created at %s, want the export time %s",
				artifact.ID, artifact.Metadata.CreatedAt, checkpoint.Authorization.CreatedAt)
		}
	}
}

func productionVerificationClaimsCounts(t *testing.T, raw *sql.DB, p *productionPublicationHarness) [3]int {
	t.Helper()
	var counts [3]int
	for index, table := range []string{"artifacts", "candidate_authorizations", "verification_commands"} {
		if err := raw.QueryRowContext(p.ctx, "SELECT COUNT(*) FROM "+table).Scan(&counts[index]); err != nil {
			t.Fatal(err)
		}
	}
	return counts
}

func TestVerificationCheckpointCommitsWithItsEvidenceOrNotAtAll(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	var before [3]int
	p.workflow = p.newEngine(t, productionCrashSeams{
		transitionHook: func(transition engine.DurableTransition, side engine.DurableTransitionSide) error {
			if transition != engine.DurableTransitionVerificationEvidence || side != engine.DurableTransitionBefore {
				return nil
			}
			before = productionVerificationClaimsCounts(t, raw, p)
			return p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
				_, _, err := tx.RecordInbox(p.ctx, "production-verification/"+string(p.runID)+"/"+p.replay.HeadSHA,
					"production_verification_checkpoint", []byte(`{"version":"conflicting"}`))
				return err
			})
		},
	}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("a checkpoint over a conflicting row = %v, want ErrImmutableTransition", err)
	}
	if after := productionVerificationClaimsCounts(t, raw, p); after != before {
		t.Fatalf("artifacts, authorizations, and command rows = %v after the refused checkpoint, want %v", after, before)
	}
}

func TestTransientCheckpointBlobFaultStaysRetryable(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.workflow = p.newEngine(t, productionCrashSeams{
		afterVerification: func() error { return errors.New("stop after the checkpoint") },
	}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err == nil {
		t.Fatal("verification seam did not interrupt reconciliation")
	}
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	var payload []byte
	if err := raw.QueryRowContext(p.ctx, `SELECT payload FROM inbox WHERE idempotency_key = ?`,
		"production-verification/"+string(p.runID)+"/"+p.replay.HeadSHA).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var checkpoint struct {
		Artifacts []domain.Artifact `json:"artifacts"`
	}
	if err := json.Unmarshal(payload, &checkpoint); err != nil || len(checkpoint.Artifacts) == 0 {
		t.Fatalf("checkpoint artifacts = %v, %v", checkpoint.Artifacts, err)
	}
	blob := filepath.Join(p.blobDir, "sha256-"+strings.TrimPrefix(string(checkpoint.Artifacts[0].Digest), "sha256:"))
	if err := os.Chmod(blob, 0); err != nil {
		t.Fatal(err)
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if _, err := p.reconcileLanes(); errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("an unreadable checkpoint blob = %v, want a retryable fault, not a contradiction", err)
	}
	if err := os.Chmod(blob, 0o600); err != nil {
		t.Fatal(err)
	}
	p.now = p.now.Add(time.Hour)
	reconcileToReady(t, p)
	p.assertReady(t)
}
