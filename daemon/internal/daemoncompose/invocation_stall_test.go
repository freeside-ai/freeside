package daemoncompose

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestInvocationStallNoticeLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	now := func() time.Time { return time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC) }
	report := InvocationStallNotice(st, 5*time.Minute, now)
	const (
		inv   domain.InvocationID = "inv-implement-run-1"
		other domain.InvocationID = "inv-implement-run-1-b"
	)
	open := func() []domain.AttentionItem {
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
	openIDs := func() []string {
		t.Helper()
		var ids []string
		for _, item := range open() {
			ids = append(ids, string(item.ID))
		}
		return ids
	}
	stepReport := func(id domain.InvocationID, r runnerio.StallReport) {
		t.Helper()
		if err := report(ctx, id, r); err != nil {
			t.Fatalf("report(%s, %+v): %v", id, r, err)
		}
	}
	step := func(id domain.InvocationID, stalled bool) {
		t.Helper()
		stepReport(id, runnerio.StallReport{Stalled: stalled})
	}
	onlyOpen := func(id domain.InvocationID) domain.AttentionItem {
		t.Helper()
		var mine []domain.AttentionItem
		for _, item := range open() {
			if IsInvocationStallNotice(string(item.ID), id) {
				mine = append(mine, item)
			}
		}
		if len(mine) != 1 {
			t.Fatalf("open notices for %s = %v, want one", id, openIDs())
		}
		return mine[0]
	}

	step(inv, true)
	step(inv, true)
	items := open()
	if len(items) != 1 {
		t.Fatalf("open notices after two stall reports = %v, want one", openIDs())
	}
	first := items[0]
	if !strings.HasPrefix(string(first.ID), "invocation-stalled-inv-implement-run-1-") ||
		first.HealthDiagnostic == nil || first.HealthDiagnostic.Code != "invocation_stalled" ||
		first.HealthDiagnostic.Impairs != domain.ImpairedCapabilityNone ||
		first.Posture == nil || *first.Posture != domain.HealthPostureAdvisory ||
		first.Subject.Type != domain.SubjectSystem ||
		!slices.Equal(first.RequestedDecision, []domain.Action{domain.ActionAcknowledge}) ||
		!strings.Contains(first.Reason, string(inv)) || !strings.Contains(first.Reason, "5m0s") ||
		!strings.Contains(first.Reason, "A quiet provider is all the daemon observed") ||
		!strings.Contains(first.Reason, "use Stop Task") {
		t.Fatalf("stall notice = %+v", first)
	}

	for _, tc := range []struct {
		silence runnerio.WriterSilence
		want    []string
	}{
		{runnerio.WriterSilence{CPU: 72 * time.Second, Over: 4*time.Minute + 30*time.Second}, []string{
			"used 1m12s of CPU time in 4m30s of that silence", "a tool command is most likely running",
			"Nothing needs doing", "unchanged hard budget",
		}},
		{runnerio.WriterSilence{CPU: 230 * time.Millisecond, Over: 4*time.Minute + 30*time.Second}, []string{
			"used almost no CPU (230ms of CPU time in 4m30s of that silence)", "use Stop Task",
			"unchanged hard budget",
		}},
	} {
		stepReport(inv, runnerio.StallReport{Stalled: true, Silence: &tc.silence})
		notice := onlyOpen(inv)
		for _, phrase := range append(tc.want, string(inv), "5m0s", "resolves itself") {
			if !strings.Contains(notice.Reason, phrase) {
				t.Fatalf("notice for %+v = %q, want %q", tc.silence, notice.Reason, phrase)
			}
		}
	}

	pressured := runnerio.StallReport{Stalled: true, MemoryPressure: &runnerio.MemoryPressure{
		Size:               runnerio.ContainerSize{CPUs: 4, MemoryMiB: 2048},
		ReadBytesPerMinute: 190 << 30,
		Held:               5*time.Minute + 30*time.Second,
	}}
	stepReport(inv, pressured)
	stepReport(inv, pressured)
	pressure := onlyOpen(inv)
	if pressure.ID == first.ID || pressure.HealthDiagnostic == nil ||
		pressure.HealthDiagnostic.Code != "invocation_stalled" ||
		!strings.Contains(pressure.Reason, "2048 MiB memory limit") ||
		!strings.Contains(pressure.Reason, "190.0 GiB a minute") ||
		!strings.Contains(pressure.Reason, "for 5 minutes") ||
		!strings.Contains(pressure.Reason, "hard budget is unchanged") ||
		!strings.Contains(pressure.Reason, "memory-limit failure") {
		t.Fatalf("memory pressure notice = %+v", pressure)
	}
	step(inv, true)
	if plain := onlyOpen(inv); plain.ID == pressure.ID || plain.Reason != first.Reason {
		t.Fatalf("notice after pressure cleared = %+v, want the plain stall text", plain)
	}

	step(other, true)
	step(inv, false)
	ids := openIDs()
	if len(ids) != 1 || !strings.HasPrefix(ids[0], "invocation-stalled-inv-implement-run-1-b-") {
		t.Fatalf("open notices after recovery = %v, want only the other invocation's", ids)
	}

	step(inv, true)
	if ids := openIDs(); len(ids) != 2 || slices.Contains(ids, string(first.ID)) {
		t.Fatalf("open notices after a second stall = %v, want a new notice beside the other's", ids)
	}

	if err := concludeInvocationStallNotices(ctx, st); err != nil {
		t.Fatal(err)
	}
	if ids := openIDs(); len(ids) != 0 {
		t.Fatalf("open notices after the startup sweep = %v", ids)
	}
}

func TestStallIntervalNamesWardsDefaultForAZeroFlag(t *testing.T) {
	t.Parallel()
	if got := StallInterval(0); got != ward.DefaultStallInterval {
		t.Fatalf("StallInterval(0) = %s, want ward's default %s", got, ward.DefaultStallInterval)
	}
	if got := StallInterval(7 * time.Minute); got != 7*time.Minute {
		t.Fatalf("StallInterval(7m) = %s, want the configured 7m", got)
	}
}
