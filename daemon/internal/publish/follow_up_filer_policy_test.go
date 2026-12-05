package publish_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const issueWorkflowPath = ".github/workflows/label.yml"

// trustIssues records a trust profile that accepts one issues workflow, and
// points the harness auditor at a default branch running that exact workflow.
func (h *filingHarness) trustIssues() {
	h.t.Helper()
	h.trustIssuesFor(testRepoID)
}

func (h *filingHarness) trustIssuesFor(repositoryID int64) {
	h.t.Helper()
	accepted := []domain.IssueCommentWorkflow{{Path: issueWorkflowPath, Digest: filingDigest("i")}}
	h.audit = workflowAuditForRepo(h.t, filingRepo)
	h.audit.IssueWorkflows = accepted
	evidence := workflowAuditEvidenceForRepo(h.t, filingRepo)
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       filingRepo,
		RepositoryID:               repositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        evidence.Digest(),
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: testRecipe},
		AllowIssueWorkflows:        true,
		IssueWorkflows:             accepted,
	})
	if err != nil {
		h.t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	if err := h.store.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(context.Background(), profile, filingAt)
	}); err != nil {
		h.t.Fatalf("record trust profile: %v", err)
	}
}

// proposePending admits a follow-up filing instance without opening a card or
// recording any approval, as the engine does when gates.follow_up_filing is
// off and the trust profile accepts the repository's issues workflows.
func (h *filingHarness) proposePending(run filingRun, finding int) domain.ProposalInstance {
	h.t.Helper()
	ctx := context.Background()
	proposal := h.proposal(run, finding, filingBody)
	created := filingAt.Add(time.Hour + time.Duration(finding)*time.Minute)
	var instance domain.ProposalInstance
	if err := h.store.Write(ctx, func(tx *store.WriteTx) error {
		err := storetest.PutNewDuplicateSearch(ctx, tx, run.id, proposal.FilingProposal.Source,
			domain.FollowUpFilingRepository{Repo: run.target.Repo, RepositoryID: run.target.RepositoryID}, created)
		if err != nil {
			return err
		}
		instance, _, err = tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{
				Source:          domain.ProposalSourceUpstreamEvent,
				UpstreamEventID: fmt.Sprintf("pending-filing-%s-%d", run.id, finding),
			},
			domain.ProposalBatchID(fmt.Sprintf("batch-%s-%d", run.id, finding)), proposal, created)
		return err
	}); err != nil {
		h.t.Fatalf("propose pending filing %s/%d: %v", run.id, finding, err)
	}
	return instance
}

