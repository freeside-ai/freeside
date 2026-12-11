package daemoncompose

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const InvocationStalledItemPrefix = "invocation-stalled-"

func invocationStalledPrefix(id domain.InvocationID) string {
	return InvocationStalledItemPrefix + string(id) + "-"
}

func IsInvocationStallNotice(itemID string, id domain.InvocationID) bool {
	revision, ok := strings.CutPrefix(itemID, invocationStalledPrefix(id))
	return ok && revision != "" && strings.Trim(revision, "0123456789") == ""
}

func InvocationStallNotice(
	st *store.Store, interval time.Duration, now func() time.Time,
) func(context.Context, domain.InvocationID, runnerio.StallReport) error {
	return func(ctx context.Context, id domain.InvocationID, report runnerio.StallReport) error {
		return st.Write(ctx, func(tx *store.WriteTx) error {
			open, err := OpenInvocationStallNotices(ctx, tx, func(itemID string) bool {
				return IsInvocationStallNotice(itemID, id)
			})
			if err != nil {
				return err
			}
			if !report.Stalled {
				return ResolveInvocationStallNotices(ctx, tx, open, now().UTC(),
					"Resolved when the writer recovered or its wait ended.")
			}
			reason := invocationStallReason(id, interval, report)
			if len(open) == 1 && open[0].Reason == reason {
				return nil
			}
			if err := ResolveInvocationStallNotices(ctx, tx, open, now().UTC(),
				"Replaced by a notice for the writer's current condition."); err != nil {
				return err
			}
			item, err := invocationStalledItem(ctx, tx, id, reason, now().UTC())
			if err != nil {
				return err
			}
			return tx.PutAttentionItem(ctx, item)
		})
	}
}

const writerBusyCPUShare = 0.05

const (
	writerSilenceResolves = "This notice resolves itself when provider responses resume or the writer stops."
	writerQuietAction     = "Check the run's live transcript, and if its last tool command is stuck, use Stop Task " +
		"on its task. Otherwise the writer still ends at its unchanged hard budget."
)

func invocationStallReason(id domain.InvocationID, interval time.Duration, report runnerio.StallReport) string {
	pressure := report.MemoryPressure
	if pressure == nil {
		return invocationSilenceReason(id, interval, report.Silence)
	}
	return fmt.Sprintf(
		"Invocation %s is at its %d MiB memory limit and has been rereading about %.1f GiB a minute "+
			"from disk for %d minutes. The writer is still running, and its hard budget is unchanged. "+
			"If this lasts %d minutes, the ward ends the writer as a memory-limit failure. "+
			"This notice resolves itself when the pressure clears or the writer stops.",
		id, pressure.Size.MemoryMiB, float64(pressure.ReadBytesPerMinute)/(1<<30),
		int(pressure.Held/time.Minute), int(ward.MemoryPressureEndWindow/time.Minute))
}

func invocationSilenceReason(id domain.InvocationID, interval time.Duration, silence *runnerio.WriterSilence) string {
	quiet := fmt.Sprintf("Invocation %s has had no provider response for %s.", id, interval)
	if silence == nil {
		return quiet + " A quiet provider is all the daemon observed, because the writer's container CPU use " +
			"wasn't available. " + writerQuietAction + " " + writerSilenceResolves
	}
	used := fmt.Sprintf("%s of CPU time in %s of that silence",
		silence.CPU.Round(10*time.Millisecond), silence.Over.Round(time.Second))
	if float64(silence.CPU) >= writerBusyCPUShare*float64(silence.Over) {
		return quiet + " The writer used " + used + ", so a tool command is most likely running. " +
			"Nothing needs doing: the writer still ends at its unchanged hard budget, " +
			"and Stop Task on its task ends it sooner. " + writerSilenceResolves
	}
	return quiet + " The writer used almost no CPU (" + used + "), so it may be waiting on something " +
		"that won't finish. " + writerQuietAction + " " + writerSilenceResolves
}

func InvocationStalledItem(
	ctx context.Context, tx *store.WriteTx, id domain.InvocationID, interval time.Duration, createdAt time.Time,
) (domain.AttentionItem, error) {
	reason := invocationStallReason(id, interval, runnerio.StallReport{Stalled: true})
	return invocationStalledItem(ctx, tx, id, reason, createdAt)
}

func invocationStalledItem(
	ctx context.Context, tx *store.WriteTx, id domain.InvocationID, reason string, createdAt time.Time,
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
		ID:        domain.ItemID(fmt.Sprintf("%s%d", invocationStalledPrefix(id), state.Revision+1)),
		ProjectID: "project-system", Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason:            reason,
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: "invocation_stalled", Impairs: domain.ImpairedCapabilityNone,
		},
		DisplayNames: names, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
	}, nil)
}

func OpenInvocationStallNotices(
	ctx context.Context, tx *store.WriteTx, match func(itemID string) bool,
) ([]domain.AttentionItem, error) {
	items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return nil, err
	}
	matching := items[:0]
	for _, item := range items {
		if match(string(item.ID)) {
			matching = append(matching, item)
		}
	}
	return matching, nil
}

func ResolveInvocationStallNotices(
	ctx context.Context, tx *store.WriteTx, items []domain.AttentionItem, now time.Time, reason string,
) error {
	for _, item := range items {
		item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, now, reason, nil)
		if err != nil {
			return err
		}
		item.ItemVersion++
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
	}
	return nil
}

func StallInterval(configured time.Duration) time.Duration {
	if configured == 0 {
		return ward.DefaultStallInterval
	}
	return configured
}

func concludeInvocationStallNotices(ctx context.Context, st *store.Store) error {
	return st.Write(ctx, func(tx *store.WriteTx) error {
		open, err := OpenInvocationStallNotices(ctx, tx, func(itemID string) bool {
			return strings.HasPrefix(itemID, InvocationStalledItemPrefix) ||
				strings.HasPrefix(itemID, StageRecoveryStalledItemPrefix) ||
				strings.HasPrefix(itemID, SimulatorDevicesHeldItemPrefix) ||
				isRaisedHeldWorkNotice(itemID)
		})
		if err != nil {
			return err
		}
		return ResolveInvocationStallNotices(ctx, tx, open, time.Now().UTC(),
			"Resolved when the daemon restarted: no writer wait or recovery deferral survives a restart.")
	})
}

const RaisedHeldWorkItemPrefix = "raised-work-held-"

func isRaisedHeldWorkNotice(itemID string) bool {
	return strings.HasPrefix(itemID, RaisedHeldWorkItemPrefix)
}
