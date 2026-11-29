package daemoncompose

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// A stalled recovery files one advisory notice however often it is
// reported, the deferral's end resolves it, another invocation's notice is
// left alone, and the startup sweep resolves whatever a restart left open.
func TestStageRecoveryNoticeLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	now := func() time.Time { return time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC) }
	report := StageRecoveryNotice(st, now)
	const (
		inv   domain.InvocationID = "inv-implement-run-1"
		other domain.InvocationID = "inv-implement-run-1-b"
	)
	stalled := func(id domain.InvocationID, cause string) stage.RecoveryStall {
		return stage.RecoveryStall{
			InvocationID: id, RunID: "freeside-run-1", Phase: "import_pending",
			Elapsed: 5*time.Minute + 300*time.Millisecond, Grace: 30 * time.Minute,
			Error: cause, Stalled: true,
		}
	}
	openIDs := func() []string {
		t.Helper()
		var ids []string
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
			for _, item := range items {
				ids = append(ids, string(item.ID))
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	step := func(r stage.RecoveryStall) {
		t.Helper()
		if err := report(ctx, r); err != nil {
			t.Fatalf("report(%+v): %v", r, err)
		}
	}

	step(stalled(inv, "finish released export: fetch import base: network down"))
	step(stalled(inv, "a different error"))
	ids := openIDs()
	if len(ids) != 1 || !IsStageRecoveryNotice(ids[0], inv) {
		t.Fatalf("open notices after two stall reports = %v, want one for %s", ids, inv)
	}
	var first domain.AttentionItem
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		first, err = tx.GetAttentionItem(ctx, domain.ItemID(ids[0]))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if first.HealthDiagnostic == nil || first.HealthDiagnostic.Code != "stage_recovery_stalled" ||
		first.HealthDiagnostic.Impairs != domain.ImpairedCapabilityNone ||
		first.Posture == nil || *first.Posture != domain.HealthPostureAdvisory ||
		first.Subject.Type != domain.SubjectSystem ||
		!slices.Equal(first.RequestedDecision, []domain.Action{domain.ActionAcknowledge}) {
		t.Fatalf("recovery notice = %+v", first)
	}
	for _, want := range []string{string(inv), "freeside-run-1", "import_pending", "5m0s", "30m0s", "network down"} {
		if !strings.Contains(first.Reason, want) {
			t.Errorf("reason %q does not name %q", first.Reason, want)
		}
	}

	step(stalled(other, "network down"))
	step(stage.RecoveryStall{InvocationID: inv})
	if ids := openIDs(); len(ids) != 1 || !IsStageRecoveryNotice(ids[0], other) {
		t.Fatalf("open notices after the deferral ended = %v, want only the other invocation's", ids)
	}
	if IsStageRecoveryNotice(openIDs()[0], inv) {
		t.Fatalf("the notice of %s matches %s", other, inv)
	}

	if err := concludeInvocationStallNotices(ctx, st); err != nil {
		t.Fatal(err)
	}
	if ids := openIDs(); len(ids) != 0 {
		t.Fatalf("open notices after the startup sweep = %v", ids)
	}
}

// A held current-policy re-check files one advisory stage_recovery_stalled
// notice whose reason says recovery has not started or cannot continue until it
// passes, the wait is never abandoned, gives the latest error, and tells the
// operator how to fix a permanent cause; ending the hold resolves it (#3654).
func TestStageRecoveryNoticeCurrentCheck(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	now := func() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) }
	report := StageRecoveryNotice(st, now)
	const inv domain.InvocationID = "inv-implement-run-hold-1"

	openItems := func() []domain.AttentionItem {
		t.Helper()
		var items []domain.AttentionItem
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			items, err = tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return items
	}
	step := func(r stage.RecoveryStall) {
		t.Helper()
		if err := report(ctx, r); err != nil {
			t.Fatalf("report(%+v): %v", r, err)
		}
	}

	step(stage.RecoveryStall{
		InvocationID: inv, RunID: "freeside-run-hold-1", Phase: "running",
		Elapsed: 5*time.Minute + 400*time.Millisecond,
		Error:   "authenticate current intent: x509: certificate signed by unknown authority",
		Stalled: true, CurrentCheck: true,
	})
	step(stage.RecoveryStall{
		InvocationID: inv, RunID: "freeside-run-hold-1", Phase: "running",
		Elapsed: 7 * time.Minute, Error: "a different error",
		Stalled: true, CurrentCheck: true,
	})
	items := openItems()
	if len(items) != 1 || !IsStageRecoveryNotice(string(items[0].ID), inv) {
		t.Fatalf("open notices after two CurrentCheck reports = %+v, want one for %s", items, inv)
	}
	item := items[0]
	if item.HealthDiagnostic == nil || item.HealthDiagnostic.Code != "stage_recovery_stalled" ||
		item.HealthDiagnostic.Impairs != domain.ImpairedCapabilityNone ||
		item.Posture == nil || *item.Posture != domain.HealthPostureAdvisory ||
		item.Subject.Type != domain.SubjectSystem ||
		!slices.Equal(item.RequestedDecision, []domain.Action{domain.ActionAcknowledge}) {
		t.Fatalf("current-check notice = %+v", item)
	}
	for _, want := range []string{
		string(inv), "freeside-run-hold-1", "running", "5m0s",
		"Re-check against current policy",
		"so recovery has not started or cannot continue until it passes",
		"keeps its execution slot", "retries the re-check on every pass",
		"never abandons the wait", "x509: certificate signed by unknown authority",
		"fix it and restart the daemon",
	} {
		if !strings.Contains(item.Reason, want) {
			t.Errorf("reason %q does not contain %q", item.Reason, want)
		}
	}
	for _, forbid := range []string{"abandoned as failed", "after its first failure", "GitHub"} {
		if strings.Contains(item.Reason, forbid) {
			t.Errorf("reason %q must not contain %q", item.Reason, forbid)
		}
	}

	step(stage.RecoveryStall{InvocationID: inv})
	if items := openItems(); len(items) != 0 {
		t.Fatalf("open notices after resolve = %+v, want none", items)
	}
}
