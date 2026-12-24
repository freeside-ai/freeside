package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	continuationRecheckCommand = "recheck-publication"
	continuationAnswerCommand  = "answer-continuation"
)

type publicationContinuationFixture struct {
	*findingAdjudicationFixture
	engine *Engine
	itemID domain.ItemID
	review domain.ReviewRecord
	source productionPublicationTask
}

func (f *publicationContinuationFixture) intentKey() string {
	return domain.PublicationContinuationIntent{Successor: domain.PublicationSuccessor{
		RunID: f.task.RunID, CommandID: continuationAnswerCommand,
	}}.Key()
}

func (f *publicationContinuationFixture) submit(
	t *testing.T, commandID string, itemID domain.ItemID, action domain.Action, message string,
) error {
	t.Helper()
	snapshot, err := f.signet.GetAttentionItem(f.ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.signet.Submit(f.ctx, signet.ClientCommand{
		CommandID: commandID, DeviceID: "device-test", ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: itemID, ItemVersion: snapshot.Item.ItemVersion, PRHeadSHA: snapshot.Item.PRHeadSHA,
			ArtifactDigests: snapshot.Item.ArtifactDigests, Action: action, Message: message,
		},
	})
	return err
}

func (f *publicationContinuationFixture) answer(t *testing.T, action domain.Action, message string) error {
	t.Helper()
	return f.submit(t, continuationAnswerCommand, f.itemID, action, message)
}

