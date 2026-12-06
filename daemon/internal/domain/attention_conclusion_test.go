package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var conclusionAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func dismissDecision() domain.ConclusionDecision {
	return domain.ConclusionDecision{
		CommandID: "cmd-1", Action: domain.ActionDismiss, DeviceID: "dev-1", DeviceDisplayName: "Test Mac",
	}
}

func closedItem(t *testing.T, status domain.ItemStatus, decided bool) domain.AttentionItem {
	t.Helper()
	in := validItemInput(domain.AttentionSpecApproval)
	in.Status = status
	in.ItemVersion = 2
	item := mustItem(t, in)
	if decided {
		var err error
		if item, err = item.WithDecidedAt(conclusionAt); err != nil {
			t.Fatalf("WithDecidedAt: %v", err)
		}
	}
	return item
}

func TestConclusionCauseAdmitsStatus(t *testing.T) {
	admitted := map[domain.ConclusionCause][]domain.ItemStatus{
		domain.ConcludedByDecision:     {domain.StatusResolved, domain.StatusDismissed, domain.StatusSuperseded},
		domain.ConcludedByExpiry:       {domain.StatusExpired},
		domain.ConcludedBySupersession: {domain.StatusSuperseded},
		domain.ConcludedByDaemon:       {domain.StatusResolved},
	}
	for _, cause := range domain.AllConclusionCauses {
		for _, status := range domain.AllItemStatuses {
			if status == domain.StatusOpen {
				continue
			}
			t.Run(string(cause)+" "+string(status), func(t *testing.T) {
				decided := cause == domain.ConcludedByDecision
				var conclusion domain.Conclusion
				var err error
				if decided {
					conclusion, err = domain.NewDecisionConclusion(conclusionAt, dismissDecision())
				} else {
					conclusion, err = domain.NewDaemonConclusion(cause, conclusionAt, "Closed by the daemon.", nil)
				}
				if err != nil {
					t.Fatalf("conclusion: %v", err)
				}
				_, err = closedItem(t, status, decided).WithConclusion(conclusion)
				want := false
				for _, s := range admitted[cause] {
					want = want || s == status
				}
				if want && err != nil {
					t.Fatalf("WithConclusion = %v, want accepted", err)
				}
				if !want && !errors.Is(err, domain.ErrConclusionStatusMismatch) {
					t.Fatalf("WithConclusion = %v, want ErrConclusionStatusMismatch", err)
				}
			})
		}
	}
}

func TestConclusionShape(t *testing.T) {
	successor := domain.ItemID("item-2")
	empty := domain.ItemID("")
	routes := []domain.ConcludedRoute{
		{FindingID: "finding-1", Route: domain.RouteRemediate},
		{FindingID: "finding-2", Route: domain.RouteDecline},
	}
	adjudicate := func(routes []domain.ConcludedRoute) domain.ConclusionDecision {
		d := dismissDecision()
		d.Action = domain.ActionAdjudicateFindings
		d.FindingRoutes = routes
		return d
	}
	t.Run("accepted", func(t *testing.T) {
		if _, err := domain.NewDecisionConclusion(conclusionAt, adjudicate(routes)); err != nil {
			t.Fatalf("adjudication = %v", err)
		}
		if _, err := domain.NewDaemonConclusion(domain.ConcludedBySupersession, conclusionAt, "Replaced.", &successor); err != nil {
			t.Fatalf("supersession = %v", err)
		}
		alternative := adjudicate(routes)
		alternative.Action = domain.ActionChooseAlternativeRoute
		if _, err := domain.NewDecisionConclusion(conclusionAt, alternative); err != nil {
			t.Fatalf("alternative route = %v", err)
		}
		if _, err := domain.NewDaemonConclusion(domain.ConcludedByDaemon, conclusionAt, strings.Repeat("r", 1024), nil); err != nil {
			t.Fatalf("reason at the bound = %v", err)
		}
	})
	rejected := []struct {
		name  string
		build func() error
	}{
		{"unknown cause", func() error {
			_, err := domain.NewDaemonConclusion("", conclusionAt, "Closed.", nil)
			return err
		}},
		{"daemon close without a reason", func() error {
			_, err := domain.NewDaemonConclusion(domain.ConcludedByExpiry, conclusionAt, "  ", nil)
			return err
		}},
		{"daemon cause given as decision", func() error {
			_, err := domain.NewDaemonConclusion(domain.ConcludedByDecision, conclusionAt, "Closed.", nil)
			return err
		}},
		{"empty successor", func() error {
			_, err := domain.NewDaemonConclusion(domain.ConcludedBySupersession, conclusionAt, "Replaced.", &empty)
			return err
		}},
		{"decision without a device name", func() error {
			d := dismissDecision()
			d.DeviceDisplayName = ""
			_, err := domain.NewDecisionConclusion(conclusionAt, d)
			return err
		}},
		{"routes on an action that carries none", func() error {
			d := dismissDecision()
			d.FindingRoutes = routes
			_, err := domain.NewDecisionConclusion(conclusionAt, d)
			return err
		}},
		{"empty routes", func() error {
			_, err := domain.NewDecisionConclusion(conclusionAt, adjudicate([]domain.ConcludedRoute{}))
			return err
		}},
		{"unsorted routes", func() error {
			_, err := domain.NewDecisionConclusion(conclusionAt, adjudicate([]domain.ConcludedRoute{routes[1], routes[0]}))
			return err
		}},
		{"duplicate route", func() error {
			_, err := domain.NewDecisionConclusion(conclusionAt, adjudicate([]domain.ConcludedRoute{routes[0], routes[0]}))
			return err
		}},
		{"decision with a reason", func() error {
			decision := dismissDecision()
			return domain.Conclusion{
				Cause: domain.ConcludedByDecision, ConcludedAt: conclusionAt, Reason: "Dismissed.", Decision: &decision,
			}.Validate()
		}},
		{"daemon close carrying a decision", func() error {
			decision := dismissDecision()
			return domain.Conclusion{
				Cause: domain.ConcludedByExpiry, ConcludedAt: conclusionAt, Reason: "Expired.", Decision: &decision,
			}.Validate()
		}},
		{"reason over the bound", func() error {
			_, err := domain.NewDaemonConclusion(domain.ConcludedByDaemon, conclusionAt, strings.Repeat("r", 1025), nil)
			return err
		}},
		{"non-UTC instant", func() error {
			_, err := domain.NewDaemonConclusion(domain.ConcludedByExpiry,
				conclusionAt.In(time.FixedZone("x", 3600)), "Closed.", nil)
			return err
		}},
	}
	for _, tt := range rejected {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.build(); err == nil {
				t.Fatal("accepted, want refused")
			}
		})
	}
}

