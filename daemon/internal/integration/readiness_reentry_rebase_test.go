package integration_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (p *productionPublicationHarness) landRebase(t *testing.T) (head, tree string) {
	t.Helper()
	pull := p.forge.PullRequests()[0]
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "fetch", "-q", headRepo(t, p.transport), "refs/heads/"+pull.HeadRef)
	tree = runGit(t, dir, "rev-parse", "FETCH_HEAD^{tree}")
	head = runGit(t, dir, "commit-tree", tree, "-p", "FETCH_HEAD^", "-m", "rebased by the lander")
	if err := p.transport.LandPullHead(dir, pull.HeadRef, pull.Number, head); err != nil {
		t.Fatal(err)
	}
	return head, tree
}

func (p *productionPublicationHarness) startRebaseReentry(t *testing.T) (superseded domain.AttentionItem, head, tree string) {
	t.Helper()
	p.publishReady(t)
	head, tree = p.landRebase(t)
	superseded, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: head,
	})
	if !started {
		t.Fatal("a head change started no re-entry")
	}
	return superseded, head, tree
}

func (p *productionPublicationHarness) rebaseState(
	t *testing.T, head string,
) (proof domain.WorkUnitRebaseProof, effectiveHead string, review domain.ReviewRecord, proofErr error) {
	t.Helper()
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		declaration, err := tx.GetWorkUnitDeclarationByRun(p.ctx, p.runID)
		if err != nil {
			return err
		}
		proof, proofErr = tx.GetWorkUnitRebaseProof(p.ctx, declaration.ID, head)
		effective, err := tx.EffectiveWorkUnitPRBinding(p.ctx, declaration.ID)
		if err != nil {
			return err
		}
		effectiveHead = effective.HeadSHA
		review, err = tx.LatestReviewRecord(p.ctx, p.runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return proof, effectiveHead, review, proofErr
}

func (p *productionPublicationHarness) assertQuietEnd(t *testing.T) {
	t.Helper()
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		successor, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if _, err := tx.GetAttentionItem(p.ctx, successor.BlockedItemID()); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a quiet end raised a hold: %v", err)
		}
		if _, err := tx.GetAttentionItem(p.ctx, successor.ReadyItemID()); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a quiet end wrote a ready item: %v", err)
		}
		if hold, held, err := tx.GetRunHold(p.ctx, p.runID); err != nil || held {
			t.Errorf("a quiet end left run hold %#v, %v", hold, err)
		}
		entry, err := tx.GetOutbox(p.ctx, successor.TaskKey())
		if err != nil {
			return err
		}
		if !entry.Dispatched() {
			t.Error("a quiet end left its task pending")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadinessReentryEndsQuietlyOnAProvenRebase(t *testing.T) {
	t.Parallel()
	for name, landing := range map[string]publish.RebaseProof{
		"onto the reviewed base": {},
		"onto a newer base": {
			LandingBaseSHA: strings.Repeat("b", 40), LandingTreeSHA: strings.Repeat("7", 40),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarnessWithBoundIssue(t, "", 443)
			_, head, tree := p.startRebaseReentry(t)
			verdict := landing
			verdict.Proven, verdict.TreeSHA = true, tree
			p.transport.ScriptRebaseProof(verdict)

			result, err := p.reconcileLanes()
			if err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
				t.Fatalf("proven rebase result = %#v, %v", result, err)
			}
			p.assertQuietEnd(t)
			proof, effectiveHead, review, proofErr := p.rebaseState(t, head)
			if proofErr != nil || !proof.Proven || proof.ReviewedHeadSHA != p.replay.HeadSHA ||
				proof.ReviewedBaseSHA != p.baseSHA || proof.ReviewedTreeSHA != tree ||
				proof.LandingBaseSHA != landing.LandingBaseSHA || proof.LandingTreeSHA != landing.LandingTreeSHA {
				t.Fatalf("proof = %#v, %v", proof, proofErr)
			}
			if effectiveHead != head {
				t.Errorf("completion compares head %s, want the proven %s", effectiveHead, head)
			}
			if review.Round != 1 || review.BaseSHA != p.baseSHA || p.room.runs != 1 {
				t.Errorf("a proven rebase was reviewed (round %d on %s) or verified (%d runs)",
					review.Round, review.BaseSHA, p.room.runs)
			}

			if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
				t.Fatalf("second pass = %#v, %v", result, err)
			}
			if _, proofs := p.transport.ProofCounts(); proofs != 1 {
				t.Errorf("proofs = %d, want 1", proofs)
			}
		})
	}
}

func TestReadinessReentryReviewsARefusedRebase(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarnessWithBoundIssue(t, "", 443)
	superseded, head, tree := p.startRebaseReentry(t)
	p.transport.ScriptRebaseProof(publish.RebaseProof{
		TreeSHA: tree, Detail: "range-diff does not pair the reviewed commits as identical",
	})
	p.scriptCleanReview(2, p.baseSHA, head)

	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("refused rebase result = %#v, %v", result, err)
	}
	p.assertReentered(t, superseded, 2, p.baseSHA, head)
	proof, _, _, proofErr := p.rebaseState(t, head)
	if proofErr != nil || proof.Proven || proof.Detail == "" {
		t.Fatalf("refusal = %#v, %v", proof, proofErr)
	}
}

