package integration_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const failedCheckJob = "daemon / linux (test)"

func (p *productionPublicationHarness) failRequiredCheck(
	t *testing.T, published domain.AttentionItem, class domain.CheckFailureClass, log string,
) domain.RequiredCheckFailure {
	t.Helper()
	excerpt := domain.ScreenCheckFailureExcerpt([]byte(log))
	digest := domain.Digest(contentaddr.Sum([]byte(excerpt)))
	if _, err := p.blobs.Put(digest, bytes.NewReader([]byte(excerpt))); err != nil {
		t.Fatal(err)
	}
	var failure domain.RequiredCheckFailure
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		item, err := tx.GetAttentionItem(p.ctx, published.ID)
		if err != nil {
			return err
		}
		item.RequiredCheck = &domain.RequiredCheck{
			State: domain.RequiredCheckFailed, FailureClass: &class, HeadSHA: item.PRHeadSHA,
			FailedJobs: []string{failedCheckJob}, ObservedAt: p.now.UTC(),
		}
		item.ItemVersion++
		if err := tx.PutAttentionItem(p.ctx, item); err != nil {
			return err
		}
		binding, err := tx.GetReadyItemPRBinding(p.ctx, item.ID)
		if err != nil {
			return err
		}
		if _, err := tx.AppendPullMergeFact(p.ctx, domain.PullMergeFact{
			Repo: binding.Repo, RepositoryID: binding.RepositoryID, PRNumber: binding.PRNumber,
			State: domain.PullRequestOpen, BaseRef: binding.BaseRef, HeadSHA: binding.HeadSHA, ObservedAt: p.now,
		}); err != nil {
			return err
		}
		failure = domain.RequiredCheckFailure{
			Version: domain.RequiredCheckFailureVersion, RunID: p.runID,
			Repo: binding.Repo, PRNumber: binding.PRNumber, HeadSHA: binding.HeadSHA,
			Jobs: []domain.CheckFailureJob{{
				Name: failedCheckJob, JobID: 41, WorkflowRunID: 7, Attempt: 1, ExcerptDigest: digest,
			}},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return failure
}

func (p *productionPublicationHarness) startCheckFailure(
	t *testing.T, itemID domain.ItemID, failure domain.RequiredCheckFailure,
) bool {
	t.Helper()
	var due bool
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		due, err = engine.CheckFailureReentryDue(p.ctx, tx, itemID, p.reentryGate)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !due {
		return false
	}
	var started bool
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		var err error
		started, err = engine.StartCheckFailureReentry(p.ctx, tx, itemID, failure, p.reentryGate)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !started {
		t.Fatal("the probe reported a check failure cycle due and the writer started none")
	}
	return true
}

func TestCheckFailureCycleFixesTheHead(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	head := first.PRHeadSHA
	failure := p.failRequiredCheck(t, first, domain.CheckFailureCode,
		"--- FAIL: TestHandle (0.01s)\n    handle_test.go:12: want 2, got 3\nFAIL\n")

	if !p.startCheckFailure(t, first.ID, failure) {
		t.Fatal("a code failure on the published head started no cycle")
	}
	if p.startCheckFailure(t, first.ID, failure) {
		t.Fatal("one failure started a second cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, head)
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}
	var successor domain.PublicationSuccessor
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		current, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil || current == nil || !current.ReworksCheckFailure() {
			return errors.Join(err, errors.New("no check_failure authority is current"))
		}
		successor = *current
		check, err := tx.GetHandoffCheck(p.ctx, p.runID, successor.InPlaceHandoffID())
		if err != nil {
			return err
		}
		if !check.Proved() || check.TipSHA != p.baseSHA || check.HeadSHA != head {
			t.Errorf("in-place handoff check = %#v, want %s handed off at %s", check, head, p.baseSHA)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if successor.Reentry.HeadSHA != head || successor.Reentry.BaseSHA != p.baseSHA || successor.ReviewRound != 2 {
		t.Fatalf("authority = %#v (re-entry %#v)", successor, successor.Reentry)
	}

	remediated, input := p.remediateExternalCycle(t, 2, "production change\nfixed the failing test\n")
	if len(input.Findings) != 0 || len(input.ExternalFindings) != 0 || !strings.Contains(input.Instruction, "check_failure") {
		t.Fatalf("remediation input = %#v, want the check's failure and no finding", input)
	}
	account := input.CheckFailure
	if account == nil || account.RecordDigest != successor.CheckFailureDigest || len(account.Jobs) != 1 ||
		account.Jobs[0].Name != failedCheckJob || account.Jobs[0].ExcerptDigest != failure.Jobs[0].ExcerptDigest ||
		!strings.Contains(account.Jobs[0].Excerpt, "want 2, got 3") {
		t.Fatalf("check failure account = %#v", account)
	}
	pr := p.forge.PullRequests()[0]
	p.forge.Mu.Lock()
	pushed := p.forge.Refs[pr.HeadRef]
	p.forge.Mu.Unlock()
	if pushed != remediated.HeadSHA {
		t.Fatalf("pull request head = %s, want the fix %s", pushed, remediated.HeadSHA)
	}
	ready := p.currentReadyItem(t)
	if ready.ID != successor.ReadyItemID() || ready.Status != domain.StatusOpen ||
		ready.PRHeadSHA != remediated.HeadSHA || ready.RequiredCheck != nil {
		t.Fatalf("ready item = %#v, want the fix ready with no check reading", ready)
	}
	timeline, err := p.attention.GetRunTimeline(p.ctx, p.runID)
	if err != nil {
		t.Fatalf("run timeline after the fix: %v", err)
	}
	if timeline.Review == nil || len(timeline.Review.Rounds) != 3 {
		t.Fatalf("timeline review = %#v, want three rounds", timeline.Review)
	}
	if fix := timeline.Review.Rounds[1].Remediation; fix == nil || len(fix.FindingIDs) != 0 || fix.DecidedAt != nil {
		t.Errorf("round 2 remediation = %#v, want the fix with no finding and no decision", fix)
	}
	if subject := timeline.Review.Rounds[2].Subject; subject == nil || subject.Kind != domain.ReviewSubjectRemediation {
		t.Errorf("round 3 subject = %#v, want the remediation", subject)
	}
	again := p.failRequiredCheck(t, ready, domain.CheckFailureCode, "--- FAIL: TestHandle again\n")
	if !p.startCheckFailure(t, ready.ID, again) {
		t.Fatal("the fix's failed check started no cycle")
	}
}

func TestCheckFailureCycleSendsReviewFindingsToAPerson(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	head := first.PRHeadSHA
	if !p.startCheckFailure(t, first.ID, p.failRequiredCheck(t, first, domain.CheckFailureCode, "FAIL\n")) {
		t.Fatal("a code failure started no cycle")
	}
	p.reviewer.Script(engine.ProductionReviewInvocationID(p.runID, 2), fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.ReviewResult{
			BaseSHA: p.baseSHA, HeadSHA: head,
			CompletedAt: p.now, CompletionEvidence: productionDigest([]byte("check failure findings")),
			Findings: []domain.Finding{{
				ID: "check-failure-finding-1", RunID: p.runID, Source: "codex_local", Severity: "P1",
				Location: &domain.FindingLocation{Path: "README.md", StartLine: 1, EndLine: 1},
				Message:  "the handle leaks", RawText: "the handle leaks", CreatedAt: p.now,
			}},
		},
	})
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
		t.Fatalf("findings result = %#v, %v", result, err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(p.ctx, productionReviewItemIDForTest(p.runID, 2))
		if err != nil {
			return err
		}
		if item.Type != domain.AttentionReviewDispute || item.Status != domain.StatusOpen || item.PRHeadSHA != head {
			t.Errorf("review item = %#v", item)
		}
		if _, err := tx.GetOutbox(p.ctx, string(domain.RemediationInvocationID(p.runID, 2))); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("findings on the head started a remediation: %v", err)
		}
		pending, err := tx.ListPendingOutbox(p.ctx, engine.KindProductionPublicationRequested)
		if err != nil {
			return err
		}
		if len(pending) != 0 {
			t.Errorf("findings left %d publication tasks pending", len(pending))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckFailureStartsNothingButACodeFailure(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.CheckFailureClass{domain.CheckFailureInfrastructure, domain.CheckFailureOther} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarness(t, "")
			first := p.publishReady(t)
			if p.startCheckFailure(t, first.ID, p.failRequiredCheck(t, first, class, "FAIL\n")) {
				t.Fatalf("a %s failure started a cycle", class)
			}
		})
	}
}

func TestCheckFailureRefusesAnotherHeadsRecord(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	failure := p.failRequiredCheck(t, first, domain.CheckFailureCode, "FAIL\n")
	otherHead := failure
	otherHead.HeadSHA = strings.Repeat("e", 40)
	otherJob := failure
	otherJob.Jobs = []domain.CheckFailureJob{failure.Jobs[0]}
	otherJob.Jobs[0].Name = "app / macos (test)"
	for name, record := range map[string]domain.RequiredCheckFailure{"head": otherHead, "job": otherJob} {
		err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
			_, err := engine.StartCheckFailureReentry(p.ctx, tx, first.ID, record, p.reentryGate)
			return err
		})
		if !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Fatalf("a record naming another %s = %v, want ErrParentKeyMismatch", name, err)
		}
	}
	if item := p.currentReadyItem(t); item.ID != first.ID || item.Status != domain.StatusOpen {
		t.Fatalf("a refused record moved the ready item: %#v", item)
	}
	if !p.startCheckFailure(t, first.ID, failure) {
		t.Fatal("the trigger's own record started no cycle after the refusals")
	}
}

