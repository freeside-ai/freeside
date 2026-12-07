package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func proposalFixture(t *testing.T) (domain.ResolvedPolicy, domain.EffectProposal, []domain.OpaqueSubjectHandle) {
	t.Helper()
	policy, err := domain.NewResolvedPolicy("proposal-policy-run", []domain.PolicyKey{{
		Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	handles := []domain.OpaqueSubjectHandle{domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(policy.RunID))}
	proposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handles[0], Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 10, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	return policy, proposal, handles
}

func putProposalPolicy(t *testing.T, ctx context.Context, tx *store.WriteTx, policy domain.ResolvedPolicy) error {
	t.Helper()
	if err := tx.PutRun(ctx, domain.Run{
		ID: policy.RunID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
	}); err != nil {
		return err
	}
	if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
		return err
	}
	declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
		CompletionCriterion: domain.CompletionBoundPRMerged,
		DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
	}, policy.RunID, "project-1", time.Date(2026, 8, 11, 11, 0, 0, 0, time.UTC))
	if err != nil {
		return err
	}
	return tx.RecordWorkUnitDeclaration(ctx, declaration)
}

func TestAllocateProposalInstanceOccurrenceIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, proposal, _ := proposalFixture(t)
	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	firstKey := domain.ProposalAdmissionKey{
		Source: domain.ProposalSourceClientCommand, SubmissionCommandID: "command-1",
	}
	secondKey := firstKey
	secondKey.SubmissionCommandID = "command-2"

	var first, retry, repeated domain.ProposalInstance
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := putProposalPolicy(t, ctx, tx, policy); err != nil {
			return err
		}
		var inserted bool
		var err error
		first, inserted, err = tx.AllocateProposalInstance(ctx, firstKey, "batch-1", proposal, at)
		if err != nil || !inserted {
			return errors.New("first allocation did not insert")
		}
		retry, inserted, err = tx.AllocateProposalInstance(ctx, firstKey, "batch-1", proposal, at)
		if err != nil || inserted {
			return errors.New("retry did not converge")
		}
		repeated, inserted, err = tx.AllocateProposalInstance(ctx, secondKey, "batch-1", proposal, at)
		if err != nil || !inserted {
			return errors.New("deliberate repeat did not insert")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != retry.ID {
		t.Fatalf("retry ids = %q/%q", first.ID, retry.ID)
	}
	if repeated.ID == first.ID {
		t.Fatalf("new command reused instance id %q", first.ID)
	}
	if repeated.Proposal.Digest != first.Proposal.Digest {
		t.Fatal("semantic collision fixture did not retain one digest")
	}

	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		batch, err := tx.ListProposalBatch(ctx, "batch-1")
		if err != nil {
			return err
		}
		if len(batch) != 2 {
			t.Fatalf("batch size = %d, want 2", len(batch))
		}
		got, err := tx.GetProposalInstance(ctx, first.ID)
		if err == nil && got.ID != first.ID {
			t.Fatalf("got id = %q", got.ID)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAllocateProposalInstanceRefusesOccurrenceRewrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, proposal, handles := proposalFixture(t)
	key := domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "event-1"}
	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := putProposalPolicy(t, ctx, tx, policy); err != nil {
			return err
		}
		_, _, err := tx.AllocateProposalInstance(ctx, key, "batch-1", proposal, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	revised, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handles[0], Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 20, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	err = st.Write(ctx, func(tx *store.WriteTx) error {
		_, _, err := tx.AllocateProposalInstance(ctx, key, "batch-1", revised, at)
		return err
	})
	if !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("rewrite error = %v, want ErrImmutableConflict", err)
	}
}

func TestAllocateProposalInstanceUsesSubjectPolicyNotProposalClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	current, _, handles := proposalFixture(t)
	historical, err := domain.NewResolvedPolicy("historical-policy-run", current.Keys)
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handles[0], Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 10, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, historical)
	if err != nil {
		t.Fatal(err)
	}
	err = st.Write(ctx, func(tx *store.WriteTx) error {
		if err := putProposalPolicy(t, ctx, tx, current); err != nil {
			return err
		}
		if err := putProposalPolicy(t, ctx, tx, historical); err != nil {
			return err
		}
		_, _, err := tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "stale-policy"},
			"batch-1", proposal, time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC))
		return err
	})
	if !errors.Is(err, domain.ErrProposalPolicyMismatch) {
		t.Fatalf("stale proposal policy error = %v, want ErrProposalPolicyMismatch", err)
	}
}

