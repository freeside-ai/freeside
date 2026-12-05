package integration_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func productionHandoffClaimsFastForwardBaseToHead(t *testing.T, p *productionPublicationHarness) {
	t.Helper()
	checkouts, err := filepath.Glob(filepath.Join(filepath.Dir(t.TempDir()), "*", "checkout"))
	if err != nil || len(checkouts) != 1 {
		t.Fatalf("replay checkouts = %v, %v; want exactly one", checkouts, err)
	}
	runGit(t, p.baseDir, "fetch", "-q", checkouts[0], p.replay.HeadSHA)
	runGit(t, p.baseDir, "merge", "-q", "--ff-only", p.replay.HeadSHA)
	if tip := runGit(t, p.baseDir, "rev-parse", "HEAD"); tip != p.replay.HeadSHA {
		t.Fatalf("target tip = %s, want the head %s", tip, p.replay.HeadSHA)
	}
}

func TestHandoffAtATipThatAlreadyIsTheHeadBlocksWithoutAMerge(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	productionHandoffClaimsFastForwardBaseToHead(t, p)
	p.audit.AuditedCommitSHA = p.replay.HeadSHA
	p.recordReviews(t)
	for range 3 {
		p.now = p.now.Add(time.Minute)
		if _, err := p.reconcileLanes(); err != nil {
			t.Fatal(err)
		}
	}
	p.assertHandoffBlocked(t, domain.PublicationBlockBaseAdvanced)
	if check := p.handoffCheck(t); check.TipSHA != p.replay.HeadSHA || check.Merge != nil {
		t.Fatalf("handoff check = %#v, want the head sealed as the tip with no merge", check)
	}
}

func TestInPlaceHandoffThatBlocksStopsTheCycleOnItsPullRequest(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
	tip := p.advanceBase(t, "package.json", `{"name":"fixture","private":true,"dependencies":{"upstream":"^1.0.0"}}`+"\n")
	p.audit.AuditedCommitSHA = tip
	comment, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rebase broke the build")
	if !started {
		t.Fatal("a hand-back comment on the adopted head started no cycle")
	}
	p.recordReviews(t)
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(comment.ID))
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("blocked in-place handoff = %#v, %v", result, err)
	}
	stop := p.reentryStopItem(t)
	if !strings.Contains(stop.Reason, domain.PublicationBlockHandoffVerification) ||
		!stop.Offers(domain.ActionOpenPR) || !stop.Offers(domain.ActionStop) {
		t.Fatalf("stop item = %#v, want the handoff block on the cycle's pull request", stop)
	}
	if _, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("run's own blocked item = %v, want none: the cycle stops, the run does not end", err)
	}
}

func TestHandoffMergeEvidenceCarriesTheTaskTimeNotThePassTime(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	p.advanceBaseBeforePublication(t, "UPSTREAM.md", "upstream change\n")
	p.reconcileUntilReady(t, 3)
	var task store.QueueEntry
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		task, err = tx.GetOutbox(p.ctx, "production-publication/"+string(p.runID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	var payload []byte
	if err := raw.QueryRowContext(p.ctx, `SELECT payload FROM inbox WHERE idempotency_key LIKE ?`,
		"production-verification/"+string(p.runID)+"/"+p.replay.HeadSHA+"/handoff/%").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var checkpoint struct {
		Artifacts []domain.Artifact `json:"artifacts"`
	}
	if err := json.Unmarshal(payload, &checkpoint); err != nil {
		t.Fatal(err)
	}
	if len(checkpoint.Artifacts) == 0 {
		t.Fatal("the handoff checkpoint names no evidence")
	}
	for _, artifact := range checkpoint.Artifacts {
		if !artifact.Metadata.CreatedAt.Equal(task.CreatedAt) {
			t.Fatalf("handoff evidence %s created at %s, want the task's recorded time %s",
				artifact.ID, artifact.Metadata.CreatedAt, task.CreatedAt)
		}
	}
}
