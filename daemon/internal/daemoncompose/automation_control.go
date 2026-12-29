package daemoncompose

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type AutomationCommand struct {
	Operation            string
	Scope                domain.AutomationScope
	Holder, Next         domain.Digest
	Revision, Generation int64
}

type AutomationStatus struct {
	Landing                  *store.LandingSelection `json:",omitempty"`
	HostCleanup              []hostCleanupStatus
	RepositoryCleanup        []repositoryCleanupStatus `json:",omitempty"`
	Holder, Next, Snapshot   domain.Digest
	Designation              domain.AutomationHolder
	Revision, Generation     int64
	SnapshotRevision         int64
	Enabled, Paused, Revoked bool
	Uncertain, Unfinished    int
	Admission                string
	InstallationID           int64
	Holds                    []string
	Checks                   []operations.AutomationCheck
}

func (a *AutomationController) automationState(ctx context.Context, tx *store.ReadTx, s domain.AutomationScope) (domain.AutomationControl, AutomationStatus, error) {
	var v AutomationStatus
	p, err := tx.GetProject(ctx, s.Project)
	if err != nil || p.RepositoryID != s.RepositoryID {
		return domain.AutomationControl{}, v, domain.ErrAutomationDenied
	}
	last, err := tx.LastAutomationSnapshot(ctx, s)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return domain.AutomationControl{}, v, err
	}
	v.SnapshotRevision = last.Revision
	c, err := tx.LatestAutomationControl(ctx, s.RepositoryID, s.Role)
	if errors.Is(err, store.ErrNotFound) {
		v.Holder = "none"
		return c, v, nil
	}
	if err != nil {
		return c, v, err
	}
	v.Revision, v.Designation, v.Generation = c.Revision, c.Designation, c.Designation.Generation
	v.Enabled, v.Paused = c.Enabled, c.Paused
	v.Holder, err = domain.AutomationDigest(c.Designation)
	if err != nil {
		return c, v, err
	}
	v.Revoked, err = tx.AutomationRevoked(ctx, v.Holder)
	if err != nil {
		return c, v, err
	}
	pin, err := tx.LastAutomationSnapshot(ctx, c.Designation.Scope)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return c, v, err
	}
	if pin.Holder == c.Designation {
		v.Snapshot, err = domain.AutomationDigest(pin)
		if err != nil {
			return c, v, err
		}
	}
	backlog, err := a.automationBacklog(ctx, tx, s)
	for _, task := range backlog.hosts {
		v.HostCleanup = append(v.HostCleanup, task.status)
	}
	v.RepositoryCleanup = shownCleanups(backlog.repository)
	v.Uncertain, v.Unfinished = len(backlog.unknown), len(backlog.unfinished)
	if err != nil {
		return c, v, err
	}
	pending, err := a.pendingMerges(ctx, tx, backlog.unknown)
	for _, p := range pending {
		v.Holds = append(v.Holds, p.reason())
	}
	return c, v, err
}