func TestAttentionItemConclusionAgreesWithItem(t *testing.T) {
	if err := closedItem(t, domain.StatusResolved, true).Validate(); err != nil {
		t.Fatalf("legacy closed item without a conclusion = %v, want accepted", err)
	}
	decision, err := domain.NewDecisionConclusion(conclusionAt, dismissDecision())
	if err != nil {
		t.Fatal(err)
	}
	expiry, err := domain.NewDaemonConclusion(domain.ConcludedByExpiry, conclusionAt, "Expired.", nil)
	if err != nil {
		t.Fatal(err)
	}
	open := mustItem(t, validItemInput(domain.AttentionSpecApproval))
	open.Conclusion = &expiry
	if err := open.Validate(); !errors.Is(err, domain.ErrConclusionOnOpenItem) {
		t.Fatalf("open item with a conclusion = %v, want ErrConclusionOnOpenItem", err)
	}
	undecided := closedItem(t, domain.StatusDismissed, false)
	undecided.Conclusion = &decision
	if err := undecided.Validate(); !errors.Is(err, domain.ErrInvalidConclusion) {
		t.Fatalf("decision conclusion without decided_at = %v, want ErrInvalidConclusion", err)
	}
	moved := closedItem(t, domain.StatusDismissed, true)
	later := decision
	later.ConcludedAt = conclusionAt.Add(time.Second)
	moved.Conclusion = &later
	if err := moved.Validate(); !errors.Is(err, domain.ErrInvalidConclusion) {
		t.Fatalf("decision conclusion off decided_at = %v, want ErrInvalidConclusion", err)
	}
	decidedExpiry := closedItem(t, domain.StatusExpired, true)
	decidedExpiry.Conclusion = &expiry
	if err := decidedExpiry.Validate(); !errors.Is(err, domain.ErrInvalidConclusion) {
		t.Fatalf("daemon conclusion with decided_at = %v, want ErrInvalidConclusion", err)
	}
	self := domain.ItemID("item-1")
	selfSuccession, err := domain.NewDaemonConclusion(domain.ConcludedBySupersession, conclusionAt, "Replaced.", &self)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := closedItem(t, domain.StatusSuperseded, false).WithConclusion(selfSuccession); !errors.Is(err, domain.ErrInvalidConclusion) {
		t.Fatalf("self successor = %v, want ErrInvalidConclusion", err)
	}
	concludedOnce, err := closedItem(t, domain.StatusExpired, false).WithConclusion(expiry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := concludedOnce.WithConclusion(expiry); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("second conclusion = %v, want ErrImmutableTransition", err)
	}
}

