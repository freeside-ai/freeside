package engine

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// heldCardFixtures returns the card a hold writes and an open definitive block
// stored under the same identity.
func heldCardFixtures() (hold, block domain.AttentionItem) {
	runID := domain.RunID("run-held-card")
	hold = domain.AttentionItem{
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
	block = hold
	block.RequestedDecision = productionRerunnableBlockActions
	block.Reason = productionBlockVerification
	return hold, block
}

// TestHeldCardWaits: a hold over a card that belongs to its task updates it
// while it is open and waits on it once it is a concluded definitive block.
// Any other card under the hold's identity fails closed.
func TestHeldCardWaits(t *testing.T) {
	t.Parallel()
	hold, block := heldCardFixtures()
	otherRun := domain.RunID("run-other")

	agreeing := []struct {
		name  string
		edit  func(*domain.AttentionItem)
		waits bool
	}{
		{name: "open hold", edit: func(c *domain.AttentionItem) { *c = hold }},
		{name: "open definitive block", edit: func(*domain.AttentionItem) {}},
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

// TestHeldCardAfterFailedUpdate: a hold whose update of its card failed waits
// only when the update was stale and the card was answered in between. Any
// other failure, a card still open, or a card the gate refuses is an error.
func TestHeldCardAfterFailedUpdate(t *testing.T) {
	t.Parallel()
	hold, block := heldCardFixtures()
	resolved := block
	resolved.Status = domain.StatusResolved
	otherRun := domain.RunID("run-other")
	foreign := resolved
	foreign.Subject.RunID = &otherRun
	concludedHold := hold
	concludedHold.Status = domain.StatusResolved
	stale := fmt.Errorf("put held card: %w", store.ErrStaleWrite)
	unreadable := errors.New("card doesn't read")

	for _, tc := range []struct {
		name      string
		updateErr error
		card      domain.AttentionItem
		readErr   error
		want      []error
	}{
		{name: "resolved rerunnable block", updateErr: stale, card: resolved},
		{name: "open block", updateErr: stale, card: block, want: []error{store.ErrStaleWrite}},
		{
			name: "another run's card", updateErr: stale, card: foreign,
			want: []error{store.ErrStaleWrite, domain.ErrParentKeyMismatch},
		},
		{
			name: "resolved hold", updateErr: stale, card: concludedHold,
			want: []error{store.ErrStaleWrite, domain.ErrParentKeyMismatch},
		},
		{
			name: "unreadable card", updateErr: stale, card: resolved, readErr: unreadable,
			want: []error{store.ErrStaleWrite, unreadable},
		},
		{
			name: "failure other than stale", updateErr: store.ErrImmutableConflict, card: resolved,
			want: []error{store.ErrImmutableConflict},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := heldCardAfterFailedUpdate(hold, tc.updateErr, func() (domain.AttentionItem, error) {
				return tc.card, tc.readErr
			})
			if (err == nil) != (tc.want == nil) {
				t.Fatalf("heldCardAfterFailedUpdate = %v, want errors %v", err, tc.want)
			}
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Fatalf("heldCardAfterFailedUpdate error %v doesn't match %v", err, want)
				}
			}
			mismatched := slices.Contains(tc.want, domain.ErrParentKeyMismatch)
			if errors.Is(err, domain.ErrParentKeyMismatch) != mismatched {
				t.Fatalf("heldCardAfterFailedUpdate error %v, want a mismatch: %v", err, mismatched)
			}
		})
	}
}
