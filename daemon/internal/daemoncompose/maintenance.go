package daemoncompose

import (
	"context"

	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type maintenanceCall func(context.Context, domain.MaintenanceRequest, cordonhost.MaintenanceAuthority) (domain.MaintenanceResult, error)

func namedMaintenance(host domain.ExecutionHost, send maintenanceCall) maintenanceCall {
	return func(ctx context.Context, q domain.MaintenanceRequest, a cordonhost.MaintenanceAuthority) (domain.MaintenanceResult, error) {
		if host.Validate() != nil || host.Reach == nil || host.ID != q.Scope.Host || host.RunAccount.DaemonOwner || *host.RunAccount.Name != q.Scope.Name {
			return domain.MaintenanceResult{}, domain.ErrAutomationDenied
		}
		return send(ctx, q, a)
	}
}

func (n *namedHosts) Maintenance(ctx context.Context, local *cordonhost.MaintenanceGate, q domain.MaintenanceRequest, a cordonhost.MaintenanceAuthority) (domain.MaintenanceResult, error) {
	if q.Scope.Host == domain.DaemonHostID {
		return local.Local(ctx, q, a)
	}
	if n != nil {
		if o := n.observers[q.Scope.Host]; o != nil && o.maintenance != nil {
			return o.maintenance(ctx, q, a)
		}
	}
	return domain.MaintenanceResult{}, domain.ErrAutomationUnsupported
}
