package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/observe/observedb"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (p *productionPublicationHarness) advanceBase(t *testing.T, name, content string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(p.baseDir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, p.baseDir, "add", "-A")
	runGit(t, p.baseDir, "commit", "-q", "-m", "advance "+name)
	return runGit(t, p.baseDir, "rev-parse", "HEAD")
}

func (p *productionPublicationHarness) pushToPullRequest(t *testing.T, name, content string) string {
	t.Helper()
	return p.pushCommitToPullRequest(t, func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	})
}

func (p *productionPublicationHarness) pushCommitToPullRequest(t *testing.T, change func(dir string)) string {
	t.Helper()
	pull := p.forge.PullRequests()[0]
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "fetch", "-q", headRepo(t, p.transport), "refs/heads/"+pull.HeadRef)
	runGit(t, dir, "checkout", "-q", "--detach", "FETCH_HEAD")
	change(dir)
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "push to the pull request")
	head := runGit(t, dir, "rev-parse", "HEAD")
	if err := p.transport.PushBranchHead(dir, pull.HeadRef, head); err != nil {
		t.Fatal(err)
	}
	return head
}

func (p *productionPublicationHarness) currentReadyItem(t *testing.T) domain.AttentionItem {
	t.Helper()
	var item domain.AttentionItem
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		id, err := tx.CurrentProductionReadyItemID(p.ctx, p.runID)
		if err != nil {
			return err
		}
		item, err = tx.GetAttentionItem(p.ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return item
}

func (p *productionPublicationHarness) invalidateReady(
	t *testing.T, fact domain.ReadinessInvalidation,
) (domain.AttentionItem, bool) {
	t.Helper()
	item := p.currentReadyItem(t)
	if item.Status != domain.StatusOpen {
		t.Fatalf("ready item %s is %s, want open", item.ID, item.Status)
	}
	fact.ObservedAt = p.now.UTC()
	item.ReadinessInvalidation = &fact
	item.Status = domain.StatusSuperseded
	item.ItemVersion++
	started := false
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		item = domaintest.MustConclude(item)
		if err := tx.PutAttentionItem(p.ctx, item); err != nil {
			return err
		}
		var err error
		started, err = engine.StartReadinessReentry(p.ctx, tx, item, p.reentryGate)
		return err
	}); errors.Is(err, domain.ErrProjectNotReady) {
		return item, false
	} else if err != nil {
		t.Fatal(err)
	}
	return item, started
}

func (p *productionPublicationHarness) scriptCleanReview(round int, baseSHA, headSHA string) {
	p.reviewer.Script(engine.ProductionReviewInvocationID(p.runID, round), fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.ReviewResult{
			BaseSHA: baseSHA, HeadSHA: headSHA,
			CompletedAt:        p.now.UTC(),
			CompletionEvidence: productionDigest([]byte("clean re-entry review")),
		},
	})
}

type reviewedTree struct {
	*faultReviewSource
	t        *testing.T
	requests []exec.ReviewRequest
	files    []map[string]string
}

func (r *reviewedTree) RequestReview(
	ctx context.Context, id domain.InvocationID, req exec.ReviewRequest,
) error {
	files := map[string]string{}
	for _, name := range []string{"README.md", "UPSTREAM.md", "FOLLOWUP.md"} {
		body, err := os.ReadFile(filepath.Join(req.Workspace, name)) //nolint:gosec // G304: fixed names in the test-owned review workspace.
		if err == nil {
			files[name] = string(body)
		} else if !errors.Is(err, os.ErrNotExist) {
			r.t.Errorf("read review workspace %s: %v", name, err)
		}
	}
	r.requests, r.files = append(r.requests, req), append(r.files, files)
	return r.faultReviewSource.RequestReview(ctx, id, req)
}

func (p *productionPublicationHarness) recordReviews(t *testing.T) *reviewedTree {
	t.Helper()
	recorded := &reviewedTree{faultReviewSource: &faultReviewSource{ReviewSource: p.reviewer}, t: t}
	p.reviewSource = recorded
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	return recorded
}

func (p *productionPublicationHarness) publishReady(t *testing.T) domain.AttentionItem {
	t.Helper()
	p.startAndRecordExport(t)
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("first cycle = %#v, %v", result, err)
	}
	return p.currentReadyItem(t)
}