// TestFollowUpFilerAutonomousAcceptedFilesAndNotifies: with the gate off and
// the issues set accepted, the filer rechecks at the default branch, records a
// policy approval, rechecks again before creating, ledgers the issue, and
// raises one advisory follow_up_filing_filed notice with no card opened.
func TestFollowUpFilerAutonomousAcceptedFilesAndNotifies(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	run := h.seedRun("run-auto", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	instance := h.proposePending(run, 0)

	h.mustPass()

	issues := h.forgeIssues()
	if len(issues) != 1 {
		t.Fatalf("created issues = %d, want 1", len(issues))
	}
	h.assertLedgered(instance.ID, issues[0].Number)
	if h.audits != 3 {
		t.Fatalf("audits = %d, want 3 (first recheck + pre-open recheck + pre-create recheck)", h.audits)
	}
	for _, ref := range h.auditedRefs {
		if ref != "main" {
			t.Fatalf("audited ref = %q, want main", ref)
		}
	}
	h.assertNotice(instance.ID, "follow_up_filing_filed", domain.StatusOpen)
	notice := h.healthItem(instance.ID, "follow_up_filing_filed")
	wantIssueRef := fmt.Sprintf("%s#%d", filingRepo, issues[0].Number)
	if !strings.Contains(notice.Reason, wantIssueRef) {
		t.Fatalf("filed notice %q does not name %q", notice.Reason, wantIssueRef)
	}
	if err := h.store.Read(context.Background(), func(tx *store.ReadTx) error {
		_, _, open, err := tx.OpenEffectItemForInstance(context.Background(), instance.ID)
		if err != nil {
			return err
		}
		if open {
			t.Fatal("autonomous filing opened an effect_proposal card")
		}
		approved, err := tx.ApprovedFollowUpFiling(context.Background(), instance.ID)
		if err != nil {
			return err
		}
		if !approved.ByPolicy {
			t.Fatal("approval not marked ByPolicy")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestFollowUpFilerAutonomousAdoptedNotifiesEvenWhenWorkflowClosed: adopting a
// lost create response for a policy-approved filing raises the filed notice in
// the ledger transaction even after the run's workflow closes.
func TestFollowUpFilerAutonomousAdoptedNotifiesEvenWhenWorkflowClosed(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	run := h.seedRun("run-auto-adopt", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	instance := h.proposePending(run, 0)

	h.respond(fakeCreateResponse{Commit: true, Drop: true})
	h.mustPass()
	if h.filed(instance.ID) != nil {
		t.Fatal("lost response should not be ledgered before settle")
	}

	// Close the run's workflow while the create is settling.
	publish.CloseWorkflowForTest(t, h.store, run.id, h.now)
	h.advance(10 * time.Minute)
	h.mustPass()

	issues := h.forgeIssues()
	if len(issues) != 1 {
		t.Fatalf("forge issues = %d, want 1", len(issues))
	}
	h.assertLedgered(instance.ID, issues[0].Number)
	h.assertNotice(instance.ID, "follow_up_filing_filed", domain.StatusOpen)
	notice := h.healthItem(instance.ID, "follow_up_filing_filed")
	if !strings.Contains(notice.Reason, fmt.Sprintf("%s#%d", filingRepo, issues[0].Number)) {
		t.Fatalf("adopted filed notice %q does not name the filed issue", notice.Reason)
	}
}

// TestFollowUpFilerAutonomousFirstRecheckDriftOpensCardAndNotifiesOnce: when
// the issues set drifts before the filer's first recheck, each pending filing
// takes its card with no policy approval recorded, nothing is created, and the
// run gets at most one follow_up_filing_autonomy_refused notice. A pending
// filing whose workflow already closed gets neither a card nor a policy
// approval.
func TestFollowUpFilerAutonomousFirstRecheckDriftOpensCardAndNotifiesOnce(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	// Drift the audited issues set relative to the approved profile.
	h.audit.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: issueWorkflowPath, Digest: filingDigest("d")}}

	run := h.seedRun("run-drift-1", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	first := h.proposePending(run, 0)
	second := h.proposePending(run, 1)

	closedRun := h.seedRun("run-closed-pending", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	closedPending := h.proposePending(closedRun, 0)
	publish.CloseWorkflowForTest(t, h.store, closedRun.id, h.now)

	h.mustPass()

	if len(h.forgeIssues()) != 0 {
		t.Fatalf("drifted filings created %d issues, want 0", len(h.forgeIssues()))
	}
	if err := h.store.Read(context.Background(), func(tx *store.ReadTx) error {
		for _, id := range []domain.ProposalInstanceID{first.ID, second.ID} {
			if _, err := tx.ApprovedFollowUpFiling(context.Background(), id); !errors.Is(err, domain.ErrFollowUpFilingNotApproved) {
				t.Fatalf("drifted %q approval = %v, want ErrFollowUpFilingNotApproved", id, err)
			}
			_, _, open, err := tx.OpenEffectItemForInstance(context.Background(), id)
			if err != nil {
				return err
			}
			if !open {
				t.Fatalf("drifted %q did not open its card", id)
			}
		}
		noticeID := publish.FollowUpFilingAutonomyRefusedItemID(run.id)
		notice, err := tx.GetAttentionItem(context.Background(), noticeID)
		if err != nil {
			t.Fatalf("autonomy refused notice: %v", err)
		}
		if notice.HealthDiagnostic == nil || notice.HealthDiagnostic.Code != "follow_up_filing_autonomy_refused" {
			t.Fatalf("notice diagnostic = %+v", notice.HealthDiagnostic)
		}
		if notice.Reason != publish.FollowUpFilingAutonomyRefusedReason(run.id, filingRepo) {
			t.Fatalf("notice reason = %q, want %q", notice.Reason, publish.FollowUpFilingAutonomyRefusedReason(run.id, filingRepo))
		}
		// Closed workflow pending filing gets neither card nor policy approval nor notice.
		if _, err := tx.ApprovedFollowUpFiling(context.Background(), closedPending.ID); !errors.Is(err, domain.ErrFollowUpFilingNotApproved) {
			t.Fatalf("closed workflow %q approval = %v", closedPending.ID, err)
		}
		if _, _, open, err := tx.OpenEffectItemForInstance(context.Background(), closedPending.ID); err != nil || open {
			t.Fatalf("closed workflow %q card open=%t err=%v", closedPending.ID, open, err)
		}
		if _, err := tx.GetAttentionItem(context.Background(), publish.FollowUpFilingAutonomyRefusedItemID(closedRun.id)); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("closed workflow notice = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestFollowUpFilerAutonomousSecondRecheckDriftRefuses: when the issues set
// drifts after policy approval and before the create, the filing ends refused
// with a follow_up_filing_refused notice and sends nothing.
func TestFollowUpFilerAutonomousSecondRecheckDriftRefuses(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	approvedAudit := h.audit
	driftedAudit := h.audit
	driftedAudit.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: issueWorkflowPath, Digest: filingDigest("e")}}
	h.auditFn = func(_, baseRef string) (domain.WorkflowAudit, error) {
		if h.audits == 1 {
			a := approvedAudit
			a.AuditedRef = baseRef
			return a, nil
		}
		a := driftedAudit
		a.AuditedRef = baseRef
		return a, nil
	}

	run := h.seedRun("run-drift-2", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	instance := h.proposePending(run, 0)

	h.mustPass()

	if len(h.forgeIssues()) != 0 {
		t.Fatalf("second-recheck drift created %d issues, want 0", len(h.forgeIssues()))
	}
	if h.audits != 3 {
		t.Fatalf("audits = %d, want 3", h.audits)
	}
	notice := h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
		domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
	if !strings.Contains(notice.Reason, "issues workflows on main") {
		t.Fatalf("refusal notice %q does not explain issues workflow drift", notice.Reason)
	}
}

// TestFollowUpFilerAutonomousAuditErrorRetriesWithoutApprovingOrOpeningCard:
// an audit failure leaves a pending filing pending with no policy approval and
// no card; the next pass retries and files once the audit succeeds.
func TestFollowUpFilerAutonomousAuditErrorRetriesWithoutApprovingOrOpeningCard(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	auditErr := errors.New("github audit unavailable")
	failAudit := true
	h.auditFn = func(_, baseRef string) (domain.WorkflowAudit, error) {
		if failAudit {
			return domain.WorkflowAudit{}, auditErr
		}
		a := h.audit
		a.AuditedRef = baseRef
		return a, nil
	}

	run := h.seedRun("run-audit-err", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	instance := h.proposePending(run, 0)

	if err := h.pass(); !errors.Is(err, auditErr) {
		t.Fatalf("pass error = %v, want %v", err, auditErr)
	}
	if len(h.forgeIssues()) != 0 {
		t.Fatalf("created %d issues on audit error, want 0", len(h.forgeIssues()))
	}
	if err := h.store.Read(context.Background(), func(tx *store.ReadTx) error {
		if _, err := tx.ApprovedFollowUpFiling(context.Background(), instance.ID); !errors.Is(err, domain.ErrFollowUpFilingNotApproved) {
			t.Fatalf("approval after audit error = %v, want ErrFollowUpFilingNotApproved", err)
		}
		if _, _, open, err := tx.OpenEffectItemForInstance(context.Background(), instance.ID); err != nil || open {
			t.Fatalf("card after audit error open=%t err=%v, want false", open, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Persistent audit failure past the stall threshold raises a pending-specific
	// stall notice that does not claim later filings wait behind it.
	h.advance(16 * time.Minute)
	if err := h.pass(); !errors.Is(err, auditErr) {
		t.Fatalf("stalled pass error = %v, want %v", err, auditErr)
	}
	stalled := h.healthItem(instance.ID, "follow_up_filing_stalled")
	if stalled == nil || stalled.Status != domain.StatusOpen ||
		!strings.Contains(stalled.Reason, "check whether it may file without a card") ||
		!strings.Contains(stalled.Reason, "Nothing was filed and no approval card opened") ||
		strings.Contains(stalled.Reason, "wait behind it") {
		t.Fatalf("pending stall notice = %+v, want accurate pending-stall wording", stalled)
	}

	failAudit = false
	h.mustPass()
	issues := h.forgeIssues()
	if len(issues) != 1 {
		t.Fatalf("retry created %d issues, want 1", len(issues))
	}
	h.assertLedgered(instance.ID, issues[0].Number)
	h.assertNotice(instance.ID, "follow_up_filing_stalled", domain.StatusResolved)
}

// TestFollowUpFilerCardApprovedSkipsAuditorAndFiledNotice: a human-approved
// card filing files without calling the workflow auditor and raises no
// follow_up_filing_filed notice.
func TestFollowUpFilerCardApprovedSkipsAuditorAndFiledNotice(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	run := h.seedRun("run-card", nil, nil)
	instance := h.approve(run, 0)

	h.mustPass()

	issues := h.forgeIssues()
	if len(issues) != 1 {
		t.Fatalf("created %d issues, want 1", len(issues))
	}
	h.assertLedgered(instance.ID, issues[0].Number)
	if h.audits != 0 {
		t.Fatalf("card-approved filing called auditor %d times, want 0", h.audits)
	}
	if err := h.store.Read(context.Background(), func(tx *store.ReadTx) error {
		_, err := tx.GetAttentionItem(context.Background(), domain.ItemID("follow-up-filing/"+string(instance.ID)+"/follow_up_filing_filed"))
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("card-approved filing filed notice = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// fixFindingInRoundTwo records a later review round and clean remediation that
// marks finding fixed, so an earlier deferred-disposition filing for it goes
// stale.
func (h *filingHarness) fixFindingInRoundTwo(run filingRun, finding domain.Finding) {
	h.t.Helper()
	ctx := context.Background()
	r2ID := domain.InvocationID("review-" + string(run.id) + "-2")
	r2, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: r2ID, RunID: run.id, Round: 2,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.id, r2ID),
		ConfigurationDigest: filingDigest("c"), InstructionDigest: filingDigest("d"),
		BaseSHA: "base", HeadSHA: "head-2", CompletedAt: filingAt.Add(3 * time.Hour),
		CompletionEvidence: filingDigest("e"), Outcome: domain.ReviewFindings,
		FindingIDs: []domain.FindingID{finding.ID},
	})
	if err != nil {
		h.t.Fatal(err)
	}
	r3ID := domain.InvocationID("review-" + string(run.id) + "-3")
	r3, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: r3ID, RunID: run.id, Round: 3,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.id, r3ID),
		ConfigurationDigest: filingDigest("c"), InstructionDigest: filingDigest("d"),
		BaseSHA: "base", HeadSHA: "head-3", CompletedAt: filingAt.Add(4 * time.Hour),
		CompletionEvidence: filingDigest("e"), Outcome: domain.ReviewClean,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutReviewRecord(ctx, r2, []domain.Finding{finding}); err != nil {
			return err
		}
		if err := tx.PutReviewRecord(ctx, r3, nil); err != nil {
			return err
		}
		return tx.PutFindingDisposition(ctx, domain.ReviewDispositionRecord{
			FindingID: finding.ID, RunID: run.id, Round: 2,
			Disposition: domain.ReviewDispositionFixed, Reason: "fixed in round 2",
			RemediationInvocationID: r3.InvocationID, CreatedAt: filingAt.Add(5 * time.Hour),
		})
	}); err != nil {
		h.t.Fatalf("fix finding in round 2: %v", err)
	}
}

// TestFollowUpFilerUnreadableWhenApprovalLostAfterIntentOpens: once an intent
// is open with a dispatched attempt, an approval row that stops reading (for
// example the decision row now says decline) raises follow_up_filing_unreadable
// instead of stopping silently, so an already-sent create is reported.
func TestFollowUpFilerUnreadableWhenApprovalLostAfterIntentOpens(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	run := h.seedRun("run-lost-approval", nil, nil)
	instance := h.approve(run, 0)

	h.respond(fakeCreateResponse{Commit: true, Drop: true})
	h.mustPass()
	if intent := h.intent(instance.ID); intent == nil || len(intent.Attempts) != 1 || intent.Terminal != nil {
		t.Fatalf("intent after dropped create = %+v, want open with 1 attempt", intent)
	}

	h.tamper(`UPDATE effect_proposal_decisions SET action = 'decline', selected_digest = NULL WHERE instance_id = ?`,
		string(instance.ID))
	h.advance(10 * time.Minute)

	err := h.pass()
	if err == nil || !strings.Contains(err.Error(), string(instance.ID)) {
		t.Fatalf("pass after decision changed under open intent = %v, want error naming %q", err, instance.ID)
	}
	item := h.healthItem(instance.ID, "follow_up_filing_unreadable")
	if item == nil || item.Status != domain.StatusOpen ||
		!strings.Contains(item.Reason, string(instance.ID)) ||
		!strings.Contains(item.Reason, "the issue may exist") {
		t.Fatalf("unreadable notice = %+v, want open notice naming instance and warning issue may exist", item)
	}
	if h.creates() != 1 {
		t.Fatalf("create requests = %d, want 1", h.creates())
	}
}

// TestFollowUpFilerStalePendingFilingSkipsAuditCardAndApproval: a pending
// filing whose source went stale takes no workflow audit, no card, and no
// policy approval, and shows withdrawn in the run outcome list. If the source
// goes stale during a drifted audit, the write-lock recheck prevents opening
// a card or raising the autonomy-refused notice.
func TestFollowUpFilerStalePendingFilingSkipsAuditCardAndApproval(t *testing.T) {
	t.Parallel()
	t.Run("stale before pass", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		h.trustIssues()
		h.audit.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: issueWorkflowPath, Digest: filingDigest("d")}}
		run := h.seedRun("run-stale-pending", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
		instance := h.proposePending(run, 0)
		h.fixFindingInRoundTwo(run, run.findings[0])

		h.mustPass()

		if h.audits != 0 {
			t.Fatalf("audits = %d, want 0 for a stale pending filing", h.audits)
		}
		if len(h.forgeIssues()) != 0 {
			t.Fatalf("created %d issues, want 0", len(h.forgeIssues()))
		}
		if err := h.store.Read(context.Background(), func(tx *store.ReadTx) error {
			if _, err := tx.ApprovedFollowUpFiling(context.Background(), instance.ID); !errors.Is(err, domain.ErrFollowUpFilingNotApproved) {
				t.Fatalf("approval = %v, want ErrFollowUpFilingNotApproved", err)
			}
			if _, _, open, err := tx.OpenEffectItemForInstance(context.Background(), instance.ID); err != nil || open {
				t.Fatalf("card open=%t err=%v, want false", open, err)
			}
			if _, err := tx.GetAttentionItem(context.Background(), publish.FollowUpFilingAutonomyRefusedItemID(run.id)); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("autonomy refused notice = %v, want ErrNotFound", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		outcomes := h.runOutcomes(run.id)
		posts := postsByInstance(t, outcomes, instance)
		assertPost(t, posts[instance.ID], domain.EffectFollowUpFiling, signet.RunOutcomeWithdrawn)
	})

	t.Run("stale during drifted audit", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		h.trustIssues()
		drifted := h.audit
		drifted.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: issueWorkflowPath, Digest: filingDigest("d")}}
		run := h.seedRun("run-stale-mid-audit", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
		instance := h.proposePending(run, 0)
		h.auditFn = func(_, baseRef string) (domain.WorkflowAudit, error) {
			h.fixFindingInRoundTwo(run, run.findings[0])
			a := drifted
			a.AuditedRef = baseRef
			return a, nil
		}

		h.mustPass()

		if h.audits != 1 {
			t.Fatalf("audits = %d, want 1", h.audits)
		}
		if len(h.forgeIssues()) != 0 {
			t.Fatalf("created %d issues, want 0", len(h.forgeIssues()))
		}
		if err := h.store.Read(context.Background(), func(tx *store.ReadTx) error {
			if _, err := tx.ApprovedFollowUpFiling(context.Background(), instance.ID); !errors.Is(err, domain.ErrFollowUpFilingNotApproved) {
				t.Fatalf("approval = %v, want ErrFollowUpFilingNotApproved", err)
			}
			if _, _, open, err := tx.OpenEffectItemForInstance(context.Background(), instance.ID); err != nil || open {
				t.Fatalf("card open=%t err=%v, want false", open, err)
			}
			if _, err := tx.GetAttentionItem(context.Background(), publish.FollowUpFilingAutonomyRefusedItemID(run.id)); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("autonomy refused notice = %v, want ErrNotFound", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		outcomes := h.runOutcomes(run.id)
		posts := postsByInstance(t, outcomes, instance)
		assertPost(t, posts[instance.ID], domain.EffectFollowUpFiling, signet.RunOutcomeWithdrawn)
	})
}

// TestFollowUpFilerAutonomousRechecksBeforeRetryCreate: the filer rechecks the
// issues workflow set again immediately before each create, including a retry
// after a transient rate-limit rejection. Drift before the retry refuses the
// filing without sending a second create request.
func TestFollowUpFilerAutonomousRechecksBeforeRetryCreate(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	run := h.seedRun("run-retry-drift", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	instance := h.proposePending(run, 0)

	h.respond(fakeCreateResponse{Status: http.StatusTooManyRequests})
	h.mustPass()

	if h.creates() != 1 {
		t.Fatalf("creates after first attempt = %d, want 1", h.creates())
	}
	if h.audits != 3 {
		t.Fatalf("audits after first attempt = %d, want 3", h.audits)
	}
	if intent := h.intent(instance.ID); intent == nil || intent.Terminal != nil || len(intent.Attempts) != 1 {
		t.Fatalf("intent after rate limit = %+v, want open with 1 attempt", intent)
	}

	h.audit.IssueWorkflows = []domain.IssueCommentWorkflow{{Path: issueWorkflowPath, Digest: filingDigest("e")}}
	h.advance(2 * time.Minute)
	h.mustPass()

	if h.creates() != 1 {
		t.Fatalf("creates after drifted retry = %d, want 1", h.creates())
	}
	if h.audits != 4 {
		t.Fatalf("audits after drifted retry = %d, want 4", h.audits)
	}
	notice := h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
		domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
	if !strings.Contains(notice.Reason, "issues workflows on main") {
		t.Fatalf("refusal notice %q does not explain issues workflow drift", notice.Reason)
	}
}

// TestFollowUpFilerAutonomousSecondRecheckAuditErrorRetries: an audit error at
// the pre-create recheck in dispatch sends nothing and leaves the intent open;
// the next pass rechecks and files.
func TestFollowUpFilerAutonomousSecondRecheckAuditErrorRetries(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	auditErr := errors.New("audit error before create")
	h.auditFn = func(_, baseRef string) (domain.WorkflowAudit, error) {
		if h.audits == 3 {
			return domain.WorkflowAudit{}, auditErr
		}
		a := h.audit
		a.AuditedRef = baseRef
		return a, nil
	}
	run := h.seedRun("run-second-audit-err", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	instance := h.proposePending(run, 0)

	if err := h.pass(); !errors.Is(err, auditErr) {
		t.Fatalf("pass error = %v, want %v", err, auditErr)
	}
	if h.creates() != 0 {
		t.Fatalf("creates on second-recheck audit error = %d, want 0", h.creates())
	}
	if h.audits != 3 {
		t.Fatalf("audits = %d, want 3", h.audits)
	}
	if intent := h.intent(instance.ID); intent == nil || intent.Terminal != nil || len(intent.Attempts) != 0 {
		t.Fatalf("intent after second-recheck audit error = %+v, want open with 0 attempts", intent)
	}

	h.mustPass()

	if h.audits != 4 {
		t.Fatalf("audits after recovery = %d, want 4", h.audits)
	}
	issues := h.forgeIssues()
	if len(issues) != 1 {
		t.Fatalf("created %d issues after recovery, want 1", len(issues))
	}
	h.assertLedgered(instance.ID, issues[0].Number)
	h.assertNotice(instance.ID, "follow_up_filing_filed", domain.StatusOpen)
}

// TestFollowUpFilerAutonomousFirstRecheckRefusalsWithoutDrift: when the first
// recheck finds no trust profile, a newer profile without allow_issue_workflows
// recorded after the filing became pending, or a definite target repository
// error (missing issues: write permission or repository gone), the filing opens
// its card with no policy approval and raises the run's one
// follow_up_filing_autonomy_refused notice.
func TestFollowUpFilerAutonomousFirstRecheckRefusalsWithoutDrift(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(h *filingHarness)
	}{
		{
			name:  "no profile recorded",
			setup: func(*filingHarness) {},
		},
		{
			name: "profile without key after pending",
			setup: func(h *filingHarness) {
				// Empty observed issues set: only the absent key refuses.
				h.audit.IssueWorkflows = nil
				evidence := workflowAuditEvidenceForRepo(h.t, filingRepo)
				profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
					Repo:                       filingRepo,
					RepositoryID:               testRepoID,
					PRExecution:                domain.PRExecutionAuditedSameRepo,
					CandidateAutomationChanges: domain.AutomationChangesBlocked,
					PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
					CommitPlan:                 domain.CommitPlanSingleCommit,
					MessageRuleset:             domain.MessageRulesetGitHub1,
					WorkflowAuditDigest:        evidence.Digest(),
					Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: testRecipe},
				})
				if err != nil {
					h.t.Fatalf("NewAutomationTrustProfile: %v", err)
				}
				if err := h.store.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
					return tx.RecordTrustProfile(context.Background(), profile, filingAt.Add(time.Hour))
				}); err != nil {
					h.t.Fatalf("record profile without key: %v", err)
				}
			},
		},
		{
			name: "missing issues permission (grant mismatch)",
			setup: func(h *filingHarness) {
				h.trustIssues()
				h.tokens = errTokenSource{fmt.Errorf("mint: %w", publish.ErrGrantMismatch)}
			},
		},
		{
			name: "missing issues permission (mint 422)",
			setup: func(h *filingHarness) {
				h.trustIssues()
				h.tokens = errTokenSource{&publish.APIError{
					Status: http.StatusUnprocessableEntity, RequestPath: "/app/installations/1/access_tokens",
				}}
			},
		},
		{
			name: "repository gone (404)",
			setup: func(h *filingHarness) {
				h.trustIssues()
				h.gh.filing.repoStatus = http.StatusNotFound
			},
		},
		{
			name: "repository gone (410)",
			setup: func(h *filingHarness) {
				h.trustIssues()
				h.gh.filing.repoStatus = http.StatusGone
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			if tc.name == "profile without key after pending" {
				h.trustIssues()
			}
			run := h.seedRun("run-refusal", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
			instance := h.proposePending(run, 0)
			tc.setup(h)

			h.mustPass()

			if len(h.forgeIssues()) != 0 {
				t.Fatalf("created %d issues, want 0", len(h.forgeIssues()))
			}
			if err := h.store.Read(context.Background(), func(tx *store.ReadTx) error {
				if _, err := tx.ApprovedFollowUpFiling(context.Background(), instance.ID); !errors.Is(err, domain.ErrFollowUpFilingNotApproved) {
					t.Fatalf("approval = %v, want ErrFollowUpFilingNotApproved", err)
				}
				if _, _, open, err := tx.OpenEffectItemForInstance(context.Background(), instance.ID); err != nil || !open {
					t.Fatalf("card open=%t err=%v, want true", open, err)
				}
				notice, err := tx.GetAttentionItem(context.Background(), publish.FollowUpFilingAutonomyRefusedItemID(run.id))
				if err != nil {
					t.Fatalf("autonomy refused notice: %v", err)
				}
				if notice.HealthDiagnostic == nil || notice.HealthDiagnostic.Code != "follow_up_filing_autonomy_refused" {
					t.Fatalf("notice diagnostic = %+v", notice.HealthDiagnostic)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestFollowUpFilerAutonomousOverlappingPolicyApprovalRollsBackCard: when an
// overlapping pass records a policy approval while this pass's first audit
// reports drift, the write transaction rolls back on the actor conflict so no
// unbound effect_proposal card is left behind, the policy approval stands, no
// autonomy-refused notice is raised, and the pass returns nil.
func TestFollowUpFilerAutonomousOverlappingPolicyApprovalRollsBackCard(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	run := h.seedRun("run-overlap-refuse", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	instance := h.proposePending(run, 0)
	ctx := context.Background()
	h.auditFn = func(_, baseRef string) (domain.WorkflowAudit, error) {
		if h.audits == 1 {
			if err := h.store.Write(ctx, func(tx *store.WriteTx) error {
				return tx.RecordPolicyFollowUpFilingApproval(ctx, instance.ID, h.now)
			}); err != nil {
				t.Fatalf("record overlapping policy approval: %v", err)
			}
		}
		a := h.audit
		a.AuditedRef = baseRef
		a.IssueWorkflows = nil
		return a, nil
	}

	if err := h.pass(); err != nil {
		t.Fatalf("pass error = %v, want nil", err)
	}
	if err := h.store.Read(ctx, func(tx *store.ReadTx) error {
		effectID := domain.ItemID(string(instance.ID) + "/effect")
		if item, err := tx.GetAttentionItemRecord(ctx, effectID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("effect item record = %+v err=%v, want ErrNotFound", item, err)
		}
		approved, err := tx.ApprovedFollowUpFiling(ctx, instance.ID)
		if err != nil {
			t.Fatalf("approved follow-up filing: %v", err)
		}
		if !approved.ByPolicy {
			t.Fatal("policy approval did not stand")
		}
		if notice, err := tx.GetAttentionItem(ctx, publish.FollowUpFilingAutonomyRefusedItemID(run.id)); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("autonomy refused notice = %+v err=%v, want ErrNotFound", notice, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestFollowUpFilerAutonomousPostApprovalAuditErrorDoesNotBlockCardFiling:
// when a policy-approved filing's post-approval workflow audit errors, it
// holds no repository slot, so a card-approved filing in the same repository
// still files; the policy-approved filing has no intent until the audit
// recovers, and then files.
func TestFollowUpFilerAutonomousPostApprovalAuditErrorDoesNotBlockCardFiling(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	autoRun := h.seedRun("run-auto-err", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	autoInstance := h.proposePending(autoRun, 0)
	cardRun := h.seedRun("run-card-ok", nil, nil)

	auditErr := errors.New("audit down after approval")
	failPostApproval := true
	h.auditFn = func(_, baseRef string) (domain.WorkflowAudit, error) {
		if h.audits > 1 && failPostApproval {
			return domain.WorkflowAudit{}, auditErr
		}
		a := h.audit
		a.AuditedRef = baseRef
		return a, nil
	}

	if err := h.pass(); !errors.Is(err, auditErr) {
		t.Fatalf("pass 1 error = %v, want %v", err, auditErr)
	}
	if intent := h.intent(autoInstance.ID); intent != nil {
		t.Fatalf("auto intent after post-approval audit error = %+v, want nil", intent)
	}

	cardInstance := h.approve(cardRun, 1)
	if err := h.pass(); !errors.Is(err, auditErr) {
		t.Fatalf("pass 2 error = %v, want %v", err, auditErr)
	}
	if intent := h.intent(autoInstance.ID); intent != nil {
		t.Fatalf("auto intent while audit still failing = %+v, want nil", intent)
	}
	issues := h.forgeIssues()
	if len(issues) != 1 {
		t.Fatalf("issues after card filing = %d, want 1", len(issues))
	}
	h.assertLedgered(cardInstance.ID, issues[0].Number)

	// Persistent post-approval audit failure past the stall threshold raises an
	// approved stall notice that does not claim later filings wait behind it,
	// because this filing holds no repository slot.
	h.advance(16 * time.Minute)
	if err := h.pass(); !errors.Is(err, auditErr) {
		t.Fatalf("stalled pass error = %v, want %v", err, auditErr)
	}
	stalled := h.healthItem(autoInstance.ID, "follow_up_filing_stalled")
	wantStallReason := fmt.Sprintf(
		"Follow-up issue filing for proposal instance %s has failed on every attempt for 15 minutes and is not finished. It is retried automatically. The daemon log carries the error.",
		autoInstance.ID)
	if stalled == nil || stalled.Status != domain.StatusOpen ||
		stalled.Reason != wantStallReason ||
		strings.Contains(stalled.Reason, "wait behind it") {
		t.Fatalf("post-approval no-intent stall notice = %+v, want reason %q", stalled, wantStallReason)
	}

	failPostApproval = false
	h.mustPass()
	issues = h.forgeIssues()
	if len(issues) != 2 {
		t.Fatalf("issues after audit recovery = %d, want 2", len(issues))
	}
	h.assertLedgered(autoInstance.ID, issues[1].Number)
	h.assertNotice(autoInstance.ID, "follow_up_filing_filed", domain.StatusOpen)
	h.assertNotice(autoInstance.ID, "follow_up_filing_stalled", domain.StatusResolved)
}

// TestFollowUpFilerStalePendingCountsTowardRateCap: a pending filing approved
// and ledgered by an overlapping pass while this pass's evaluation errors
// still counts toward max_per_day for another filing in the same repository.
func TestFollowUpFilerStalePendingCountsTowardRateCap(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	capKey := map[string]string{
		string(domain.WorkflowGateFollowUpFiling): "false",
		"follow_up_filing.max_per_day":            "1",
	}
	pendingRun := h.seedRun("run-stale-cap", capKey, nil)
	pendingInstance := h.proposePending(pendingRun, 0)
	cardRun := h.seedRun("run-card-cap", map[string]string{"follow_up_filing.max_per_day": "1"}, nil)
	cardInstance := h.approve(cardRun, 1)

	auditErr := errors.New("audit error after overlapping pass filed")
	ctx := context.Background()
	h.auditFn = func(_, _ string) (domain.WorkflowAudit, error) {
		if h.audits == 1 {
			if err := h.store.Write(ctx, func(tx *store.WriteTx) error {
				if err := tx.RecordPolicyFollowUpFilingApproval(ctx, pendingInstance.ID, h.now); err != nil {
					return err
				}
				if _, err := tx.OpenFollowUpFilingIntent(ctx, pendingInstance.ID, h.now); err != nil {
					return err
				}
				if _, err := tx.RecordFollowUpFilingPreDispatch(ctx, pendingInstance.ID, nil, filingBotID, h.now); err != nil {
					return err
				}
				if _, err := tx.StartFollowUpFilingAttempt(ctx, pendingInstance.ID, h.now); err != nil {
					return err
				}
				_, err := tx.LedgerFollowUpFilingSuccess(ctx, pendingInstance.ID, 500, h.now)
				return err
			}); err != nil {
				t.Fatalf("simulate overlapping filing: %v", err)
			}
		}
		return domain.WorkflowAudit{}, auditErr
	}

	if err := h.pass(); !errors.Is(err, auditErr) {
		t.Fatalf("pass error = %v, want %v", err, auditErr)
	}
	if h.creates() != 0 {
		t.Fatalf("card created %d issues past max_per_day, want 0", h.creates())
	}
	if intent := h.intent(cardInstance.ID); intent != nil {
		t.Fatalf("capped card intent = %+v, want nil", intent)
	}
	h.assertNotice(cardInstance.ID, "follow_up_filing_waiting", domain.StatusOpen)
}

func TestFollowUpFilerAutonomousRefusesAProfileForAnotherRepository(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssuesFor(testRepoID + 1)
	run := h.seedRun("run-rebound", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	instance := h.proposePending(run, 0)

	h.mustPass()

	if len(h.forgeIssues()) != 0 {
		t.Fatalf("created %d issues, want 0", len(h.forgeIssues()))
	}
	if err := h.store.Read(context.Background(), func(tx *store.ReadTx) error {
		if _, _, open, err := tx.OpenEffectItemForInstance(context.Background(), instance.ID); err != nil || !open {
			t.Fatalf("card open=%t err=%v, want true", open, err)
		}
		if _, err := tx.GetAttentionItem(context.Background(), publish.FollowUpFilingAutonomyRefusedItemID(run.id)); err != nil {
			t.Fatalf("autonomy refused notice: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFollowUpFilerAutonomousGoneRepositoryAfterApprovalEndsRefused(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustIssues()
	h.auditFn = func(_, baseRef string) (domain.WorkflowAudit, error) {
		h.gh.filing.repoStatus = http.StatusNotFound
		a := h.audit
		a.AuditedRef = baseRef
		return a, nil
	}
	run := h.seedRun("run-gone", map[string]string{string(domain.WorkflowGateFollowUpFiling): "false"}, nil)
	instance := h.proposePending(run, 0)

	h.mustPass()

	if h.audits != 1 {
		t.Fatalf("audits = %d, want only the first recheck's", h.audits)
	}
	if len(h.forgeIssues()) != 0 {
		t.Fatalf("issues = %+v, want none in a gone repository", h.forgeIssues())
	}
	h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
		domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
}
