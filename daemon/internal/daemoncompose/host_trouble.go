package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// hostTroubleItemPrefix starts the ID of every notice of a host's trouble.
// The condition, the host's id, and the filing revision follow it.
const hostTroubleItemPrefix = "execution-host-trouble-"

// hostTroubleConditions are the conditions that raise a notice. A build
// other than the daemon's gets its own with #3112.
var hostTroubleConditions = []domain.ExecutionHostCondition{
	domain.ExecutionHostUnreachable,
	domain.ExecutionHostNoDesktopSession,
	domain.ExecutionHostProofNotCurrent,
}

// hostTrouble keeps one open advisory system_health notice per execution
// host and condition in hostTroubleConditions (plan §5.7, Host states),
// resolved once the host leaves the condition or is removed. The notices
// are advisory because a blocking one stops all unattended admission, and
// one host's trouble never stops admission on another.
//
// It converges on the store's host records rather than on what set them, so
// a notice a restart or a failed write left wrong is put right by the next
// pass. Each pass reads first and opens a Write only to change something,
// because every Write moves the server revision.
type hostTrouble struct {
	store  hostConditionStore
	now    func() time.Time
	logger *slog.Logger
	wake   chan struct{}
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newHostTrouble(st hostConditionStore, logger *slog.Logger) *hostTrouble {
	return &hostTrouble{
		store: st, now: func() time.Time { return time.Now().UTC() }, logger: logger,
		wake: make(chan struct{}, 1),
	}
}

// changed asks for a pass soon, after a host's conditions changed.
func (h *hostTrouble) changed() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// start runs a pass now, after each change, and every hostObserveInterval,
// so the unreachable notice follows launches that join or leave the host.
func (h *hostTrouble) start(ctx context.Context) {
	ctx, h.cancel = context.WithCancel(ctx)
	h.wg.Go(func() {
		timer := time.NewTimer(hostObserveInterval)
		defer timer.Stop()
		for {
			if err := h.converge(ctx); err != nil && ctx.Err() == nil {
				h.logger.Error("show execution hosts' trouble", "error", err)
			}
			timer.Reset(hostObserveInterval)
			select {
			case <-ctx.Done():
				return
			case <-h.wake:
			case <-timer.C:
			}
		}
	})
}

// stop ends the passes and waits for the one under way.
func (h *hostTrouble) stop() {
	if h == nil || h.cancel == nil {
		return
	}
	h.cancel()
	h.wg.Wait()
}

// converge brings the open notices in line with the hosts' conditions.
func (h *hostTrouble) converge(ctx context.Context) error {
	var plan hostTroublePlan
	if err := h.store.Read(ctx, func(tx *store.ReadTx) (err error) {
		plan, err = planHostTrouble(ctx, tx)
		return err
	}); err != nil || plan.empty() {
		return err
	}
	return h.store.Write(ctx, func(tx *store.WriteTx) error {
		// Read again: the records may have changed since.
		plan, err := planHostTrouble(ctx, &tx.ReadTx)
		if err != nil {
			return err
		}
		return plan.apply(ctx, tx, h.now())
	})
}

// hostTroubleNotice is what one notice should show. Its key is the notice's
// id without the filing revision.
type hostTroubleNotice struct {
	key       string
	condition domain.ExecutionHostCondition
	reason    string
	// loss is what declaring the host lost would cover, and nil when the
	// notice doesn't offer that.
	loss *domain.HostLossBinding
}

// shows reports whether item already shows the notice. Its actions follow
// from the binding, so they need no comparison of their own.
func (n hostTroubleNotice) shows(item domain.AttentionItem) bool {
	return item.Reason == n.reason && item.HostLossBinding.Equal(n.loss)
}

// show puts the notice's content on item.
func (n hostTroubleNotice) show(item domain.AttentionItem) domain.AttentionItem {
	item.Reason, item.RequestedDecision, item.HostLossBinding = n.reason, n.actions(), n.loss
	return item
}

func (n hostTroubleNotice) actions() []domain.Action {
	if n.loss == nil {
		return []domain.Action{domain.ActionAcknowledge}
	}
	return []domain.Action{domain.ActionAcknowledge, domain.ActionDeclareHostLost}
}

// hostTroublePlan is what a pass changes.
type hostTroublePlan struct {
	raise   []hostTroubleNotice
	rewrite []domain.AttentionItem
	resolve []domain.AttentionItem
}

func (p hostTroublePlan) empty() bool {
	return len(p.raise) == 0 && len(p.rewrite) == 0 && len(p.resolve) == 0
}

func planHostTrouble(ctx context.Context, tx *store.ReadTx) (hostTroublePlan, error) {
	hosts, err := tx.ListExecutionHosts(ctx)
	if err != nil {
		return hostTroublePlan{}, err
	}
	open := map[string][]domain.AttentionItem{}
	items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return hostTroublePlan{}, err
	}
	for _, item := range items {
		if key, ok := hostTroubleItemKey(item.ID); ok {
			open[key] = append(open[key], item)
		}
	}
	var plan hostTroublePlan
	for _, host := range hosts {
		for _, condition := range hostTroubleConditions {
			if !hostIn(host, condition) {
				continue
			}
			notice, err := hostTroubleNoticeFor(ctx, tx, host, condition)
			if err != nil {
				return hostTroublePlan{}, err
			}
			shown := open[notice.key]
			if len(shown) == 0 {
				plan.raise = append(plan.raise, notice)
				continue
			}
			if !notice.shows(shown[0]) {
				plan.rewrite = append(plan.rewrite, notice.show(shown[0]))
			}
			open[notice.key] = shown[1:]
		}
	}
	for _, left := range items {
		key, ok := hostTroubleItemKey(left.ID)
		if !ok {
			continue
		}
		plan.resolve = append(plan.resolve, open[key]...)
		delete(open, key)
	}
	return plan, nil
}

