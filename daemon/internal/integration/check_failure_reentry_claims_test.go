package integration_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (p *productionPublicationHarness) checkFailureReentryClaimsDue(t *testing.T, itemID domain.ItemID) bool {
	t.Helper()
	var due bool
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		due, err = engine.CheckFailureReentryDue(p.ctx, tx, itemID, p.reentryGate)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return due
}

func (p *productionPublicationHarness) checkFailureReentryClaimsPull(
	t *testing.T, itemID domain.ItemID, change func(*domain.PullMergeFact),
) {
	t.Helper()
	p.now = p.now.Add(time.Second)
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		binding, err := tx.GetReadyItemPRBinding(p.ctx, itemID)
		if err != nil {
			return err
		}
		fact := domain.PullMergeFact{
			Repo: binding.Repo, RepositoryID: binding.RepositoryID, PRNumber: binding.PRNumber,
			State: domain.PullRequestOpen, BaseRef: binding.BaseRef, HeadSHA: binding.HeadSHA, ObservedAt: p.now,
		}
		change(&fact)
		_, err = tx.AppendPullMergeFact(p.ctx, fact)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckFailureStartsOnlyWhileThePullIsOpenOnTheReadyHead(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*domain.PullMergeFact){
		"closed":     func(f *domain.PullMergeFact) { f.State = domain.PullRequestClosed },
		"other head": func(f *domain.PullMergeFact) { f.HeadSHA = strings.Repeat("e", 40) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarness(t, "")
			first := p.publishReady(t)
			failure := p.failRequiredCheck(t, first, domain.CheckFailureCode, "FAIL\n")
			p.checkFailureReentryClaimsPull(t, first.ID, change)
			if p.startCheckFailure(t, first.ID, failure) {
				t.Fatalf("a code failure started a cycle while the pull was %s", name)
			}
			p.checkFailureReentryClaimsPull(t, first.ID, func(*domain.PullMergeFact) {})
			if !p.startCheckFailure(t, first.ID, failure) {
				t.Fatal("the failure started no cycle once the pull was open on the head again")
			}
		})
	}
}

func TestCheckFailureStartsNothingOnAForeignHead(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	superseded, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	})
	if !started {
		t.Fatal("a head change started no re-entry")
	}
	p.scriptCleanReview(2, p.baseSHA, pushed)
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("re-entry result = %#v, %v", result, err)
	}
	ready := p.assertReentered(t, superseded, 2, p.baseSHA, pushed)
	if p.startCheckFailure(t, ready.ID, p.failRequiredCheck(t, ready, domain.CheckFailureCode, "FAIL\n")) {
		t.Fatal("a code failure started a cycle on a head Freeside did not push")
	}
}

