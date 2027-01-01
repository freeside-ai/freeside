package signet_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const corpusCompletionBoundIssue = 443

func (f corpusFixture) seedPublishedRun(
	t *testing.T, runID domain.RunID, attemptInvocation domain.InvocationID, readiness ...domain.ReadinessDetail,
) domain.ResolvedPolicy {
	t.Helper()
	ctx := context.Background()
	policy, err := domain.NewResolvedPolicy(runID, []domain.PolicyKey{{
		Key: "paths", Value: "daemon/,devlog/",
		Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride, Digest: domain.Digest("sha256:" + strings.Repeat("cd", 32)),
		},
	}})
	if err != nil {
		t.Fatalf("NewResolvedPolicy: %v", err)
	}
	run := corpusRun(runID, corpusAttempt(runID, attemptInvocation))
	run.PolicyDigest = policy.Digest
	f.mustWrite(t, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.PutResolvedPolicy(ctx, policy)
	})
	admission := f.seedAdmissionWithPolicy(
		t, runID, corpusStageID(runID), corpusAttempt(runID, attemptInvocation).ID,
		attemptInvocation, policy.Digest,
	)
	f.seedExport(t, admission)
	item, err := f.readyItem(runID)
	if err != nil {
		t.Fatalf("readyItem: %v", err)
	}
	if len(readiness) == 1 {
		item.CreatedAt = &f.at
		item.ReadinessDetail = &readiness[0]
		item.Readiness = &domain.ReadinessSummary{Class: readiness[0].Class(), EvaluationSetDigest: readiness[0].EvaluationSetDigest}
	}
	f.seedItem(t, item)
	f.seedReadyBinding(t, runID, attemptInvocation, publicationInvocation(runID))
	return policy
}

func (f corpusFixture) seedCompletionRecords(
	t *testing.T, runID domain.RunID, policy domain.ResolvedPolicy,
) domain.WorkUnitCompletion {
	t.Helper()
	return f.seedCompletionRecordsForPR(t, runID, policy, corpusReadyPRNumber)
}

const corpusReadyPRNumber = 123

func (f corpusFixture) seedCompletionRecordsForPR(
	t *testing.T, runID domain.RunID, policy domain.ResolvedPolicy, prNumber int,
) domain.WorkUnitCompletion {
	t.Helper()
	ctx := context.Background()
	boundIssue := corpusCompletionBoundIssue
	declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
		CompletionCriterion: domain.CompletionBoundIssueClosedByMergedPR,
		BoundIssue:          &boundIssue,
		DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
	}, runID, "proj-1", f.at)
	if err != nil {
		t.Fatalf("NewWorkUnitDeclaration: %v", err)
	}
	binding := domain.WorkUnitPRBinding{
		UnitID: declaration.ID, Repo: "owner/repo", RepositoryID: corpusRepositoryID,
		PRNumber: prNumber, BaseRef: "refs/heads/main", HeadSHA: "cafebabe",
		RecordedAt: f.at.Add(time.Hour),
	}
	pull := domain.PullMergeFact{
		Repo: "owner/repo", RepositoryID: corpusRepositoryID, PRNumber: prNumber,
		State: domain.PullRequestClosed, Merged: true,
		MergeCommitSHA: "feedface", BaseRef: "refs/heads/main", HeadSHA: "cafebabe",
		ObservedAt: f.at.Add(4 * time.Hour),
	}
	issue := domain.IssueStateFact{
		Repo: "owner/repo", RepositoryID: corpusRepositoryID, IssueNumber: boundIssue,
		State: domain.IssueClosed, ClosedByCommitSHA: "feedface",
		ObservedAt: f.at.Add(4 * time.Hour),
	}
	completion, ok := domain.EvaluateWorkUnitCompletion(declaration, binding, pull, &issue)
	if !ok {
		t.Fatal("completion fixture did not evaluate as completed")
	}
	f.mustWriteInternal(t, func(tx *store.InternalTx) error {
		if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
			return err
		}
		if err := tx.RecordWorkUnitPRBinding(ctx, binding); err != nil {
			return err
		}
		if _, err := tx.AppendPullMergeFact(ctx, pull); err != nil {
			return err
		}
		if _, err := tx.AppendIssueStateFact(ctx, issue); err != nil {
			return err
		}
		return tx.RecordWorkUnitCompletion(ctx, completion)
	})
	return completion
}

func (f corpusFixture) appendPublicationReady(t *testing.T, runID domain.RunID) {
	t.Helper()
	f.appendMilestone(t, domain.RunMilestone{
		RunID: runID, Kind: domain.MilestonePublicationReady,
		InvocationID: ptr(publicationInvocation(runID)), RecordedAt: f.at.Add(3 * time.Hour),
	})
}

func (f corpusFixture) appendWorkUnitCompleted(t *testing.T, runID domain.RunID, at time.Time) {
	t.Helper()
	f.appendMilestone(t, domain.RunMilestone{
		RunID: runID, Kind: domain.MilestoneWorkUnitCompleted,
		InvocationID: ptr(publicationInvocation(runID)), RecordedAt: at,
	})
}

