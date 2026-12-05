package integration_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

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