func (p *productionPublicationHarness) assertReentered(
	t *testing.T, predecessor domain.AttentionItem, round int, baseSHA, headSHA string,
) domain.AttentionItem {
	t.Helper()
	ready := p.currentReadyItem(t)
	if ready.ID == predecessor.ID || ready.Status != domain.StatusOpen ||
		ready.Type != domain.AttentionReadyForFinalReview || ready.PRHeadSHA != headSHA ||
		ready.ReadinessInvalidation != nil {
		t.Fatalf("re-entered ready item = %#v", ready)
	}
	if detail := ready.ReadinessDetail; detail == nil || detail.HandoffTip != baseSHA ||
		detail.HandoffMerge != nil {
		t.Fatalf("re-entered ready detail = %#v, want tip %s and no merge", detail, baseSHA)
	}
	var (
		binding, prior domain.ReadyItemPRBinding
		review         domain.ReviewRecord
	)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		if binding, err = tx.GetReadyItemPRBinding(p.ctx, ready.ID); err != nil {
			return err
		}
		if prior, err = tx.GetReadyItemPRBinding(p.ctx, predecessor.ID); err != nil {
			return err
		}
		review, err = tx.LatestReviewRecord(p.ctx, p.runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if binding.PRNumber != prior.PRNumber || binding.RepositoryID != prior.RepositoryID ||
		binding.ProducingInvocationID != prior.ProducingInvocationID ||
		binding.HeadSHA != headSHA || binding.RunID != p.runID {
		t.Fatalf("re-entered binding = %#v, predecessor %#v", binding, prior)
	}
	if review.Round != round || review.Outcome != domain.ReviewClean ||
		review.BaseSHA != baseSHA || review.HeadSHA != headSHA {
		t.Fatalf("re-entry review = %#v, want clean round %d of %s..%s",
			review, round, baseSHA, headSHA)
	}
	if refs, prs := p.forge.Counts(); refs != 1 || prs != 1 {
		t.Fatalf("re-entry changed publication effects: %d refs, %d PRs", refs, prs)
	}
	return ready
}

func TestReadinessReentryConclusionAuthenticatesTaskSuccessor(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	p.scriptCleanReview(2, p.baseSHA, pushed)
	p.reconcileUntilReady(t, 1)
	assertObservedReentryConclusion(t, p, domain.RunConclusion{Outcome: domain.RunOutcomePublished, Final: true})
	var successor *domain.PublicationSuccessor
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		successor, err = tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		return err
	}); err != nil || successor == nil {
		t.Fatalf("current successor = %#v, %v", successor, err)
	}
	key := successor.TaskKey()
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(readOutboxPayload(t, p, key), &payload); err != nil {
		t.Fatal(err)
	}
	successor.ReviewRound++
	if err := successor.Validate(); err != nil {
		t.Fatal(err)
	}
	forged, err := json.Marshal(successor)
	if err != nil {
		t.Fatal(err)
	}
	payload["successor"] = forged
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	writeOutboxPayload(t, p, key, body)
	if _, conclusion, err := observedb.Borrow(p.store).ObserveConclusion(p.ctx, p.runID); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("divergent successor returned conclusion %#v, %v; want parent-key mismatch", conclusion, err)
	}
}

func TestReadinessReentryConclusionRequiresReadyProof(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	p.scriptCleanReview(2, p.baseSHA, pushed)
	p.reconcileUntilReady(t, 1)
	assertObservedReentryConclusion(t, p, domain.RunConclusion{Outcome: domain.RunOutcomePublished, Final: true})
	item := p.currentReadyItem(t)
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := raw.ExecContext(p.ctx, "DELETE FROM ready_item_pr_bindings WHERE item_id = ?", item.ID); err != nil {
		t.Fatal(err)
	}
	if _, conclusion, err := observedb.Borrow(p.store).ObserveConclusion(p.ctx, p.runID); err == nil {
		t.Fatalf("missing ready proof returned conclusion %#v", conclusion)
	}
}

func TestReadinessReentersAfterHeadChange(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarnessWithBoundIssue(t, "", 1986)
	p.publishReady(t)
	head := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	superseded, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: head,
	})
	if !started {
		t.Fatal("a head change started no re-entry")
	}
	reviews := p.recordReviews(t)
	p.scriptCleanReview(2, p.baseSHA, head)
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("re-entry result = %#v, %v", result, err)
	}
	p.assertReentered(t, superseded, 2, p.baseSHA, head)
	if len(reviews.requests) != 1 ||
		reviews.requests[0].BaseSHA != p.baseSHA || reviews.requests[0].HeadSHA != head ||
		reviews.files[0]["FOLLOWUP.md"] != "pushed after readiness\n" {
		t.Fatalf("review request = %#v, tree %#v", reviews.requests, reviews.files)
	}
	if p.room.runs != 2 || p.transport.MergeCount() != 0 {
		t.Fatalf("verification runs = %d, merges = %d, want 2 and 0",
			p.room.runs, p.transport.MergeCount())
	}
	assertVerificationResults(t, p.store, p.runID,
		domain.MilestoneVerificationPassed, domain.MilestoneVerificationPassed)
	assertObservedReentryConclusion(t, p, domain.RunConclusion{Outcome: domain.RunOutcomePublished, Final: true})
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 ||
		result.PublicationTasksCompleted != 0 {
		t.Fatalf("converged replay = %#v, %v", result, err)
	}
	if p.room.runs != 2 {
		t.Fatalf("converged replay re-ran verification: %d runs", p.room.runs)
	}
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		binding, err := tx.EffectiveWorkUnitPRBinding(p.ctx, p.declaration.ID)
		if err != nil {
			return err
		}
		if binding.HeadSHA != head {
			t.Fatalf("effective binding head = %s, want the pushed head %s", binding.HeadSHA, head)
		}
		pull := domain.PullMergeFact{
			Repo: binding.Repo, RepositoryID: binding.RepositoryID, PRNumber: binding.PRNumber,
			State: domain.PullRequestClosed, Merged: true, MergeCommitSHA: "deadbeef",
			BaseRef: binding.BaseRef, HeadSHA: binding.HeadSHA, ObservedAt: p.now,
		}
		issue := domain.IssueStateFact{
			Repo: binding.Repo, RepositoryID: binding.RepositoryID, IssueNumber: *p.declaration.BoundIssue,
			State: domain.IssueClosed, ClosedByCommitSHA: "deadbeef", ObservedAt: p.now,
		}
		if _, err := tx.AppendPullMergeFact(p.ctx, pull); err != nil {
			return err
		}
		if _, err := tx.AppendIssueStateFact(p.ctx, issue); err != nil {
			return err
		}
		completion, ok := domain.EvaluateWorkUnitCompletion(*p.declaration, binding, pull, &issue)
		if !ok {
			t.Fatal("fixture did not derive work-unit completion")
		}
		if err := tx.RecordWorkUnitCompletion(p.ctx, completion); err != nil {
			return err
		}
		invocation, err := tx.PublishedPublicationInvocationID(p.ctx, p.runID)
		if err != nil {
			return err
		}
		return tx.AppendRunMilestone(p.ctx, domain.RunMilestone{
			RunID: p.runID, Kind: domain.MilestoneWorkUnitCompleted,
			InvocationID: &invocation, RecordedAt: p.now,
		})
	}); err != nil {
		t.Fatal(err)
	}
	want := domain.RunConclusion{Outcome: domain.RunOutcomeCompleted, Final: true}
	assertObservedReentryConclusion(t, p, want)
	if got := authenticatedProductionConclusion(t, p); got != want {
		t.Fatalf("engine conclusion = %#v, want %#v", got, want)
	}
}

