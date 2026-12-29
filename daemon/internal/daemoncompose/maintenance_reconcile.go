package daemoncompose

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type hostMaintenance struct {
	named  *namedHosts
	local  *cordonhost.MaintenanceGate
	verify func(context.Context, domain.AutomationScope, int) (domain.PullMergeFact, domain.CleanupArtifact, error)
	fetch  func(context.Context, domain.PullMergeFact, string) (*domain.MaintenanceBundle, []byte, error)
	scans  keyedrun.Group[bool]
	tasks  keyedrun.Group[domain.ExecutionHostID]
}

type hostBinding struct {
	Grant        domain.AutomationGrantID
	Scope        domain.MaintenanceScope
	Reach        *domain.HostReach
	ExpectAbsent bool
	Registration *domain.MaintenanceRegistration
}

func (b hostBinding) valid(t hostTask) bool {
	s := b.Scope
	id, err := t.grant.ID()
	if err != nil || id != b.Grant || s.Host != t.status.Host || s.Scope != t.occurrence.Event.Scope || s.Action != t.status.Action ||
		(domain.MaintenanceRequest{Scope: s, Discover: true}).Validate() != nil {
		return false
	}
	if s.Host == domain.DaemonHostID {
		if b.Reach != nil {
			return false
		}
	} else if b.Reach == nil || t.grant.Host.Account.DaemonOwner || *t.grant.Host.Account.Name != s.Name {
		return false
	}
	if b.ExpectAbsent {
		return b.Registration == nil
	}
	return b.Registration != nil && b.Registration.Checkout == t.status.Checkout && (domain.MaintenanceDiscovery{Registrations: []domain.MaintenanceRegistration{*b.Registration}}).ValidFor(s)
}

func (a *AutomationController) pinHostBindings(ctx context.Context, tx *store.ReadTx, id domain.Digest, pin domain.AutomationSnapshot, administrator ed25519.PublicKey) error {
	for _, gid := range pin.Grants {
		g, err := tx.AutomationGrant(ctx, gid)
		if err != nil {
			return err
		}
		if g.Host == nil {
			continue
		}
		target := cleanupTarget(id, g.Host, g.Action)
		key, err := domain.AutomationDigest(target)
		if err != nil {
			return err
		}
		t := hostTask{status: hostCleanupStatus{ID: key}}
		if err = a.retain(t.file("administrator"), administrator); err != nil {
			return err
		}
		var b hostBinding
		if err = a.readFile(filepath.Join("registrations", string(gid)), &b); err != nil {
			b = hostBinding{}
		}
		if err = a.retain(t.file("binding"), b); err != nil {
			return err
		}
	}
	return nil
}

func (a *AutomationController) binding(ctx context.Context, tx *store.ReadTx, t hostTask) (hostBinding, error) {
	var b hostBinding
	gid, err := t.grant.ID()
	if err != nil {
		return b, err
	}
	var pinned hostBinding
	if a.readFile(t.file("binding"), &pinned) != nil || a.readFile(filepath.Join("registrations", string(gid)), &b) != nil || !b.valid(t) || !reflect.DeepEqual(b, pinned) {
		return b, domain.ErrAutomationDenied
	}
	h, err := tx.ExecutionHost(ctx, b.Scope.Host)
	if err != nil {
		return b, err
	}
	if !reflect.DeepEqual(h.RunAccount, t.grant.Host.Account) || !reflect.DeepEqual(h.Reach, b.Reach) {
		return b, domain.ErrAutomationDenied
	}
	if h.Reach != nil && a.maintenance.named != nil {
		if route := a.maintenance.named.observers[h.ID]; route != nil && !reflect.DeepEqual(route.maintenanceReach, h.Reach) {
			return b, domain.ErrAutomationDenied
		}
	}
	c, err := tx.CurrentAutomationControl(ctx, b.Scope.Scope)
	if err != nil {
		return b, err
	}
	if !c.Enabled || c.Paused || c.Designation != t.grant.Holder || a.now().Before(t.grant.ValidFrom) || !a.now().Before(t.grant.ValidUntil) {
		return b, domain.ErrAutomationDenied
	}
	for _, id := range []domain.Digest{domain.Digest(gid), t.status.Occurrence} {
		revoked, err := tx.AutomationRevoked(ctx, id)
		if err != nil {
			return b, err
		}
		if revoked {
			return b, domain.ErrAutomationDenied
		}
	}
	return b, nil
}

