package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func publicationClosureTask(runID domain.RunID, recipe, sourceIssue string) productionPublicationTask {
	return productionPublicationTask{
		RunID: runID, PublicationID: "pub-1", HeadSHA: strings.Repeat("c", 40),
		Publication: ProductionPublication{Recipe: recipe, SourceIssue: sourceIssue},
	}
}

func publicationClosureWant(task productionPublicationTask) productionClosureCheckpoint {
	return productionClosureCheckpoint{
		Version: productionClosureCheckpointVersion, RunID: task.RunID, PublicationID: task.PublicationID,
	}
}

func publicationClosureKey(task productionPublicationTask) string {
	return productionClosureCheckpointKey(task.RunID, task.PublicationID)
}

func TestPublicationClosureSkipsARecipeWithoutAnAuthor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, policy, taskID := seedClosureChain(t, "run-v1")
	w := &productionPublicationWorkflow{store: s}
	task := publicationClosureTask(policy.RunID, clientPublicationRecipeV1, "")
	if err := w.reconcilePublicationClosure(ctx, task, closureStoreBinding(policy, taskID), closureStoreBaseSHA,
		productionVerificationCheckpoint{}, exec.ReviewInstructionBinding{}, "", nil); err != nil {
		t.Fatalf("reconcile v1 closure: %v", err)
	}
	if _, found, err := w.loadClosureCheckpoint(ctx, publicationClosureKey(task), publicationClosureWant(task)); err != nil || found {
		t.Fatalf("v1 closure checkpoint: found=%t err=%v, want none", found, err)
	}
}

func TestCrossRepositoryClientSourceRecordsANoProposalAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, policy, taskID := seedClosureChainWithSource(t, "run-cross", nil)
	w := &productionPublicationWorkflow{store: s}
	binding := closureStoreBinding(policy, taskID)
	task := publicationClosureTask(policy.RunID, clientPublicationRecipeV2, "https://github.com/other/repo/issues/9")
	if _, _, ok, err := w.decideClosableSource(ctx, task, binding); ok || err != nil {
		t.Fatalf("cross-repository client source: closable=%t err=%v, want none", ok, err)
	}
	decided, err := w.reconcileClosureDecision(ctx, task, binding, productionVerificationCheckpoint{},
		exec.ReviewInstructionBinding{}, "", nil)
	if err != nil || decided.HasProposal {
		t.Fatalf("closure decision = %+v, %v; want no proposal", decided, err)
	}
	stored, found, err := w.loadClosureCheckpoint(ctx, publicationClosureKey(task), publicationClosureWant(task))
	if err != nil || !found || stored != decided {
		t.Fatalf("stored answer = %+v (found %t, err %v), want %+v", stored, found, err, decided)
	}
}

func TestClosureGateRejectionDegradesToNoProposalButAStoreFaultPropagates(t *testing.T) {
	t.Parallel()
	if err := closureBindNonBlocking(fmt.Errorf("bind: %w", domain.ErrClosableSourceAbsent)); err != nil {
		t.Errorf("a re-gate refusal blocked the bind: %v", err)
	}
	fault := errors.New("database is locked")
	if err := closureBindNonBlocking(fault); !errors.Is(err, fault) {
		t.Errorf("a store fault = %v, want it propagated", err)
	}
	ctx := context.Background()
	s, policy, _ := seedClosureChain(t, "run-regate")
	w := &productionPublicationWorkflow{store: s}
	task := publicationClosureTask(policy.RunID, clientPublicationRecipeV2, "")
	recommended := domain.ClosableSource{
		Present: true, Provenance: domain.ClosureProvenanceRecommended,
		Repo: closureStoreRepo, RepositoryID: closureStoreRepoID,
	}
	target := domain.IssueSubjectRef{Repo: closureStoreRepo, RepositoryID: closureStoreRepoID, IssueNumber: 99}
	_, admitted, err := w.admitClosureProposal(ctx, publicationClosureKey(task), publicationClosureWant(task), task,
		recommended, target, domain.ClosureFlagOriginPolicyDefault, true, "")
	if admitted || err != nil {
		t.Fatalf("a source the store refuses: admitted=%t err=%v, want no proposal and no error", admitted, err)
	}
}

func TestClosureAdmissionAllocatesNothingWhenItsAnswerCannotBeRecorded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, policy, taskID := seedClosureChain(t, "run-atomic")
	w := &productionPublicationWorkflow{store: s}
	task := publicationClosureTask(policy.RunID, clientPublicationRecipeV2, "")
	source, target, ok, err := w.decideClosableSource(ctx, task, closureStoreBinding(policy, taskID))
	if err != nil || !ok {
		t.Fatalf("decide closable source: ok=%t err=%v", ok, err)
	}
	if err := w.putClosureCheckpoint(ctx, publicationClosureKey(task), publicationClosureWant(task)); err != nil {
		t.Fatal(err)
	}
	_, _, err = w.admitClosureProposal(ctx, publicationClosureKey(task), publicationClosureWant(task), task,
		source, target, domain.ClosureFlagOriginPolicyDefault, true, "")
	if !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("admission over a recorded answer = %v, want ErrImmutableTransition", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		batch, err := tx.ListProposalBatch(ctx, closureProposalBatchID(task.RunID))
		if err != nil {
			return err
		}
		if len(batch) != 0 {
			t.Errorf("refused admission left %d allocated instances, want none", len(batch))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClosureMergeNamesTheTargetBaseNotTheAdmittedOne(t *testing.T) {
	t.Parallel()
	binding := closureStoreBinding(domain.ResolvedPolicy{RunID: "run-merge"}, "task-1")
	binding.image.RecipeDigest = domain.Digest("sha256:" + strings.Repeat("e", 64))
	task := publicationClosureTask("run-merge", clientPublicationRecipeV2, "")
	tip := strings.Repeat("9", 40)
	w := &productionPublicationWorkflow{}
	checkpoint := productionVerificationCheckpoint{Artifacts: []domain.Artifact{{Digest: domain.Digest("sha256:" + strings.Repeat("a", 64))}}}
	merge, err := w.publicationClosureMerge(task, binding, tip, checkpoint)
	if err != nil || merge.BaseSHA != tip || merge.CandidateHeadSHA != task.HeadSHA || merge.BaseRef != closureStoreBaseRef {
		t.Fatalf("closure merge = %+v, %v; want head %s on %s at %s", merge, err, task.HeadSHA, closureStoreBaseRef, tip)
	}
}

func TestNoProposalAnswerHandsThePublisherTheClientSourceLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, policy, _ := seedClosureChainWithSource(t, "run-link", nil)
	w := &productionPublicationWorkflow{store: s}
	source := "https://github.com/other/repo/issues/9"
	task := publicationClosureTask(policy.RunID, clientPublicationRecipeV2, source)
	if err := w.putClosureCheckpoint(ctx, publicationClosureKey(task), publicationClosureWant(task)); err != nil {
		t.Fatal(err)
	}
	var candidate publish.Candidate
	if err := w.applyClosureReference(ctx, task, &candidate); err != nil {
		t.Fatal(err)
	}
	if candidate.SourceIssueURL != source || candidate.ClosureInstanceID != "" {
		t.Fatalf("candidate reference = (%q, %q), want the link %q and no instance",
			candidate.SourceIssueURL, candidate.ClosureInstanceID, source)
	}
}
