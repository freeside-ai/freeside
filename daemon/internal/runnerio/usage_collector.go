package runnerio

import (
	"context"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type UsageCollector interface {
	CollectUsage(ctx context.Context, request UsageCollectionRequest) (UsageCollection, error)
}

type UsageCollectionRequest struct {
	Enrollment domain.ClientEnrollment
	Generation int
}

type UsageCollection struct {
	Availability domain.AvailabilityAnswer
	Plan         *string
	Windows      []domain.WindowReading
	ModelWindows []domain.ModelWindow
	Detail       string
}

type UsageThrottleError struct {
	RetryAfter time.Duration
	Detail     string
}

func (e *UsageThrottleError) Error() string {
	return fmt.Sprintf("usage collection throttled for %s: %s", e.RetryAfter, e.Detail)
}
