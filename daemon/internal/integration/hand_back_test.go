package integration_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (p *productionPublicationHarness) handBack(
	t *testing.T, published domain.AttentionItem, comment int, reviewer domain.ExternalReviewer,
	head, base, text string,
) (domain.Finding, bool) {
	t.Helper()
	finding, err := domain.NewExternalFinding(domain.ExternalFindingInput{
		RunID: p.runID, Forge: reviewer.Forge,
		ReviewerAccountID: reviewer.AccountID, ReviewerLogin: reviewer.Login,
		ThreadID: fmt.Sprintf("issue_comment/%d", comment), HeadSHA: head,
		Severity: "P2", Message: text, RawText: text,
		CreatedAt: p.now.UTC().Add(time.Duration(comment) * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		binding, err := tx.GetReadyItemPRBinding(p.ctx, published.ID)
		if err != nil {
			return err
		}
		if _, err := tx.AppendPullMergeFact(p.ctx, domain.PullMergeFact{
			Repo: binding.Repo, RepositoryID: binding.RepositoryID, PRNumber: binding.PRNumber,
			State: domain.PullRequestOpen, BaseRef: binding.BaseRef, HeadSHA: head, ObservedAt: p.now,
		}); err != nil {
			return err
		}
		return tx.PutExternalFinding(p.ctx, finding)
	}); err != nil {
		t.Fatal(err)
	}
	var due bool
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		due, err = engine.HandBackReentryDue(p.ctx, tx, p.runID, head)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !due {
		return finding, false
	}
	var started bool
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		var err error
		_, started, err = engine.StartHandBackReentry(p.ctx, tx, p.runID, head, base, "needs rework", "applied", p.reentryGate)
		return err
	}); errors.Is(err, domain.ErrProjectNotReady) {
		return finding, false
	} else if err != nil {
		t.Fatal(err)
	}
	if !started {
		t.Fatal("the probe reported a hand-back due and the writer started none")
	}
	return finding, true
}

func TestHandBackCycleHandsOffTheAdoptedHead(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
	tip := p.advanceBase(t, "TIP.md", "a change that landed meanwhile\n")
	p.audit.AuditedCommitSHA = tip
	pushes := p.transport.PushCount()

	comment, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rebase broke the build")
	if !started {
		t.Fatal("a hand-back comment on the adopted head started no cycle")
	}
	if _, again := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rebase broke the build"); again {
		t.Fatal("one comment started a second hand-back cycle")
	}
	reviews := p.recordReviews(t)
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(comment.ID))
	result, err := p.reconcileLanes()
	if err != nil || result.ReadyItemsCreated != 1 || result.BlockedItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}
	if len(reviews.requests) != 1 || reviews.requests[0].BaseSHA != p.baseSHA ||
		reviews.requests[0].HeadSHA != head {
		t.Fatalf("review requests = %#v, want one of %s at its merge base %s", reviews.requests, head, p.baseSHA)
	}
	if p.transport.MergeCount() != 1 || p.transport.PushCount() != pushes {
		t.Fatalf("merges = %d, pushes %d (was %d); want the handoff merge and no push",
			p.transport.MergeCount(), p.transport.PushCount(), pushes)
	}

	var (
		successor domain.PublicationSuccessor
		check     domain.HandoffCheck
	)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		current, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil || current == nil {
			return fmt.Errorf("current successor %v: %w", current, err)
		}
		successor = *current
		check, err = tx.GetHandoffCheck(p.ctx, p.runID, successor.InPlaceHandoffID())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !successor.HandsBack() || successor.Reentry.HeadSHA != head || successor.Reentry.BaseSHA != p.baseSHA {
		t.Fatalf("authority = %#v (re-entry %#v), want a hand_back cycle on %s", successor, successor.Reentry, head)
	}
	if !check.Proved() || check.TipSHA != tip || check.HeadSHA != head || check.EvidenceBaseSHA != p.baseSHA ||
		check.Merge == nil {
		t.Fatalf("in-place handoff check = %#v, want a verified merge of %s into %s", check, head, tip)
	}
	ready := p.currentReadyItem(t)
	if ready.ID != successor.ReadyItemID() || ready.Status != domain.StatusOpen || ready.PRHeadSHA != head {
		t.Fatalf("ready item = %#v", ready)
	}
	detail := ready.ReadinessDetail
	if detail == nil || detail.HandoffTip != tip || detail.HandoffMerge == nil ||
		detail.HandoffMerge.HeadSHA != head || detail.HandoffMerge.MergeSHA != check.Merge.MergeSHA {
		t.Fatalf("ready detail = %#v, want the handoff of %s onto %s", detail, head, tip)
	}
}