func TestRunObservationCompletedBaseline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCorpusFixture(t)
	f.seedAuthIdentity(t)
	runID := domain.RunID("run-completed")
	policy := f.seedPublishedRun(t, runID, "inv-completed-attempt")
	completion := f.seedCompletionRecords(t, runID, policy)
	f.appendPublicationReady(t, runID)
	f.appendWorkUnitCompleted(t, runID, completion.RecordedAt)
	if err := f.read(ctx, runID); err != nil {
		t.Fatalf("valid work_unit_completed baseline: %v", err)
	}

	wantFacts := signet.WorkUnitCompletionFacts{
		PRReference: domain.PRReference{Repo: "owner/repo", Number: 123},
		PRNumber:    123, MergeCommitSHA: "feedface",
		BoundIssue: ptr(corpusCompletionBoundIssue), RecordedAt: completion.RecordedAt,
	}
	assertFacts := func(t *testing.T, name string, got *signet.WorkUnitCompletionFacts) {
		t.Helper()
		if got == nil || got.BoundIssue == nil {
			t.Fatalf("%s completion = %+v, want %+v", name, got, wantFacts)
		}
		if got.PRReference != wantFacts.PRReference ||
			got.PRNumber != wantFacts.PRNumber || got.MergeCommitSHA != wantFacts.MergeCommitSHA ||
			*got.BoundIssue != *wantFacts.BoundIssue || !got.RecordedAt.Equal(wantFacts.RecordedAt) {
			t.Fatalf("%s completion = %+v, want %+v", name, *got, wantFacts)
		}
	}
	run, err := f.service.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Run.Outcome != domain.RunOutcomeCompleted || run.Run.Lifecycle != domain.RunLifecycleFinished {
		t.Fatalf("run outcome/lifecycle = %s/%s, want completed/finished", run.Run.Outcome, run.Run.Lifecycle)
	}
	if run.Run.SupersededBy != nil {
		t.Fatalf("superseded_by = %q, want null", *run.Run.SupersededBy)
	}
	if run.Run.LatestMilestone == nil || *run.Run.LatestMilestone != domain.MilestoneWorkUnitCompleted {
		t.Fatalf("latest milestone = %v, want work_unit_completed", run.Run.LatestMilestone)
	}
	assertFacts(t, "run", run.Run.Completion)
	if run.Run.BillableCostSoFar != nil {
		t.Fatalf("billable_cost_so_far = %+v, want null before any billable observation", run.Run.BillableCostSoFar)
	}
	timeline, err := f.service.GetRunTimeline(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if last := timeline.Milestones[len(timeline.Milestones)-1]; last.Kind != domain.MilestoneWorkUnitCompleted {
		t.Fatalf("timeline ends with %s, want work_unit_completed", last.Kind)
	}
	assertFacts(t, "timeline", timeline.Completion)
	runs, err := f.service.ListRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Run.Outcome != domain.RunOutcomeCompleted {
		t.Fatalf("ListRuns = %+v, want the one completed run", runs)
	}
}

func TestAuthenticatedRunConclusionRejectsUnsupportedCompletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []forgeCase{
		{"no_completion_record", func(t *testing.T, f corpusFixture) domain.RunID {
			runID := domain.RunID("run-1")
			f.seedPublishedRun(t, runID, "inv-1")
			f.appendPublicationReady(t, runID)
			f.appendWorkUnitCompleted(t, runID, f.at.Add(4*time.Hour))
			return runID
		}},
		{"foreign_publication_invocation", func(t *testing.T, f corpusFixture) domain.RunID {
			runID := domain.RunID("run-1")
			policy := f.seedPublishedRun(t, runID, "inv-1")
			completion := f.seedCompletionRecords(t, runID, policy)
			f.appendPublicationReady(t, runID)
			f.appendMilestone(t, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestoneWorkUnitCompleted,
				InvocationID: ptr(publicationInvocation("run-other")), RecordedAt: completion.RecordedAt,
			})
			return runID
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCorpusFixture(t)
			f.seedAuthIdentity(t)
			runID := tc.build(t, f)
			var conclusion domain.RunConclusion
			err := f.store.Read(ctx, func(tx *store.ReadTx) error {
				run, err := tx.GetRun(ctx, runID)
				if err != nil {
					return err
				}
				observation, err := tx.ObserveRun(ctx, runID)
				if err != nil {
					return err
				}
				conclusion, err = signet.AuthenticatedRunConclusion(ctx, tx, run, observation, true)
				return err
			})
			if !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("AuthenticatedRunConclusion() = %+v, %v, want ErrParentKeyMismatch", conclusion, err)
			}
		})
	}
}

