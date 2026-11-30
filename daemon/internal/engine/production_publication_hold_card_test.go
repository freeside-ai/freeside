package engine

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestHeldCardWaits: a hold over a card that belongs to its task waits on a
// definitive block at any status and updates any other open card. Any other
// card under the hold's identity fails closed.
func TestHeldCardWaits(t *testing.T) {
	t.Parallel()
	runID, otherRun := domain.RunID("run-held-card"), domain.RunID("run-other")
	hold := domain.AttentionItem{
		ID: "item-held-card", ProjectID: "project-held-card",
		Subject: domain.Subject{
			Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID,
		},
		Type: domain.AttentionPublishBlocked, PRHeadSHA: "head",
		RequestedDecision: []domain.Action{domain.ActionInspectTrustFailure},
		// A transport refusal's hold and the definitive trust block share a
		// reason, so only the decision list tells those two cards apart.
		Reason: productionBlockTrust, Status: domain.StatusOpen,
	}
	block := hold
	block.RequestedDecision = productionRerunnableBlockActions
	block.Reason = productionBlockVerification

	agreeing := []struct {
		name  string
		edit  func(*domain.AttentionItem)
		waits bool
	}{
		{name: "open hold", edit: func(c *domain.AttentionItem) { *c = hold }},
		{name: "open block with a hold reason", edit: func(c *domain.AttentionItem) {
			c.Reason = productionBlockExternal
		}},
		{name: "open rerunnable block", waits: true, edit: func(*domain.AttentionItem) {}},
		{name: "open stop-only block", waits: true, edit: func(c *domain.AttentionItem) {
			c.RequestedDecision = productionShadowStopBlockActions
		}},
		{name: "resolved rerunnable block", waits: true, edit: func(c *domain.AttentionItem) {
			c.Status = domain.StatusResolved
		}},
		{name: "resolved stop-only block", waits: true, edit: func(c *domain.AttentionItem) {
			c.RequestedDecision = productionShadowStopBlockActions
			c.Status = domain.StatusResolved
		}},
		{name: "superseded block", waits: true, edit: func(c *domain.AttentionItem) {
			c.Status = domain.StatusSuperseded
		}},
	}
	for _, tc := range agreeing {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			current := block
			tc.edit(&current)
			if waits, err := heldCardWaits(current, hold); err != nil || waits != tc.waits {
				t.Fatalf("heldCardWaits = %v, %v, want %v", waits, err, tc.waits)
			}
		})
	}

	foreign := []struct {
		name string
		edit func(*domain.AttentionItem)
	}{
		{"project", func(c *domain.AttentionItem) { c.ProjectID = "project-other" }},
		{"subject type", func(c *domain.AttentionItem) { c.Subject.Type = domain.SubjectProject }},
		{"subject", func(c *domain.AttentionItem) { c.Subject.ID = domain.SubjectID(otherRun) }},
		{"run", func(c *domain.AttentionItem) { c.Subject.RunID = &otherRun }},
		{"no run", func(c *domain.AttentionItem) { c.Subject.RunID = nil }},
		{"type", func(c *domain.AttentionItem) { c.Type = domain.AttentionExecutionFailure }},
		{"head", func(c *domain.AttentionItem) { c.PRHeadSHA = "other-head" }},
	}
	for _, tc := range foreign {
		for _, status := range []domain.ItemStatus{domain.StatusOpen, domain.StatusResolved} {
			t.Run("wrong "+tc.name+", "+string(status), func(t *testing.T) {
				t.Parallel()
				current := block
				current.Status = status
				tc.edit(&current)
				if waits, err := heldCardWaits(current, hold); waits || !errors.Is(err, domain.ErrParentKeyMismatch) {
					t.Fatalf("heldCardWaits = %v, %v, want a parent-key mismatch", waits, err)
				}
			})
		}
	}

	concluded := []struct {
		name string
		edit func(*domain.AttentionItem)
	}{
		{"superseded hold", func(c *domain.AttentionItem) {
			*c = hold
			c.Status = domain.StatusSuperseded
		}},
		{"resolved hold with a pull request", func(c *domain.AttentionItem) {
			c.RequestedDecision = []domain.Action{domain.ActionInspectTrustFailure, domain.ActionOpenPR}
			c.Reason = productionBlockTrust
		}},
		{"re-entry stop", func(c *domain.AttentionItem) { c.RequestedDecision = reentryStopActions }},
		{"reordered decisions", func(c *domain.AttentionItem) {
			c.RequestedDecision = []domain.Action{
				domain.ActionStop, domain.ActionInspectTrustFailure, domain.ActionRerunTrustEvaluation,
			}
		}},
		{"hold reason", func(c *domain.AttentionItem) { c.Reason = productionBlockExternal }},
		{"foreign reason", func(c *domain.AttentionItem) { c.Reason = "Some other reason." }},
	}
	for _, tc := range concluded {
		t.Run("concluded card, "+tc.name, func(t *testing.T) {
			t.Parallel()
			current := block
			current.Status = domain.StatusResolved
			tc.edit(&current)
			if waits, err := heldCardWaits(current, hold); waits || !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("heldCardWaits = %v, %v, want a parent-key mismatch", waits, err)
			}
		})
	}
}