func (m *hostMaintenance) verifyMerge(ctx context.Context, o domain.AutomationOccurrence) error {
	if m.verify == nil {
		return domain.ErrAutomationUnsupported
	}
	fact, artifact, err := m.verify(ctx, o.Event.Scope, o.Event.PR)
	if err != nil {
		return err
	}
	if fact.Validate() != nil || fact.ObservedAt.Before(o.Event.Merge.ObservedAt) || !contentaddr.Valid(string(artifact.Proof)) {
		return domain.ErrAutomationDenied
	}
	fact.ObservedAt = o.Event.Merge.ObservedAt
	if fact != *o.Event.Merge || artifact.HeadRepositoryID != o.Event.Scope.RepositoryID || artifact.HeadRef != o.Cleanup.HeadRef ||
		artifact.ClosingIssues == nil || !slices.Equal(artifact.ClosingIssues, o.Cleanup.ClosingIssues) {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (a *AutomationController) wakeMaintenance(ctx context.Context, logger *slog.Logger) {
	m := a.maintenance
	if m == nil {
		return
	}
	m.scans.Go(true, func() {
		if err := a.scanHosts(ctx, logger); err != nil && ctx.Err() == nil {
			logger.Error("scan host cleanup", "error", err)
		}
	})
}

func (a *AutomationController) scanHosts(ctx context.Context, logger *slog.Logger) error {
	var scopes []domain.AutomationScope
	err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		all, err := tx.AutomationScopes(ctx)
		if err != nil {
			return err
		}
		seen := map[int64]bool{}
		for _, s := range all {
			if s.Role != domain.MergeCleanup || seen[s.RepositoryID] {
				continue
			}
			c, err := tx.LatestAutomationControl(ctx, s.RepositoryID, s.Role)
			if err != nil {
				return err
			}
			scopes = append(scopes, c.Designation.Scope)
			seen[s.RepositoryID] = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	byHost := map[domain.ExecutionHostID][]hostTask{}
	for _, s := range scopes {
		if err := a.Recover(ctx, s); err != nil {
			logger.Warn("recover host cleanup", "project", s.Project, "error", err)
		}
		var backlog automationWork
		err := a.st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			backlog, err = a.automationBacklog(ctx, tx, s)
			return err
		})
		if err != nil {
			return err
		}
		for _, t := range backlog.hosts {
			if t.status.State == "pending" {
				byHost[t.status.Host] = append(byHost[t.status.Host], t)
			}
		}
	}
	for host, tasks := range byHost {
		a.maintenance.tasks.Go(host, func() {
			lanes := make(chan struct{}, 4)
			var runs sync.WaitGroup
			defer runs.Wait()
			for _, part := range keyedrun.Partition(tasks, func(t hostTask) string { return t.status.Checkout }) {
				select {
				case <-ctx.Done():
					return
				case lanes <- struct{}{}:
				}
				runs.Go(func() {
					defer func() { <-lanes }()
					for _, t := range part.Items {
						if ctx.Err() != nil {
							return
						}
						attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
						err := a.runHost(attempt, t)
						cancel()
						if err != nil && ctx.Err() == nil {
							logger.Warn("host cleanup held", "target", t.status.ID, "error", err)
						}
					}
				})
			}
		})
	}
	return nil
}

func (a *AutomationController) runHost(ctx context.Context, t hostTask) error {
	hold := func(reason string, attempt domain.Digest, err error) error {
		h := hostHold{t.status.hostTarget, attempt, reason}
		b, encErr := json.Marshal(h)
		if encErr != nil {
			return encErr
		}
		if !filepath.IsAbs(a.root) {
			return domain.ErrAutomationUnsupported
		}
		return errors.Join(err, atomicfile.WriteFile(filepath.Join(a.root, t.file("hold")), b, 0o600))
	}
	if retired, err := a.retireHost(ctx, t); err != nil {
		return hold("verify retirement signature and scope", "", err)
	} else if retired || !t.ready {
		return nil
	}
	var b hostBinding
	err := a.withInventoryAuthority(ctx, t, func(current hostBinding) error {
		b = current
		return nil
	})
	if err != nil {
		return hold("check enrollment, registration and grant", "", err)
	}
	m := a.maintenance
	if err = m.verifyMerge(ctx, t.occurrence); err != nil {
		return hold("verify merge and closing issues", "", err)
	}
	q := domain.MaintenanceRequest{Scope: b.Scope, Discover: true}
	r, err := m.named.Maintenance(ctx, m.local, q, nil)
	if err != nil || !r.Matches(q) {
		return hold("reconnect and complete host inventory", "", domain.ErrAutomationDenied)
	}
	d := discoveryRecord{t.status.hostTarget, b, *r.Discovery}
	if b.Registration == nil && len(d.Inventory.Registrations) > 0 {
		if err = a.retain(t.file("conflict"), d); err != nil {
			return err
		}
	}
	if !d.Inventory.Complete {
		return hold("reconnect and complete host inventory", "", domain.ErrAutomationDenied)
	}
	if b.Registration == nil {
		var conflict discoveryRecord
		if !errors.Is(a.readFile(t.file("conflict"), &conflict), domain.ErrAutomationUnsupported) || t.previous != "" {
			return hold("resolve conflicting inventory", "", domain.ErrAutomationDenied)
		}
		err = a.recordObservation(ctx, t, b, "empty", d)
		if err != nil {
			return hold("recheck empty inventory", "", err)
		}
		return nil
	}
	if !slices.Contains(r.Discovery.Registrations, *b.Registration) {
		return hold("restore the registered checkout", "", domain.ErrAutomationDenied)
	}
	d.Inventory.Registrations = []domain.MaintenanceRegistration{*b.Registration}
	if err = a.retain(t.file("discovery"), d); err != nil {
		return hold("verify discovery evidence", "", err)
	}
	effect, data, err := a.prepareMaintenance(ctx, t, b)
	if err != nil {
		return hold("check refs and verified base objects", "", err)
	}
	if effect.Maintenance == nil {
		return nil
	}
	key, err := effect.Key()
	if err != nil {
		return err
	}
	payload, err := domain.AutomationDigest(effect)
	if err != nil {
		return err
	}
	err = a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if t.previous == "" {
			return tx.RecordAutomationEffect(ctx, effect)
		}
		return tx.ReplaceAutomationEffect(ctx, effect, t.previous)
	})
	if err != nil {
		return err
	}
	p := preparedMaintenance{task: t, binding: b, payload: payload, data: data}
	if err = a.dispatch(ctx, key, &p); err != nil {
		if p.sent {
			return hold("reconcile host outcome: "+p.outcome, p.attempt, err)
		}
		return hold("check dispatch authority and grant limits", "", err)
	}
	return nil
}