func TestCheckFailureBlockedInPlaceHandoffStopsTheCycleOnItsPullRequest(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	failure := p.failRequiredCheck(t, first, domain.CheckFailureCode, "--- FAIL: TestHandle\nFAIL\n")
	tip := p.advanceBase(t, "UPSTREAM.md", "upstream change\n")
	p.audit.AuditedCommitSHA = tip
	p.room.runErr = fmt.Errorf("compare materialized workspace: %w", verify.ErrWorkspaceMismatch)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if !p.startCheckFailure(t, first.ID, failure) {
		t.Fatal("a code failure started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, first.PRHeadSHA)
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
		t.Fatalf("run's own blocked item = %v, want none", err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		pending, err := tx.ListPendingOutbox(p.ctx, engine.KindProductionPublicationRequested)
		if err != nil {
			return err
		}
		if len(pending) != 0 {
			t.Errorf("stopped cycle left %d publication tasks pending", len(pending))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	second, err := p.reconcileLanes()
	if err != nil || second.BlockedItemsCreated != 0 || second.ReadyItemsCreated != 0 {
		t.Fatalf("reconcile after stop = %#v, %v", second, err)
	}
}

func TestCheckFailureUndeliverableRemediationInputStopsTheCycleOnItsPullRequest(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarnessWithFiles(t, "", nil, nil, map[string]string{
		"OVERSIZED.txt": strings.Repeat("a", int(exec.ProductionMaxInputBytes)) + "\n",
	})
	first := p.publishReady(t)
	failure := p.failRequiredCheck(t, first, domain.CheckFailureCode, "--- FAIL: TestHandle\nFAIL\n")
	if !p.startCheckFailure(t, first.ID, failure) {
		t.Fatal("a code failure started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, first.PRHeadSHA)
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("undeliverable remediation input = %#v, %v", result, err)
	}
	stop := p.reentryStopItem(t)
	if !strings.Contains(stop.Reason, failedCheckJob) ||
		!strings.Contains(stop.Reason, "too large to deliver to a remediator") ||
		!stop.Offers(domain.ActionOpenPR) || !stop.Offers(domain.ActionStop) {
		t.Fatalf("stop item = %#v, want the undeliverable input stop on the cycle's pull request", stop)
	}
	if _, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("run's own blocked item = %v, want none", err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetOutbox(p.ctx, string(domain.RemediationInvocationID(p.runID, 2))); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("undeliverable input started a remediation: %v", err)
		}
		pending, err := tx.ListPendingOutbox(p.ctx, engine.KindProductionPublicationRequested)
		if err != nil {
			return err
		}
		if len(pending) != 0 {
			t.Errorf("stopped cycle left %d publication tasks pending", len(pending))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	second, err := p.reconcileLanes()
	if err != nil || second.BlockedItemsCreated != 0 || second.ReadyItemsCreated != 0 {
		t.Fatalf("reconcile after stop = %#v, %v", second, err)
	}
}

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

func TestInPlaceHandoffThatBlocksStopsTheCycleOnItsPullRequest(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
	tip := p.advanceBase(t, "UPSTREAM.md", "upstream change\n")
	p.audit.AuditedCommitSHA = tip
	comment, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rebase broke the build")
	if !started {
		t.Fatal("a hand-back comment on the adopted head started no cycle")
	}
	p.recordReviews(t)
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(comment.ID))
	p.failHandoffVerification(t, func(room *productionRoom) {
		room.runErr = fmt.Errorf("compare materialized workspace: %w", verify.ErrWorkspaceMismatch)
	})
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