func (a *AutomationController) Run(ctx context.Context, q AutomationCommand) (AutomationStatus, error) {
	var v AutomationStatus
	if a == nil || q.Scope.Validate() != nil {
		return v, domain.ErrAutomationUnsupported
	}
	read := func(tx *store.ReadTx) error {
		var err error
		_, v, err = a.automationState(ctx, tx, q.Scope)
		if err != nil || q.Operation != "inspect" || q.Scope.Role != domain.LandApprovedPRs || v.Revision == 0 {
			return err
		}
		selection, err := tx.LandingSelection(ctx, q.Scope.RepositoryID)
		if err != nil {
			return err
		}
		progress, err := tx.AutomationProgress(ctx, v.Designation.Scope)
		if err != nil {
			return err
		}
		var reason string
		switch {
		case !v.Enabled || v.Paused || v.Revoked:
			reason = "Inactive landing role. Revalidate the designation and consent before a new scan"
		case selection.Generation != v.Generation || selection.ControlRevision != v.Revision:
			reason = "Scan the repository under the current landing designation and control"
		case len(progress.Gaps) > 0 || selection.CoverageRevision != progress.Revision:
			reason = "Reconcile incomplete repository history before selecting or resuming"
		}
		if reason != "" {
			selection.Holds = []string{reason}
			selection.Advice = ""
			selection.OmittedHolds = 0
		}
		v.Landing = &selection
		return nil
	}
	if err := a.st.Read(ctx, read); err != nil {
		return v, err
	}
	var live automationAdmission
	var err error
	switch q.Operation {
	case "inspect":
		return v, nil
	case "preflight", "setup", "transfer", "resume":
		challenge := automationChallenge{Scope: q.Scope, Operation: q.Operation, Revision: v.Revision, SnapshotRevision: v.SnapshotRevision}
		if q.Operation == "resume" {
			challenge.Snapshot = v.Snapshot
		}
		live, err = a.admit(ctx, challenge)
		if q.Operation == "preflight" {
			v.Admission = "unavailable"
			h := live.Designation
			if err != nil {
				live.Probe = publish.AutomationProbe{}
				v.Holds = append(v.Holds, "independent admission unavailable")
				if c, readErr := a.consent(q.Scope); readErr == nil {
					h = c.Enrollment.Holder
				} else {
					h.Scope = q.Scope
					v.Holds = append(v.Holds, "operator consent unavailable")
				}
			}
			var base, repo string
			if readErr := a.st.Read(ctx, func(tx *store.ReadTx) error {
				project, readErr := StoredProjectAuthority(ctx, tx, q.Scope.Project)
				if readErr == nil && project.RepositoryID == q.Scope.RepositoryID {
					base, repo = project.BaseRef, project.Repo
				}
				return readErr
			}); readErr != nil || repo == "" {
				v.Holds = append(v.Holds, "project settings unavailable")
			}
			var installation *publish.AutomationProbe
			probeFailed := false
			if a.probe != nil && repo != "" && h.Validate() == nil {
				probe, probeErr := a.probe(ctx, repo, h)
				if probeErr != nil || !probe.Matches(h) || probe.Permissions == nil {
					probeFailed = true
				} else {
					installation = &probe
					v.InstallationID = probe.InstallationID
				}
			}
			if err == nil && len(v.Holds) == 0 && (!probeFailed || live.handover.Standalone()) {
				q.Next, err = domain.AutomationDigest(h)
				if err != nil {
					return v, err
				}
				err = a.st.Read(ctx, func(tx *store.ReadTx) error {
					old, current, err := a.automationState(ctx, tx, q.Scope)
					if err != nil {
						return err
					}
					if current.Revision != live.Challenge.Revision || current.Holder != v.Holder {
						return store.ErrStaleWrite
					}
					q.Operation = "setup"
					if old.Revision > 0 && old.Designation != h {
						q.Operation = "transfer"
					}
					return a.checkInstall(ctx, tx, q, old, current, live)
				})
				if err == nil {
					v.Admission, v.Next = "verified", q.Next
				} else {
					v.Holds = append(v.Holds, "holder, transfer, pin, build or policy unverified")
				}
			}
			if probeFailed {
				v.Holds = append(v.Holds, "App installation probe failed")
			}
			if q.Scope.Role == domain.MergeCleanup {
				v.Holds = append(v.Holds, a.cleanupHolds(q.Scope)...)
			}
			v.Checks = operations.AutomationPreflight(h, base, live.Probe)
			for i, check := range v.Checks {
				if a.probe != nil {
					v.Checks[i].ObserveInstallation(installation)
				}
				action := domain.AutomationAction(check.Operation)
				if slices.Contains(domain.AllAutomationActions, action) && !a.supports(action) {
					v.Checks[i].Denied = append(v.Checks[i].Denied, "transport unavailable")
				}
			}
			return v, nil
		}
		if err != nil {
			return v, err
		}
	case "pause", "drain", "revoke":
	default:
		return v, domain.ErrAutomationUnsupported
	}
	a.mu.Lock()
	err = a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		c, current, err := a.automationState(ctx, &tx.ReadTx, q.Scope)
		if err != nil {
			return err
		}
		if current.Holder != q.Holder || current.Generation != q.Generation || current.Revision != q.Revision ||
			(live.Designation.Generation > 0 && live.Challenge.Revision != current.Revision) {
			return store.ErrStaleWrite
		}
		if q.Operation == "setup" || q.Operation == "transfer" {
			return a.install(ctx, tx, q, c, current, live)
		}
		if c.Designation.Scope != q.Scope || c.Revision == 0 {
			return domain.ErrAutomationDenied
		}
		switch q.Operation {
		case "pause", "drain":
			c.Paused = true
		case "revoke":
			evidence, err := domain.AutomationDigest(q)
			if err != nil {
				return err
			}
			if err = tx.RevokeAutomation(ctx, current.Holder, evidence, a.now().UTC()); err != nil {
				return err
			}
			c.Enabled, c.Paused = false, true
		case "resume":
			if err := a.resume(ctx, &tx.ReadTx, c, live); err != nil {
				return err
			}
			c.Paused = false
		default:
			return domain.ErrAutomationUnsupported
		}
		c.Revision++
		return tx.SetAutomationControl(ctx, c)
	})
	a.mu.Unlock()
	if err != nil {
		return v, err
	}
	if q.Operation == "drain" {
		if err = a.Recover(ctx, q.Scope); err != nil {
			return v, err
		}
	}
	err = a.st.Read(ctx, read)
	return v, err
}