func TestReadinessReentryEndsQuietlyWhenThePullRequestMerged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		midway bool
	}{
		{name: "merged before the cycle"},
		{name: "merged while the cycle runs", midway: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarnessWithBoundIssue(t, "", 443)
			_, head, _ := p.startRebaseReentry(t)
			pull := p.forge.PullRequests()[0]
			if err := p.transport.DeleteBranch(pull.HeadRef); err != nil {
				t.Fatal(err)
			}
			recordMerge := func() {
				var predecessor domain.ReadyItemPRBinding
				if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
					successor, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
					if err != nil {
						return err
					}
					predecessor, err = tx.GetReadyItemPRBinding(p.ctx, successor.PredecessorItemID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
					_, err := tx.AppendPullMergeFact(p.ctx, domain.PullMergeFact{
						Repo: predecessor.Repo, RepositoryID: predecessor.RepositoryID,
						PRNumber: predecessor.PRNumber, State: domain.PullRequestClosed, Merged: true,
						MergeCommitSHA: "1234567890abcdef1234567890abcdef12345678",
						BaseRef:        predecessor.BaseRef, HeadSHA: head, ObservedAt: p.now.UTC(),
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.midway {
				p.transport.OnHeadFetch(func(int) { recordMerge() })
			} else {
				recordMerge()
			}

			result, err := p.reconcileLanes()
			if err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
				t.Fatalf("merged result = %#v, %v", result, err)
			}
			p.assertQuietEnd(t)
			if _, _, _, proofErr := p.rebaseState(t, head); !errors.Is(proofErr, store.ErrNotFound) {
				t.Errorf("an unprovable head recorded a verdict: %v", proofErr)
			}
		})
	}
}

func (p *productionPublicationHarness) productionReentryRebaseClaimsRecord(t *testing.T, head, tree string, proven bool) {
	t.Helper()
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		declaration, err := tx.GetWorkUnitDeclarationByRun(p.ctx, p.runID)
		if err != nil {
			return err
		}
		unit, err := tx.GetWorkUnitPRBinding(p.ctx, declaration.ID)
		if err != nil {
			return err
		}
		proof := domain.WorkUnitRebaseProof{
			UnitID: unit.UnitID, RepositoryID: unit.RepositoryID, PRNumber: unit.PRNumber,
			ReviewedBaseSHA: p.baseSHA, ReviewedHeadSHA: p.replay.HeadSHA,
			ProvenHeadSHA: head, Proven: proven, RecordedAt: p.now.UTC(),
		}
		if proven {
			proof.ReviewedTreeSHA = tree
		} else {
			proof.Detail = "range-diff does not pair the reviewed commits as identical"
		}
		return tx.RecordWorkUnitRebaseProof(p.ctx, proof)
	}); err != nil {
		t.Fatal(err)
	}
}

func (p *productionPublicationHarness) productionReentryRebaseClaimsLaterReview(
	t *testing.T, change func(*domain.ReviewRecord) []domain.Finding,
) {
	t.Helper()
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		record, err := tx.LatestReviewRecord(p.ctx, p.runID)
		if err != nil {
			return err
		}
		record.InvocationID, record.Round = engine.ProductionReviewInvocationID(p.runID, 2), 2
		record.Admission = fake.RecordAdmission(domain.RoleReviewer, record.RunID, record.InvocationID)
		return tx.PutReviewRecord(p.ctx, record, change(&record))
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadinessReentryFinishesFromARecordedVerdictWithoutASecondProof(t *testing.T) {
	t.Parallel()
	for name, proven := range map[string]bool{"proven": true, "refused": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarnessWithBoundIssue(t, "", 443)
			superseded, head, tree := p.startRebaseReentry(t)
			p.productionReentryRebaseClaimsRecord(t, head, tree, proven)
			p.transport.ScriptRebaseProof(publish.RebaseProof{Proven: !proven, TreeSHA: tree})
			p.scriptCleanReview(2, p.baseSHA, head)
			result, err := p.reconcileLanes()
			if err != nil {
				t.Fatal(err)
			}
			if _, proofs := p.transport.ProofCounts(); proofs != 0 {
				t.Fatalf("a recorded %s verdict ran %d more proofs", name, proofs)
			}
			if proven {
				if result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
					t.Fatalf("recorded proof result = %#v", result)
				}
				p.assertQuietEnd(t)
				return
			}
			if result.ReadyItemsCreated != 1 {
				t.Fatalf("recorded refusal result = %#v, want the head reviewed", result)
			}
			p.assertReentered(t, superseded, 2, p.baseSHA, head)
		})
	}
}

func TestReadinessReentryProvesOnlyOverTheLatestCleanReviewOfThePublishedHead(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*domain.ReviewRecord) []domain.Finding{
		"findings": func(record *domain.ReviewRecord) []domain.Finding {
			finding := domain.Finding{
				ID: "rebase-claims-finding", RunID: record.RunID, Source: "codex_local", Severity: domain.FindingSeverityP2,
				Location: &domain.FindingLocation{Path: "README.md", StartLine: 1, EndLine: 1},
				Message:  "a finding on the reviewed head", RawText: "a finding on the reviewed head",
				CreatedAt: record.CompletedAt,
			}
			record.Outcome, record.FindingIDs = domain.ReviewFindings, []domain.FindingID{finding.ID}
			return []domain.Finding{finding}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarnessWithBoundIssue(t, "", 443)
			p.publishReady(t)
			p.productionReentryRebaseClaimsLaterReview(t, change)
			head, tree := p.landRebase(t)
			if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
				Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: head,
			}); !started {
				t.Fatal("a head change started no re-entry")
			}
			p.transport.ScriptRebaseProof(publish.RebaseProof{Proven: true, TreeSHA: tree})
			if _, err := p.reconcileLanes(); err != nil {
				t.Fatal(err)
			}
			if _, proofs := p.transport.ProofCounts(); proofs != 0 {
				t.Fatalf("a latest review with %s ran %d rebase proofs", name, proofs)
			}
		})
	}
}