func (f *publicationContinuationFixture) reconcile(t *testing.T) int {
	t.Helper()
	queued, err := f.engine.reconcilePublicationContinuations(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return queued
}

func (f *publicationContinuationFixture) recordCompletion(t *testing.T) {
	t.Helper()
	seedRunCompletion(t, f.store, f.binding.run, f.binding.resolvedPolicy, 450, f.workflow.now())
}

func (f *publicationContinuationFixture) continuationIntent(t *testing.T) (store.QueueEntry, bool) {
	t.Helper()
	var entry store.QueueEntry
	err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(f.ctx, f.intentKey())
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return entry, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return entry, true
}

func (f *publicationContinuationFixture) seedPending(t *testing.T, key, kind string, payload []byte) {
	t.Helper()
	if err := f.store.WriteInternal(f.ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(f.ctx, key, kind, payload)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *publicationContinuationFixture) assertOnlyQuarantineCard(
	t *testing.T, runID domain.RunID, want domain.ItemID, reason string,
) {
	t.Helper()
	if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
		open, err := tx.ListOpenAttentionItemRecordsForRun(f.ctx, runID)
		if err != nil {
			return err
		}
		held := slices.DeleteFunc(open, func(item domain.AttentionItem) bool {
			return !strings.Contains(string(item.ID), "-quarantined-")
		})
		if len(held) != 1 || held[0].ID != want || held[0].Reason != reason {
			t.Fatalf("run %s quarantine cards = %#v, want only %s", runID, held, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *publicationContinuationFixture) assertNoRemediation(t *testing.T) {
	t.Helper()
	if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
		pending, err := tx.ListPendingOutbox(f.ctx, KindRemediationInvocationRequested)
		if err != nil {
			return err
		}
		if len(pending) != 0 {
			t.Fatalf("remediation rows = %#v, want none", pending)
		}
		chain, err := tx.PublicationSuccessorChain(f.ctx, f.task.RunID)
		if err != nil {
			return err
		}
		if len(chain) != 0 {
			t.Fatalf("publication successors = %#v, want none", chain)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *publicationContinuationFixture) assertCompletedRefusalCard(t *testing.T) {
	t.Helper()
	item, err := f.signet.GetAttentionItem(f.ctx, operatorFeedbackUndeliverableItemID(continuationAnswerCommand))
	if err != nil {
		t.Fatal(err)
	}
	if item.Item.Status != domain.StatusOpen || item.Item.Type != domain.AttentionSystemHealth ||
		!slices.Equal(item.Item.RequestedDecision, []domain.Action{domain.ActionAcknowledge}) ||
		!strings.Contains(item.Item.Reason, "remediation continuation cannot start because the published work unit completed") {
		t.Fatalf("continuation refusal card = %#v", item.Item)
	}
}

func newPublicationContinuationFixture(t *testing.T, legacyCard bool) *publicationContinuationFixture {
	t.Helper()
	f := &publicationContinuationFixture{findingAdjudicationFixture: newFindingAdjudicationFixtureWithOptions(
		t, domain.FindingSeverityP2, nil, "high", "high", findingAdjudicationFixtureOptions{
			note: "producer=fake/test; fixture",
			admissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
				domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
			},
		})}
	f.workflow.artifacts = f.artifacts
	f.workflow.workDir = t.TempDir()
	f.workflow.transport = fetchBaseTransport{fetch: func(string) (PublicationCheckout, error) {
		t.Error("refused continuation fetched its publication base")
		return nil, errors.New("unexpected fetch")
	}}
	f.engine = &Engine{store: f.store, signet: f.signet, productionPublication: f.workflow}
	f.itemID = domain.ItemID(domain.PublicationContinuationItemPrefix + continuationRecheckCommand)
	runID := f.task.RunID
	base := domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "main", BaseSHA: f.record.BaseSHA}

	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: base.Repo, RepositoryID: base.RepositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit, MessageRuleset: domain.MessageRulesetGitHub1,
		WorkflowAuditDigest: "sha256:workflow-audit",
		Review:              domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config"},
	})
	if err != nil {
		t.Fatal(err)
	}
	project, err := domain.NewProject(f.task.ProjectID, base.Repo, base.RepositoryID)
	if err != nil {
		t.Fatal(err)
	}

	source := validPublicationTask(t, runID, f.task.ProjectID)
	source.HeadSHA, source.Replay.HeadSHA = f.record.HeadSHA, f.record.HeadSHA
	source.Replay.ObservedBaseSHA = base.BaseSHA
	policy, err := (importer.Policy{
		Allowlist: domain.CanonicalDeclaredPaths(f.binding.resolvedPolicy),
	}).WithProtectedPaths(profile)
	if err != nil {
		t.Fatal(err)
	}
	source.Replay.ImportOptions = importer.Options{
		BaseSHA: base.BaseSHA, CommitDate: source.Replay.ImportOptions.CommitDate,
		AuthorName: source.Publication.CommitAuthor.Name(), AuthorEmail: source.Publication.CommitAuthor.Email(),
		Policy: policy,
	}
	f.source = source
	sourcePayload, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}

	stageID := productionStageID(runID)
	attemptID := domain.AttemptID("attempt-" + string(stageID))
	run := f.binding.run
	run.Stages = []domain.Stage{{
		ID: stageID, RunID: runID, Name: productionStageName,
		Attempts: []domain.Attempt{{
			ID: attemptID, StageID: stageID, Number: 1, InvocationID: source.ProducingInvocationID,
		}},
	}}
	f.binding.run = run
	subject := domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID}
	card := func(input domain.AttentionItemInput) domain.AttentionItem {
		t.Helper()
		input.ProjectID, input.Subject, input.PRHeadSHA = run.ProjectID, subject, source.HeadSHA
		input.ItemVersion, input.Status = 1, domain.StatusOpen
		item, err := domain.NewAttentionItem(input, nil)
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	ready := card(domain.AttentionItemInput{
		ID: domain.ProductionReadyItemID(runID), Type: domain.AttentionReadyForFinalReview,
		Priority: domain.PriorityNormal, Reason: "published",
		RequestedDecision: []domain.Action{domain.ActionOpenPR},
		PRReference:       &domain.PRReference{Repo: base.Repo, Number: 450},
		InterruptionClass: domain.InterruptionPlannedGate,
	})
	blocked := card(domain.AttentionItemInput{
		ID: domain.ProductionBlockedItemID(runID), Type: domain.AttentionPublishBlocked,
		Priority: domain.PriorityHigh, Reason: domain.PublicationBlockVerification,
		RequestedDecision: productionRerunnableBlockActions,
		InterruptionClass: domain.InterruptionExceptional,
	})
	at := f.workflow.now().UTC()
	if err := f.store.WriteInternal(f.ctx, func(tx *store.InternalTx) error {
		if err := tx.RegisterProject(f.ctx, project); err != nil {
			return err
		}
		if err := tx.RecordTrustProfile(f.ctx, profile, at); err != nil {
			return err
		}
		if _, _, err := tx.EnqueueOutbox(f.ctx, source.intentKey(), KindProductionPublicationRequested, sourcePayload); err != nil {
			return err
		}
		return tx.MarkOutboxDispatched(f.ctx, source.intentKey())
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(f.ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(f.ctx, run); err != nil {
			return err
		}
		if err := tx.PutAttentionItem(f.ctx, ready); err != nil {
			return err
		}
		return tx.PutAttentionItem(f.ctx, blocked)
	}); err != nil {
		t.Fatal(err)
	}
	recordPublishedReadyItem(t, f.store, ready, domain.ExecutionAdmissionInput{
		InvocationID: source.ProducingInvocationID, RunID: runID, StageID: stageID, AttemptID: attemptID,
		Backend: "continuation-test", Capabilities: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		OperatingMode: domain.ModeAttendedDev, CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile: domain.EgressCleanVerification,
		ImageRef:      new(domain.ImageRef("ghcr.io/freeside-ai/agent@" + string(adjudicationDigest("a")))),
		SpecDigest:    run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: "sha256:input",
		Base: base, Workspace: "workspace", AdmittedAt: at.Add(-time.Hour),
		RecipeBinding: &domain.RecipeBinding{
			Repository: base.Repo, RepositoryID: base.RepositoryID,
			CommitSHA: base.BaseSHA, RecipeDigest: adjudicationDigest("b"),
		},
	}, source.Replay.ManifestDigest)

	if err := f.submit(t, continuationRecheckCommand, blocked.ID, domain.ActionRerunTrustEvaluation, ""); err != nil {
		t.Fatal(err)
	}
	f.escalateRecheck(t, legacyCard)
	return f
}

func (f *publicationContinuationFixture) escalateRecheck(t *testing.T, legacyCard bool) {
	t.Helper()
	runID := f.task.RunID
	at := f.workflow.now().UTC()
	finding := f.finding
	finding.ID = "finding-recheck"
	review := f.record
	review.Round = 2
	review.InvocationID = ProductionReviewInvocationID(runID, review.Round)
	review.Admission = execfake.RecordAdmission(domain.RoleReviewer, runID, review.InvocationID)
	review.FindingIDs = []domain.FindingID{finding.ID}
	review.CompletionEvidence = adjudicationDigest("8")
	review.CompletedAt = at
	review, err := domain.NewReviewRecord(review)
	if err != nil {
		t.Fatal(err)
	}
	f.review = review
	adjudication, err := domain.NewFindingAdjudication(
		runID, review.Round, f.binding.run.SpecDigest, review.InstructionDigest, f.binding.resolvedPolicy.Digest,
		[]domain.FindingAdjudicationEntry{adjudicationRouteEntry(t, finding.ID, domain.RouteRemediate)}, "", at)
	if err != nil {
		t.Fatal(err)
	}
	requestKey := signet.PublicationReevaluationKey(runID, continuationRecheckCommand)
	terminalID := signet.PublicationReevaluationTerminalInvocationID(continuationRecheckCommand)
	terminal, err := json.Marshal(productionTerminalRecord{
		InvocationID: terminalID, RunID: runID, StageID: productionStageID(runID),
		Status: exec.StatusCompleted, HeadSHA: f.source.HeadSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(f.ctx, func(tx *store.WriteTx) error {
		if err := tx.PutReviewRecord(f.ctx, review, []domain.Finding{finding}); err != nil {
			return err
		}
		if err := tx.PutFindingAdjudication(f.ctx, adjudication); err != nil {
			return err
		}
		blocked, err := tx.GetAttentionItemRecord(f.ctx, domain.ProductionBlockedItemID(runID))
		if err != nil {
			return err
		}
		completion, err := signet.EncodePublicationReevaluationCompletion(signet.PublicationReevaluationCompletion{
			RunID: runID, CommandID: continuationRecheckCommand, IntentKey: requestKey,
			Outcome: signet.PublicationReevaluationReviewEscalated, PRHeadSHA: f.source.HeadSHA,
			EvidenceItemID: blocked.ID, EvidenceItemVersion: blocked.ItemVersion, TerminalInvocationID: terminalID,
		})
		if err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(f.ctx, requestKey); err != nil {
			return err
		}
		if _, _, err := tx.RecordInbox(f.ctx, string(terminalID), kindProductionStageTerminal, terminal); err != nil {
			return err
		}
		_, _, err = tx.RecordDispatchedOutbox(f.ctx, signet.PublicationReevaluationCompletionKey(continuationRecheckCommand),
			signet.PublicationReevaluationCompletedKind, completion)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !legacyCard {
		if err := f.workflow.putReviewAttentionWithActionsAndID(f.ctx, f.source, review,
			publicationContinuationReason, domain.AttentionReviewDispute, f.itemID,
			[]domain.Action{domain.ActionApprove, domain.ActionDiscuss, domain.ActionStop}, nil); err != nil {
			t.Fatal(err)
		}
		return
	}
	legacy, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: f.itemID, ProjectID: f.source.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionReviewDispute, Priority: domain.PriorityHigh,
		Reason:            "The rechecked successor needs code changes. This completed publication cycle cannot launch another remediation; discuss a new authorized continuation.",
		RequestedDecision: []domain.Action{domain.ActionDiscuss, domain.ActionStop},
		PRHeadSHA:         f.source.HeadSHA, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(f.ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(f.ctx, legacy)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPublicationContinuationOffersALegacyDisputeOnce(t *testing.T) {
	t.Parallel()
	f := newPublicationContinuationFixture(t, true)
	retained := func() [][]byte {
		t.Helper()
		var payloads [][]byte
		if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
			for _, key := range []string{
				f.source.intentKey(),
				signet.PublicationReevaluationKey(f.task.RunID, continuationRecheckCommand),
				signet.PublicationReevaluationCompletionKey(continuationRecheckCommand),
			} {
				entry, err := tx.GetOutbox(f.ctx, key)
				if err != nil {
					return err
				}
				payloads = append(payloads, entry.Payload)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return payloads
	}
	before, err := f.signet.GetAttentionItem(f.ctx, f.itemID)
	if err != nil {
		t.Fatal(err)
	}
	payloads := retained()
	for range 2 {
		if queued := f.reconcile(t); queued != 0 {
			t.Fatalf("offering queued %d continuations, want none", queued)
		}
	}
	after, err := f.signet.GetAttentionItem(f.ctx, f.itemID)
	if err != nil {
		t.Fatal(err)
	}
	binding := after.Item.ReviewDispute
	if after.Item.ItemVersion != before.Item.ItemVersion+1 || binding == nil ||
		binding.Round != f.review.Round || !slices.Equal(binding.FindingIDs, f.review.FindingIDs) ||
		binding.CompletionEvidence != f.review.CompletionEvidence || !after.Item.Offers(domain.ActionApprove) {
		t.Fatalf("legacy dispute became %#v, want one version step to one bound approval", after.Item)
	}
	if !slices.EqualFunc(payloads, retained(), bytes.Equal) {
		t.Fatal("offering changed a retained task or completion row")
	}
	if err := f.answer(t, domain.ActionApprove, ""); err != nil {
		t.Fatal(err)
	}
	if queued := f.reconcile(t); queued != 1 {
		t.Fatalf("approving the offered card queued %d continuations, want 1", queued)
	}
}

func TestOnlyApproveQueuesAPublicationContinuation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		action  domain.Action
		message string
	}{
		{action: domain.ActionStop},
		{action: domain.ActionDiscuss, message: "Explain the proposed correction."},
	} {
		t.Run(string(tc.action), func(t *testing.T) {
			t.Parallel()
			f := newPublicationContinuationFixture(t, false)
			if err := f.answer(t, tc.action, tc.message); err != nil {
				t.Fatal(err)
			}
			if queued := f.reconcile(t); queued != 0 {
				t.Fatalf("%s queued %d continuations, want none", tc.action, queued)
			}
			if entry, found := f.continuationIntent(t); found {
				t.Fatalf("%s left a continuation intent: %#v", tc.action, entry)
			}
			f.assertNoRemediation(t)
		})
	}
}

func TestStoppedLegacyDisputeIsNotOfferedAgain(t *testing.T) {
	t.Parallel()
	f := newPublicationContinuationFixture(t, true)
	if err := f.answer(t, domain.ActionStop, ""); err != nil {
		t.Fatal(err)
	}
	card := func() domain.AttentionItem {
		t.Helper()
		var item domain.AttentionItem
		if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
			var err error
			item, err = tx.GetAttentionItemRecord(f.ctx, f.itemID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return item
	}
	stopped := card()
	for range 2 {
		if queued := f.reconcile(t); queued != 0 {
			t.Fatalf("stopped legacy dispute queued %d continuations, want none", queued)
		}
	}
	after := card()
	if after.Status == domain.StatusOpen || after.ReviewDispute != nil || after.Offers(domain.ActionApprove) ||
		after.ItemVersion != stopped.ItemVersion {
		t.Fatalf("stopped legacy dispute became %#v, want it unchanged", after)
	}
	f.assertNoRemediation(t)
}

func TestLegacyDisputeOfAClosedTaskIsNotOffered(t *testing.T) {
	t.Parallel()
	f := newPublicationContinuationFixture(t, true)
	before, err := f.signet.GetAttentionItem(f.ctx, f.itemID)
	if err != nil {
		t.Fatal(err)
	}
	closeWorkflowForTest(t, f.store, f.task.RunID, false)
	if queued := f.reconcile(t); queued != 0 {
		t.Fatalf("closed task's dispute queued %d continuations, want none", queued)
	}
	after, err := f.signet.GetAttentionItem(f.ctx, f.itemID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.Item, before.Item) {
		t.Fatalf("closed task's dispute became %#v, want %#v", after.Item, before.Item)
	}
}

func TestCompletedPublicationRefusesItsContinuation(t *testing.T) {
	t.Parallel()
	t.Run("before approve", func(t *testing.T) {
		t.Parallel()
		f := newPublicationContinuationFixture(t, false)
		f.recordCompletion(t)
		if err := f.answer(t, domain.ActionApprove, ""); !errors.Is(err, store.ErrPublicationCompleted) {
			t.Fatalf("approve after completion = %v, want ErrPublicationCompleted", err)
		}
	})
	t.Run("after approve", func(t *testing.T) {
		t.Parallel()
		f := newPublicationContinuationFixture(t, false)
		if err := f.answer(t, domain.ActionApprove, ""); err != nil {
			t.Fatal(err)
		}
		f.recordCompletion(t)
		f.reconcile(t)
		f.assertCompletedRefusalCard(t)
		if entry, found := f.continuationIntent(t); found {
			t.Fatalf("completed publication queued a continuation: %#v", entry)
		}
		f.assertNoRemediation(t)
	})
	t.Run("after queue", func(t *testing.T) {
		t.Parallel()
		f := newPublicationContinuationFixture(t, false)
		if err := f.answer(t, domain.ActionApprove, ""); err != nil {
			t.Fatal(err)
		}
		if queued := f.reconcile(t); queued != 1 {
			t.Fatalf("continuations queued = %d, want 1", queued)
		}
		entry, _ := f.continuationIntent(t)
		task, err := f.workflow.decodePendingTask(f.ctx, entry)
		if err != nil {
			t.Fatal(err)
		}
		f.recordCompletion(t)
		if outcome, err := f.workflow.reconcileTask(f.ctx, task); err != nil || !outcome.completed {
			t.Fatalf("reconcile completed continuation = %#v, %v", outcome, err)
		}
		f.assertCompletedRefusalCard(t)
		if entry, found := f.continuationIntent(t); !found || !entry.Dispatched() {
			t.Fatalf("refused continuation intent = %#v, found %t, want dispatched", entry, found)
		}
		f.assertNoRemediation(t)
	})
}

func TestContinuationOfAClosedTaskWritesNoRefusal(t *testing.T) {
	t.Parallel()
	assertNoRefusalCard := func(t *testing.T, f *publicationContinuationFixture) {
		t.Helper()
		if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
			_, err := tx.GetAttentionItem(f.ctx, operatorFeedbackUndeliverableItemID(continuationAnswerCommand))
			return err
		}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("closed task continuation card = %v, want ErrNotFound", err)
		}
	}
	t.Run("before queue", func(t *testing.T) {
		t.Parallel()
		f := newPublicationContinuationFixture(t, false)
		if err := f.answer(t, domain.ActionApprove, ""); err != nil {
			t.Fatal(err)
		}
		f.recordCompletion(t)
		closeWorkflowForTest(t, f.store, f.task.RunID, true)
		for range 2 {
			if queued := f.reconcile(t); queued != 0 {
				t.Fatalf("closed task queued %d continuations, want none", queued)
			}
		}
		assertNoRefusalCard(t, f)
		if entry, found := f.continuationIntent(t); found {
			t.Fatalf("closed task queued a continuation: %#v", entry)
		}
	})
	t.Run("after queue", func(t *testing.T) {
		t.Parallel()
		f := newPublicationContinuationFixture(t, false)
		if err := f.answer(t, domain.ActionApprove, ""); err != nil {
			t.Fatal(err)
		}
		if queued := f.reconcile(t); queued != 1 {
			t.Fatalf("continuations queued = %d, want 1", queued)
		}
		entry, _ := f.continuationIntent(t)
		task, err := f.workflow.decodePendingTask(f.ctx, entry)
		if err != nil {
			t.Fatal(err)
		}
		f.recordCompletion(t)
		closeWorkflowForTest(t, f.store, f.task.RunID, true)
		if outcome, err := f.workflow.refuseCompletedPublicationContinuation(
			f.ctx, task,
		); !errors.Is(err, store.ErrTaskWorkflowClosed) || outcome.completed {
			t.Fatalf("refuse closed task continuation = %#v, %v, want ErrTaskWorkflowClosed", outcome, err)
		}
		assertNoRefusalCard(t, f)
		if entry, found := f.continuationIntent(t); !found || entry.Dispatched() {
			t.Fatalf("closed task continuation intent = %#v, found %t, want pending", entry, found)
		}
	})
}

func TestMalformedContinuationIntentIsQuarantinedPerRun(t *testing.T) {
	t.Parallel()
	f := newPublicationContinuationFixture(t, false)
	if err := f.answer(t, domain.ActionApprove, ""); err != nil {
		t.Fatal(err)
	}
	if queued := f.reconcile(t); queued != 1 {
		t.Fatalf("continuations queued = %d, want 1", queued)
	}
	f.recordCompletion(t)
	malformed := domain.RunID("a-malformed-continuation")
	seedProductionOwnershipRun(t, f.ctx, f.store, productionOwnershipRun(malformed))
	key := domain.PublicationContinuationIntent{Successor: domain.PublicationSuccessor{
		RunID: malformed, CommandID: continuationAnswerCommand,
	}}.Key()
	f.seedPending(t, key, domain.PublicationContinuationRequestedKind, []byte(`{"version":"invalid"}`))
	for range 2 {
		if _, err := f.workflow.reconcile(f.ctx, true); err != nil {
			t.Fatalf("malformed continuation intent stopped the pass: %v", err)
		}
	}
	f.assertOnlyQuarantineCard(t, malformed,
		productionQuarantineOccurrenceID(productionTaskQuarantinePrefix, malformed, 1), productionQuarantineUnreadableTask)
	f.assertCompletedRefusalCard(t)
	if entry, found := f.continuationIntent(t); !found || !entry.Dispatched() {
		t.Fatalf("healthy continuation beside a malformed one = %#v, found %t, want dispatched", entry, found)
	}
}

func TestMalformedIntentOfAnApprovedContinuationIsHeld(t *testing.T) {
	t.Parallel()
	f := newPublicationContinuationFixture(t, false)
	if err := f.answer(t, domain.ActionApprove, ""); err != nil {
		t.Fatal(err)
	}
	f.seedPending(t, f.intentKey(), domain.PublicationContinuationRequestedKind, []byte(`{"version":"invalid"}`))
	for range 2 {
		if queued := f.reconcile(t); queued != 0 {
			t.Fatalf("continuations queued over a malformed intent = %d, want 0", queued)
		}
		if _, err := f.workflow.reconcile(f.ctx, true); err != nil {
			t.Fatalf("malformed intent stopped the pass: %v", err)
		}
	}
	f.assertOnlyQuarantineCard(t, f.task.RunID,
		productionQuarantineOccurrenceID(productionTaskQuarantinePrefix, f.task.RunID, 1), productionQuarantineUnreadableTask)
	f.assertNoRemediation(t)
}

func TestPublicationContinuationOfferDoesNotAdvanceRevisionForClosedDispute(t *testing.T) {
	t.Parallel()
	f := newAttentionDiscussionFixture(t, domain.AttentionReviewDispute, nil)
	item := f.item
	item.ID = domain.ItemID(domain.PublicationContinuationItemPrefix + "old-recheck")
	item.Status, item.DecidedAt = domain.StatusResolved, &f.now
	item = domaintest.MustConclude(item)
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error { return tx.PutAttentionItem(t.Context(), item) }); err != nil {
		t.Fatal(err)
	}
	before, err := f.store.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{store: f.store}
	for range 2 {
		if err := e.offerPublicationContinuation(t.Context(), domain.Command{CommandID: "old-recheck"}); err != nil {
			t.Fatal(err)
		}
	}
	after, err := f.store.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision != before.Revision {
		t.Fatalf("unchanged legacy offer advanced sync revision: before=%d after=%d", before.Revision, after.Revision)
	}
}