func (a *AutomationController) checkInstall(ctx context.Context, tx *store.ReadTx, q AutomationCommand, old domain.AutomationControl, v AutomationStatus, live automationAdmission) error {
	if _, _, err := a.verify(ctx, tx, live); err != nil {
		return err
	}
	h := live.Designation
	next, err := domain.AutomationDigest(h)
	if err != nil || next != q.Next || v.Uncertain != 0 {
		return domain.ErrAutomationDenied
	}
	update := old.Designation == h
	if q.Operation == "setup" {
		if old.Revision != 0 && !update {
			return domain.ErrAutomationDenied
		}
		if update && (v.Unfinished != 0 || !old.Enabled || old.Transfer == nil || old.Transfer.Exclusion != live.Transfer) {
			return domain.ErrAutomationDenied
		}
	} else {
		if update || old.Revision == 0 || old.Enabled && !old.Paused || h.Generation <= old.Designation.Generation {
			return domain.ErrAutomationDenied
		}
		work, err := a.automationBacklog(ctx, tx, old.Designation.Scope)
		if err != nil {
			return err
		}
		for _, key := range work.unfinished {
			if !slices.Contains(live.handover.Confirmed, key) {
				return domain.ErrAutomationDenied
			}
		}
		for _, episode := range work.started {
			if slices.Contains(live.handover.PendingApprovals, episode) || slices.Contains(live.handover.UnfinishedCleanup, episode) {
				return domain.ErrAutomationDenied
			}
		}
	}
	latest := old
	for _, role := range domain.AllAutomationRoles {
		if role == q.Scope.Role {
			continue
		}
		other, err := tx.LatestAutomationControl(ctx, q.Scope.RepositoryID, role)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if !update && other.Revision > 0 {
			if other.Designation.Generation > latest.Designation.Generation {
				latest = other
			}
			if other.Designation.Generation > live.handover.Previous.Generation || other.Enabled && (!other.Paused || !live.handover.Retains(other.Designation)) {
				return domain.ErrAutomationDenied
			}
			pending, err := a.unknownAutomation(ctx, tx, other.Designation.Scope)
			if err != nil {
				return err
			}
			if len(pending) > 0 {
				return domain.ErrAutomationDenied
			}
		}
	}
	if !update && latest.Revision > 0 {
		if err := a.checkPredecessor(latest, old, live.handover); err != nil {
			return err
		}
	}
	if live.handover.Standalone() {
		return nil
	}
	progress, err := tx.AutomationProgress(ctx, q.Scope)
	if err != nil {
		return err
	}
	if start := live.handover.ReplayFrom; start > 0 && progress.Revision > 0 && progress.Cutoff > start {
		return domain.ErrAutomationDenied
	}
	p := live.Snapshot
	last, err := tx.LastAutomationSnapshot(ctx, q.Scope)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if p.Revision <= 0 || p.Revision-1 != last.Revision {
		return store.ErrStaleWrite
	}
	return a.checkPin(ctx, tx, live, p)
}

