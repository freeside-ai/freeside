package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAuthoredFollowUpFilingSectionRefusesAProcessingInstruction(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"Run the <?php echo 1 ?> probe.", "Return a Result<T> from the call."} {
		if got := authoredFollowUpFilingSection(text, domain.MaxFollowUpFilingObjectiveBytes); got != authoredFollowUpFilingFallbackSection {
			t.Errorf("section for %q = %q, want the fallback", text, got)
		}
	}
}

func TestIssueWorkflowsAcceptedErrsOnlyOnACancelledContext(t *testing.T) {
	t.Parallel()
	f := newFollowUpFilingFixture(t, domain.FindingSeverityP2, domain.RouteDefer, nil)
	target := domain.FollowUpFilingTarget{Repo: "owner/unprofiled", RepositoryID: 9}
	cancelled, cancel := context.WithCancel(f.ctx)
	cancel()
	if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
		accepted, err := issueWorkflowsAccepted(f.ctx, tx, target)
		if accepted || err != nil {
			t.Fatalf("no profile: accepted, err = %v, %v, want false, nil", accepted, err)
		}
		if _, err := issueWorkflowsAccepted(cancelled, tx, target); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled context: err = %v, want context.Canceled", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFollowUpFilingRefusalKeepsTheFirstNoticeWhateverItsClass(t *testing.T) {
	t.Parallel()
	f := newFollowUpFilingFixture(t, domain.FindingSeverityP2, domain.RouteDefer, nil)
	if err := f.store.Write(f.ctx, func(tx *store.WriteTx) error {
		for _, class := range []string{"policy_invalid", "duplicate_search_unavailable"} {
			if err := f.workflow.recordFollowUpFilingRefused(f.ctx, tx, f.task.ProjectID, f.task.RunID, class); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("second refusal: %v", err)
	}
	if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
		notice, err := tx.GetAttentionItem(f.ctx, followUpFilingRefusedItemID(f.task.RunID))
		if err != nil {
			return err
		}
		if !strings.Contains(notice.Reason, "policy_invalid") || strings.Contains(notice.Reason, "duplicate_search_unavailable") {
			t.Fatalf("notice reason = %q, want the first class only", notice.Reason)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
