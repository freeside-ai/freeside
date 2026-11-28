package daemoncompose

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// SimulatorDevicesHeldItemPrefix starts the ID of every notice that a
// Simulator run's end waits on its host's devices.
const SimulatorDevicesHeldItemPrefix = "simulator-devices-held-"

// isSimulatorHoldNotice reports whether itemID is a hold notice filed for
// exactly this run; the rest of the ID is the filing revision alone, as for
// IsStageRecoveryNotice.
func isSimulatorHoldNotice(itemID, runID string) bool {
	revision, ok := strings.CutPrefix(itemID, SimulatorDevicesHeldItemPrefix+runID+"-")
	return ok && revision != "" && strings.Trim(revision, "0123456789") == ""
}

// simulatorHoldNotice returns what shows a Simulator run's hold on host: one
// open advisory simulator_devices_held health notice for as long as hold
// isn't nil, rewritten in place when what holds the run changes and resolved
// once nothing does. It opens a Write only to change something, because every
// Write moves the server revision.
//
// As for StageRecoveryNotice, the subject is the system, so an advisory
// notice that resolves itself never ends a supervised run. The reason names
// the host, the run, and device identifiers: never a device's name, which
// the run chose.
func simulatorHoldNotice(
	st *store.Store, host domain.ExecutionHostID, now func() time.Time,
) func(context.Context, string, *cordon.DeviceHold) error {
	return func(ctx context.Context, runID string, hold *cordon.DeviceHold) error {
		mine := func(itemID string) bool { return isSimulatorHoldNotice(itemID, runID) }
		if hold == nil {
			var open []domain.AttentionItem
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
				for _, item := range items {
					if mine(string(item.ID)) {
						open = append(open, item)
					}
				}
				return err
			}); err != nil || len(open) == 0 {
				return err
			}
		}
		return st.Write(ctx, func(tx *store.WriteTx) error {
			open, err := OpenInvocationStallNotices(ctx, tx, mine)
			if err != nil {
				return err
			}
			if hold == nil {
				return ResolveInvocationStallNotices(ctx, tx, open, now(),
					"Resolved when nothing on the host held the run's end any longer.")
			}
			reason := simulatorHoldReason(host, runID, *hold)
			if len(open) > 0 {
				item := open[0]
				if item.Reason == reason {
					return nil
				}
				item.Reason = reason
				item.ItemVersion++
				return tx.PutAttentionItem(ctx, item)
			}
			item, err := simulatorHoldItem(ctx, tx, runID, reason, now())
			if err != nil {
				return err
			}
			return tx.PutAttentionItem(ctx, item)
		})
	}
}

// simulatorHoldReason is the notice's text: what holds the run and what an
// operator can do about it.
func simulatorHoldReason(host domain.ExecutionHostID, runID string, hold cordon.DeviceHold) string {
	devices := strings.Join(hold.Devices, ", ")
	if devices == "" {
		devices = "none named"
	}
	var why, next string
	switch hold.Reason {
	case cordon.HoldRunningDevice:
		why = "a Simulator device that wasn't running when it started, and that it didn't mark as its own, is running"
		next = "Shut the device down there when you have finished with it. Freeside won't, because it may be yours."
	case cordon.HoldDeleteFailed:
		why = "one of its own Simulator devices couldn't be shut down and deleted"
		next = "Freeside keeps trying. If it doesn't succeed, delete the device there or restart the host."
	case cordon.HoldUnreadable:
		why = "the host's Simulator devices, or the run's records of them, couldn't be read or written"
		next = "Freeside keeps trying. If it doesn't succeed, check that `xcrun simctl list devices` works there."
	}
	return fmt.Sprintf("Simulator run %s on host %s has stopped, but its work isn't taken back yet: %s (devices: %s). %s "+
		"Other Simulator runs on the host wait too. This notice resolves itself when the run ends.",
		runID, host, why, devices, next)
}

func simulatorHoldItem(
	ctx context.Context, tx *store.WriteTx, runID, reason string, createdAt time.Time,
) (domain.AttentionItem, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	posture := domain.HealthPostureAdvisory
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        domain.ItemID(fmt.Sprintf("%s%s-%d", SimulatorDevicesHeldItemPrefix, runID, state.Revision+1)),
		ProjectID: "project-system", Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityHigh, Reason: reason,
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: "simulator_devices_held", Impairs: domain.ImpairedCapabilityNone,
		},
		DisplayNames: names, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
	}, nil)
}

// deviceHoldInterval paces the reads of a waiting run's hold, and
// deviceHoldTimeout bounds the read after a wait that failed.
const (
	deviceHoldInterval = 30 * time.Second
	deviceHoldTimeout  = 10 * time.Second
)

// watchDeviceHold shows what holds runID's end while a Launch or a Recover
// waits for it. The caller calls ended with that wait's error. A wait that
// ended the run resolves the notice. One that failed may have left the run
// held, as a dropped connection does, so the hold is read once more and the
// notice follows it: a hold that can't be read keeps its notice, for the
// next wait on the run or the next start to settle.
func (g *cordonGate) watchDeviceHold(ctx context.Context, runID string) (ended func(error)) {
	// A canceled launch still waits for its hold, so ctx's end doesn't end
	// the watch.
	ctx = context.WithoutCancel(ctx)
	watch, stop := context.WithCancel(ctx)
	var shown *cordon.DeviceHold
	// Until something is shown, an earlier wait's notice may be open.
	settled := false
	show := func(ctx context.Context, hold *cordon.DeviceHold) {
		if settled && reflect.DeepEqual(hold, shown) {
			return
		}
		err := g.deviceHold(ctx, runID, hold)
		if err != nil && ctx.Err() == nil {
			g.logger.Warn("show what holds a Simulator run's end", "run", runID, "error", err)
		}
		shown, settled = hold, err == nil
	}
	read := func(ctx context.Context) {
		// A launcher that can't answer now is asked again; the wait it
		// shares the host with reports the failure.
		if hold, err := g.backend.DeviceHold(ctx, runID); err == nil {
			show(ctx, hold)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			read(watch)
			select {
			case <-watch.Done():
				return
			case <-time.After(deviceHoldInterval):
			}
		}
	}()
	return func(err error) {
		stop()
		<-done
		if err == nil {
			show(ctx, nil)
			return
		}
		last, cancel := context.WithTimeout(ctx, deviceHoldTimeout)
		defer cancel()
		read(last)
	}
}