func TestCheckFailureWaitsForTheTaskThatWroteTheReadyItem(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.workflow = p.newEngine(t, productionCrashSeams{
		afterReady: func() error { return errors.New("stop after durable ready item") },
	}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err == nil {
		t.Fatal("ready-item seam did not interrupt reconciliation")
	}
	first := p.currentReadyItem(t)
	failure := p.failRequiredCheck(t, first, domain.CheckFailureCode, "FAIL\n")
	if p.startCheckFailure(t, first.ID, failure) {
		t.Fatal("a code failure started a cycle while the task that wrote the ready item was pending")
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	if !p.startCheckFailure(t, first.ID, failure) {
		t.Fatal("the failure started no cycle once the task that wrote the ready item ended")
	}
}

func TestCheckFailureStartsNoCycleOverAnEarlierCyclesOpenEnding(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	if !p.startCheckFailure(t, first.ID, p.failRequiredCheck(t, first, domain.CheckFailureCode, "FAIL\n")) {
		t.Fatal("a code failure started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, first.PRHeadSHA)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	p.remediateExternalCycle(t, 2, "production change\nfixed the failing test\n")
	ready := p.currentReadyItem(t)
	ending, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "check-failure-claims-open-ending", ProjectID: ready.ProjectID, Subject: ready.Subject,
		Type: domain.AttentionPublishBlocked, Priority: domain.PriorityHigh,
		Reason:            "An earlier cycle stopped on a person.",
		RequestedDecision: []domain.Action{domain.ActionStop},
		PRHeadSHA:         first.PRHeadSHA, ItemVersion: 1,
		InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		CreatedAt: &p.now, DisplayNames: ready.DisplayNames,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.attention.PutItem(p.ctx, ending); err != nil {
		t.Fatal(err)
	}
	failure := p.failRequiredCheck(t, ready, domain.CheckFailureCode, "--- FAIL: TestHandle again\n")
	if p.checkFailureReentryClaimsDue(t, ready.ID) {
		t.Fatal("the probe reported a cycle due over an earlier cycle's open ending")
	}
	ending.ItemVersion, ending.Status = 2, domain.StatusResolved
	if err := p.attention.PutItem(p.ctx, domaintest.MustConclude(ending)); err != nil {
		t.Fatal(err)
	}
	if !p.startCheckFailure(t, ready.ID, failure) {
		t.Fatal("the failure started no cycle once the earlier ending closed")
	}
}

func TestCheckFailureStartsOnlyOnTheLatestReviewOfThePublishedHead(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	failure := p.failRequiredCheck(t, first, domain.CheckFailureCode, "FAIL\n")
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	reviewID := engine.ProductionReviewInvocationID(p.runID, 1)
	var original []byte
	if err := raw.QueryRowContext(p.ctx, `SELECT body FROM review_records WHERE invocation_id = ?`, reviewID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	write := func(head string, body []byte) {
		t.Helper()
		if _, err := raw.ExecContext(p.ctx, `UPDATE review_records SET head_sha = ?, body = ?, body_digest = ? WHERE invocation_id = ?`,
			head, string(body), contentaddr.Sum(body), reviewID); err != nil {
			t.Fatal(err)
		}
	}
	var record map[string]any
	if err := json.Unmarshal(original, &record); err != nil {
		t.Fatal(err)
	}
	otherHead := strings.Repeat("e", 40)
	record["head_sha"] = otherHead
	forged, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	write(otherHead, forged)
	if p.checkFailureReentryClaimsDue(t, first.ID) {
		t.Fatal("the probe reported a cycle due while the latest review was of another head")
	}
	write(first.PRHeadSHA, original)
	if !p.startCheckFailure(t, first.ID, failure) {
		t.Fatal("the failure started no cycle once the latest review was of the published head")
	}
}

func TestCheckFailureStartsNoCycleWithoutRoomForTwoMoreReviewRounds(t *testing.T) {
	t.Parallel()
	for limit, wantStart := range map[string]bool{"2": false, "3": true} {
		t.Run(limit, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarnessWithPolicyKeys(t, "", []domain.PolicyKey{{
				Key: "review.hard_round_limit", Value: limit,
				Provenance: domain.KeyProvenance{
					Source: domain.ProvenanceOverride,
					Digest: submissionDigest("run-production-publication", "review-hard-round-limit"),
				},
			}})
			first := p.publishReady(t)
			failure := p.failRequiredCheck(t, first, domain.CheckFailureCode, "FAIL\n")
			if got := p.startCheckFailure(t, first.ID, failure); got != wantStart {
				t.Fatalf("a code failure after round 1 under a hard limit of %s started = %v, want %v",
					limit, got, wantStart)
			}
		})
	}
}

func TestCheckFailureProbeRefusesAnUnreadyProject(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	failure := p.failRequiredCheck(t, first, domain.CheckFailureCode, "FAIL\n")
	var due bool
	err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		due, err = engine.CheckFailureReentryDue(p.ctx, tx, first.ID, refuseNotReady)
		return err
	})
	if due || !errors.Is(err, domain.ErrProjectNotReady) {
		t.Fatalf("probe for an unready project = %v, %v; want not due and ErrProjectNotReady", due, err)
	}
	if !p.startCheckFailure(t, first.ID, failure) {
		t.Fatal("the failure started no cycle once the project was ready")
	}
}
