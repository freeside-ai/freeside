package publish_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func stopPublicationTask(t *testing.T, st *store.Store, runID domain.RunID) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		run, err := tx.GetRun(t.Context(), runID)
		if err != nil {
			return err
		}
		state, err := tx.ServerState(t.Context())
		if err != nil {
			return err
		}
		_, _, err = tx.StopTask(t.Context(), domain.StopTaskRequest{CommandID: "publication-stop", DeviceID: "device", TaskID: run.TaskID, ProjectID: run.ProjectID, ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTaskCancellationPublicationBoundaryOrder(t *testing.T) {
	t.Parallel()
	testTaskPublicationBoundaryOrder(t, false)
}

func TestTaskWorkflowClosurePublicationBoundaryOrder(t *testing.T) {
	t.Parallel()
	testTaskPublicationBoundaryOrder(t, true)
}

func closePublicationWorkflow(t *testing.T, st *store.Store, runID domain.RunID) {
	t.Helper()
	var taskID domain.TaskID
	var ordinal int
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		run, err := tx.GetRun(t.Context(), runID)
		if err != nil {
			return err
		}
		taskID = run.TaskID
		if err := tx.RecordTaskStart(t.Context(), runID, time.Now().UTC()); err != nil {
			return err
		}
		task, err := tx.GetTask(t.Context(), taskID)
		if err != nil {
			return err
		}
		ordinal = task.CurrentStart().Ordinal
		_, err = tx.AbandonTask(t.Context(), taskID, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, _, err := tx.CloseTaskWorkflow(t.Context(), taskID, ordinal, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func testTaskPublicationBoundaryOrder(t *testing.T, workflowClosure bool) {
	t.Helper()
	for _, boundary := range []string{"before-intent", "after-intent", "before-pr", "in-flight-pr"} {
		t.Run(boundary, func(t *testing.T) {
			head := testHeadSHA
			st := newExecutionBoundStore(t, executionChainOptions{})
			seedDecisionRecords(t, st)
			reservation := seedExecutionPublicationChain(t, st, executionChainOptions{exportHead: &head})
			gh := newFakeGitHub(t)
			p := storeBackedPublisher(t, st, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)})
			candidate := testCandidate(t)
			candidate.RunID = reservation.RunID
			withTestHandoff(t, st, &candidate)
			stopped := false
			stop := func() {
				if !stopped {
					stopped = true
					if workflowClosure {
						closePublicationWorkflow(t, st, candidate.RunID)
					} else {
						stopPublicationTask(t, st, candidate.RunID)
					}
				}
			}
			fence := store.ErrTaskCancellationFenced
			reconcile := p.ReconcileCancelledRun
			if workflowClosure {
				fence = store.ErrTaskWorkflowClosed
				reconcile = p.ReconcileClosedWorkflowRun
			}
			if boundary == "before-intent" {
				stop()
			}
			gh.onRequest = func(method, path string) {
				if path == testRepoPath+"/pulls" && ((boundary == "before-pr" && method == http.MethodGet) || (boundary == "in-flight-pr" && method == http.MethodPost)) {
					stop()
				}
			}
			result, err := p.PublishExecutionAfterGateAndFinalize(t.Context(), publish.ExecutionCandidate{Candidate: candidate, ProducingInvocationID: testProducingInvocationID}, testApprovedRecipes(), func(context.Context, publish.GatedHead) error {
				if boundary == "after-intent" {
					stop()
				}
				return nil
			})
			if !stopped {
				t.Fatal("race fixture did not reach Stop boundary")
			}
			if boundary == "in-flight-pr" {
				if err != nil || result.PRNumber == 0 {
					t.Fatalf("lost in-flight publication evidence: %+v, %v", result, err)
				}
				writes := len(gh.writeRequests())
				if err := reconcile(t.Context(), candidate.RunID); err != nil {
					t.Fatal(err)
				}
				if len(gh.writeRequests()) != writes {
					t.Fatal("cancellation recovery mutated forge")
				}
				return
			}
			if !errors.Is(err, fence) {
				t.Fatalf("publication crossed fence: %v", err)
			}
			for _, write := range gh.writeRequests() {
				if write == http.MethodPost+" "+testRepoPath+"/pulls" {
					t.Fatal("created PR after Stop")
				}
			}
			if boundary == "before-intent" || boundary == "after-intent" {
				if len(gh.writeRequests()) != 0 {
					t.Fatalf("post-fence writes: %v", gh.writeRequests())
				}
			}
			if boundary != "before-intent" {
				before := len(gh.writeRequests())
				if err := reconcile(t.Context(), candidate.RunID); err == nil {
					t.Fatal("missing external outcome claimed settled")
				}
				if len(gh.writeRequests()) != before {
					t.Fatal("uncertain recovery retried a forbidden write")
				}
			}
		})
	}
}

// TestTaskCancellationFencesDraftMutationAfterContentPatch pins the per-write
// cancellation fence for the draft repair under a MANAGED draft intent (the
// Part D case; Part C production keeps draft unmanaged, so this drives
// convergePR directly through the test seam). When content and draft state both
// drift, convergePR patches the body and then toggles draft; the content PATCH
// is a forge round-trip during which the task can be stopped. The draft
// mutation must re-check the durable fence and fail closed, never releasing the
// hold on a cancelled task's PR after the batch's first fence check.
func TestTaskCancellationFencesDraftMutationAfterContentPatch(t *testing.T) {
	t.Parallel()
	testTaskFenceDraftMutationAfterContentPatch(t, false)
}

func TestTaskWorkflowClosureFencesDraftMutationAfterContentPatch(t *testing.T) {
	t.Parallel()
	testTaskFenceDraftMutationAfterContentPatch(t, true)
}

func testTaskFenceDraftMutationAfterContentPatch(t *testing.T, workflowClosure bool) {
	t.Helper()
	managed := func(b bool) *bool { return &b }
	head := testHeadSHA
	st := newExecutionBoundStore(t, executionChainOptions{})
	seedDecisionRecords(t, st)
	reservation := seedExecutionPublicationChain(t, st, executionChainOptions{exportHead: &head})
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, st, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)})
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, st, &candidate)
	identity := testCandidateIdentity(t)

	// A stale, still-draft owned PR: convergePR patches content, then a managed
	// not-draft intent would mark it ready. The marker keeps it recognized as
	// ours before and after the patch.
	gh.prs = append(gh.prs, fakePR{
		Number:  4242,
		State:   "open",
		Title:   "Stale title",
		Body:    identity.Marker(),
		HeadRef: identity.BranchName(),
		HeadSHA: candidate.HeadSHA,
		Draft:   true,
		NodeID:  "PR_node_4242",
	})
	title := "Fresh title"
	body := "Fresh prose.\n\n" + identity.Marker()

	stopped := false
	draftMutationAfterStop := false
	gh.onRequest = func(method, path string) {
		if stopped && method == http.MethodPost && path == "/graphql" {
			draftMutationAfterStop = true
			return
		}
		if !stopped && method == http.MethodPatch && strings.HasPrefix(path, testRepoPath+"/pulls/") {
			stopped = true
			if workflowClosure {
				closePublicationWorkflow(t, st, candidate.RunID)
			} else {
				stopPublicationTask(t, st, candidate.RunID)
			}
		}
	}

	_, _, err := p.ConvergePRForTest(
		t.Context(), candidate.Repo, identity, candidate, title, body, managed(false), false, 4242,
	)

	if !stopped {
		t.Fatal("fixture never reached the in-flight content PATCH")
	}
	fence := store.ErrTaskCancellationFenced
	if workflowClosure {
		fence = store.ErrTaskWorkflowClosed
	}
	if !errors.Is(err, fence) {
		t.Fatalf("draft repair crossed the fence: %v", err)
	}
	if draftMutationAfterStop {
		t.Fatal("setPRDraft ran after Stop: draft mutation escaped the cancellation fence")
	}
}

