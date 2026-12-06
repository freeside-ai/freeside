package daemoncompose

import (
	"context"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/usagecollect"
)

type usageOperator struct {
	coordinator *usagecollect.Coordinator
}

var _ signet.UsageOperator = usageOperator{}

func (o usageOperator) RefreshUsage(
	_ context.Context, _ *store.WriteTx, pool domain.UsagePoolID, _ time.Time,
) (func(), error) {
	return func() { o.coordinator.RequestRefresh(pool) }, nil
}

func (o usageOperator) ReassignCollector(
	ctx context.Context, tx *store.WriteTx, pool domain.UsagePoolID, collector domain.ClientEnrollmentID, now time.Time,
) (func(), error) {
	result, err := usagecollect.ReassignTx(ctx, tx, pool, collector, now)
	if err != nil || !result.Recorded {
		return nil, err
	}
	return func() { o.coordinator.CollectorReassigned(pool) }, nil
}