func (a *AutomationController) withInventoryAuthority(ctx context.Context, t hostTask, use func(hostBinding) error) error {
	o := t.occurrence
	q := automationChallenge{Scope: o.Event.Scope, Operation: "begin", Snapshot: o.Snapshot}
	if err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		c, err := tx.CurrentAutomationControl(ctx, q.Scope)
		q.Revision = c.Revision
		return err
	}); err != nil {
		return err
	}
	live, err := a.admit(ctx, q)
	if err != nil {
		return err
	}
	return a.st.Read(ctx, func(tx *store.ReadTx) error {
		c, err := tx.CurrentAutomationControl(ctx, q.Scope)
		if err != nil {
			return err
		}
		if !live.coversEvent(o.Event) || c.Revision != q.Revision || c.Transfer == nil || c.Transfer.Exclusion != live.Transfer {
			return domain.ErrAutomationDenied
		}
		if _, _, err = a.verify(ctx, tx, live); err != nil {
			return err
		}
		pin, err := tx.AutomationSnapshot(ctx, o.Snapshot)
		if err != nil {
			return err
		}
		if err = a.checkPin(ctx, tx, live, pin); err != nil {
			return err
		}
		if _, err = tx.PinnedGuidance(ctx, t.status.Occurrence); err != nil {
			return err
		}
		progress, err := tx.AutomationProgress(ctx, q.Scope)
		if err != nil {
			return err
		}
		if len(progress.Gaps) != 0 {
			return domain.ErrAutomationDenied
		}
		b, err := a.binding(ctx, tx, t)
		if err != nil {
			return err
		}
		return use(b)
	})
}

