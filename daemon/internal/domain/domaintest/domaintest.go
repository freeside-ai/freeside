package domaintest

import (
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ConcludedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func MustConclude(item domain.AttentionItem) domain.AttentionItem {
	if item.Conclusion != nil {
		return item
	}
	var (
		conclusion domain.Conclusion
		err        error
	)
	if item.Status == domain.StatusDismissed && item.DecidedAt == nil {
		if item, err = item.WithDecidedAt(ConcludedAt); err != nil {
			panic(fmt.Sprintf("domaintest.MustConclude(%s): %v", item.ID, err))
		}
	}
	if item.DecidedAt != nil {
		action := domain.ActionApprove
		if item.Status == domain.StatusDismissed {
			action = domain.ActionDismiss
		}
		conclusion, err = domain.NewDecisionConclusion(*item.DecidedAt, domain.ConclusionDecision{
			CommandID: "test-command", Action: action, DeviceID: "test-device", DeviceDisplayName: "Test device",
		})
	} else {
		var cause domain.ConclusionCause
		switch item.Status {
		case domain.StatusExpired:
			cause = domain.ConcludedByExpiry
		case domain.StatusSuperseded:
			cause = domain.ConcludedBySupersession
		case domain.StatusResolved:
			cause = domain.ConcludedByDaemon
		case domain.StatusOpen, domain.StatusDismissed:
		}
		conclusion, err = domain.NewDaemonConclusion(cause, ConcludedAt, "Closed by the test.", nil)
	}
	if err == nil {
		item, err = item.WithConclusion(conclusion)
	}
	if err != nil {
		panic(fmt.Sprintf("domaintest.MustConclude(%s, status %q): %v", item.ID, item.Status, err))
	}
	return item
}