// hostTroubleItemKey is the part of a trouble notice's id that names its
// condition and host, and whether the id is such a notice's.
func hostTroubleItemKey(id domain.ItemID) (string, bool) {
	if !strings.HasPrefix(string(id), hostTroubleItemPrefix) {
		return "", false
	}
	cut := strings.LastIndexByte(string(id), '-')
	revision := string(id)[cut+1:]
	if revision == "" || strings.Trim(revision, "0123456789") != "" {
		return "", false
	}
	return string(id)[:cut], true
}

func hostIn(host domain.ExecutionHost, condition domain.ExecutionHostCondition) bool {
	for _, observed := range host.Conditions {
		if observed.Condition == condition {
			return true
		}
	}
	return false
}

func (p hostTroublePlan) apply(ctx context.Context, tx *store.WriteTx, now time.Time) error {
	for _, notice := range p.raise {
		item, err := hostTroubleItem(ctx, tx, notice, now)
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
	}
	for _, item := range p.rewrite {
		item.ItemVersion++
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
	}
	return ResolveInvocationStallNotices(ctx, tx, p.resolve, now,
		"Resolved when the host left this state.")
}

func hostTroubleItem(
	ctx context.Context, tx *store.WriteTx, notice hostTroubleNotice, createdAt time.Time,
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
	input := domain.AttentionItemInput{
		ID:        domain.ItemID(fmt.Sprintf("%s-%d", notice.key, state.Revision+1)),
		ProjectID: "project-system", Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityHigh, Reason: notice.reason,
		RequestedDecision: notice.actions(), HostLossBinding: notice.loss,
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: "execution_host_" + string(notice.condition), Impairs: domain.ImpairedCapabilityNone,
		},
		DisplayNames: names, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
	}
	return domain.NewAttentionItem(input, nil)
}

func hostTroubleNoticeFor(
	ctx context.Context, tx *store.ReadTx, host domain.ExecutionHost, condition domain.ExecutionHostCondition,
) (hostTroubleNotice, error) {
	var launches []domain.ExecutionAdmission
	if condition == domain.ExecutionHostUnreachable {
		var err error
		if launches, err = tx.ExecutionHostLaunches(ctx, host.ID); err != nil {
			return hostTroubleNotice{}, err
		}
	}
	notice := hostTroubleNotice{
		key:       fmt.Sprintf("%s%s-%s", hostTroubleItemPrefix, condition, host.ID),
		condition: condition,
		reason:    hostTroubleReason(host, condition, launches),
	}
	if !hostIn(host, domain.ExecutionHostLost) {
		notice.loss = domain.NewHostLossBinding(host.ID, launches)
	}
	return notice, nil
}

// hostTroubleReason is a notice's text: what the state closes, what the host
// holds, and what a person can do there.
func hostTroubleReason(
	host domain.ExecutionHost, condition domain.ExecutionHostCondition, launches []domain.ExecutionAdmission,
) string {
	closes := "launches"
	var what, next string
	switch condition {
	case domain.ExecutionHostUnreachable:
		what = "the daemon can't reach its launcher"
		next = "Check that the host is awake and on the network, and that its launcher is running the daemon's build."
	case domain.ExecutionHostNoDesktopSession:
		what = "no user is logged in to its desktop"
		next = "Log the host's run account in at its desktop."
	case domain.ExecutionHostProofNotCurrent:
		// The recorded condition is the cordoned class's alone.
		closes = "cordoned launches"
		what = "its proof of the cordoned class failed or lapsed"
		next = "The daemon's log and `freesided doctor` name the check that failed. The scheduled doctor pass proves the " +
			"host again. Simulator and desktop-control launches go by their own proofs."
	case domain.ExecutionHostOtherBuild, domain.ExecutionHostLost, domain.ExecutionHostCordonedCountFull,
		domain.ExecutionHostMemoryPressure, domain.ExecutionHostNoDesktopControl, domain.ExecutionHostNoSimulator:
	}
	var held string
	switch {
	case hostIn(host, domain.ExecutionHostLost):
		held = "It was declared lost, so its attempts end without asking it, and it stays closed until " +
			"a report it sends on its return names nothing left over. "
	case len(launches) > 0:
		ids := make([]string, len(launches))
		for i, launch := range launches {
			ids[i] = string(launch.InvocationID)
		}
		held = fmt.Sprintf("It holds %d launches that keep their identity and their place there "+
			"until it returns or you declare it lost: %s. ", len(launches), strings.Join(ids, ", "))
		if len(launches) == 1 {
			held = fmt.Sprintf("It holds launch %s, which keeps its identity and its place there "+
				"until it returns or you declare it lost. ", ids[0])
		}
	}
	return fmt.Sprintf("Execution host %s (%s) takes no new %s: %s. %s%s "+
		"Other hosts still take launches. This notice resolves itself when the host leaves this state.",
		host.Name, host.ID, closes, what, held, next)
}