func TestReadinessReentryAtTheRoundLimitKeepsItsOwnItem(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"resolved dispute", "adjudication", "unoccupied", "open legacy exhaustion", "resolved legacy exhaustion"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hardLimit := 1
			if name == "adjudication" {
				hardLimit = 2
			}
			p := newProductionPublicationHarnessWithPolicyKeys(t, "", []domain.PolicyKey{{
				Key: "review.hard_round_limit", Value: fmt.Sprint(hardLimit),
				Provenance: domain.KeyProvenance{
					Source: domain.ProvenanceOverride,
					Digest: submissionDigest("run-production-publication", "review-hard-round-limit"),
				},
			}})
			ready := p.publishReady(t)
			if name == "adjudication" {
				p.seedReadinessRoundLimitAdjudication(t, ready)
			}
			head := p.replay.HeadSHA
			occupied := productionReviewItemIDForTest(p.runID, hardLimit)
			if name != "adjudication" && name != "unoccupied" {
				itemType := domain.AttentionReviewDispute
				actions := []domain.Action{domain.ActionDiscuss, domain.ActionStop}
				if strings.Contains(name, "legacy exhaustion") {
					itemType = domain.AttentionReviewDiminishing
					actions = []domain.Action{domain.ActionFinishNow}
				}
				seeded, err := domain.NewAttentionItem(domain.AttentionItemInput{
					ID: occupied, ProjectID: ready.ProjectID, Subject: ready.Subject,
					Type: itemType, Priority: domain.PriorityNormal,
					Reason:            "The earlier cycle used the round-limit identity.",
					RequestedDecision: actions, PRHeadSHA: head, ItemVersion: 1,
					InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
					CreatedAt: &p.now, DisplayNames: ready.DisplayNames,
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := p.attention.PutItem(p.ctx, seeded); err != nil {
					t.Fatal(err)
				}
				if name != "open legacy exhaustion" {
					seeded.ItemVersion, seeded.Status = 2, domain.StatusResolved
					if err := p.attention.PutItem(p.ctx, domaintest.MustConclude(seeded)); err != nil {
						t.Fatal(err)
					}
				}
			}
			head = p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
			fact := domain.ReadinessInvalidation{
				Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: head,
			}
			if _, started := p.invalidateReady(t, fact); !started {
				t.Fatal("invalidation started no re-entry")
			}
			reviews := p.recordReviews(t)
			if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
				t.Fatalf("re-entry result = %#v, %v", result, err)
			}
			end := p.externalReviewEnd(t)
			wantItems := 1
			if name == "open legacy exhaustion" {
				wantItems = 2
			}
			if len(end.reviewItems) != wantItems || end.readyItem || end.pending != 0 {
				t.Fatalf("cycle end = %#v", end)
			}
			want := domain.ItemID("production-readiness-review-exhaustion-" +
				strings.TrimPrefix(string(end.successor.PublicationID()), "publish-reentry-"))
			var item domain.AttentionItem
			for _, candidate := range end.reviewItems {
				if candidate.ID == want {
					item = candidate
				} else if candidate.ID != occupied || candidate.Status != domain.StatusOpen {
					t.Fatalf("unexpected review item = %#v", candidate)
				}
			}
			if item.ID != want || item.Type != domain.AttentionReviewDiminishing || item.PRHeadSHA != head {
				t.Fatalf("exhaustion item = %#v, want %s on %s", item, want, head)
			}
			if len(reviews.requests) != 0 || p.room.runs != 2 {
				t.Fatalf("review requests = %d, verification runs = %d", len(reviews.requests), p.room.runs)
			}
			var before []store.Snapshotted[domain.AttentionItem]
			if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
				var err error
				before, err = tx.ListAttentionItems(p.ctx)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 || result.PublicationTasksCompleted != 0 {
				t.Fatalf("converged replay = %#v, %v", result, err)
			}
			if after := p.externalReviewEnd(t); !reflect.DeepEqual(end, after) || len(reviews.requests) != 0 || p.room.runs != 2 {
				t.Fatalf("second pass changed the cycle: %#v", after)
			}
			if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
				after, err := tx.ListAttentionItems(p.ctx)
				if err == nil && !reflect.DeepEqual(before, after) {
					t.Fatal("second pass changed attention items")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func (p *productionPublicationHarness) seedReadinessRoundLimitAdjudication(t *testing.T, ready domain.AttentionItem) {
	t.Helper()
	finding := domain.Finding{
		ID: "round-limit-finding", RunID: p.runID, Source: "codex_local", Severity: domain.FindingSeverityP2,
		Location: &domain.FindingLocation{Path: "README.md", StartLine: 1, EndLine: 1},
		Message:  "outside the approved task", RawText: "outside the approved task", CreatedAt: p.now,
	}
	entry, err := domain.NewModelAdjudicationEntry(finding.ID, domain.GoalContradictory, nil,
		domain.RouteDecline, domain.ConfidenceHigh, "outside the approved task",
		nil, []string{"AGENTS.md"}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var artifact domain.FindingAdjudication
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		record, err := tx.LatestReviewRecord(p.ctx, p.runID)
		if err != nil {
			return err
		}
		record.InvocationID, record.Round = engine.ProductionReviewInvocationID(p.runID, 2), 2
		record.Admission = fake.RecordAdmission(domain.RoleReviewer, record.RunID, record.InvocationID)
		record.Outcome, record.FindingIDs = domain.ReviewFindings, []domain.FindingID{finding.ID}
		if err := tx.PutReviewRecord(p.ctx, record, []domain.Finding{finding}); err != nil {
			return err
		}
		run, err := tx.GetRun(p.ctx, p.runID)
		if err != nil {
			return err
		}
		artifact, err = domain.NewFindingAdjudication(p.runID, 2, run.SpecDigest, record.InstructionDigest,
			run.PolicyDigest, []domain.FindingAdjudicationEntry{entry}, "", p.now)
		if err != nil {
			return err
		}
		return tx.PutFindingAdjudication(p.ctx, artifact)
	}); err != nil {
		t.Fatal(err)
	}
	card, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: productionReviewItemIDForTest(p.runID, 2), ProjectID: ready.ProjectID, Subject: ready.Subject,
		Type: domain.AttentionFindingAdjudication, Priority: domain.PriorityHigh,
		Reason: "Choose the finding route.",
		RequestedDecision: []domain.Action{
			domain.ActionAcceptRecommendedRoute, domain.ActionDiscuss,
			domain.ActionStop, domain.ActionChooseAlternativeRoute,
		},
		PRHeadSHA: p.replay.HeadSHA, ItemVersion: 1,
		InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		CreatedAt: &p.now, DisplayNames: ready.DisplayNames,
		FindingAdjudication: &domain.FindingAdjudicationBinding{
			RunID: artifact.RunID, Round: artifact.Round, AdjudicationDigest: artifact.Digest,
			Proposals: []domain.FindingAdjudicationProposal{{
				FindingID: finding.ID, FindingMessage: finding.Message, FindingLocation: finding.Location,
				Producer: entry.Producer, GoalRelationship: entry.GoalRelationship,
				Compatibility: entry.Compatibility, Route: entry.Route, Rationale: entry.Rationale,
				Evidence: entry.Evidence, CitedRules: entry.CitedRules, Assumptions: entry.Assumptions,
				OpenQuestions: entry.OpenQuestions, Confidence: entry.Confidence,
				OfferedAlternatives: entry.OfferedAlternatives,
			}},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.attention.PutItem(p.ctx, card); err != nil {
		t.Fatal(err)
	}
	card.ItemVersion, card.Status = 2, domain.StatusResolved
	if err := p.attention.PutItem(p.ctx, domaintest.MustConclude(card)); err != nil {
		t.Fatal(err)
	}
}

func (p *productionPublicationHarness) reconcileUntilReady(t *testing.T, maxPasses int) {
	t.Helper()
	for pass := 1; pass <= maxPasses; pass++ {
		p.now = p.now.Add(time.Minute)
		if _, err := p.reconcileLanes(); err != nil {
			t.Fatalf("pass %d/%d: %v", pass, maxPasses, err)
		}
		var open bool
		if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
			id, err := tx.CurrentProductionReadyItemID(p.ctx, p.runID)
			if err != nil {
				return err
			}
			item, err := tx.GetAttentionItem(p.ctx, id)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			open = item.Status == domain.StatusOpen
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if open {
			return
		}
	}
	t.Fatalf("no open ready item within %d passes", maxPasses)
}

func TestReadinessReentryConvergesAcrossRestarts(t *testing.T) {
	t.Parallel()
	for _, transition := range []engine.DurableTransition{
		engine.DurableTransitionVerificationEvidence,
		engine.DurableTransitionReviewRequest,
		engine.DurableTransitionReviewResult,
		engine.DurableTransitionReadyItem,
	} {
		for _, side := range engine.AllDurableTransitionSides {
			t.Run(string(transition)+"/"+string(side), func(t *testing.T) {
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
				p.restartDurableState(t)
				reviewCalls := &faultReviewSource{ReviewSource: p.reviewer}
				p.reviewSource = reviewCalls
				p.scriptCleanReview(2, p.baseSHA, pushed)
				injected := false
				p.workflow = p.newEngine(t, productionCrashSeams{
					transitionHook: func(
						got engine.DurableTransition, observed engine.DurableTransitionSide,
					) error {
						if !injected && got == transition && observed == side {
							injected = true
							return errors.New("injected process loss")
						}
						return nil
					},
				}, true)
				if _, err := p.reconcileLanes(); err == nil || !injected {
					t.Fatalf("%s/%s did not interrupt the cycle: %v", transition, side, err)
				}
				p.restartDurableState(t)
				round := 2
				if transition == engine.DurableTransitionReviewRequest &&
					side == engine.DurableTransitionAfter {
					round = 3
				}
				p.scriptCleanReview(2, p.baseSHA, pushed)
				p.scriptCleanReview(3, p.baseSHA, pushed)
				p.workflow = p.newEngine(t, productionCrashSeams{}, true)
				p.reconcileUntilReady(t, 3)
				ready := p.assertReentered(t, superseded, round, p.baseSHA, pushed)
				p.restartDurableState(t)
				p.workflow = p.newEngine(t, productionCrashSeams{}, true)
				for range 2 {
					if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
						t.Fatalf("converged replay = %#v, %v", result, err)
					}
				}
				if got := p.currentReadyItem(t); got.ID != ready.ID || got.ItemVersion != ready.ItemVersion {
					t.Fatalf("restart rewrote the ready item: %#v", got)
				}
				for id, count := range reviewCalls.requestIDs {
					if count != 1 {
						t.Fatalf("restart requested review %s %d times, want 1", id, count)
					}
				}
				wantRuns := 2
				if transition == engine.DurableTransitionVerificationEvidence &&
					side == engine.DurableTransitionBefore {
					wantRuns = 3
				}
				if p.room.runs != wantRuns {
					t.Fatalf("verification runs = %d, want %d", p.room.runs, wantRuns)
				}
			})
		}
	}
}

func TestReadinessReentryDiscardsCycleWhenHeadMoves(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	second := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	superseded, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: second,
	})
	if !started {
		t.Fatal("a head change started no re-entry")
	}
	p.scriptCleanReview(2, p.baseSHA, second)
	var third string
	p.transport.OnHeadFetch(func(call int) {
		if call == 2 {
			third = p.pushToPullRequest(t, "LATER.md", "pushed during the cycle\n")
			p.scriptCleanReview(3, p.baseSHA, third)
		}
	})
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	if third == "" {
		t.Fatal("the cycle never checked the live head before readiness")
	}
	var discarded domain.AttentionItem
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		chain, err := tx.PublicationSuccessorChain(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if len(chain) != 2 || chain[1].Reentry == nil || chain[1].Reentry.HeadSHA != third ||
			chain[1].PredecessorItemID != chain[0].ReadyItemID() {
			t.Fatalf("successor chain = %#v", chain)
		}
		if chain[0].PredecessorItemID != superseded.ID {
			t.Fatalf("first cycle predecessor = %s, want %s", chain[0].PredecessorItemID, superseded.ID)
		}
		if discarded, err = tx.GetAttentionItem(p.ctx, chain[0].ReadyItemID()); err != nil {
			return err
		}
		if hold, held, err := tx.GetRunHold(p.ctx, p.runID); err != nil || held {
			t.Errorf("a moved head left run hold %#v, %v", hold, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fact := discarded.ReadinessInvalidation
	if discarded.Status != domain.StatusSuperseded || discarded.ItemVersion != 1 || fact == nil ||
		fact.Reason != domain.ReadinessInvalidationHeadChanged ||
		fact.Bound != second || fact.Observed != third {
		t.Fatalf("discarded ready item = %#v", discarded)
	}
	assertObservedReentryConclusion(t, p, domain.RunConclusion{Outcome: domain.RunOutcomePending})
	p.transport.OnHeadFetch(nil)
	p.reconcileUntilReady(t, 2)
	p.assertReentered(t, discarded, 3, p.baseSHA, third)
	assertObservedReentryConclusion(t, p, domain.RunConclusion{Outcome: domain.RunOutcomePublished, Final: true})
	if p.room.runs != 3 {
		t.Fatalf("verification runs = %d, want 3", p.room.runs)
	}
}

func TestReadinessReentryStopsOnHeadTheBranchLacks(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	absent := strings.Repeat("a", 40)
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: absent,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("missing head result = %#v, %v", result, err)
	}
	stop := p.reentryStopItem(t)
	if !strings.Contains(stop.Reason, absent) || !stop.Offers(domain.ActionStop) ||
		!stop.Offers(domain.ActionOpenPR) {
		t.Fatalf("stop item = %#v", stop)
	}
	if p.room.runs != 1 {
		t.Fatalf("a refused head was verified: %d runs", p.room.runs)
	}
}

func (p *productionPublicationHarness) reentryStopItem(t *testing.T) domain.AttentionItem {
	t.Helper()
	var stop domain.AttentionItem
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		successor, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if stop, err = tx.GetAttentionItem(p.ctx, successor.BlockedItemID()); err != nil {
			return err
		}
		held, err := tx.GetHeldItemPRBinding(p.ctx, stop.ID)
		if err != nil {
			return err
		}
		if held.PRNumber != p.forge.PullRequests()[0].Number {
			t.Errorf("stop item pull request = %d", held.PRNumber)
		}
		if _, err := tx.GetAttentionItem(p.ctx, successor.ReadyItemID()); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a stopped cycle wrote a ready item: %v", err)
		}
		if hold, held, err := tx.GetRunHold(p.ctx, p.runID); err != nil || held {
			t.Errorf("a stopped cycle left run hold %#v, %v", hold, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if stop.Status != domain.StatusOpen || stop.Type != domain.AttentionPublishBlocked {
		t.Fatalf("stop item = %#v", stop)
	}
	return stop
}

func TestReadinessReentryStopsOnFailedVerification(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	p.room.fail = true
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("failed verification result = %#v, %v", result, err)
	}
	stop := p.reentryStopItem(t)
	if len(stop.EvidenceSnapshot) == 0 || !strings.Contains(stop.Reason, pushed) {
		t.Fatalf("stop item = %#v", stop)
	}
	assertVerificationResults(t, p.store, p.runID,
		domain.MilestoneVerificationPassed, domain.MilestoneVerificationFailed)
	var review domain.ReviewRecord
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		review, err = tx.LatestReviewRecord(p.ctx, p.runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if review.Round != 1 {
		t.Fatalf("a failed verification still reached review round %d", review.Round)
	}
}

func TestReadinessReentryStopCardResolvesWhenItsPullRequestMerges(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	p.room.fail = true
	if result, err := p.reconcileLanes(); err != nil || result.BlockedItemsCreated != 1 {
		t.Fatalf("failed verification result = %#v, %v", result, err)
	}
	stop := p.reentryStopItem(t)
	var held domain.HeldItemPRBinding
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		held, err = tx.GetHeldItemPRBinding(p.ctx, stop.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mergeCommit := strings.Repeat("b", 40)
	merged := false
	pulls := 0
	reconciler := daemoncompose.ActiveResourceReconciler{
		Store: p.store,
		Pull: func(context.Context, string, int) (publish.PullObservation, error) {
			pulls++
			observation := publish.PullObservation{
				BaseRepoID: held.RepositoryID, Number: held.PRNumber, State: "open",
				BaseRef: held.BaseRef, HeadSHA: pushed,
			}
			if merged {
				observation.State, observation.Merged, observation.MergeCommitSHA = "closed", true, mergeCommit
			}
			return observation, nil
		},
		Now: func() time.Time { return time.Now().UTC() },
	}

	result, err := reconciler.Reconcile(p.ctx)
	if err != nil || len(result.Failures) != 0 {
		t.Fatalf("open pull request pass = %v, %v", result.Failures, err)
	}
	if pulls > 1 {
		t.Fatalf("one pass polled the pull request %d times", pulls)
	}
	if got := p.attentionItem(t, stop.ID); got.Status != domain.StatusOpen || got.ItemVersion != stop.ItemVersion {
		t.Fatalf("an open pull request changed the stop card: status %s version %d", got.Status, got.ItemVersion)
	}

	merged = true
	result, err = reconciler.Reconcile(p.ctx)
	if err != nil || len(result.Failures) != 0 {
		t.Fatalf("merged pull request pass = %v, %v", result.Failures, err)
	}
	got := p.attentionItem(t, stop.ID)
	if got.Status != domain.StatusResolved || got.Conclusion == nil ||
		got.Conclusion.Cause != domain.ConcludedByDaemon ||
		!strings.Contains(got.Conclusion.Reason, fmt.Sprintf("#%d", held.PRNumber)) ||
		!strings.Contains(got.Conclusion.Reason, mergeCommit) {
		t.Fatalf("stop card after the merge: status %s, conclusion %+v", got.Status, got.Conclusion)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(p.ctx, p.runID)
		if err != nil {
			return err
		}
		open, err := tx.ListOpenAttentionItemRecordsForTask(p.ctx, run.TaskID)
		if err != nil {
			return err
		}
		for _, item := range open {
			if item.Type == domain.AttentionPublishBlocked {
				t.Errorf("task %s still has an open blocked card %s", run.TaskID, item.ID)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (p *productionPublicationHarness) attentionItem(t *testing.T, id domain.ItemID) domain.AttentionItem {
	t.Helper()
	var item domain.AttentionItem
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItem(p.ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return item
}

func TestReadinessReentryStopsOnTreeVerificationRefuses(t *testing.T) {
	t.Parallel()
	h := newPublicationHarnessWithRecipe(t,
		[]byte(`{"commands":[["scripts/verify.sh"]],"capture":"none"}`))
	p := newProductionPublicationHarnessFromBase(t, h, "", nil, nil, nil)
	p.publishReady(t)
	head := p.pushCommitToPullRequest(t, func(dir string) {
		if err := os.Mkdir(filepath.Join(dir, "scripts"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../README.md", filepath.Join(dir, "scripts", "verify.sh")); err != nil {
			t.Fatal(err)
		}
	})
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: head,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	runs := p.room.runs
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("unverifiable tree result = %#v, %v", result, err)
	}
	stop := p.reentryStopItem(t)
	if !strings.Contains(stop.Reason, head) || !strings.Contains(stop.Reason, "symbolic link") ||
		!strings.Contains(stop.Reason, "scripts/verify.sh") {
		t.Fatalf("stop item = %#v", stop)
	}
	if p.room.runs != runs {
		t.Fatalf("a refused tree ran %d verification commands", p.room.runs-runs)
	}
	assertVerificationResults(t, p.store, p.runID,
		domain.MilestoneVerificationPassed, domain.MilestoneVerificationFailed)
	if result, err := p.reconcileLanes(); err != nil || result.BlockedItemsCreated != 0 {
		t.Fatalf("pass after the stop = %#v, %v", result, err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		pending, err := tx.ListPendingOutbox(p.ctx, engine.KindProductionPublicationRequested)
		if err != nil || len(pending) != 0 {
			t.Errorf("a stopped cycle left %d pending tasks, %v", len(pending), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadinessReentryStopWithdrawsItsOwnReadyItem(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	p.scriptCleanReview(2, p.baseSHA, pushed)
	injected := false
	p.workflow = p.newEngine(t, productionCrashSeams{
		transitionHook: func(got engine.DurableTransition, side engine.DurableTransitionSide) error {
			if !injected && got == engine.DurableTransitionReadyItem && side == engine.DurableTransitionAfter {
				injected = true
				return errors.New("injected process loss")
			}
			return nil
		},
	}, true)
	if _, err := p.reconcileLanes(); err == nil || !injected {
		t.Fatalf("the ready item write was not interrupted: %v", err)
	}
	if ready := p.currentReadyItem(t); ready.Status != domain.StatusOpen {
		t.Fatalf("interrupted cycle's ready item = %#v", ready)
	}
	replacement := t.TempDir()
	runGit(t, replacement, "init", "-q")
	if err := os.WriteFile(filepath.Join(replacement, "REWRITTEN.md"), []byte("rewritten\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, replacement, "add", "-A")
	runGit(t, replacement, "commit", "-q", "-m", "rewrite the branch")
	if err := p.transport.PushBranchHead(replacement, p.forge.PullRequests()[0].HeadRef,
		runGit(t, replacement, "rev-parse", "HEAD")); err != nil {
		t.Fatal(err)
	}

	p.restartDurableState(t)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if result, err := p.reconcileLanes(); err != nil || result.BlockedItemsCreated != 1 {
		t.Fatalf("pass after the force-push = %#v, %v", result, err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		successor, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil {
			return err
		}
		ready, err := tx.GetAttentionItem(p.ctx, successor.ReadyItemID())
		if err != nil {
			return err
		}
		if ready.Status != domain.StatusSuperseded {
			t.Errorf("stopped cycle's ready item = status %s, want superseded", ready.Status)
		}
		stop, err := tx.GetAttentionItem(p.ctx, successor.BlockedItemID())
		if err != nil {
			return err
		}
		if stop.Status != domain.StatusOpen || !strings.Contains(stop.Reason, pushed) {
			t.Errorf("stop item = %#v", stop)
		}
		pending, err := tx.ListPendingOutbox(p.ctx, engine.KindProductionPublicationRequested)
		if err != nil || len(pending) != 0 {
			t.Errorf("a stopped cycle left %d pending tasks, %v", len(pending), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadinessReentryFindingsRaiseReviewItem(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	p.reviewer.Script(engine.ProductionReviewInvocationID(p.runID, 2), fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.ReviewResult{
			BaseSHA: p.baseSHA, HeadSHA: pushed,
			CompletedAt: p.now, CompletionEvidence: productionDigest([]byte("re-entry findings")),
			Findings: []domain.Finding{{
				ID: "reentry-finding-1", RunID: p.runID, Source: "codex_local", Severity: "P1",
				Location: &domain.FindingLocation{Path: "README.md", StartLine: 1, EndLine: 1},
				Message:  "unsafe after the merge", RawText: "unsafe after the merge",
				CreatedAt: p.now,
			}},
		},
	})
	result, err := p.reconcileLanes()
	if err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
		t.Fatalf("findings result = %#v, %v", result, err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(p.ctx, productionReviewItemIDForTest(p.runID, 2))
		if err != nil {
			return err
		}
		if item.Type != domain.AttentionReviewDispute || item.Status != domain.StatusOpen ||
			item.PRHeadSHA != pushed {
			t.Errorf("review item = %#v", item)
		}
		successor, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if _, err := tx.GetAttentionItem(p.ctx, successor.ReadyItemID()); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("findings still wrote a ready item: %v", err)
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
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("findings replay = %#v, %v", result, err)
	}
}

func TestReadinessReentryHoldCarriesThePullRequest(t *testing.T) {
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
	p.workflow = p.newEngineWithApprovedRecipes(t, productionCrashSeams{}, true,
		map[domain.Digest]bool{productionDigest([]byte("another recipe")): true})
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("held result = %#v, %v", result, err)
	}
	var holdItem domain.ItemID
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		successor, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil {
			return err
		}
		holdItem = successor.BlockedItemID()
		held, err := tx.GetHeldItemPRBinding(p.ctx, holdItem)
		if err != nil {
			return err
		}
		if held.PRNumber != p.forge.PullRequests()[0].Number {
			t.Errorf("hold item pull request = %d", held.PRNumber)
		}
		hold, present, err := tx.GetRunHold(p.ctx, p.runID)
		if err != nil || !present || hold.Reason != domain.HoldRecipeRevoked {
			t.Errorf("run hold = %#v, %t, %v", hold, present, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if p.room.runs != 1 {
		t.Fatalf("a held cycle ran verification: %d runs", p.room.runs)
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	p.reconcileUntilReady(t, 2)
	p.assertReentered(t, superseded, 2, p.baseSHA, pushed)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(p.ctx, holdItem)
		if err != nil {
			return err
		}
		if item.Status == domain.StatusOpen {
			t.Errorf("hold item stayed open beside the ready item: %#v", item)
		}
		if hold, present, err := tx.GetRunHold(p.ctx, p.runID); err != nil || present {
			t.Errorf("run hold after readiness = %#v, %v", hold, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadinessReentryFindingsEndAnEarlierHold(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	p.workflow = p.newEngineWithApprovedRecipes(t, productionCrashSeams{}, true,
		map[domain.Digest]bool{productionDigest([]byte("another recipe")): true})
	if result, err := p.reconcileLanes(); err != nil || result.BlockedItemsCreated != 1 {
		t.Fatalf("held result = %#v, %v", result, err)
	}
	p.reviewer.Script(engine.ProductionReviewInvocationID(p.runID, 2), fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.ReviewResult{
			BaseSHA: p.baseSHA, HeadSHA: pushed,
			CompletedAt: p.now, CompletionEvidence: productionDigest([]byte("re-entry findings")),
			Findings: []domain.Finding{{
				ID: "reentry-finding-1", RunID: p.runID, Source: "codex_local", Severity: "P1",
				Location: &domain.FindingLocation{Path: "README.md", StartLine: 1, EndLine: 1},
				Message:  "unsafe after the merge", RawText: "unsafe after the merge",
				CreatedAt: p.now,
			}},
		},
	})
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	for range 3 {
		if _, err := p.reconcileLanes(); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		review, err := tx.GetAttentionItem(p.ctx, productionReviewItemIDForTest(p.runID, 2))
		if err != nil {
			return err
		}
		if review.Type != domain.AttentionReviewDispute || review.Status != domain.StatusOpen {
			t.Errorf("review item = %#v", review)
		}
		successor, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil {
			return err
		}
		hold, err := tx.GetAttentionItem(p.ctx, successor.BlockedItemID())
		if err != nil {
			return err
		}
		if hold.Status == domain.StatusOpen {
			t.Errorf("hold item stayed open beside the review item: %#v", hold)
		}
		if runHold, present, err := tx.GetRunHold(p.ctx, p.runID); err != nil || present {
			t.Errorf("run hold after the cycle ended = %#v, %v", runHold, err)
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

func TestReadinessReentryStartsOnlyFromTheCurrentInvalidation(t *testing.T) {
	t.Parallel()
	t.Run("base advanced", func(t *testing.T) {
		t.Parallel()
		p := newProductionPublicationHarness(t, "")
		p.publishReady(t)
		advanced := p.advanceBase(t, "UPSTREAM.md", "upstream change\n")
		if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
			Reason: domain.ReadinessInvalidationBaseAdvanced, Bound: p.baseSHA, Observed: advanced,
		}); started {
			t.Fatal("a base advance re-entered")
		}
		p.assertNoPublicationTask(t)
	})
	t.Run("retargeted", func(t *testing.T) {
		t.Parallel()
		p := newProductionPublicationHarness(t, "")
		p.publishReady(t)
		if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
			Reason: domain.ReadinessInvalidationRetargeted, Bound: "main", Observed: "release",
		}); started {
			t.Fatal("a retargeted pull request re-entered")
		}
		p.assertNoPublicationTask(t)
	})
	t.Run("head change from another head", func(t *testing.T) {
		t.Parallel()
		p := newProductionPublicationHarness(t, "")
		p.publishReady(t)
		if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
			Reason: domain.ReadinessInvalidationHeadChanged,
			Bound:  strings.Repeat("b", 40), Observed: strings.Repeat("c", 40),
		}); started {
			t.Fatal("a head change bound to another head re-entered")
		}
		p.assertNoPublicationTask(t)
	})
	t.Run("second writer", func(t *testing.T) {
		t.Parallel()
		p := newProductionPublicationHarness(t, "")
		p.publishReady(t)
		head := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
		superseded, started := p.invalidateReady(t, domain.ReadinessInvalidation{
			Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: head,
		})
		if !started {
			t.Fatal("a head change started no re-entry")
		}
		if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
			again, err := engine.StartReadinessReentry(p.ctx, tx, superseded, nil)
			if again {
				t.Error("one invalidation started two cycles")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
			chain, err := tx.PublicationSuccessorChain(p.ctx, p.runID)
			if err != nil {
				return err
			}
			pending, err := tx.ListPendingOutbox(p.ctx, engine.KindProductionPublicationRequested)
			if err != nil {
				return err
			}
			if len(chain) != 1 || len(pending) != 1 {
				t.Errorf("chain = %d, pending tasks = %d, want one each", len(chain), len(pending))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func (p *productionPublicationHarness) assertNoPublicationTask(t *testing.T) {
	t.Helper()
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		pending, err := tx.ListPendingOutbox(p.ctx, engine.KindProductionPublicationRequested)
		if err != nil {
			return err
		}
		chain, err := tx.PublicationSuccessorChain(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if len(pending) != 0 || len(chain) != 0 {
			t.Errorf("skipped invalidation left %d tasks and %d successors", len(pending), len(chain))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadinessReentryReadsItsVerdictFromTheVerificationReport(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	p.room.fail = true
	p.workflow = p.newEngine(t, productionCrashSeams{
		afterVerification: func() error { return errors.New("injected process loss") },
	}, true)
	if _, err := p.reconcileLanes(); err == nil {
		t.Fatal("the crash seam after verification did not interrupt the cycle")
	}
	p.restartDurableState(t)

	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	}()
	const kind = "production_reentry_verification_checkpoint"
	var payload []byte
	if err := raw.QueryRowContext(p.ctx,
		"SELECT payload FROM inbox WHERE kind=?", kind).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	failed, passed := []byte(`"outcome":"failed"`), []byte(`"outcome":"passed"`)
	if bytes.Count(payload, failed) != 1 {
		t.Fatalf("checkpoint does not record one failed outcome: %s", payload)
	}
	if _, err := raw.ExecContext(p.ctx, "UPDATE inbox SET payload=? WHERE kind=?",
		bytes.Replace(payload, failed, passed, 1), kind); err != nil {
		t.Fatal(err)
	}

	p.scriptCleanReview(2, p.baseSHA, pushed)
	reviews := p.recordReviews(t)
	if _, err := p.reconcileLanes(); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("altered verdict: err = %v, want a parent-key mismatch", err)
	}
	if len(reviews.requests) != 0 {
		t.Fatalf("an altered verdict reached review (%d requests)", len(reviews.requests))
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		successor, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if _, err := tx.GetAttentionItem(p.ctx, successor.ReadyItemID()); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("an altered verdict wrote a ready item: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUnreadableReentryTaskDoesNotEndTheEngineLoop(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	stranded := domain.RunID("run-unreadable-reentry")
	seedFutureVersionProductionRun(t, p, stranded, "freeside.production-invocation/v2")
	key := domain.PublicationSuccessor{
		Version: domain.PublicationReentryVersion, RunID: stranded,
		PredecessorItemID:       domain.ItemID("production-ready-" + string(stranded)),
		PriorReviewInvocationID: engine.ProductionReviewInvocationID(stranded, 1),
		ReviewRound:             2,
		Origin:                  domain.PublicationSuccessorReadinessInvalidation,
		Reentry: &domain.PublicationSuccessorReentry{
			Reason:  domain.ReadinessInvalidationHeadChanged,
			BaseSHA: strings.Repeat("b", 40), HeadSHA: strings.Repeat("c", 40),
		},
	}.TaskKey()
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(
			p.ctx, key, engine.KindProductionPublicationRequested,
			[]byte(`{"version":9,"run_id":"run-unreadable-reentry"}`),
		)
		return err
	}); err != nil {
		t.Fatalf("seed unreadable re-entry task: %v", err)
	}
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatalf("reconcile beside an unreadable re-entry task: %v", err)
	}
	p.assertReady(t)
	var item domain.AttentionItem
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItemRecord(
			p.ctx, domain.ItemID("production-task-quarantined-1-"+string(stranded)))
		return err
	}); err != nil {
		t.Fatalf("read task quarantine item: %v", err)
	}
	if item.Type != domain.AttentionExecutionFailure || item.Status != domain.StatusOpen {
		t.Fatalf("task quarantine item = %#v", item)
	}
}

func TestReadinessReentryStopIsTheNextVersionOfAnEarlierHold(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	p.workflow = p.newEngineWithApprovedRecipes(t, productionCrashSeams{}, true,
		map[domain.Digest]bool{productionDigest([]byte("another recipe")): true})
	if result, err := p.reconcileLanes(); err != nil || result.BlockedItemsCreated != 1 {
		t.Fatalf("held result = %#v, %v", result, err)
	}
	var hold domain.AttentionItem
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		successor, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil {
			return err
		}
		hold, err = tx.GetAttentionItem(p.ctx, successor.BlockedItemID())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if err := p.transport.DeleteBranch(p.forge.PullRequests()[0].HeadRef); err != nil {
		t.Fatal(err)
	}
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatalf("stop after the hold: %v", err)
	}
	stop := p.reentryStopItem(t)
	if stop.ID != hold.ID || stop.ItemVersion <= hold.ItemVersion ||
		!strings.Contains(stop.Reason, "does not contain the head commit") {
		t.Fatalf("stop = %s v%d %q, want the next version of hold %s v%d",
			stop.ID, stop.ItemVersion, stop.Reason, hold.ID, hold.ItemVersion)
	}
}
