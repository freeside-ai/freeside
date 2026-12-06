package integration_test

import (
	"fmt"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestHandBackRemediationIsAdmittedAtTheAdoptedHeadsMergeBaseNotTheRunsBase(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	moved := p.advanceBase(t, "UPSTREAM.md", "upstream change\n")
	head := p.pushCommitToPullRequest(t, func(dir string) {
		runGit(t, dir, "fetch", "-q", p.baseDir, "HEAD")
		runGit(t, dir, "merge", "-q", "--no-ff", "--no-commit", "FETCH_HEAD")
	})

	comment, started := p.handBack(t, first, 1, maintainer, head, moved, "the merge of main drops the handle check")
	if !started {
		t.Fatal("a hand-back comment on a head merged with the moved base started no cycle")
	}
	p.scriptCleanReview(2, moved, head)
	scriptAdjudication(t, driver, remediateVerdict(comment.ID))
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}

	p.restartDurableState(t)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	remediationID := domain.InvocationID(fmt.Sprintf("inv-remediate-2-%s", p.runID))
	p.driver.Script(remediationID, fake.StageScript{
		PendingInspects: 1, Outcome: fake.OutcomeComplete,
		Result: exec.StageResult{Summary: "Remediation export completed."},
	})
	if result, err := p.workflow.Reconcile(p.ctx); err != nil || result.InvocationsStarted != 1 {
		t.Fatalf("remediation dispatch = %#v, %v", result, err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		current, err := tx.CurrentPublicationSuccessor(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if current == nil || !current.HandsBack() || current.Reentry.BaseSHA != moved {
			t.Fatalf("current authority = %#v, want a hand_back cycle at the merge base %s", current, moved)
		}
		admission, err := tx.GetExecutionAdmissionRecord(p.ctx, remediationID)
		if err != nil {
			return err
		}
		if admission.Base.BaseSHA != moved {
			t.Errorf("hand-back remediation admitted at %s, want the merge base %s, not the run's base %s",
				admission.Base.BaseSHA, moved, p.baseSHA)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