func TestProposalBuiltInRecipeBindsAttentionItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, proposal, _ := proposalFixture(t)
	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	key := domain.ProposalAdmissionKey{Source: domain.ProposalSourceClientCommand, SubmissionCommandID: "command-1"}
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := putProposalPolicy(t, ctx, tx, policy); err != nil {
			return err
		}
		instance, _, err := tx.AllocateProposalInstance(ctx, key, "batch-1", proposal, at)
		if err != nil {
			return err
		}
		artifact, err := instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(instance.ID), ProjectID: "project-1",
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: "batch-1"},
			Type:    domain.AttentionTaskProposal, Priority: domain.PriorityNormal,
			Reason:            "start the accepted work",
			RequestedDecision: []domain.Action{domain.ActionStart, domain.ActionStartWithChanges, domain.ActionDecline, domain.ActionSnooze},
			EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if len(item.ArtifactDigests) != 1 || item.ArtifactDigests[0] != proposal.Digest {
			t.Fatalf("item binding = %v", item.ArtifactDigests)
		}
		return tx.PutAttentionItem(ctx, item)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProposalTaskNamesTheSubjectRunsTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, proposal, _ := proposalFixture(t)
	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	key := domain.ProposalAdmissionKey{Source: domain.ProposalSourceClientCommand, SubmissionCommandID: "command-1"}
	var itemID domain.ItemID
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := putProposalPolicy(t, ctx, tx, policy); err != nil {
			return err
		}
		instance, _, err := tx.AllocateProposalInstance(ctx, key, "batch-1", proposal, at)
		if err != nil {
			return err
		}
		artifact, err := instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(instance.ID), ProjectID: "project-1",
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: "batch-1"},
			Type:    domain.AttentionTaskProposal, Priority: domain.PriorityNormal,
			Reason:            "start the accepted work",
			RequestedDecision: []domain.Action{domain.ActionStart, domain.ActionDecline},
			EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		itemID = item.ID
		return tx.BindProposalItem(ctx, item.ID, instance.ID, proposal.Digest, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(ctx, policy.RunID)
		if err != nil {
			return err
		}
		task, err := tx.ProposalTask(ctx, itemID)
		if err != nil {
			return err
		}
		if run.TaskID == "" || task != run.TaskID {
			t.Fatalf("proposal task = %q, want the subject run's task %q", task, run.TaskID)
		}
		if _, err := tx.ProposalTask(ctx, "item-never-bound"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("unbound item: error = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAllocateProposalInstanceRefusesAClosedRunWorkflow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, proposal, _ := proposalFixture(t)
	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := putProposalPolicy(t, ctx, tx, policy); err != nil {
			return err
		}
		run, err := tx.GetRun(ctx, policy.RunID)
		if err != nil {
			return err
		}
		if err := tx.RecordTaskStart(ctx, policy.RunID, at); err != nil {
			return err
		}
		if _, err := tx.AbandonTask(ctx, run.TaskID, at); err != nil {
			return err
		}
		_, _, err = tx.CloseTaskWorkflow(ctx, run.TaskID, 1, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	key := domain.ProposalAdmissionKey{Source: domain.ProposalSourceClientCommand, SubmissionCommandID: "command-1"}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		_, _, err := tx.AllocateProposalInstance(ctx, key, "batch-1", proposal, at)
		return err
	}); !errors.Is(err, store.ErrTaskWorkflowClosed) {
		t.Fatalf("allocation under a closed run workflow = %v", err)
	}
}

func TestSeparateWorkCommentIsRefusedOnceItsAdjudicationIsRevised(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	fx := seedFiling(t, ctx, st, "project-1")

	revise := func(prior domain.FindingAdjudication, name string, at time.Time) domain.FindingAdjudication {
		t.Helper()
		conversation := adjudicationConversation(t, domain.ConversationID("conversation-"+name), []string{"reconsider"}, at)
		invocation, feedback := adjudicationFeedback(t, conversation, domain.InvocationID("invocation-"+name), 1)
		successor := successorAdjudication(t, prior, feedback, "amended in "+name, at.Add(time.Minute))
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			if err := putAdjudicationFeedbackAuthority(
				t, ctx, tx, prior, conversation, invocation, domain.ItemID("item-"+name), 2,
			); err != nil {
				return err
			}
			return tx.PutFindingAdjudication(ctx, successor)
		}); err != nil {
			t.Fatalf("append %s: %v", name, err)
		}
		return successor
	}

	searched := fx
	searched.adjudication = revise(fx.adjudication, "first-revision", filingAt.Add(2*time.Hour))
	search := duplicateRecord(t, searched, fx.findings[1].ID, domain.FollowUpSourceSeparateWorkVerdict)
	if err := putDuplicateSearch(ctx, st, search); err != nil {
		t.Fatalf("search the separate-work finding: %v", err)
	}
	proposal := fx.commentProposal(t, search)
	approve, approveCommand := openFilingCard(t, ctx, st, fx, proposal, "event-approve", domain.ActionApprove)
	decline, declineCommand := openFilingCard(t, ctx, st, fx, proposal, "event-decline", domain.ActionDecline)

	revise(searched.adjudication, "second-revision", filingAt.Add(4*time.Hour))

	if _, err := getFiling(ctx, st, approve.ID); err != nil {
		t.Fatalf("read a comment whose verdict was revised: %v", err)
	}
	if err := decideFiling(ctx, st, approve, approveCommand); !errors.Is(err, domain.ErrFollowUpFilingSourceStale) {
		t.Fatalf("approve after the verdict was revised = %v, want ErrFollowUpFilingSourceStale", err)
	}
	if err := decideFiling(ctx, st, decline, declineCommand); err != nil {
		t.Fatalf("decline a comment whose verdict was revised: %v", err)
	}
	if _, err := allocateFiling(ctx, st, proposal, "event-after-revision"); !errors.Is(err, domain.ErrFollowUpFilingSourceStale) {
		t.Fatalf("admission after the verdict was revised = %v, want ErrFollowUpFilingSourceStale", err)
	}
}

