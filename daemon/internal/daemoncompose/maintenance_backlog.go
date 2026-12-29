package daemoncompose

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type hostTarget struct {
	Occurrence domain.Digest
	Host       domain.ExecutionHostID
	Checkout   string
	Action     domain.AutomationAction
}

func cleanupTarget(id domain.Digest, h *domain.AutomationHost, op domain.AutomationAction) hostTarget {
	return hostTarget{id, h.ID, h.Checkout, op}
}

type hostCleanupStatus struct {
	hostTarget
	PR            int
	ID            domain.Digest
	State, Hold   string
	Attempt       domain.Digest
	Actor, Reason string
}

type hostTask struct {
	status     hostCleanupStatus
	occurrence domain.AutomationOccurrence
	grant      domain.AutomationGrant
	previous   domain.Digest
	ready      bool
}

func (a *AutomationController) hostBacklog(ctx context.Context, tx *store.ReadTx, backlog *automationWork, o domain.AutomationOccurrence, id domain.Digest, work []store.AutomationWork, confirmed map[domain.Digest]bool) error {
	pin, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return err
	}
	effects, err := tx.AutomationEffects(ctx, id)
	if err != nil {
		return err
	}
	recorded := map[hostTarget]domain.AutomationEffect{}
	for _, e := range effects {
		if e.Host != nil {
			recorded[cleanupTarget(id, e.Host, e.Action)] = e
		}
	}
	pending := map[hostTarget]store.AutomationWork{}
	for _, w := range work {
		if e := w.Effect; e.Host != nil {
			pending[cleanupTarget(id, e.Host, e.Action)] = w
		}
	}
	seen := map[hostTarget]bool{}
	first := len(backlog.hosts)
	waiting := map[hostTarget]bool{}
	for _, gid := range pin.Grants {
		g, err := tx.AutomationGrant(ctx, gid)
		if err != nil {
			return err
		}
		if g.Host == nil {
			continue
		}
		target := cleanupTarget(id, g.Host, g.Action)
		if seen[target] {
			continue
		}
		seen[target] = true
		key, err := domain.AutomationDigest(target)
		if err != nil {
			return err
		}
		t := hostTask{occurrence: o, grant: g, status: hostCleanupStatus{hostTarget: target, ID: key, PR: o.Event.PR, State: "pending"}, ready: true}
		e, exists := recorded[target]
		w, unfinished := pending[target]
		transfer, err := transferEffectKey(o.Event, domain.AutomationEffect{Host: g.Host, Action: g.Action})
		if err != nil {
			return err
		}
		if confirmed[transfer] && w.Uncertain == nil {
			t.status.State, t.ready = "confirmed", false
		}
		if exists {
			t.previous, err = domain.AutomationDigest(e)
			if err != nil {
				return err
			}
			switch {
			case w.Uncertain != nil:
				t.status.Attempt, err = domain.AutomationDigest(w.Uncertain)
				if err != nil {
					return err
				}
				t.status.State, t.status.Hold, t.ready = "uncertain", "reconcile the outstanding attempt", false
			case !unfinished || confirmed[transfer]:
				t.status.State, t.ready = "confirmed", false
			case w.Exhausted:
				t.status.Hold, t.ready = "attempt limit reached", false
			case w.RetryAt != nil && a.now().Before(*w.RetryAt):
				t.status.Hold, t.ready = "waiting for retry backoff", false
			}
		}
		if t.status.State == "pending" {
			a.hostDisposition(&t)
			if t.status.State == "pending" && !exists {
				backlog.unfinished = append(backlog.unfinished, transfer)
			}
			if t.status.State != "pending" && exists {
				if backlog.disposed == nil {
					backlog.disposed = map[hostTarget]bool{}
				}
				backlog.disposed[target] = true
			}
		}
		if t.status.State == "pending" || t.status.State == "uncertain" {
			var h hostHold
			if a.readFile(t.file("hold"), &h) == nil && h.Target == target && h.Attempt == t.status.Attempt && h.Reason != "" && (t.ready || t.status.Attempt != "") {
				t.status.Hold = h.Reason
			}
			if t.status.Hold == "" {
				t.status.Hold = "awaiting verified host inventory"
			}
		}
		if g.Action == domain.RemoveCheckout && (t.status.State == "pending" || t.status.State == "uncertain") {
			waiting[cleanupTarget(id, g.Host, domain.PruneLocalRef)] = true
		}
		backlog.hosts = append(backlog.hosts, t)
	}
	for i := first; i < len(backlog.hosts); i++ {
		t := &backlog.hosts[i]
		if t.ready && waiting[t.status.hostTarget] {
			t.ready, t.status.Hold = false, "waiting for checkout removal"
		}
	}
	return nil
}

type hostHold struct {
	Target  hostTarget
	Attempt domain.Digest
	Reason  string
}

