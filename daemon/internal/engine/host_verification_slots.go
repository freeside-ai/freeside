package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const hostSlotsQuarantinedPrefix = "host-slots-quarantined-"

func hostSlotsQuarantined(err error) (*macverify.NoFreeSlotError, bool) {
	var refused *macverify.NoFreeSlotError
	if !errors.As(err, &refused) || !refused.AllQuarantined() {
		return nil, false
	}
	return refused, true
}

func hostSlotsQuarantinedReason(refused *macverify.NoFreeSlotError) string {
	return fmt.Sprintf("The macOS executor at %s has no slot to verify this task on: "+
		"all %d of its %d slots are quarantined (%s). It quarantines a slot whose processes "+
		"it could not prove gone after a command, or one that failed its pre-job probe, "+
		"and leases no quarantined slot again until freesided restarts. "+
		"Check those slot accounts for leftover processes, then restart freesided; "+
		"the task keeps retrying until then. Or stop the task.",
		refused.ExecutorRoot, len(refused.Quarantined), refused.Slots,
		strings.Join(refused.Quarantined, ", "))
}

type hostSlotsRoom struct {
	verify.Room
	served bool
}

func (r *hostSlotsRoom) Placement() verify.Placement {
	return verify.Placement{
		IsolationClass:  domain.BackendCredentialFreeHostVerification,
		ExecutionHostID: domain.DaemonHostID,
	}
}

func (r *hostSlotsRoom) Run(ctx context.Context, workdir string, argv []string) (verify.StepResult, error) {
	result, err := r.Room.Run(ctx, workdir, argv)
	if _, quarantined := hostSlotsQuarantined(err); !quarantined {
		r.served = true
	}
	return result, err
}

func (w *productionPublicationWorkflow) retireHostSlotsNotice(
	ctx context.Context, task productionPublicationTask,
	rooms map[verify.ExecutionClass]verify.Room, verifyErr error,
) error {
	host, ok := rooms[verify.ClassMacOSHost].(*hostSlotsRoom)
	if !ok || !host.served {
		return nil
	}
	if _, quarantined := hostSlotsQuarantined(verifyErr); quarantined {
		return nil
	}
	return releaseProductionQuarantine(ctx, w.store, w.attention, hostSlotsQuarantinedPrefix, task.RunID)
}
