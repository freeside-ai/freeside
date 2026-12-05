package engine

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestLatestModelAdjudicationHoldsSkippedHumanRowToItsChain(t *testing.T) {
	t.Parallel()
	f, command := parkedReviewDispute(t, true)
	if _, err := f.signet.Submit(f.ctx, command); err != nil {
		t.Fatal(err)
	}
	if _, err := f.workflow.reconcileFindingAdjudication(f.ctx, f.task, f.binding, f.record, f.baseRoot, f.headRoot); err != nil {
		t.Fatal(err)
	}
	latest := func() (domain.FindingAdjudication, error) {
		var artifact domain.FindingAdjudication
		err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
			var err error
			artifact, err = tx.LatestModelFindingAdjudication(f.ctx, f.task.RunID, 1)
			return err
		})
		return artifact, err
	}
	if artifact, err := latest(); err != nil || artifact.Revision != 1 || artifact.Decision != nil {
		t.Fatalf("intact read = revision %d, decision %v, %v; want model revision 1",
			artifact.Revision, artifact.Decision, err)
	}

	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var body []byte
	if err := db.QueryRowContext(f.ctx,
		`SELECT body FROM finding_adjudications WHERE revision = 2`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	human, err := domain.DecodeFindingAdjudication(body)
	if err != nil {
		t.Fatal(err)
	}
	if human.Decision == nil {
		t.Fatal("revision 2 carries no human decision")
	}
	human.Revision = 3
	human.Digest, err = human.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	forged, err := human.Encode()
	if err != nil {
		t.Fatalf("forged human row does not validate on its own, so the chain check is not what refuses it: %v", err)
	}
	if _, err := db.ExecContext(f.ctx, `UPDATE finding_adjudications
		SET revision = 3, content_digest = ?, body_digest = ?, body = ? WHERE revision = 2`,
		string(human.Digest), contentaddr.Sum(forged), string(forged)); err != nil {
		t.Fatal(err)
	}

	if _, err := latest(); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("human row whose predecessor is not the revision before it = %v, want ErrParentKeyMismatch", err)
	}
}
