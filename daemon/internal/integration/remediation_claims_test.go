package integration_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestCheckFailureRemediationRefusesACleanReviewAtAnotherBaseThanItsRequest(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	failure := p.failRequiredCheck(t, first, domain.CheckFailureCode, "--- FAIL: TestHandle (0.01s)\nFAIL\n")
	if !p.startCheckFailure(t, first.ID, failure) {
		t.Fatal("a code failure on the published head started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, first.PRHeadSHA)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	remediationID := fmt.Sprintf("inv-remediate-2-%s", p.runID)
	stageID := domain.StageID(fmt.Sprintf("remediate-2-%s", p.runID))
	authenticate := func() error {
		return p.store.Read(p.ctx, func(tx *store.ReadTx) error {
			entry, err := tx.GetOutbox(p.ctx, remediationID)
			if err != nil {
				return err
			}
			_, err = engine.AuthenticateRemediationInvocationTransition(p.ctx, tx, entry, p.runID, stageID)
			return err
		})
	}
	if err := authenticate(); err != nil {
		t.Fatalf("the cycle's own remediation request = %v, want it authenticated", err)
	}
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	reviewID := engine.ProductionReviewInvocationID(p.runID, 2)
	var body []byte
	if err := raw.QueryRowContext(p.ctx, `SELECT body FROM review_records WHERE invocation_id = ?`, reviewID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	otherBase := strings.Repeat("9", 40)
	record["base_sha"] = otherBase
	forged, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(p.ctx, `UPDATE review_records SET base_sha = ?, body = ?, body_digest = ? WHERE invocation_id = ?`,
		otherBase, string(forged), contentaddr.Sum(forged), reviewID); err != nil {
		t.Fatal(err)
	}
	if err := authenticate(); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("a clean review at another base than its request = %v, want ErrParentKeyMismatch", err)
	}
}
