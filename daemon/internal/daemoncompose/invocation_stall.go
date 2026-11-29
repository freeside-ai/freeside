package daemoncompose

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const InvocationStalledItemPrefix = "invocation-stalled-"

func invocationStalledPrefix(id domain.InvocationID) string {
	return InvocationStalledItemPrefix + string(id) + "-"
}

// IsInvocationStallNotice reports whether itemID is a stall notice filed for
// exactly this invocation. The remainder after the prefix is the filing
// revision alone, so invocation "inv-a" never matches the notice of "inv-a-b".
func IsInvocationStallNotice(itemID string, id domain.InvocationID) bool {
	revision, ok := strings.CutPrefix(itemID, invocationStalledPrefix(id))
	return ok && revision != "" && strings.Trim(revision, "0123456789") == ""
}

// InvocationStallNotice returns the stage driver's Stall hook: it files one
// advisory invocation_stalled health notice when ward reports a running
// writer stalled, and resolves it when ward reports recovery or the end of
// the writer wait (plan §5.12). The notice holds nothing and never touches
// the writer's hard budget; ward calls this off its wait path.
//
// The subject is the system, not the run: an open run-subject item with a
// requested decision reads as attention_required to run supervision, and a
// self-resolving advisory notice must not end a supervised run. The reason
// names the invocation instead.
func InvocationStallNotice(
	st *store.Store, interval time.Duration, now func() time.Time,
) func(context.Context, domain.InvocationID, bool) error {
	return func(ctx context.Context, id domain.InvocationID, stalled bool) error {
		return st.Write(ctx, func(tx *store.WriteTx) error {
			open, err := OpenInvocationStallNotices(ctx, tx, func(itemID string) bool {
				return IsInvocationStallNotice(itemID, id)
			})
			if err != nil {
				return err
			}
			if !stalled {
				return ResolveInvocationStallNotices(ctx, tx, open, now().UTC(),
					"Resolved when the writer recovered or its wait ended.")
			}
			if len(open) > 0 {
				return nil
			}
			item, err := InvocationStalledItem(ctx, tx, id, interval, now().UTC())
			if err != nil {
				return err
			}
			return tx.PutAttentionItem(ctx, item)
		})
	}
}

func InvocationStalledItem(
	ctx context.Context, tx *store.WriteTx, id domain.InvocationID, interval time.Duration, createdAt time.Time,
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
		Reason: fmt.Sprintf(
			"Invocation %s has had no provider response for %s. The writer is still running, "+
				"possibly a long tool command, and its hard budget is unchanged. "+
				"This notice resolves itself when provider responses resume or the writer stops.",
			id, interval),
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

// StallInterval resolves a zero flag to ward's default, so the notice names
// the interval ward actually applies.
func StallInterval(configured time.Duration) time.Duration {
	if configured == 0 {
		return ward.DefaultStallInterval
	}
	return configured
}

// concludeInvocationStallNotices resolves every open stall notice at
// startup. No writer wait survives a daemon restart, and neither does a
// stage recovery's deferral clock, so any open writer-stall or
// stage-recovery notice is stale. A Simulator hold may have ended while the
// daemon was down; recovery files a fresh notice for one that hasn't. A
// held-work notice raised by `freesided
// raise-item` goes in the same write, so a start costs one revision, not
// two.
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

// RaisedHeldWorkItemPrefix must not parse as the engine's own held-work
// notice ID (work-held-<run>-<unix>): the engine resolves every open notice
// of that form whose run has no matching hold, and a raised item has none.
// The daemon resolves these itself at its next start.
const RaisedHeldWorkItemPrefix = "raised-work-held-"

// isRaisedHeldWorkNotice reports whether an item is a held-work notice this
// command raised. The daemon resolves these with the stall notices at
// startup: the engine resolves a real one when its hold clears and its sweep
// must not own a raised one, so nothing else ever would. The notice offers
// no action that closes it.
func isRaisedHeldWorkNotice(itemID string) bool {
	return strings.HasPrefix(itemID, RaisedHeldWorkItemPrefix)
}