func (a *AutomationController) install(ctx context.Context, tx *store.InternalTx, q AutomationCommand, old domain.AutomationControl, v AutomationStatus, live automationAdmission) error {
	if err := a.checkInstall(ctx, &tx.ReadTx, q, old, v, live); err != nil {
		return err
	}
	h := live.Designation
	prior, err := tx.AutomationControl(ctx, q.Scope)
	if err != nil {
		return err
	}
	transfer, err := live.handover.Transfer(a.now())
	if err != nil {
		return err
	}
	c := domain.AutomationControl{
		Designation: h, Consent: live.consent.Enrollment.Holder, Revision: prior.Revision + 1, Transfer: transfer,
		Enabled: !live.handover.Standalone(), Paused: true,
	}
	if old.Designation == h {
		c.Paused = old.Paused
	}
	if err = tx.SetAutomationControl(ctx, c); err != nil {
		return err
	}
	if !c.Enabled {
		return tx.RevokeAutomation(ctx, q.Next, live.Transfer, a.now().UTC())
	}
	if start := live.handover.ReplayFrom; start > 0 && old.Designation != h {
		progress, err := tx.AutomationProgress(ctx, q.Scope)
		if err != nil {
			return err
		}
		if progress.Revision == 0 {
			progress.Revision, progress.Cutoff, progress.Through = 1, start, start
			if err = tx.AdvanceAutomationProgress(ctx, progress); err != nil {
				return err
			}
		}
	}
	for _, g := range live.Grants {
		if err = tx.RecordAutomationGrant(ctx, g); err != nil {
			return err
		}
	}
	if err = tx.AcceptAutomationSnapshot(ctx, live.Snapshot); err != nil || live.consent.Enrollment.Guidance == nil {
		return err
	}
	policy, err := live.consent.Enrollment.GuidanceFor(live.Snapshot)
	if err != nil {
		return err
	}
	return tx.EnrollGuidance(ctx, policy)
}

func (a *AutomationController) resume(ctx context.Context, tx *store.ReadTx, c domain.AutomationControl, live automationAdmission) error {
	if !c.Enabled || !c.Paused || c.Designation != live.Designation || live.Challenge.Revision != c.Revision ||
		c.Transfer == nil || c.Transfer.Exclusion != live.Transfer {
		return domain.ErrAutomationDenied
	}
	if _, _, err := a.verify(ctx, tx, live); err != nil {
		return err
	}
	pending, err := a.unknownAutomation(ctx, tx, c.Designation.Scope)
	if err != nil {
		return err
	}
	if len(pending) > 0 {
		return domain.ErrAutomationDenied
	}
	pin, err := tx.LastAutomationSnapshot(ctx, c.Designation.Scope)
	if err != nil {
		return err
	}
	return a.checkPin(ctx, tx, live, pin)
}

type pairedAutomationKey struct{ scope domain.AutomationScope }

func (a *AutomationController) prepareResume(ctx context.Context, device domain.DeviceID, c domain.AutomationControl, epoch string) context.Context {
	h := c.Designation
	consent, err := a.consent(h.Scope)
	if err != nil || consent.Enrollment.Holder != h || !slices.Contains(consent.Devices, device) || consent.SyncEpoch != epoch {
		return ctx
	}
	challenge := automationChallenge{Scope: h.Scope, Operation: "resume", Revision: c.Revision}
	err = a.st.Read(ctx, func(tx *store.ReadTx) error {
		pin, err := tx.LastAutomationSnapshot(ctx, h.Scope)
		if err != nil {
			return err
		}
		challenge.Snapshot, err = domain.AutomationDigest(pin)
		return err
	})
	if err != nil {
		return ctx
	}
	live, err := a.admit(ctx, challenge)
	if err != nil {
		return ctx
	}
	return context.WithValue(ctx, pairedAutomationKey{h.Scope}, live)
}

