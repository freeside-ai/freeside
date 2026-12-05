package integration_test

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestReadinessReentryProvesARebaseWithoutItsBranchOrMergeFact(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarnessWithBoundIssue(t, "", 443)
	_, head, tree := p.startRebaseReentry(t)
	p.transport.ScriptRebaseProof(publish.RebaseProof{Proven: true, TreeSHA: tree})
	pull := p.forge.PullRequests()[0]
	if err := p.transport.DeleteBranch(pull.HeadRef); err != nil {
		t.Fatal(err)
	}
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		successor, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil {
			return err
		}
		predecessor, err := tx.GetReadyItemPRBinding(p.ctx, successor.PredecessorItemID)
		if err != nil {
			return err
		}
		_, err = tx.AppendPullMergeFact(p.ctx, domain.PullMergeFact{
			Repo: predecessor.Repo, RepositoryID: predecessor.RepositoryID,
			PRNumber: predecessor.PRNumber, State: domain.PullRequestClosed, Merged: true,
			MergeCommitSHA: "1234567890abcdef1234567890abcdef12345678",
			BaseRef:        predecessor.BaseRef, HeadSHA: head, ObservedAt: p.now.UTC(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	result, err := p.reconcileLanes()
	if err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
		t.Fatalf("proven rebase of a merged, deleted branch = %#v, %v", result, err)
	}
	p.assertQuietEnd(t)
	proof, _, _, proofErr := p.rebaseState(t, head)
	if proofErr != nil || !proof.Proven || proof.ReviewedTreeSHA != tree {
		t.Fatalf("proof = %#v, %v; want it recorded before the branch and merge were consulted", proof, proofErr)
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