func TestTaskCancellationObservesUnrecordedPublishedPR(t *testing.T) {
	t.Parallel()
	testTaskFenceObservesUnrecordedPublishedPR(t, false)
}

func TestTaskWorkflowClosureObservesUnrecordedPublishedPR(t *testing.T) {
	t.Parallel()
	testTaskFenceObservesUnrecordedPublishedPR(t, true)
}

// TestTaskWorkflowClosureUnsettledByForeignPR pins what one closed-workflow
// observation costs and how it reports an intent nothing can settle: the
// branch's only pull request is another run's merged one, as in #2343. The
// engine paces attempts, so one GitHub request per attempt is what bounds the
// calls, and the sentinel is what the engine counts toward a durable hold.
func TestTaskWorkflowClosureUnsettledByForeignPR(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	st := newExecutionBoundStore(t, executionChainOptions{})
	seedDecisionRecords(t, st)
	reservation := seedExecutionPublicationChain(t, st, executionChainOptions{exportHead: &head})
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, st, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)})
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, st, &candidate)
	// Close the workflow after the intent commits and before any forge write,
	// leaving the intent pending with nothing of its own on the branch.
	if _, err := p.PublishExecutionAfterGateAndFinalize(t.Context(), publish.ExecutionCandidate{Candidate: candidate, ProducingInvocationID: testProducingInvocationID}, testApprovedRecipes(), func(context.Context, publish.GatedHead) error {
		closePublicationWorkflow(t, st, candidate.RunID)
		return nil
	}); !errors.Is(err, store.ErrTaskWorkflowClosed) {
		t.Fatalf("publication crossed the closure fence: %v", err)
	}
	pending := pendingPublications(t, st)
	if len(pending) != 1 {
		t.Fatalf("pending publication intents = %d, want 1", len(pending))
	}
	intent, err := publish.DecodeStoredIntent(pending[0])
	if err != nil {
		t.Fatal(err)
	}
	gh.mu.Lock()
	gh.prs = append(gh.prs, fakePR{
		Number: 3, State: "closed", Title: "Another run's change",
		HeadRef: publicationrecord.ExpectedBranch(intent), HeadSHA: strings.Repeat("b", 40),
		MergedAt: "2026-10-26T16:00:00Z",
	})
	gh.mu.Unlock()

	before := len(gh.requestLog())
	err = p.ReconcileClosedWorkflowRun(t.Context(), candidate.RunID)
	if !errors.Is(err, publish.ErrPublicationUnsettled) {
		t.Fatalf("reconcile error = %v, want ErrPublicationUnsettled", err)
	}
	if got := gh.requestLog()[before:]; len(got) != 1 || got[0] != http.MethodGet+" "+testRepoPath+"/pulls" {
		t.Fatalf("observation requests = %v, want exactly one pull request listing", got)
	}
	if len(pendingPublications(t, st)) != 1 {
		t.Fatal("an unsettled observation retired the publication intent")
	}
}