func (a *AutomationController) PrepareAutomationStatus(ctx context.Context, device domain.DeviceID, projects []domain.ProjectID) (context.Context, error) {
	var paused []domain.AutomationControl
	var epoch string
	err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		epoch = state.SyncEpoch
		scopes, err := tx.AutomationScopes(ctx)
		if err != nil {
			return err
		}
		for _, s := range scopes {
			if !slices.Contains(projects, s.Project) {
				continue
			}
			c, err := tx.LatestAutomationControl(ctx, s.RepositoryID, s.Role)
			if err != nil {
				return err
			}
			if c.Designation.Scope == s && c.Enabled && c.Paused {
				paused = append(paused, c)
			}
		}
		return nil
	})
	if err != nil {
		return ctx, err
	}
	for _, c := range paused {
		ctx = a.prepareResume(ctx, device, c, epoch)
	}
	return ctx, nil
}

func (a *AutomationController) PrepareAutomation(ctx context.Context, r domain.AutomationControlReceipt) (context.Context, func()) {
	if r.Action == domain.ResumeAutomation {
		c, err := a.consent(r.Scope())
		if err == nil && c.Enrollment.Holder.Generation == r.Generation {
			current := domain.AutomationControl{Designation: c.Enrollment.Holder, Revision: r.ControlRevision}
			ctx = a.prepareResume(ctx, r.DeviceID, current, r.SyncEpoch)
		}
	}
	a.mu.Lock()
	return ctx, a.mu.Unlock
}

func (a *AutomationController) Authorized(ctx context.Context, tx *store.ReadTx, device domain.DeviceID, h domain.AutomationHolder, rev int64, pin domain.Digest, action domain.AutomationControlAction, _ time.Time) (bool, error) {
	c, err := a.consent(h.Scope)
	if err != nil || c.Enrollment.Holder != h || !slices.Contains(c.Devices, device) {
		return false, nil
	}
	state, err := tx.ServerState(ctx)
	if err != nil || state.SyncEpoch != c.SyncEpoch {
		return false, err
	}
	current, err := tx.CurrentAutomationControl(ctx, h.Scope)
	if err != nil || current.Designation != h || current.Revision != rev {
		return false, err
	}
	if action == domain.ResumeAutomation {
		live, ok := ctx.Value(pairedAutomationKey{h.Scope}).(automationAdmission)
		if !ok {
			return false, nil
		}
		if live.Challenge.Snapshot != pin {
			return false, domain.ErrAutomationDenied
		}
		if err = a.resume(ctx, tx, current, live); err != nil {
			if store.NewWorkClosed(err) || errors.Is(err, store.ErrCrashLoopHoldInForce) || errors.Is(err, store.ErrCordonAdoptionInForce) {
				return false, nil
			}
			return false, err
		}
	}
	return true, nil
}

func (a *AutomationController) Record(ctx context.Context, tx *store.InternalTx, r domain.AutomationControlReceipt, attempts []domain.Digest, _ time.Time) error {
	if r.Action == domain.ResumeAutomation {
		if _, ok := ctx.Value(pairedAutomationKey{r.Scope()}).(automationAdmission); !ok {
			return domain.ErrAutomationDenied
		}
	}
	if r.Action == domain.ReconcileAutomation {
		pending, err := a.unknownAutomation(ctx, &tx.ReadTx, r.Scope())
		if err != nil {
			return err
		}
		if len(attempts) == 0 {
			return domain.ErrAutomationDenied
		}
		for _, id := range attempts {
			if _, ok := pending[id]; !ok {
				return domain.ErrAutomationDenied
			}
		}
		return a.reconcile(ctx, tx, r.Scope(), attempts, nil)
	}
	return nil
}
