package store

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
)

func TestGuidancePublication(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	var f automationFixture
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f = seedAutomation(t, tx, domain.LandApprovedPRs)
		return nil
	}))
	scope := f.pin.Holder.Scope
	interrupted := errors.New("before snapshot commit")
	err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		admitFixture(t, tx, scope, "b", "v2")
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	check := func(revision int64) {
		t.Helper()
		automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
			p, err := tx.LastAutomationSnapshot(ctx, scope)
			automationOK(t, err)
			if p.Revision != revision {
				t.Fatalf("revision %d", p.Revision)
			}
			advice, err := tx.PinnedGuidance(ctx, f.effect.Occurrence)
			automationOK(t, err)
			if !reflect.DeepEqual(advice, f.pin.Guidance) {
				t.Fatal("changed retry")
			}
			return nil
		}))
	}
	check(f.pin.Revision)
	winner := guidancetest.Fetch("b", "v2")
	late := func(ctx context.Context, p sg.Policy, boundary, exact string) (sg.Candidate, error) {
		automationOK(t, s.RefreshGuidance(ctx, scope, winner, GuidanceUpdate{}))
		return guidancetest.Fetch("c", "competing update")(ctx, p, boundary, exact)
	}
	if err := s.RefreshGuidance(ctx, scope, late, GuidanceUpdate{}); !errors.Is(err, ErrStaleWrite) {
		t.Fatal(err)
	}
	automationOK(t, s.RefreshGuidance(ctx, scope, winner, GuidanceUpdate{}))
	recheck := GuidanceUpdate{Revalidate: f.occurrence.Snapshot}
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		if _, err := tx.PinnedGuidance(ctx, f.effect.Occurrence); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("interrupted verification cleared by another release", err)
		}
		return nil
	}))
	automationOK(t, s.RefreshGuidance(ctx, scope, guidancetest.Fetch("a", "v1"), recheck))
	check(f.pin.Revision + 1)
	if err := s.RefreshGuidance(ctx, scope, guidancetest.Fetch("a", "substituted"), recheck); !errors.Is(err, sg.ErrInvalid) {
		t.Fatal(err)
	}
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		if _, err := tx.PinnedGuidance(ctx, f.effect.Occurrence); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("used rejected pin", err)
		}
		g, err := tx.guidanceState(ctx, scope)
		automationOK(t, err)
		if err := tx.checkGuidance(ctx, g.current); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("historical refusal left current release usable", err)
		}
		return nil
	}))
	automationOK(t, s.RefreshGuidance(ctx, scope, winner, GuidanceUpdate{}))
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		if _, err := tx.PinnedGuidance(ctx, f.effect.Occurrence); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("channel renewal cleared historical refusal", err)
		}
		return nil
	}))
	automationOK(t, s.RefreshGuidance(ctx, scope, guidancetest.Fetch("a", "v1"), recheck))
	check(f.pin.Revision + 1)
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		o := f.occurrence
		o.Event.ID = "next"
		o.Event.PR++
		automationOK(t, tx.ObserveAutomation(ctx, o.Event, nil))
		if _, err := tx.BeginAutomation(ctx, o); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("new occurrence got old pin", err)
		}
		p, err := tx.LastAutomationSnapshot(ctx, scope)
		automationOK(t, err)
		o.Snapshot = automationID(t, p)
		id, err := tx.BeginAutomation(ctx, o)
		automationOK(t, err)
		advice, err := tx.PinnedGuidance(ctx, id)
		automationOK(t, err)
		if advice.Commit != guidancetest.Revision("b") {
			t.Fatal(advice.Commit)
		}
		return nil
	}))
	incompatible := func(context.Context, sg.Policy, string, string) (sg.Candidate, error) {
		c := guidancetest.Export(scope.Role, "c", "bad")
		c.History = c.History[:1]
		c.History[0].Parent = guidancetest.Revision("b")
		delete(c.Files, sg.Manifest)
		return c, nil
	}
	for _, fetch := range []GuidanceFetch{incompatible, winner} {
		if err := s.RefreshGuidance(ctx, scope, fetch, GuidanceUpdate{}); !errors.Is(err, sg.ErrInvalid) {
			t.Fatal("older pin defeated refusal", err)
		}
	}
}

func TestGuidanceRefusalsSpendNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	var f automationFixture
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f = seedAutomation(t, tx, domain.MergeCleanup)
		return nil
	}))
	scope := f.pin.Holder.Scope
	fail := func(problem error) {
		t.Helper()
		err := s.RefreshGuidance(ctx, scope, func(context.Context, sg.Policy, string, string) (sg.Candidate, error) { return sg.Candidate{}, problem }, GuidanceUpdate{})
		if !errors.Is(err, problem) {
			t.Fatal(err)
		}
	}
	check := func(allowed bool) {
		t.Helper()
		automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.PinnedGuidance(ctx, f.effect.Occurrence)
			if allowed {
				return err
			}
			if !errors.Is(err, domain.ErrAutomationDenied) {
				t.Fatal("returned held advice", err)
			}
			if _, err := tx.StartAutomationAttempt(ctx, f.key, 1, f.live); !errors.Is(err, domain.ErrAutomationDenied) {
				t.Fatal("spent attempt", err)
			}
			attempts, err := tx.AutomationAttempts(ctx, f.key)
			if err != nil || len(attempts) != 0 {
				t.Fatal(attempts, err)
			}
			return nil
		}))
	}
	fail(sg.ErrUnavailable)
	check(true)
	fail(sg.ErrInvalid)
	fail(sg.ErrUnavailable)
	check(false)
	refresh := func() {
		t.Helper()
		automationOK(t, s.RefreshGuidance(ctx, scope, guidancetest.Fetch("a", "v1"), GuidanceUpdate{}))
	}
	refresh()
	check(true)
	interrupted, cancel := context.WithCancel(ctx)
	defer cancel()
	err := s.RefreshGuidance(interrupted, scope, func(context.Context, sg.Policy, string, string) (sg.Candidate, error) {
		cancel()
		return sg.Candidate{}, sg.ErrInvalid
	}, GuidanceUpdate{})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("expected interrupted refusal", err)
	}
	check(false)
	fail(sg.ErrUnavailable)
	check(false)
	refresh()
	check(true)
	for _, mode := range []string{"expired", "restore", "corrupt"} {
		automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
			g, err := tx.guidanceState(ctx, scope)
			automationOK(t, err)
			r, err := g.vault.Receipt(g.observation)
			automationOK(t, err)
			switch mode {
			case "restore":
				r.Epoch = "other"
			case "expired":
				r.Expires = r.Verified
			case "corrupt":
				return os.WriteFile(filepath.Join(string(g.vault), contentaddr.Hex(string(g.observation.Admission))), []byte("torn"), 0o600)
			}
			return g.vault.Admit(g.observation, r)
		}))
		check(false)
		refresh()
		check(true)
	}
	late := func(ctx context.Context, p sg.Policy, boundary, exact string) (sg.Candidate, error) {
		automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error { return tx.RevokeAutomation(ctx, f.occurrence.Snapshot, f.key, f.live.Now) }))
		return guidancetest.Fetch("b", "v2")(ctx, p, boundary, exact)
	}
	if err := s.RefreshGuidance(ctx, scope, late, GuidanceUpdate{}); !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal("revocation bypass", err)
	}
	check(false)
}

func TestGuidanceGrantExpiresBeforeRenewedReceipt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s := openTemplateStore(t, Options{})
		var f automationFixture
		automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
			f = seedAutomation(t, tx, domain.LandApprovedPRs)
			return nil
		}))
		time.Sleep(59 * time.Minute)
		automationOK(t, s.RefreshGuidance(ctx, f.pin.Holder.Scope, guidancetest.Fetch("a", "v1"), GuidanceUpdate{}))
		time.Sleep(time.Minute)
		automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
			status, err := tx.GuidanceStatus(ctx, f.pin.Holder.Scope)
			automationOK(t, err)
			if status.SourceHold != "held" || status.Freshness != "current" {
				t.Fatal(status)
			}
			if _, err := tx.PinnedGuidance(ctx, f.effect.Occurrence); !errors.Is(err, domain.ErrAutomationDenied) {
				t.Fatal("expired grant", err)
			}
			return nil
		}))
	})
}

func TestGuidanceRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	pub, priv, err := ed25519.GenerateKey(nil)
	automationOK(t, err)
	var f automationFixture
	var forward domain.AutomationSnapshot
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		f = seedAutomationKey(t, tx, domain.LandApprovedPRs, pub)
		forward = admitFixture(t, tx, f.pin.Holder.Scope, "b", "v2")
		f.control.Paused = true
		f.control.Revision++
		return tx.SetAutomationControl(ctx, f.control)
	}))
	scope := f.pin.Holder.Scope
	decision := func(action string) sg.Authorization {
		t.Helper()
		var a sg.Authorization
		automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
			status, err := tx.GuidanceStatus(ctx, scope)
			automationOK(t, err)
			to := f.occurrence.Snapshot
			if action == "reactivate" {
				to = status.Snapshot
			}
			a.Decision = sg.Decision{Action: action, Epoch: status.Epoch, Control: status.Control, Observation: status.Observation, From: status.Snapshot, To: to, Approver: "release reviewer", Reason: "restore verified behavior", Evidence: f.key}
			msg, err := json.Marshal(a.Decision)
			automationOK(t, err)
			a.Signature = ed25519.Sign(priv, msg)
			return nil
		}))
		return a
	}
	rollback := decision("rollback")
	checkpoint := filepath.Join(t.TempDir(), "before-rollback.db")
	apply := func(a sg.Authorization) error {
		return s.RefreshGuidance(ctx, scope, guidancetest.Fetch("a", "v1"), GuidanceUpdate{Decision: &a})
	}
	bad := rollback
	bad.Decision.Reason = "changed"
	if !errors.Is(apply(bad), domain.ErrAutomationDenied) {
		t.Fatal("unverified rollback")
	}
	failed := func(context.Context, sg.Policy, string, string) (sg.Candidate, error) {
		return sg.Candidate{}, sg.ErrInvalid
	}
	if err := s.RefreshGuidance(ctx, scope, failed, GuidanceUpdate{Decision: &rollback}); !errors.Is(err, sg.ErrInvalid) {
		t.Fatal(err)
	}
	automationOK(t, s.RefreshGuidance(ctx, scope, guidancetest.Fetch("b", "v2"), GuidanceUpdate{}))
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		if err := tx.checkGuidance(ctx, f.pin); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("failed rollback target remained usable", err)
		}
		return nil
	}))
	rollback = decision("rollback")
	automationOK(t, s.Checkpoint(ctx, checkpoint))
	automationOK(t, apply(rollback))
	if !errors.Is(apply(rollback), domain.ErrAutomationDenied) {
		t.Fatal("replayed decision")
	}
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		g, err := tx.guidanceState(ctx, scope)
		automationOK(t, err)
		if !g.observation.RolledBack || !g.control.Paused || g.current.Revision != f.pin.Revision+2 || g.observation.Boundary != guidancetest.Revision("b") || !reflect.DeepEqual(g.observation.Decision, &rollback) || !reflect.DeepEqual(g.current.Guidance, f.pin.Guidance) {
			t.Fatal("lost rollback evidence or boundary")
		}
		if tx.checkGuidance(ctx, f.pin) == nil {
			t.Fatal("rollback reactivated role")
		}
		return nil
	}))
	if err := s.RefreshGuidance(ctx, scope, guidancetest.Fetch("b", "v2"), GuidanceUpdate{}); !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal("followed without confirmation", err)
	}
	automationOK(t, apply(decision("reactivate")))
	unchanged := func(ctx context.Context, p sg.Policy, boundary, exact string) (sg.Candidate, error) {
		if exact == "" {
			return guidancetest.Fetch("b", "v2")(ctx, p, boundary, exact)
		}
		if exact != guidancetest.Revision("a") {
			t.Fatal("renewed wrong pin")
		}
		return guidancetest.Fetch("a", "v1")(ctx, p, boundary, exact)
	}
	automationOK(t, s.RefreshGuidance(ctx, scope, unchanged, GuidanceUpdate{}))
	incompatible := func(ctx context.Context, p sg.Policy, boundary, exact string) (sg.Candidate, error) {
		c, err := unchanged(ctx, p, boundary, exact)
		if exact == "" {
			c.Files = nil
			return c, sg.ErrInvalid
		}
		return c, err
	}
	automationOK(t, s.RefreshGuidance(ctx, scope, incompatible, GuidanceUpdate{}))
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		g, err := tx.guidanceState(ctx, scope)
		automationOK(t, err)
		if !g.control.Paused || g.observation.RolledBack || g.observation.Boundary != guidancetest.Revision("b") {
			t.Fatal("resumed or forgot boundary")
		}
		return tx.checkGuidance(ctx, g.current)
	}))
	recheck := GuidanceUpdate{Revalidate: f.occurrence.Snapshot}
	automationOK(t, s.RefreshGuidance(ctx, scope, guidancetest.Fetch("a", "v1"), recheck))
	if err := s.RefreshGuidance(ctx, scope, failed, recheck); !errors.Is(err, sg.ErrInvalid) {
		t.Fatal(err)
	}
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		g, err := tx.guidanceState(ctx, scope)
		automationOK(t, err)
		for _, pin := range []domain.AutomationSnapshot{g.current, f.pin} {
			if err := tx.checkGuidance(ctx, pin); !errors.Is(err, domain.ErrAutomationDenied) {
				t.Fatal("rejected commit still usable after rollback", err)
			}
		}
		return nil
	}))
	automationOK(t, s.RefreshGuidance(ctx, scope, unchanged, GuidanceUpdate{}))
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		if err := tx.checkGuidance(ctx, f.pin); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("current refresh cleared older refusal", err)
		}
		return nil
	}))
	if err := s.RefreshGuidance(ctx, scope, guidancetest.Fetch("a", "v1"), GuidanceUpdate{}); !errors.Is(err, sg.ErrInvalid) {
		t.Fatal("lost forward boundary", err)
	}
	automationOK(t, s.RefreshGuidance(ctx, scope, unchanged, GuidanceUpdate{}))
	renew := GuidanceUpdate{Revalidate: automationID(t, forward)}
	automationOK(t, s.RefreshGuidance(ctx, scope, guidancetest.Fetch("b", "v2"), renew))
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error { return tx.checkGuidance(ctx, forward) }))
	if err := s.RefreshGuidance(ctx, scope, failed, GuidanceUpdate{}); !errors.Is(err, sg.ErrInvalid) {
		t.Fatal(err)
	}
	successor := func(_ context.Context, p sg.Policy, boundary, _ string) (sg.Candidate, error) {
		c := guidancetest.Export(p.Holder.Scope.Role, "c", "v3")
		c.History = c.History[:1]
		c.History[0].Parent = boundary
		return c, nil
	}
	automationOK(t, s.RefreshGuidance(ctx, scope, successor, GuidanceUpdate{}))
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		if err := tx.checkGuidance(ctx, forward); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("successor cleared the rejected forward boundary", err)
		}
		return nil
	}))
	automationOK(t, s.RefreshGuidance(ctx, scope, guidancetest.Fetch("b", "v2"), renew))
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error { return tx.checkGuidance(ctx, forward) }))
	_, err = s.Restore(ctx, checkpoint)
	automationOK(t, err)
	if !errors.Is(apply(rollback), domain.ErrAutomationDenied) {
		t.Fatal("pre-restore authorization accepted")
	}
}