func TestIssueCommentNeedsTheDeferredDispositionItsSearchWasMadeFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	fx := seedFiling(t, ctx, st, "project-comment")
	search := duplicateRecord(t, fx, fx.findings[3].ID, domain.FollowUpSourceDeferredDisposition)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDuplicateSearch(ctx, search)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := allocateFiling(ctx, st, fx.commentProposal(t, search), "event-comment"); !errors.Is(err, domain.ErrFollowUpFilingSourceMismatch) {
		t.Fatalf("comment on a finding with no deferred disposition = %v, want ErrFollowUpFilingSourceMismatch", err)
	}
}

func TestFollowUpFilingDeferredSourceNeedsItsRowUnderTheNamedRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	fx := seedFiling(t, ctx, st, "project-1")
	conversation := adjudicationConversation(t, "conversation-deferred", []string{"reconsider"}, filingAt)
	invocation, feedback := adjudicationFeedback(t, conversation, "invocation-deferred-revision", 1)
	successor := successorAdjudication(
		t, fx.adjudication, feedback, "amended after discussion", filingAt.Add(2*time.Hour))
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := putAdjudicationFeedbackAuthority(
			t, ctx, tx, fx.adjudication, conversation, invocation, "item-deferred-revision", 2,
		); err != nil {
			return err
		}
		return tx.PutFindingAdjudication(ctx, successor)
	}); err != nil {
		t.Fatalf("append the successor revision: %v", err)
	}
	source := fx.deferredSource()
	source.AdjudicationDigest = successor.Digest
	if _, err := allocateFiling(ctx, st, fx.proposal(t, fx.input(source)), "event-successor"); !errors.Is(err, domain.ErrFollowUpFilingSourceMismatch) {
		t.Fatalf("deferred source under a revision with no deferred row = %v, want ErrFollowUpFilingSourceMismatch", err)
	}
}