func testTaskFenceObservesUnrecordedPublishedPR(t *testing.T, workflowClosure bool) {
	t.Helper()
	head := testHeadSHA
	st := newExecutionBoundStore(t, executionChainOptions{})
	seedDecisionRecords(t, st)
	reservation := seedExecutionPublicationChain(t, st, executionChainOptions{exportHead: &head})
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, st, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)})
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, st, &candidate)
	// Leave the successful external effect's local outbox entry pending, as
	// when the daemon exits before recording the returned PR identity.
	result, err := p.PublishExecution(t.Context(), publish.ExecutionCandidate{Candidate: candidate, ProducingInvocationID: testProducingInvocationID}, testApprovedRecipes())
	if err != nil {
		t.Fatal(err)
	}
	if len(pendingPublications(t, st)) != 1 {
		t.Fatal("fixture did not retain an unresolved publication intent")
	}
	reconcile := p.ReconcileCancelledRun
	if workflowClosure {
		closePublicationWorkflow(t, st, candidate.RunID)
		reconcile = p.ReconcileClosedWorkflowRun
	} else {
		stopPublicationTask(t, st, candidate.RunID)
	}
	writes := len(gh.writeRequests())
	if err := reconcile(t.Context(), candidate.RunID); err != nil {
		t.Fatal(err)
	}
	if len(gh.writeRequests()) != writes || len(pendingPublications(t, st)) != 0 {
		t.Fatal("recovery repeated a forge write or failed to retain the outcome")
	}
	assertOutcomeRecorded(t, st, publish.OutcomeKey(result.Identity), publish.Outcome{
		Identity: result.Identity.Digest(), Repo: candidate.Repo, BaseRef: candidate.BaseRef,
		HeadSHA: candidate.HeadSHA, Branch: result.Branch, PRNumber: result.PRNumber,
		EvidenceEligible: true,
	})
}

func TestTaskWorkflowClosureReportsAFailedListingAsRetryableNotUnsettled(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	st := newExecutionBoundStore(t, executionChainOptions{})
	seedDecisionRecords(t, st)
	reservation := seedExecutionPublicationChain(t, st, executionChainOptions{exportHead: &head})
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, st, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)})
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, st, &candidate)
	if _, err := p.PublishExecutionAfterGateAndFinalize(t.Context(), publish.ExecutionCandidate{Candidate: candidate, ProducingInvocationID: testProducingInvocationID}, testApprovedRecipes(), func(context.Context, publish.GatedHead) error {
		closePublicationWorkflow(t, st, candidate.RunID)
		return nil
	}); !errors.Is(err, store.ErrTaskWorkflowClosed) {
		t.Fatalf("publication crossed the closure fence: %v", err)
	}
	gh.mu.Lock()
	gh.onRequest = func(method, path string) {
		if method == http.MethodGet && path == testRepoPath+"/pulls" {
			panic(http.ErrAbortHandler)
		}
	}
	gh.mu.Unlock()
	err := p.ReconcileClosedWorkflowRun(t.Context(), candidate.RunID)
	if err == nil || errors.Is(err, publish.ErrPublicationUnsettled) {
		t.Fatalf("failed listing = %v, want a retryable error that is not ErrPublicationUnsettled", err)
	}
	if len(pendingPublications(t, st)) != 1 {
		t.Fatal("a failed listing retired the publication intent")
	}
}