func TestValidateAttentionItemConclusionTransition(t *testing.T) {
	open := mustItem(t, validItemInput(domain.AttentionSpecApproval))
	expiry, err := domain.NewDaemonConclusion(domain.ConcludedByExpiry, conclusionAt, "Expired.", nil)
	if err != nil {
		t.Fatal(err)
	}
	bare := closedItem(t, domain.StatusExpired, false)
	expired, err := bare.WithConclusion(expiry)
	if err != nil {
		t.Fatal(err)
	}
	if err := domain.ValidateAttentionItemTransition(open, bare); !errors.Is(err, domain.ErrConclusionMissing) {
		t.Fatalf("close without a conclusion = %v, want ErrConclusionMissing", err)
	}
	if err := domain.ValidateAttentionItemTransition(open, expired); err != nil {
		t.Fatalf("close with its conclusion = %v, want accepted", err)
	}
	next := expired
	next.ItemVersion = 3
	if err := domain.ValidateAttentionItemTransition(expired, next); err != nil {
		t.Fatalf("advance keeping the conclusion = %v, want accepted", err)
	}
	reworded := next
	changed := expiry
	changed.Reason = "Expired for another reason."
	reworded.Conclusion = &changed
	if err := domain.ValidateAttentionItemTransition(expired, reworded); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("changed conclusion = %v, want ErrImmutableTransition", err)
	}
	erased := next
	erased.Conclusion = nil
	if err := domain.ValidateAttentionItemTransition(expired, erased); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("erased conclusion = %v, want ErrImmutableTransition", err)
	}
	backfilled := next
	if err := domain.ValidateAttentionItemTransition(bare, backfilled); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("backfilled conclusion = %v, want ErrImmutableTransition", err)
	}
}

func TestAttentionItemConclusionDecodesLegacyBody(t *testing.T) {
	body, err := json.Marshal(closedItem(t, domain.StatusResolved, true))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "conclusion")
	legacy, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var decoded domain.AttentionItem
	if err := json.Unmarshal(legacy, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Conclusion != nil {
		t.Fatalf("legacy conclusion = %+v, want nil", decoded.Conclusion)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("legacy body = %v, want valid", err)
	}
}

func TestConcludeByCommandStampsOneInstantAndKeepsTheVersion(t *testing.T) {
	open := mustItem(t, validItemInput(domain.AttentionSpecApproval))
	closed, err := open.ConcludeByCommand(domain.StatusDismissed, conclusionAt, dismissDecision())
	if err != nil {
		t.Fatal(err)
	}
	if closed.Status != domain.StatusDismissed || closed.DecidedAt == nil || !closed.DecidedAt.Equal(conclusionAt) ||
		closed.Conclusion == nil || closed.Conclusion.Cause != domain.ConcludedByDecision ||
		!closed.Conclusion.ConcludedAt.Equal(conclusionAt) || closed.ItemVersion != open.ItemVersion {
		t.Fatalf("closed item = status %q decided %v conclusion %+v version %d", closed.Status, closed.DecidedAt,
			closed.Conclusion, closed.ItemVersion)
	}
	if _, err := closedItem(t, domain.StatusExpired, false).ConcludeByCommand(domain.StatusDismissed, conclusionAt,
		dismissDecision()); !errors.Is(err,
		domain.ErrImmutableTransition) {
		t.Fatalf("closing a closed item = %v, want ErrImmutableTransition", err)
	}
}

func TestConcludeByDaemonClosesToTheCausesStatus(t *testing.T) {
	open := mustItem(t, validItemInput(domain.AttentionSpecApproval))
	for cause, status := range map[domain.ConclusionCause]domain.ItemStatus{
		domain.ConcludedByExpiry:       domain.StatusExpired,
		domain.ConcludedBySupersession: domain.StatusSuperseded,
		domain.ConcludedByDaemon:       domain.StatusResolved,
	} {
		closed, err := open.ConcludeByDaemon(cause, conclusionAt, "Closed by the daemon.", nil)
		if err != nil {
			t.Fatalf("%s: %v", cause, err)
		}
		if closed.Status != status || closed.Conclusion == nil || closed.Conclusion.Cause != cause ||
			closed.Conclusion.Reason != "Closed by the daemon." || closed.DecidedAt != nil ||
			closed.ItemVersion != open.ItemVersion {
			t.Fatalf("%s: status %q conclusion %+v decided %v version %d", cause, closed.Status, closed.Conclusion,
				closed.DecidedAt, closed.ItemVersion)
		}
	}
	successor := domain.ItemID("item-2")
	replaced, err := open.ConcludeByDaemon(domain.ConcludedBySupersession, conclusionAt, "Replaced.", &successor)
	if err != nil || replaced.Conclusion.SuccessorItemID == nil || *replaced.Conclusion.SuccessorItemID != successor {
		t.Fatalf("replaced = %+v, %v; want successor %q", replaced.Conclusion, err, successor)
	}
	if _, err := open.ConcludeByDaemon(domain.ConcludedByDecision, conclusionAt, "Closed.", nil); !errors.Is(err,
		domain.ErrInvalidConclusion) {
		t.Fatalf("decision cause = %v, want ErrInvalidConclusion", err)
	}
	if _, err := closedItem(t, domain.StatusSuperseded, false).ConcludeByDaemon(domain.ConcludedByExpiry, conclusionAt,
		"Expired.", nil); !errors.Is(err,
		domain.ErrImmutableTransition) {
		t.Fatalf("closing a closed item = %v, want ErrImmutableTransition", err)
	}
}
