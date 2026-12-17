package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const hostTroubleItemPrefix = "execution-host-trouble-"

var hostTroubleConditions = []domain.ExecutionHostCondition{
	domain.ExecutionHostUnreachable,
	domain.ExecutionHostOtherBuild,
	domain.ExecutionHostNoDesktopSession,
	domain.ExecutionHostProofNotCurrent,
}

type hostTrouble struct {
	store               hostConditionStore
	now                 func() time.Time
	logger              *slog.Logger
	daemonLauncherBuild string
	launcherBuild       func(domain.ExecutionHostID) (string, bool)
	wake                chan struct{}
	cancel              context.CancelFunc
	wg                  sync.WaitGroup
}

func newHostTrouble(st hostConditionStore, logger *slog.Logger) *hostTrouble {
	return &hostTrouble{
		store: st, now: func() time.Time { return time.Now().UTC() }, logger: logger,
		launcherBuild: func(domain.ExecutionHostID) (string, bool) { return "", false },
		wake:          make(chan struct{}, 1),
	}
}

func (h *hostTrouble) changed() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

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

func (h *hostTrouble) stop() {
	if h == nil || h.cancel == nil {
		return
	}
	h.cancel()
	h.wg.Wait()
}

func (h *hostTrouble) converge(ctx context.Context) error {
	var plan hostTroublePlan
	if err := h.store.Read(ctx, func(tx *store.ReadTx) (err error) {
		plan, err = h.plan(ctx, tx)
		return err
	}); err != nil || plan.empty() {
		return err
	}
	return h.store.Write(ctx, func(tx *store.WriteTx) error {
		plan, err := h.plan(ctx, &tx.ReadTx)
		if err != nil {
			return err
		}
		return plan.apply(ctx, tx, h.now())
	})
}

type hostTroubleNotice struct {
	key        string
	condition  domain.ExecutionHostCondition
	reason     string
	loss       *domain.HostLossBinding
	keepReason bool
}

func (n hostTroubleNotice) shows(item domain.AttentionItem) bool {
	return (n.keepReason || item.Reason == n.reason) && item.HostLossBinding.Equal(n.loss)
}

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

type hostTroublePlan struct {
	raise   []hostTroubleNotice
	rewrite []domain.AttentionItem
	resolve []domain.AttentionItem
}

func (p hostTroublePlan) empty() bool {
	return len(p.raise) == 0 && len(p.rewrite) == 0 && len(p.resolve) == 0
}

