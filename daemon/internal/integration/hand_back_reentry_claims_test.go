package integration_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (p *productionPublicationHarness) handBackReentryClaimsDue(t *testing.T, head string) bool {
	t.Helper()
	var due bool
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		due, err = engine.HandBackReentryDue(p.ctx, tx, p.runID, head)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return due
}

func (p *productionPublicationHarness) handBackReentryClaimsPull(
	t *testing.T, itemID domain.ItemID, state domain.PullRequestState, head string,
) {
	t.Helper()
	p.now = p.now.Add(time.Second)
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		binding, err := tx.GetReadyItemPRBinding(p.ctx, itemID)
		if err != nil {
			return err
		}
		_, err = tx.AppendPullMergeFact(p.ctx, domain.PullMergeFact{
			Repo: binding.Repo, RepositoryID: binding.RepositoryID, PRNumber: binding.PRNumber,
			State: state, BaseRef: binding.BaseRef, HeadSHA: head, ObservedAt: p.now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHandBackStartsOnlyWhileThePullIsOpenOnTheHandedBackHead(t *testing.T) {
	t.Parallel()
	for name, pull := range map[string]func(p *productionPublicationHarness, first domain.AttentionItem, head string){
		"closed": func(p *productionPublicationHarness, first domain.AttentionItem, head string) {
			p.handBackReentryClaimsPull(t, first.ID, domain.PullRequestClosed, head)
		},
		"other head": func(p *productionPublicationHarness, first domain.AttentionItem, _ string) {
			p.handBackReentryClaimsPull(t, first.ID, domain.PullRequestOpen, first.PRHeadSHA)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarness(t, "")
			first := p.publishReady(t)
			maintainer := externalMaintainer()
			p.listExternalReviewers(t, maintainer)
			head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
			p.leaveHandBackComment(t, 1, maintainer, head, "the rebase broke the build")
			pull(p, first, head)
			if p.handBackReentryClaimsDue(t, head) {
				t.Fatalf("a hand-back was due while the pull was %s", name)
			}
			p.handBackReentryClaimsPull(t, first.ID, domain.PullRequestOpen, head)
			if !p.handBackReentryClaimsDue(t, head) {
				t.Fatal("the hand-back was not due once the pull was open on the head")
			}
		})
	}
}

func TestHandBackStartsOnlyOnACommentOnTheHandedBackHead(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
	p.leaveHandBackComment(t, 1, maintainer, first.PRHeadSHA, "on the old head")
	p.handBackReentryClaimsPull(t, first.ID, domain.PullRequestOpen, head)
	if p.handBackReentryClaimsDue(t, head) {
		t.Fatal("a comment on the old head made a hand-back of the new head due")
	}
	p.leaveHandBackComment(t, 2, maintainer, head, "the rebase broke the build")
	if !p.handBackReentryClaimsDue(t, head) {
		t.Fatal("a comment on the handed-back head made no hand-back due")
	}
}

func TestHandBackStartsNoCycleForAnAnsweredComment(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	ready, head := p.noPushHandBackToReady(t, "an extra comment")
	p.handBackReentryClaimsPull(t, ready.ID, domain.PullRequestOpen, head)
	if p.handBackReentryClaimsDue(t, head) {
		t.Fatal("comments the earlier cycle answered made a hand-back due")
	}
	p.leaveHandBackComment(t, 9, externalMaintainer(), head, "a new comment")
	if !p.handBackReentryClaimsDue(t, head) {
		t.Fatal("a new comment on the head made no hand-back due")
	}
}

func TestHandBackStartsNoCycleAfterALaterReviewFailure(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	p.leaveExternalFinding(t, 1, maintainer, first.PRHeadSHA, "this leaks the handle")
	if !p.startExternalReview(t) {
		t.Fatal("an admitted finding started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, first.PRHeadSHA)
	p.reviewSource = &faultReviewSource{
		ReviewSource: p.reviewer, failPollAt: 1,
		failPollWith: errors.Join(exec.ErrNoResult, &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureQuota, Err: errors.New("review quota exhausted"),
		}),
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	for range 4 {
		result, err := p.reconcileLanes()
		if err != nil {
			t.Fatal(err)
		}
		if result.PublicationTasksCompleted == 1 {
			break
		}
	}
	if end := p.externalReviewEnd(t); len(end.reviewItems) != 1 || end.pending != 0 {
		t.Fatalf("cycle end = %#v, want the review failure on a person's item", end)
	}
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
	if _, started := p.handBack(t, first, 2, maintainer, head, p.baseSHA, "the rebase broke the build"); started {
		t.Fatal("a hand-back started after a review failure later than the latest review")
	}
}

func TestHandBackWaitsForTheTaskThatWroteTheReadyItem(t *testing.T) {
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
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := first.PRHeadSHA
	if _, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rebase broke the build"); started {
		t.Fatal("a hand-back started while the task that wrote the ready item was pending")
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	if !p.handBackReentryClaimsDue(t, head) {
		t.Fatal("the hand-back was not due once the task that wrote the ready item ended")
	}
}

func TestHandBackStartsNoCycleOverAnEarlierHandBacksOpenEnding(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
	if _, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rework drops the handle check"); !started {
		t.Fatal("a hand-back comment started no cycle")
	}
	p.room.fail = true
	if result, err := p.reconcileLanes(); err != nil || result.BlockedItemsCreated != 1 {
		t.Fatalf("failed verification result = %#v, %v; want one blocked item", result, err)
	}
	stop := p.reentryStopItem(t)
	p.leaveHandBackComment(t, 2, maintainer, head, "still broken")
	if p.handBackReentryClaimsDue(t, head) {
		t.Fatal("a hand-back was due over the earlier hand-back's open stop item")
	}
	stop.ItemVersion++
	stop.Status = domain.StatusResolved
	if err := p.attention.PutItem(p.ctx, domaintest.MustConclude(stop)); err != nil {
		t.Fatal(err)
	}
	if !p.handBackReentryClaimsDue(t, head) {
		t.Fatal("the hand-back was not due once the earlier stop item closed")
	}
}

func TestHandBackStartsNoCycleForACommentAnEarlierCycleNamed(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarnessWithPolicyKeys(t, "", []domain.PolicyKey{{
		Key: "review.hard_round_limit", Value: "1",
		Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: submissionDigest("run-production-publication", "review-hard-round-limit"),
		},
	}})
	first := p.publishReady(t)
	head := first.PRHeadSHA
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	trigger := p.leaveHandBackComment(t, 1, maintainer, head, "this leaks the handle")
	if !p.startExternalReview(t) {
		t.Fatal("an admitted conversation comment started no external review cycle")
	}
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	end := p.externalReviewEnd(t)
	if end.pending != 0 || end.successor.ExternalFindingID != trigger.ID {
		t.Fatalf("external cycle end = %#v, want a finished cycle that named %q", end, trigger.ID)
	}
	for _, disposition := range p.externalDispositions(t) {
		if disposition.FindingID == trigger.ID {
			t.Fatalf("disposition %#v answers the trigger; want only the authority to name it", disposition)
		}
	}
	p.handBackReentryClaimsPull(t, first.ID, domain.PullRequestOpen, head)
	if p.handBackReentryClaimsDue(t, head) {
		t.Fatal("a comment an earlier cycle named made a hand-back due")
	}
	p.leaveHandBackComment(t, 2, maintainer, head, "a new comment")
	if !p.handBackReentryClaimsDue(t, head) {
		t.Fatal("a new comment on the head made no hand-back due")
	}
}