type retirement struct {
	Target        hostTarget
	Actor, Reason string
}

type signedRetirement struct {
	Decision  retirement
	Signature []byte
}

type discoveryRecord struct {
	Target    hostTarget
	Binding   hostBinding
	Inventory domain.MaintenanceDiscovery
}

type baseObservation struct {
	Target     hostTarget
	Probe      domain.MaintenanceProbe
	Inspection domain.MaintenanceInspection
}

func (v baseObservation) matches(t hostTask, b hostBinding) bool {
	o := t.occurrence
	q := domain.MaintenanceRequest{Scope: b.Scope, Inspect: &v.Probe}
	return v.Target == t.status.hostTarget && v.Target.Action == domain.FastForwardLocalBase &&
		b.valid(t) && b.Registration != nil && *b.Registration == v.Probe.Registration &&
		v.Probe.HeadRef == o.Cleanup.HeadRef && v.Probe.BaseRef == o.Event.Merge.BaseRef && v.Probe.Target == o.Event.Merge.MergeCommitSHA &&
		(domain.MaintenanceResult{Inspection: &v.Inspection}).Matches(q) && v.Inspection.TargetPresent && v.Inspection.Base.OID == v.Probe.Target
}

func (t hostTask) file(kind string) string {
	return filepath.Join("evidence", "host-"+contentaddr.Hex(string(t.status.ID))+"-"+kind)
}

func (a *AutomationController) retain(name string, v any) error {
	if !filepath.IsAbs(a.root) {
		return domain.ErrAutomationUnsupported
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > 1<<20 {
		return domain.ErrAutomationDenied
	}
	err = atomicfile.WriteFileNoReplace(filepath.Join(a.root, name), b, 0o600)
	if errors.Is(err, os.ErrExist) {
		var saved json.RawMessage
		if a.readFile(name, &saved) == nil && string(saved) == string(b) {
			return nil
		}
	}
	return err
}

func (a *AutomationController) hostDisposition(t *hostTask) {
	var r signedRetirement
	if err := a.readFile(t.file("retired"), &r); !errors.Is(err, domain.ErrAutomationUnsupported) {
		if err != nil || !a.validRetirement(*t, r, nil) {
			t.ready, t.status.Hold = false, "verify archived retirement"
			return
		}
		t.status.State, t.ready, t.status.Hold = "retired", false, ""
		t.status.Actor, t.status.Reason = r.Decision.Actor, r.Decision.Reason
		return
	}
	var d discoveryRecord
	var pinned hostBinding
	if a.readFile(t.file("binding"), &pinned) != nil {
		return
	}
	var current baseObservation
	if t.status.Action == domain.FastForwardLocalBase && a.readFile(t.file("current"), &current) == nil && current.matches(*t, pinned) {
		t.status.State, t.ready, t.status.Hold = "already current", false, ""
		return
	}
	if t.previous == "" && a.readFile(t.file("empty"), &d) == nil && d.Target == t.status.hostTarget &&
		reflect.DeepEqual(pinned, d.Binding) &&
		d.Binding.valid(*t) && d.Binding.Registration == nil && d.Inventory.Complete && d.Inventory.ValidFor(d.Binding.Scope) && len(d.Inventory.Registrations) == 0 {
		t.status.State, t.ready, t.status.Hold = "no match", false, ""
	}
}

func (a *AutomationController) validRetirement(t hostTask, r signedRetirement, current ed25519.PublicKey) bool {
	d := r.Decision
	var pinned ed25519.PublicKey
	if a.readFile(t.file("administrator"), &pinned) != nil || len(pinned) != ed25519.PublicKeySize || current != nil && !bytes.Equal(pinned, current) {
		return false
	}
	msg, err := json.Marshal(d)
	return err == nil && d.Target == t.status.hostTarget && strings.TrimSpace(d.Actor) != "" && strings.TrimSpace(d.Reason) != "" && len(d.Actor) <= 128 && len(d.Reason) <= 1024 && ed25519.Verify(pinned, msg, r.Signature)
}

func (a *AutomationController) retireHost(ctx context.Context, t hostTask) (bool, error) {
	var r signedRetirement
	if err := a.readFile(t.file("decision"), &r); err != nil {
		if errors.Is(err, domain.ErrAutomationUnsupported) {
			return false, nil
		}
		return false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		c, err := a.consent(t.occurrence.Event.Scope)
		if err != nil || !a.validRetirement(t, r, c.Administrator) {
			return domain.ErrAutomationDenied
		}
		backlog, err := a.automationBacklog(ctx, tx, t.occurrence.Event.Scope)
		if err != nil {
			return err
		}
		for _, current := range backlog.hosts {
			if current.status.ID == t.status.ID && current.status.State == "pending" {
				return a.retain(t.file("retired"), r)
			}
		}
		return domain.ErrAutomationDenied
	})
	return err == nil, err
}