func (h *hostTrouble) plan(ctx context.Context, tx *store.ReadTx) (hostTroublePlan, error) {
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
	adoption, active, err := tx.ActiveCordonAdoption(ctx)
	if err != nil {
		return hostTroublePlan{}, err
	}
	settling := active && adoption.State.Saved()
	var plan hostTroublePlan
	show := func(notice hostTroubleNotice, mayRaise bool) {
		shown := open[notice.key]
		if len(shown) == 0 {
			if mayRaise {
				plan.raise = append(plan.raise, notice)
			}
			return
		}
		if !notice.shows(shown[0]) {
			plan.rewrite = append(plan.rewrite, notice.show(shown[0]))
		}
		open[notice.key] = shown[1:]
	}
	unprovedHere := false
	for _, host := range hosts {
		for _, condition := range hostTroubleConditions {
			if !hostIn(host, condition) {
				continue
			}
			notice, err := h.noticeFor(ctx, tx, host, condition)
			if err != nil {
				return hostTroublePlan{}, err
			}
			here := host.ID == domain.DaemonHostID && condition == domain.ExecutionHostProofNotCurrent
			unprovedHere = unprovedHere || here
			show(notice, !here || !settling)
		}
	}
	update, unserved, err := unservedCordonUpdate(ctx, tx)
	if err != nil {
		return hostTroublePlan{}, err
	}
	if unserved && !update.writers && !unprovedHere {
		show(update.reviewNotice(), !settling)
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

func (h *hostTrouble) noticeFor(
	ctx context.Context, tx *store.ReadTx, host domain.ExecutionHost, condition domain.ExecutionHostCondition,
) (hostTroubleNotice, error) {
	var launches []domain.ExecutionAdmission
	if condition == domain.ExecutionHostUnreachable || condition == domain.ExecutionHostOtherBuild {
		var err error
		if launches, err = tx.ExecutionHostLaunches(ctx, host.ID); err != nil {
			return hostTroubleNotice{}, err
		}
	}
	launcherBuild, heard := h.launcherBuild(host.ID)
	notice := hostTroubleNotice{
		key:        fmt.Sprintf("%s%s-%s", hostTroubleItemPrefix, condition, host.ID),
		condition:  condition,
		reason:     h.reason(host, condition, launches, launcherBuild),
		keepReason: condition == domain.ExecutionHostOtherBuild && !heard,
	}
	if host.ID == domain.DaemonHostID && condition == domain.ExecutionHostProofNotCurrent {
		unserved, found, err := unservedCordonUpdate(ctx, tx)
		if err != nil {
			return hostTroubleNotice{}, err
		}
		if found {
			notice.reason += unserved.sentence()
		}
	}
	if !hostIn(host, domain.ExecutionHostLost) {
		notice.loss = domain.NewHostLossBinding(host.ID, launches)
	}
	return notice, nil
}

type unservedCLIUpdate struct {
	adoption domain.CordonAdoption
	writers  bool
	reviews  []domain.AgentVendor
}

func (u unservedCLIUpdate) sentence() string {
	return fmt.Sprintf(" The daemon updated the %s CLI from %s to %s and couldn't go back to a proved build on its "+
		"own. `freesided execution status` says why.",
		u.adoption.Vendor, u.adoption.PriorVersion, u.adoption.ProposedVersion)
}

func (u unservedCLIUpdate) reviewNotice() hostTroubleNotice {
	var approval string
	if slices.Contains(u.reviews, domain.AgentVendorAntigravity) {
		approval = " The Antigravity launch proves only under a sign-in that approves `proof_launch`."
	}
	return hostTroubleNotice{
		key:       hostTroubleItemPrefix + "unproved-reviews-" + string(domain.DaemonHostID),
		condition: domain.ExecutionHostProofNotCurrent,
		reason: fmt.Sprintf("The daemon holds reviews that run the %v CLI, because their launch isn't proved on the "+
			"running builds.%s Fix what it names, then restart the daemon with `freesided execution pause` and "+
			"`freesided execution resume` to prove it again. This closes once the launch proves.%s", u.reviews, u.sentence(), approval),
	}
}

func unservedCordonUpdate(ctx context.Context, tx *store.ReadTx) (update unservedCLIUpdate, found bool, err error) {
	policy, saved, err := tx.CordonAdoptionPolicy(ctx)
	if err != nil || !saved {
		return update, false, err
	}
	adoptions, err := tx.CordonAdoptions(ctx)
	if err != nil {
		return update, false, err
	}
	for _, adoption := range adoptions {
		pin := policy.Settings.Pin(adoption.Vendor)
		if adoption.State == domain.CordonAdoptionUnserved && (pin == adoption.Proposed() || pin == adoption.Prior) &&
			(!found || adoption.UpdatedAt.After(update.adoption.UpdatedAt)) {
			update.adoption, found = adoption, true
		}
	}
	if !found {
		return update, false, nil
	}
	for _, launch := range cordonedLaunchProofs {
		adapter, err := launch.proof.adapter()
		if err != nil {
			return update, false, err
		}
		record, recorded, err := tx.LatestAdapterConformance(ctx, adapter.Digest, launch.proof.Class, launch.proof.Launch)
		switch {
		case err != nil:
			return update, false, err
		case !recorded || record.Outcome == domain.ConformancePassed || record.ProvedAt.Before(update.adoption.CreatedAt):
		case launch.launch() == domain.StageNameReview:
			update.reviews = append(update.reviews, launch.vendor)
		default:
			update.writers = true
		}
	}
	return update, update.writers || len(update.reviews) > 0, nil
}

func (h *hostTrouble) reason(
	host domain.ExecutionHost, condition domain.ExecutionHostCondition, launches []domain.ExecutionAdmission,
	launcherBuild string,
) string {
	closes, until := "launches", "it returns"
	var what, next string
	switch condition {
	case domain.ExecutionHostUnreachable:
		what = "the daemon can't reach its launcher"
		next = "Check that the host is awake and on the network, and that its launcher is running."
	case domain.ExecutionHostOtherBuild:
		until = "the launcher builds match"
		what = fmt.Sprintf("its launcher's build is %q and the daemon's launcher build is %q", launcherBuild, h.daemonLauncherBuild)
		if launcherBuild == "" {
			what = fmt.Sprintf("its launcher's build differs from the daemon's launcher build, %q, and hasn't said which", h.daemonLauncherBuild)
		}
		next = "The fleet updates the host to the daemon's launcher build once no launch is alive there."
	case domain.ExecutionHostNoDesktopSession:
		what = "no user is logged in to its desktop"
		next = "Log the host's run account in at its desktop."
	case domain.ExecutionHostProofNotCurrent:
		closes = "cordoned launches"
		what = "its proof of the cordoned class failed or lapsed"
		next = "The daemon's log and `freesided doctor` name the check that failed. "
		if host.ID == domain.DaemonHostID {
			next += "For a CLI pin failure after a vendor update, `freesided settings refresh-cordon` pins the installed build and proves it again. "
		}
		next += "The scheduled doctor pass proves the host again. Simulator and desktop-control launches go by their own proofs."
	case domain.ExecutionHostLost, domain.ExecutionHostCordonedCountFull,
		domain.ExecutionHostMemoryPressure, domain.ExecutionHostNoDesktopControl, domain.ExecutionHostNoSimulator,
		domain.ExecutionHostNoAntigravitySignIn:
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
			"until %s or you declare it lost: %s. ", len(launches), until, strings.Join(ids, ", "))
		if len(launches) == 1 {
			held = fmt.Sprintf("It holds launch %s, which keeps its identity and its place there "+
				"until %s or you declare it lost. ", ids[0], until)
		}
	}
	return fmt.Sprintf("Execution host %s (%s) takes no new %s: %s. %s%s "+
		"Other hosts still take launches. This notice resolves itself when the host leaves this state.",
		host.Name, host.ID, closes, what, held, next)
}