func TestHandBackCycleContinuesARebaseThatEndedQuietly(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarnessWithBoundIssue(t, "", 443)
	driver := p.configureAdjudicator(t)
	first, head, tree := p.startRebaseReentry(t)
	p.transport.ScriptRebaseProof(publish.RebaseProof{Proven: true, TreeSHA: tree})
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
		t.Fatalf("proven rebase result = %#v, %v", result, err)
	}
	p.assertQuietEnd(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)

	comment, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "CI failed after the rebase")
	if !started {
		t.Fatal("a hand-back after a quiet rebase cycle started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(comment.ID))
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 || result.BlockedItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}

	var successor domain.PublicationSuccessor
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		current, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil || current == nil {
			return fmt.Errorf("current successor %v: %w", current, err)
		}
		successor = *current
		chain, err := tx.PublicationSuccessorChain(p.ctx, p.runID)
		if err != nil || len(chain) != 2 {
			return fmt.Errorf("chain of %d: %w", len(chain), err)
		}
		if successor.PredecessorItemID != chain[0].ReadyItemID() {
			return fmt.Errorf("predecessor %s, want the quiet cycle's item %s",
				successor.PredecessorItemID, chain[0].ReadyItemID())
		}
		if _, err := tx.GetReadyItemPRBinding(p.ctx, successor.PredecessorItemID); !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("the quiet cycle's item has a binding: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !successor.HandsBack() || successor.Reentry.HeadSHA != head {
		t.Fatalf("authority = %#v, want a hand_back cycle on %s", successor, head)
	}
	ready := p.currentReadyItem(t)
	if ready.ID != successor.ReadyItemID() || ready.Status != domain.StatusOpen || ready.PRHeadSHA != head {
		t.Fatalf("ready item = %#v", ready)
	}
	if got := p.externalDispositions(t); len(got) != 1 || got[0].FindingID != comment.ID ||
		got[0].Disposition != domain.ReviewDispositionDeclined {
		t.Fatalf("dispositions = %#v, want the comment declined", got)
	}
}