func TestRunCompletionOverARerunBlockNeedsTheRerunsCompletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, finished := range map[string]bool{"finished rerun": true, "live rerun": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCorpusFixture(t)
			f.seedPublicationReevaluationAuthority(t)
			f.seedAuthIdentity(t)
			runID := domain.RunID("run-completed-after-rerun")
			policy := f.seedPublishedRun(t, runID, "inv-completed-after-rerun")
			blocked, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
				domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
			})
			if err != nil {
				t.Fatal(err)
			}
			blocked.PRHeadSHA = "cafebabe"
			commandID := "cmd-completed-after-rerun"
			f.resolvePublicationBlockByRerun(t, blocked, commandID)
			if finished {
				f.mustWrite(t, func(tx *store.WriteTx) error {
					return tx.MarkOutboxDispatched(ctx, signet.PublicationReevaluationKey(runID, commandID))
				})
				f.seedPublicationReevaluationCompletion(t, runID, commandID,
					signet.PublicationReevaluationPublished, blocked.ID)
			}
			completion := f.seedCompletionRecords(t, runID, policy)
			f.appendMilestone(t, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestonePublicationBlocked,
				InvocationID: ptr(publicationInvocation(runID)), Reason: ptr(domain.HoldTrustBlocked),
				RecordedAt: f.at.Add(2 * time.Hour),
			})
			f.appendPublicationReady(t, runID)
			f.appendWorkUnitCompleted(t, runID, completion.RecordedAt)
			snapshot, err := f.service.GetRun(ctx, runID)
			if !finished {
				if !errors.Is(err, signet.ErrRunObservationIntegrity) {
					t.Fatalf("completion over a live rerun = %+v, %v; want ErrRunObservationIntegrity", snapshot.Run, err)
				}
				return
			}
			if err != nil || snapshot.Run.Outcome != domain.RunOutcomeCompleted {
				t.Fatalf("completion over a finished rerun = %+v, %v; want completed", snapshot.Run, err)
			}
		})
	}
}

func TestRunReadyAfterAReenteredRerunLeavesTheChainToTheNextCycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCorpusFixture(t)
	f.seedPublicationReevaluationAuthority(t)
	f.seedAuthIdentity(t)
	runID := domain.RunID("run-ready-after-reentered-rerun")
	attempt := domain.InvocationID("inv-ready-after-reentered-rerun")
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, attempt)))
	})
	producing := f.seedAdmission(t, runID, corpusStageID(runID), corpusAttempt(runID, attempt).ID, attempt)
	f.seedExport(t, producing)
	blocked, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
		domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
	})
	if err != nil {
		t.Fatal(err)
	}
	blocked.PRHeadSHA = "cafebabe"
	commandID := "cmd-ready-after-reentered-rerun"
	f.resolvePublicationBlockByRerun(t, blocked, commandID)
	ready, err := f.readyItem(runID)
	if err != nil {
		t.Fatal(err)
	}
	f.seedItem(t, ready)
	f.seedPublicationReevaluationCompletion(t, runID, commandID,
		signet.PublicationReevaluationReentered, blocked.ID)
	f.seedReadyBinding(t, runID, attempt, publicationInvocation(runID))
	f.appendMilestone(t, domain.RunMilestone{
		RunID: runID, Kind: domain.MilestonePublicationBlocked,
		InvocationID: ptr(publicationInvocation(runID)), Reason: ptr(domain.HoldTrustBlocked),
		RecordedAt: f.at.Add(3 * time.Hour),
	})
	f.appendMilestone(t, domain.RunMilestone{
		RunID: runID, Kind: domain.MilestonePublicationReady,
		InvocationID: ptr(publicationInvocation(runID)), RecordedAt: f.at.Add(4 * time.Hour),
	})
	if snapshot, err := f.service.GetRun(ctx, runID); !errors.Is(err, signet.ErrRunObservationIntegrity) {
		t.Fatalf("ready over a re-entered rerun's chain = %+v, %v; want ErrRunObservationIntegrity", snapshot.Run, err)
	}
}

func TestReturnToAgentOnMergedReadyCardIsClosed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newCorpusFixture(t)
	f.seedAuthIdentity(t)
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID: "device-1", DisplayName: "Operator Mac", Status: domain.DeviceActive,
			PairedAt: f.at, Scope: domain.DeviceScopeOperator,
		})
	})
	runID := domain.RunID("run-merged-card")
	policy := f.seedPublishedRun(t, runID, "inv-merged-card")
	open, err := f.service.GetAttentionItem(ctx, domain.ProductionReadyItemID(runID))
	if err != nil {
		t.Fatal(err)
	}
	completion := f.seedCompletionRecords(t, runID, policy)
	closed, err := open.Item.ConcludeByDaemon(
		domain.ConcludedBySupersession, completion.RecordedAt, "the pull request merged", nil)
	if err != nil {
		t.Fatal(err)
	}
	closed.ItemVersion++
	f.seedItem(t, closed)

	_, err = f.service.Submit(ctx, signet.ClientCommand{
		CommandID: "cmd-late-return", DeviceID: "device-1", ExpectedEntityVersion: open.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: open.Item.ID, Action: domain.ActionReturnToAgent,
			ItemVersion: open.Item.ItemVersion, PRHeadSHA: open.Item.PRHeadSHA, Message: "fix the wording",
		},
	})
	if _, ok := errors.AsType[*signet.ClosedItemError](err); !ok {
		t.Fatalf("Submit on a merged card = %v, want ClosedItemError", err)
	}
}
