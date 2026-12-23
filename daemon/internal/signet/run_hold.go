package signet

import (
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type RunHold struct {
	RunID           domain.RunID                `json:"run_id"`
	InvocationID    *domain.InvocationID        `json:"invocation_id"`
	Reason          domain.RunHoldReason        `json:"reason"`
	Detail          *domain.AdmissionRefusal    `json:"detail"`
	UsagePool       *domain.UsagePoolID         `json:"usage_pool"`
	QuotaWindow     *domain.QuotaWindowHold     `json:"quota_window"`
	MachineCapacity *domain.MachineCapacityHold `json:"machine_capacity"`
	CordonedLaunch  *domain.CordonedLaunchHold  `json:"cordoned_launch"`
	Prerequisites   *domain.PrerequisiteHold    `json:"prerequisites"`
	FirstObservedAt time.Time                   `json:"first_observed_at"`
	LastObservedAt  time.Time                   `json:"last_observed_at"`
}

func runHold(observation *domain.RunHoldObservation) *RunHold {
	hold := renderHold(observation)
	if hold == nil {
		return nil
	}
	return &RunHold{
		RunID: hold.RunID, InvocationID: hold.InvocationID, Reason: hold.Reason,
		Detail: hold.Detail, UsagePool: hold.UsagePool, QuotaWindow: hold.QuotaWindow,
		MachineCapacity: hold.MachineCapacity, CordonedLaunch: hold.CordonedLaunch,
		Prerequisites:   hold.Prerequisites,
		FirstObservedAt: hold.FirstObservedAt, LastObservedAt: hold.LastObservedAt,
	}
}