func TestHandBackCycleRemediatesTheComment(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")

	comment, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rework drops the handle check")
	if !started {
		t.Fatal("a hand-back comment started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, remediateVerdict(comment.ID))
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}
	remediated, input := p.remediateExternalCycle(t, 2, "production change\nrestored the handle check\n")
	assertExternalFindingsRemediated(t, input, []domain.Finding{comment})
	p.assertHandBackRemediated(t, comment, remediated.HeadSHA)
}

func TestHandBackCommentOffersAPersonAFix(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")

	comment, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rework drops the handle check")
	if !started {
		t.Fatal("a hand-back comment started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, disputeVerdict(comment.ID))
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	end := p.externalReviewEnd(t)
	if len(end.reviewItems) != 1 || end.reviewItems[0].ReviewDispute == nil ||
		len(end.reviewItems[0].ReviewDispute.Findings) != 1 {
		t.Fatalf("waiting cycle = %#v", end)
	}
	item := end.reviewItems[0]
	row := item.ReviewDispute.Findings[0]
	if row.FindingID != comment.ID || row.Location != nil || !slices.Contains(row.OfferedRoutes, domain.RouteRemediate) {
		t.Fatalf("dispute row = %#v, want a fix offered for the comment", row)
	}
	if _, err := p.attention.Submit(p.ctx, p.externalDisputeCommand(t, item, externalChoice(comment.ID, domain.RouteRemediate))); err != nil {
		t.Fatal(err)
	}
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	remediated, input := p.remediateExternalCycle(t, 2, "production change\nrestored the handle check\n")
	assertExternalFindingsRemediated(t, input, []domain.Finding{comment})
	p.assertHandBackRemediated(t, comment, remediated.HeadSHA)
}

func (p *productionPublicationHarness) assertHandBackRemediated(t *testing.T, comment domain.Finding, remediated string) {
	t.Helper()
	pr := p.forge.PullRequests()[0]
	p.forge.Mu.Lock()
	pushed := p.forge.Refs[pr.HeadRef]
	p.forge.Mu.Unlock()
	if pushed != remediated {
		t.Fatalf("pull request head = %s, want the remediated head %s", pushed, remediated)
	}
	if ready := p.currentReadyItem(t); ready.Status != domain.StatusOpen || ready.PRHeadSHA != remediated {
		t.Fatalf("ready item = %#v", ready)
	}
	dispositions := p.externalDispositions(t)
	if len(dispositions) != 1 || dispositions[0].FindingID != comment.ID || dispositions[0].Round != 2 ||
		dispositions[0].Disposition != domain.ReviewDispositionFixed {
		t.Fatalf("external dispositions = %#v, want the comment fixed", dispositions)
	}
	if end := p.externalReviewEnd(t); !end.readyItem || end.pending != 0 || len(end.reviewItems) != 0 ||
		!end.successor.HandsBack() {
		t.Fatalf("cycle end = %#v", end)
	}
}

func (p *productionPublicationHarness) commentGap(t *testing.T, head string) *engine.HandBackWait {
	t.Helper()
	var gap *engine.HandBackWait
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		gap, err = engine.HandBackCommentGap(p.ctx, tx, p.runID, head)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return gap
}

func TestHandBackCommentGapWhileACycleOwnsTheHead(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
	if _, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rebase broke the build"); !started {
		t.Fatal("a hand-back comment started no cycle")
	}
	p.listExternalReviewers(t, domain.ExternalReviewer{
		Forge: domain.ExternalReviewForgeGitHub, AccountID: 4102, Login: "other", Authority: domain.ExternalReviewDriveRound,
	})
	if gap := p.commentGap(t, head); gap != nil {
		t.Fatalf("gap = %#v, want none on the head a cycle adopted", gap)
	}
}

type removalTransport struct {
	removed  bool
	requests []string
	ready    domain.ReadyItemPRBinding
}

func (p *productionPublicationHarness) removalFixture(t *testing.T) *removalTransport {
	t.Helper()
	r := &removalTransport{}
	id := p.currentReadyItem(t).ID
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		r.ready, err = tx.GetReadyItemPRBinding(p.ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func (*removalTransport) Token(context.Context, string) (publish.InstallationToken, error) {
	return publish.InstallationToken{Token: publish.Secret("removal-fixture-token")}, nil
}

func (r *removalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requests = append(r.requests, req.Method+" "+req.URL.EscapedPath())
	w := httptest.NewRecorder()
	at := r.ready.RecordedAt.Add(-time.Minute).UTC().Format(time.RFC3339)
	labels := `{"name":"needs rework"}`
	if r.removed {
		labels = ""
	}
	switch req.URL.Path {
	case fmt.Sprintf("/repos/%s/pulls/%d", r.ready.Repo, r.ready.PRNumber):
		repo := fmt.Sprintf(`{"id":%d,"full_name":"%s","owner":{"id":7}}`, r.ready.RepositoryID, r.ready.Repo)
		_, _ = fmt.Fprintf(w, `{"number":%d,"node_id":"PR","draft":false,"merged":false,"state":"open","updated_at":"%s","base":{"repo":%s,"ref":"main"},"head":{"repo":%s,"ref":"fix","sha":"%s"},"labels":[%s]}`, r.ready.PRNumber, at, repo, repo, r.ready.HeadSHA, labels)
	case "/graphql":
		node := func(id, kind string) string {
			return fmt.Sprintf(`{"id":"%s","createdAt":"%s","__typename":"%s","label":{"name":"needs rework"},"labelable":{"id":"PR"}}`, id, at, kind)
		}
		nodes := []string{node("applied", "LabeledEvent")}

		if r.removed {
			nodes = append(nodes, node("removed", "UnlabeledEvent"))
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"databaseId":%d,"pullRequest":{"id":"PR","state":"OPEN","updatedAt":"%s","headRefOid":"%s","baseRefName":"main","headRefName":"fix","timelineItems":{"totalCount":%d,"pageInfo":{"hasNextPage":false},"nodes":[%s]}}}}}`, r.ready.RepositoryID, at, r.ready.HeadSHA, len(nodes), strings.Join(nodes, ","))
	default:
		r.removed = true
		w.WriteHeader(http.StatusNoContent)
	}
	return w.Result(), nil
}

func TestHandBackCommentGapWaitsOutFreesidesOwnLabel(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
	comment, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rework drops the handle check")
	if !started {
		t.Fatal("a hand-back comment started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, remediateVerdict(comment.ID))
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	remediated, _ := p.remediateExternalCycle(t, 2, "production change\nrestored the handle check\n")
	ready := p.currentReadyItem(t)
	if ready.Status != domain.StatusOpen || ready.PRHeadSHA != remediated.HeadSHA {
		t.Fatalf("ready item = %#v, want open on the remediated head", ready)
	}
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		binding, err := tx.GetReadyItemPRBinding(p.ctx, ready.ID)
		if err != nil {
			return err
		}
		_, err = tx.AppendPullMergeFact(p.ctx, domain.PullMergeFact{
			Repo: binding.Repo, RepositoryID: binding.RepositoryID, PRNumber: binding.PRNumber,
			State: domain.PullRequestOpen, BaseRef: binding.BaseRef, HeadSHA: remediated.HeadSHA,
			ObservedAt: p.now.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if gap := p.commentGap(t, remediated.HeadSHA); gap != nil {
		t.Fatalf("gap = %#v, want none while the label is Freeside's to remove", gap)
	}

	var project domain.ProjectID
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(p.ctx, p.runID)
		project = run.ProjectID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	labels := map[domain.ProjectID]string{"project-other": "other rework"}
	transport := p.removalFixture(t)
	remover, err := publish.NewHandBackLabelRemover(p.store, transport, &http.Client{Transport: transport},
		"https://api.example.test", func(_ context.Context, _ *store.ReadTx, project domain.ProjectID) (string, error) {
			return labels[project], nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := remover.Pass(p.ctx); err != nil || len(transport.requests) != 0 {
		t.Fatalf("remover pass with no label for %s = %v, requests %q; want none", project, err, transport.requests)
	}
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		ready, _, err := tx.HandBackReadyBinding(p.ctx, p.runID)
		if err != nil {
			return err
		}
		_, err = tx.BeginLabelRemoval(p.ctx, ready, publish.HandBackLabelRemovalKey(ready.ItemID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	labels[project] = "bug"
	if err := remover.Pass(p.ctx); err != nil || len(transport.requests) != 0 {
		t.Fatalf("wrong label: %v, requests %q", err, transport.requests)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		pending, err := tx.ExternalRemovalPending(p.ctx, p.runID)
		if pending {
			t.Fatal("reservation survived a label change")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	labels[project] = "needs rework"
	if err := remover.Pass(p.ctx); err != nil || len(transport.requests) != 5 || !strings.HasPrefix(transport.requests[2], "DELETE ") ||
		!strings.HasSuffix(transport.requests[2], "/labels/needs%20rework") {
		t.Fatalf("remover pass = %v, requests %q; want one removal of the project's label", err, transport.requests)
	}
	gap := p.commentGap(t, remediated.HeadSHA)
	if gap == nil || gap.HeadSHA != remediated.HeadSHA || gap.Repo != ready.PRReference.Repo ||
		gap.PRNumber != ready.PRReference.Number || len(gap.Commenters) != 0 {
		t.Fatalf("gap = %#v, want the remediated head waiting with no comment", gap)
	}
}

func (p *productionPublicationHarness) leaveHandBackComment(
	t *testing.T, comment int, reviewer domain.ExternalReviewer, head, text string,
) domain.Finding {
	t.Helper()
	finding, err := domain.NewExternalFinding(domain.ExternalFindingInput{
		RunID: p.runID, Forge: reviewer.Forge,
		ReviewerAccountID: reviewer.AccountID, ReviewerLogin: reviewer.Login,
		ThreadID: fmt.Sprintf("issue_comment/%d", comment), HeadSHA: head,
		Severity: "P2", Message: text, RawText: text,
		CreatedAt: p.now.UTC().Add(time.Duration(comment) * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		return tx.PutExternalFinding(p.ctx, finding)
	}); err != nil {
		t.Fatal(err)
	}
	return finding
}

func (p *productionPublicationHarness) noPushHandBackToReady(
	t *testing.T, extraComments ...string,
) (domain.AttentionItem, string) {
	t.Helper()
	driver := p.configureAdjudicator(t)
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
	tip := p.advanceBase(t, "TIP.md", "a change that landed meanwhile\n")
	p.audit.AuditedCommitSHA = tip

	extras := make([]domain.Finding, 0, len(extraComments))
	for index, text := range extraComments {
		extras = append(extras, p.leaveHandBackComment(t, index+2, maintainer, head, text))
	}
	comment, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rebase broke the build")
	if !started {
		t.Fatal("a hand-back comment on the adopted head started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, head)
	verdicts := make([]adjudicatorVerdict, 0, 1+len(extras))
	verdicts = append(verdicts, declineVerdict(comment.ID))
	for _, extra := range extras {
		verdicts = append(verdicts, declineVerdict(extra.ID))
	}
	scriptAdjudication(t, driver, verdicts...)
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 || result.BlockedItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}
	ready := p.currentReadyItem(t)
	if ready.Status != domain.StatusOpen || ready.PRHeadSHA != head {
		t.Fatalf("ready item = %#v, want open on the adopted head %s", ready, head)
	}
	if len(extras) > 0 {
		if end := p.externalReviewEnd(t); end.successor.ExternalFindingID != comment.ID {
			t.Fatalf("authority ExternalFindingID = %q, want only trigger %q", end.successor.ExternalFindingID, comment.ID)
		}
		dispositions := p.externalDispositions(t)
		if len(dispositions) != 1+len(extras) {
			t.Fatalf("dispositions = %#v, want %d declined comments", dispositions, 1+len(extras))
		}
		for _, extra := range extras {
			if !slices.ContainsFunc(dispositions, func(d domain.ExternalFindingDisposition) bool {
				return d.FindingID == extra.ID && d.Disposition == domain.ReviewDispositionDeclined
			}) {
				t.Fatalf("dispositions = %#v, want extra comment %q declined", dispositions, extra.ID)
			}
		}
	}
	return ready, head
}

func (p *productionPublicationHarness) removeHandBackLabel(t *testing.T) {
	t.Helper()
	transport := p.removalFixture(t)
	remover, err := publish.NewHandBackLabelRemover(p.store, transport, &http.Client{Transport: transport},
		"https://api.example.test", func(context.Context, *store.ReadTx, domain.ProjectID) (string, error) {
			return "needs rework", nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := remover.Pass(p.ctx); err != nil || len(transport.requests) != 5 || !strings.HasPrefix(transport.requests[2], "DELETE ") {
		t.Fatalf("remover pass = %v, requests %q; want one removal", err, transport.requests)
	}
}

func TestHandBackCommentGapOnRelabeledAdoptedHead(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	ready, head := p.noPushHandBackToReady(t, "and drop the stale check")
	if gap := p.commentGap(t, head); gap != nil {
		t.Fatalf("gap = %#v, want none while Freeside has not recorded removing its label", gap)
	}
	p.removeHandBackLabel(t)

	gap := p.commentGap(t, head)
	if gap == nil || gap.HeadSHA != head || gap.Repo != ready.PRReference.Repo ||
		gap.PRNumber != ready.PRReference.Number || !gap.Answered || len(gap.Commenters) != 0 {
		t.Fatalf("gap = %#v, want the relabeled adopted head waiting with Answered set and no unlisted commenters", gap)
	}

	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(p.ctx, domain.Device{
			ID: "dismiss-device", DisplayName: "Dismiss device", Status: domain.DeviceActive, PairedAt: p.now,
			Scope: domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := p.attention.GetAttentionItem(p.ctx, ready.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.attention.Submit(p.ctx, signet.ClientCommand{
		CommandID: "dismiss-hand-back-ready", DeviceID: "dismiss-device", ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: ready.ID, ItemVersion: ready.ItemVersion,
			PRHeadSHA: ready.PRHeadSHA, ArtifactDigests: ready.ArtifactDigests,
			Action: domain.ActionDismiss,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if got := p.currentReadyItem(t); got.Status != domain.StatusDismissed {
		t.Fatalf("ready item after dismiss = %s, want dismissed", got.Status)
	}
	if dismissed := p.commentGap(t, head); dismissed == nil || dismissed.HeadSHA != head || !dismissed.Answered {
		t.Fatalf("gap after dismissing ready card = %#v, want a wait on %s with Answered set", dismissed, head)
	}
}

func TestHandBackCommentGapAfterLaterCycleEndsOnPerson(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarnessWithPolicyKeys(t, "", []domain.PolicyKey{{
		Key: "review.hard_round_limit", Value: "2",
		Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: submissionDigest("run-production-publication", "review-hard-round-limit"),
		},
	}})
	ready, head := p.noPushHandBackToReady(t)
	p.removeHandBackLabel(t)

	trigger := p.leaveHandBackComment(t, 2, externalMaintainer(), head, "this leaks the handle")
	if !p.startExternalReview(t) {
		t.Fatal("an admitted finding on the hand-back ready head started no external-review cycle")
	}
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("external review result = %#v, %v", result, err)
	}
	end := p.externalReviewEnd(t)
	if len(end.reviewItems) != 1 || end.readyItem || end.pending != 0 ||
		end.successor.Origin != domain.PublicationSuccessorExternalReview ||
		end.successor.ExternalFindingID != trigger.ID {
		t.Fatalf("external cycle end = %#v, want a finished external-review cycle on a person's item for %q", end, trigger.ID)
	}
	if dispositions := p.externalDispositions(t); slices.ContainsFunc(dispositions, func(d domain.ExternalFindingDisposition) bool {
		return d.FindingID == trigger.ID
	}) {
		t.Fatalf("dispositions = %#v, want none for authority-only trigger %q", dispositions, trigger.ID)
	}

	gap := p.commentGap(t, head)
	if gap == nil || gap.HeadSHA != head || gap.Repo != ready.PRReference.Repo ||
		gap.PRNumber != ready.PRReference.Number || !gap.Answered || len(gap.Commenters) != 0 {
		t.Fatalf("gap = %#v, want a wait on %s with Answered set", gap, head)
	}
}

func TestHandBackCommentGapQuietAfterCycleEndsOnPerson(t *testing.T) {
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
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("failed verification result = %#v, %v; want one blocked item and no ready item", result, err)
	}
	stop := p.reentryStopItem(t)
	if stop.Status != domain.StatusOpen || stop.Type != domain.AttentionPublishBlocked {
		t.Fatalf("stop item = %#v, want an open publish_blocked item", stop)
	}
	if end := p.externalReviewEnd(t); end.pending != 0 || end.readyItem {
		t.Fatalf("cycle end = %#v, want an ended task and no ready item", end)
	}
	if gap := p.commentGap(t, head); gap != nil {
		t.Fatalf("gap = %#v, want none after the cycle ended on a person's item", gap)
	}
}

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