func (a *AutomationController) recordObservation(ctx context.Context, t hostTask, b hostBinding, kind string, record any) error {
	return a.withInventoryAuthority(ctx, t, func(current hostBinding) error {
		if !reflect.DeepEqual(current, b) {
			return domain.ErrAutomationDenied
		}
		return a.retain(t.file(kind), record)
	})
}

func (a *AutomationController) prepareMaintenance(ctx context.Context, t hostTask, b hostBinding) (domain.AutomationEffect, []byte, error) {
	m := a.maintenance
	o := t.occurrence
	fact := *o.Event.Merge
	c := &domain.MaintenanceComparison{Registration: *b.Registration, HeadRef: o.Cleanup.HeadRef, BaseRef: fact.BaseRef, MergeCommit: fact.MergeCommitSHA}
	e := domain.AutomationEffect{Occurrence: t.status.Occurrence, Head: fact.HeadSHA, Action: t.grant.Action, Host: t.grant.Host, Maintenance: c}
	q := domain.MaintenanceRequest{Scope: b.Scope, Inspect: &domain.MaintenanceProbe{Registration: *b.Registration, HeadRef: c.HeadRef, BaseRef: c.BaseRef, Target: c.MergeCommit}}
	r, err := m.named.Maintenance(ctx, m.local, q, nil)
	if err != nil || !r.Matches(q) {
		return e, nil, domain.ErrAutomationDenied
	}
	i := r.Inspection
	if e.Action == domain.PruneLocalRef {
		e.Branch = &c.HeadRef
	}
	if e.Action != domain.FastForwardLocalBase {
		if !i.Head.Absent && i.Head.OID != e.Head {
			return e, nil, domain.ErrAutomationDenied
		}
		return e, nil, e.Validate()
	}
	e.Branch = &c.BaseRef
	current := baseObservation{t.status.hostTarget, *q.Inspect, *i}
	if current.matches(t, b) {
		return domain.AutomationEffect{}, nil, a.recordObservation(ctx, t, b, "current", current)
	}
	c.Base = &domain.MaintenanceBase{Old: i.Base.OID, Target: c.MergeCommit}
	if err = e.Validate(); err != nil {
		return e, nil, err
	}
	if i.TargetPresent {
		return e, nil, nil
	}
	if m.fetch == nil {
		return e, nil, domain.ErrAutomationUnsupported
	}
	bundle, data, err := m.fetch(ctx, fact, i.Base.OID)
	if err != nil || bundle == nil || !bundle.Matches(data) {
		return e, nil, domain.ErrAutomationDenied
	}
	c.Base.Bundle = bundle
	return e, slices.Clone(data), e.Validate()
}
