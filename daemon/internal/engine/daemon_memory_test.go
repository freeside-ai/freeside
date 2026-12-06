package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const daemonMemoryBudgetMiB = 4096

func newDaemonMemory(t *testing.T, budgetMiB int) *DaemonMemory {
	t.Helper()
	return &DaemonMemory{
		Store: storetest.Open(t, filepath.Join(t.TempDir(), "state.db"), store.Options{}),
		Bound: ward.LaunchBound{BudgetMiB: budgetMiB, RuntimeVersion: ward.RuntimeNone},
		Now:   time.Now,
	}
}

func daemonWork(id domain.InvocationID, memoryMiB int) DaemonWork {
	return DaemonWork{
		Kind: domain.ReservationProofPass, ID: id,
		Size: ward.ContainerSize{CPUs: 1, MemoryMiB: memoryMiB}, VMs: 1,
	}
}

// storedOpen is every daemon reservation the store holds open, held by this
// process or not.
func storedOpen(t *testing.T, m *DaemonMemory) []domain.LaunchReservation {
	t.Helper()
	var open []domain.LaunchReservation
	if err := m.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		open, err = tx.ListOpenDaemonReservations(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return open
}

func openReservation(t *testing.T, m *DaemonMemory, id domain.InvocationID) bool {
	t.Helper()
	for _, r := range storedOpen(t, m) {
		if r.InvocationID == id {
			return true
		}
	}
	return false
}

func waiting(t *testing.T, m *DaemonMemory, id domain.InvocationID) (bool, time.Time) {
	t.Helper()
	var (
		refusedAt time.Time
		found     bool
	)
	if err := m.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		refusedAt, found, err = tx.LaunchWaitRefusedAt(t.Context(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return found, refusedAt
}

// TestDaemonMemoryWaitsUntilTheHolderReleases: a waiting reservation that
// does not fit beside a holder waits, refreshes its wait inside the lease for
// as long as the holder keeps its memory, and is granted once the holder
// proves its containers gone, leaving no wait behind.
func TestDaemonMemoryWaitsUntilTheHolderReleases(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := newDaemonMemory(t, daemonMemoryBudgetMiB)
		holder, err := m.TryReserve(t.Context(), daemonWork("holder", 3072))
		if err != nil || !holder.Held() {
			t.Fatalf("holder = %+v, %v", holder, err)
		}
		type result struct {
			reservation DaemonReservation
			err         error
		}
		done := make(chan result, 1)
		go func() {
			r, err := m.Wait(t.Context(), daemonWork("waiter", 2048))
			done <- result{r, err}
		}()
		time.Sleep(20 * time.Minute)
		synctest.Wait()
		found, refusedAt := waiting(t, m, "waiter")
		if !found || time.Since(refusedAt) > store.LaunchWaitRefresh {
			t.Fatalf("wait after 20 minutes = %t, refused %s ago; want it refreshed inside %s",
				found, time.Since(refusedAt), store.LaunchWaitRefresh)
		}
		select {
		case r := <-done:
			t.Fatalf("waiter returned while the holder holds: %+v, %v", r.reservation, r.err)
		default:
		}
		if err := holder.Release(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		r := <-done
		if r.err != nil || r.reservation.ID() != "waiter" {
			t.Fatalf("waiter = %+v, %v; want it granted", r.reservation, r.err)
		}
		if found, _ := waiting(t, m, "waiter"); found {
			t.Fatal("a granted reservation left its wait")
		}
		if openReservation(t, m, "holder") || !openReservation(t, m, "waiter") {
			t.Fatal("want only the waiter's reservation open")
		}
	})
}

// TestDaemonMemoryTryReserveNeverWaits: a reservation refused at once joins
// no order, so a launch that asks next is not held behind it.
func TestDaemonMemoryTryReserveNeverWaits(t *testing.T) {
	t.Parallel()
	m := newDaemonMemory(t, daemonMemoryBudgetMiB)
	if _, err := m.TryReserve(t.Context(), daemonWork("holder", 3072)); err != nil {
		t.Fatal(err)
	}
	r, err := m.TryReserve(t.Context(), daemonWork("refused", 2048))
	if !errors.Is(err, domain.ErrMachineCapacity) || r.Held() {
		t.Fatalf("refused = %+v, %v; want %v", r, err, domain.ErrMachineCapacity)
	}
	if found, _ := waiting(t, m, "refused"); found {
		t.Fatal("a reservation refused at once left a wait")
	}
}

// TestDaemonMemoryRefusesAReservationThatCanNeverFit: a waiting reservation
// larger than the whole budget is refused at once rather than waiting for
// memory that cannot free.
func TestDaemonMemoryRefusesAReservationThatCanNeverFit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := newDaemonMemory(t, daemonMemoryBudgetMiB)
		var never *domain.LaunchNeverFitsError
		if _, err := m.Wait(t.Context(), daemonWork("huge", daemonMemoryBudgetMiB+1)); !errors.As(err, &never) ||
			errors.Is(err, domain.ErrMachineCapacity) {
			t.Fatalf("huge = %v, want only a never-fits refusal", err)
		}
		if found, _ := waiting(t, m, "huge"); found {
			t.Fatal("a reservation that can never fit left a wait")
		}
	})
}

func TestDaemonMemoryWaitRefusesARuntimeWithNoRecordedOverhead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := newDaemonMemory(t, daemonMemoryBudgetMiB)
		m.Bound.RuntimeVersion = "9.9.9"
		if _, err := m.Wait(t.Context(), daemonWork("unknown", 1024)); !errors.Is(err, domain.ErrRuntimeOverheadUnknown) {
			t.Fatalf("Wait under an unknown runtime = %v, want %v", err, domain.ErrRuntimeOverheadUnknown)
		}
		if found, _ := waiting(t, m, "unknown"); found {
			t.Fatal("a reservation under an unknown runtime left a wait")
		}
	})
}

// TestDaemonMemoryWaitLeavesTheOrderWhenCanceled: a waiter whose context ends
// returns its cause and removes its wait, so it holds back no launch.
func TestDaemonMemoryWaitLeavesTheOrderWhenCanceled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := newDaemonMemory(t, daemonMemoryBudgetMiB)
		if _, err := m.TryReserve(t.Context(), daemonWork("holder", 3072)); err != nil {
			t.Fatal(err)
		}
		stop := errors.New("daemon stopping")
		ctx, cancel := context.WithCancelCause(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := m.Wait(ctx, daemonWork("waiter", 2048))
			done <- err
		}()
		time.Sleep(time.Minute)
		synctest.Wait()
		if found, _ := waiting(t, m, "waiter"); !found {
			t.Fatal("the waiter recorded no wait")
		}
		cancel(stop)
		if err := <-done; !errors.Is(err, stop) {
			t.Fatalf("canceled waiter = %v, want %v", err, stop)
		}
		if found, _ := waiting(t, m, "waiter"); found {
			t.Fatal("a canceled waiter left its wait")
		}
	})
}

// TestDaemonMemoryKeepsAnUnprovenReservation: a release whose proof failed
// keeps the reservation open, so the budget still counts the memory an
// unproven container may hold; a release with proof ends it.
func TestDaemonMemoryKeepsAnUnprovenReservation(t *testing.T) {
	t.Parallel()
	m := newDaemonMemory(t, daemonMemoryBudgetMiB)
	r, err := m.TryReserve(t.Context(), daemonWork("pass", 2048))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Release(t.Context(), errors.New("container still listed")); err != nil {
		t.Fatal(err)
	}
	if !openReservation(t, m, "pass") {
		t.Fatal("an unproven release ended the reservation")
	}
	if err := m.Recovered("pass").Release(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if openReservation(t, m, "pass") {
		t.Fatal("a proved release kept the reservation")
	}
}

func daemonMemoryHeldAlerts(t *testing.T, st *store.Store) []domain.AttentionItem {
	t.Helper()
	var found []domain.AttentionItem
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(t.Context())
		for _, item := range items {
			if strings.HasPrefix(string(item.Value.ID), daemonMemoryHeldItemPrefix) {
				found = append(found, item.Value)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return found
}

// TestDaemonMemoryHeldAlertLifecycle: a failed proof files one
// daemon_memory_held item naming kind, id, MiB (memory plus overhead),
// flattened proof error, and release command; keeping the same reservation
// again files no second item even after acknowledgement; a passing release
// concludes it; a canceled context files none; a reused registry id alerts
// again after release and re-reservation; and a reservation that is not open
// files nothing.
func TestDaemonMemoryHeldAlertLifecycle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	m := &DaemonMemory{
		Store: storetest.Open(t, filepath.Join(t.TempDir(), "state.db"), store.Options{}),
		// Apple container 1.1.0 adds 256 MiB overhead per VM, verifying
		// TotalMiB (memory + overhead) in the alert reason.
		Bound: ward.LaunchBound{BudgetMiB: 8192, RuntimeVersion: "apple-container 1.1.0"},
		Now:   func() time.Time { return now },
	}
	// A failed proof on a reservation that is not open files nothing.
	if err := m.Recovered("unknown-probe").Release(t.Context(), errors.New("still running")); err != nil {
		t.Fatal(err)
	}
	if alerts := daemonMemoryHeldAlerts(t, m.Store); len(alerts) != 0 {
		t.Fatalf("alerts for unknown reservation = %+v, want none", alerts)
	}

	probe, err := m.TryReserve(t.Context(), DaemonWork{
		Kind: domain.ReservationProbe, ID: "probe-kept",
		Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// A canceled context, as at shutdown, files no alert.
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := probe.Release(canceled, errors.New("proof canceled")); err != nil {
		t.Fatal(err)
	}
	if !openReservation(t, m, "probe-kept") || len(daemonMemoryHeldAlerts(t, m.Store)) != 0 {
		t.Fatalf("canceled release: open=%t alerts=%d, want open and no alert",
			openReservation(t, m, "probe-kept"), len(daemonMemoryHeldAlerts(t, m.Store)))
	}

	// Keeping with a live context files one open daemon_memory_held item.
	now = now.Add(time.Minute)
	if err := m.Recovered("probe-kept").Release(t.Context(), errors.New("line one\nline two")); err != nil {
		t.Fatal(err)
	}
	alerts := daemonMemoryHeldAlerts(t, m.Store)
	if len(alerts) != 1 || alerts[0].Status != domain.StatusOpen {
		t.Fatalf("alerts after failed proof = %+v, want one open item", alerts)
	}
	alert := alerts[0]
	if alert.Type != domain.AttentionSystemHealth || alert.Subject.Type != domain.SubjectSystem ||
		alert.Subject.ID != "daemon" || alert.HealthDiagnostic == nil ||
		alert.HealthDiagnostic.Code != daemonMemoryHeldCode ||
		alert.HealthDiagnostic.Impairs != domain.ImpairedCapabilityUnattendedAdmission {
		t.Fatalf("alert metadata = %+v, want system daemon_memory_held health item", alert)
	}
	for _, want := range []string{
		string(domain.ReservationProbe), "probe-kept", "1280 MiB",
		"line one; line two", "freesided release-daemon-memory -reservation probe-kept",
	} {
		if !strings.Contains(alert.Reason, want) {
			t.Fatalf("alert reason %q does not name %q", alert.Reason, want)
		}
	}

	// Keeping the same reservation again files no second item.
	now = now.Add(time.Minute)
	if err := m.Recovered("probe-kept").Release(t.Context(), errors.New("still held")); err != nil {
		t.Fatal(err)
	}
	if alerts := daemonMemoryHeldAlerts(t, m.Store); len(alerts) != 1 {
		t.Fatalf("alerts after second keep = %d, want 1", len(alerts))
	}

	// Acknowledging the item and keeping the same reservation still files no second item.
	now = now.Add(time.Minute)
	acked, err := alert.ConcludeByCommand(domain.StatusResolved, now, domain.ConclusionDecision{
		CommandID: "cmd-ack-1", Action: domain.ActionAcknowledge, DeviceID: "dev-1", DeviceDisplayName: "Operator",
	})
	if err != nil {
		t.Fatal(err)
	}
	acked.ItemVersion++
	if err := m.Store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(t.Context(), acked)
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := m.Recovered("probe-kept").Release(t.Context(), errors.New("still held after ack")); err != nil {
		t.Fatal(err)
	}
	if alerts := daemonMemoryHeldAlerts(t, m.Store); len(alerts) != 1 {
		t.Fatalf("alerts after keep post-ack = %d, want 1", len(alerts))
	}

	// A passing release concludes an open item.
	pass, err := m.TryReserve(t.Context(), DaemonWork{
		Kind: domain.ReservationProofPass, ID: "proof-pass-1",
		Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := pass.Release(t.Context(), errors.New("container c1 running")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := m.Recovered("proof-pass-1").Release(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	var passAlerts []domain.AttentionItem
	for _, item := range daemonMemoryHeldAlerts(t, m.Store) {
		if id, ok := daemonMemoryHeldReservation(item.ID); ok && id == "proof-pass-1" {
			passAlerts = append(passAlerts, item)
		}
	}
	if len(passAlerts) != 1 || passAlerts[0].Status != domain.StatusResolved {
		t.Fatalf("proof-pass-1 alerts after release = %+v, want one resolved item", passAlerts)
	}

	// A reused registry id (ending in digits) alerts again after release and re-reservation.
	regID := domain.InvocationID("image-registry-5000")
	regWork := DaemonWork{
		Kind: domain.ReservationImageRegistry, ID: regID,
		Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1,
	}
	now = now.Add(time.Minute)
	reg1, err := m.TryReserve(t.Context(), regWork)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := reg1.Release(t.Context(), errors.New("inspect failed 1")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := m.Recovered(regID).Release(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	reg2, err := m.TryReserve(t.Context(), regWork)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := reg2.Release(t.Context(), errors.New("inspect failed 2")); err != nil {
		t.Fatal(err)
	}
	var regAlerts []domain.AttentionItem
	for _, item := range daemonMemoryHeldAlerts(t, m.Store) {
		if id, ok := daemonMemoryHeldReservation(item.ID); ok && id == regID {
			regAlerts = append(regAlerts, item)
		}
	}
	if len(regAlerts) != 2 {
		t.Fatalf("registry alerts across reuse = %d (%+v), want 2", len(regAlerts), regAlerts)
	}
	openCount := 0
	for _, item := range regAlerts {
		if item.Status == domain.StatusOpen {
			openCount++
		}
	}
	if openCount != 1 {
		t.Fatalf("open registry alerts = %d, want 1 (first resolved, second open); alerts = %+v", openCount, regAlerts)
	}
	// Verify item id parsing exactness for digit-suffixed registry ids.
	if got, ok := daemonMemoryHeldReservation(domain.ItemID(fmt.Sprintf("daemon-memory-held-%s-17", regID))); !ok || got != regID {
		t.Fatalf("parse registry item id = %q, %t; want %q, true", got, ok, regID)
	}
}

// TestDaemonMemoryWithoutABudgetReservesNothing: with no budget, and with no
// DaemonMemory at all, work reserves nothing and its context carries no
// reservation.
func TestDaemonMemoryWithoutABudgetReservesNothing(t *testing.T) {
	t.Parallel()
	m := newDaemonMemory(t, 0)
	for name, memory := range map[string]*DaemonMemory{"no budget": m, "nil": nil} {
		r, err := memory.Wait(t.Context(), daemonWork("pass", 2048))
		if err != nil || r.Held() {
			t.Fatalf("%s: reservation = %+v, %v", name, r, err)
		}
		if _, ok := ward.LaunchReservationFrom(r.Context(t.Context())); ok {
			t.Fatalf("%s: the context carries a reservation", name)
		}
		if err := r.Release(t.Context(), nil); err != nil {
			t.Fatalf("%s: release = %v", name, err)
		}
	}
	if openReservation(t, m, "pass") {
		t.Fatal("unbudgeted work wrote a reservation")
	}
}

func daemonMemoryListed(t *testing.T, list func(context.Context) ([]domain.LaunchReservation, error)) []domain.InvocationID {
	t.Helper()
	reservations, err := list(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]domain.InvocationID, 0, len(reservations))
	for _, r := range reservations {
		ids = append(ids, r.InvocationID)
	}
	return ids
}

func TestDaemonMemoryListLeftNeverListsWorkThisProcessHolds(t *testing.T) {
	t.Parallel()
	m := newDaemonMemory(t, daemonMemoryBudgetMiB)
	earlier := &DaemonMemory{Store: m.Store, Bound: m.Bound, Now: time.Now}
	if _, err := earlier.TryReserve(t.Context(), daemonWork("earlier", 512)); err != nil {
		t.Fatal(err)
	}
	live, err := m.TryReserve(t.Context(), daemonWork("live", 512))
	if err != nil {
		t.Fatal(err)
	}
	if got := daemonMemoryListed(t, m.ListLeft); !slices.Equal(got, []domain.InvocationID{"earlier"}) {
		t.Fatalf("ListLeft with live work held = %v, want only the earlier process's", got)
	}
	if err := live.Release(t.Context(), errors.New("container still listed")); err != nil {
		t.Fatal(err)
	}
	if got := daemonMemoryListed(t, m.ListLeft); !slices.Contains(got, "live") {
		t.Fatalf("ListLeft after an unproven release = %v, want the kept reservation listed", got)
	}
}

func TestDaemonMemoryRefusedReReservationKeepsAnOpenIDHeld(t *testing.T) {
	t.Parallel()
	m := newDaemonMemory(t, daemonMemoryBudgetMiB)
	if _, err := m.TryReserve(t.Context(), daemonWork("open", 512)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.TryReserve(t.Context(), daemonWork("open", 1024)); err == nil {
		t.Fatal("a re-reservation of an open id at another size was granted")
	}
	if got := daemonMemoryListed(t, m.ListLeft); slices.Contains(got, "open") {
		t.Fatalf("ListLeft after a refused re-reservation = %v, want the held id left out", got)
	}
}

func TestDaemonMemoryListReleasableAddsOnlyHeldRegistries(t *testing.T) {
	t.Parallel()
	m := newDaemonMemory(t, daemonMemoryBudgetMiB)
	for _, work := range []DaemonWork{
		daemonWork("proof-pass-live", 512),
		{Kind: domain.ReservationImageBuild, ID: "image-build-live", Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 512}, VMs: 1},
		{Kind: domain.ReservationImageRegistry, ID: "image-registry-5000", Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 512}, VMs: 1},
	} {
		if _, err := m.TryReserve(t.Context(), work); err != nil {
			t.Fatal(err)
		}
	}
	if got := daemonMemoryListed(t, m.ListLeft); len(got) != 0 {
		t.Fatalf("ListLeft = %v, want none of this process's held work", got)
	}
	if got := daemonMemoryListed(t, m.ListReleasable); !slices.Equal(got, []domain.InvocationID{"image-registry-5000"}) {
		t.Fatalf("ListReleasable = %v, want only the held registry", got)
	}
}

func TestDaemonMemoryReleasesAProvedReservationAfterItsCallerIsCanceled(t *testing.T) {
	t.Parallel()
	m := newDaemonMemory(t, daemonMemoryBudgetMiB)
	r, err := m.TryReserve(t.Context(), daemonWork("pass", 512))
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.Release(canceled, nil); err != nil {
		t.Fatalf("release under a canceled context = %v", err)
	}
	if openReservation(t, m, "pass") {
		t.Fatal("a proved release under a canceled context kept the reservation")
	}
}

func TestNewDaemonWorkIDKeepsTwoInstancesApart(t *testing.T) {
	t.Parallel()
	first, err := NewDaemonWorkID("image-build")
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewDaemonWorkID("image-build")
	if err != nil {
		t.Fatal(err)
	}
	if first == second || !strings.HasPrefix(string(first), "image-build-") || !strings.HasPrefix(string(second), "image-build-") {
		t.Fatalf("ids = %q, %q; want two distinct ids named for the work", first, second)
	}
}

func TestDaemonMemoryClearWaitsRemovesAnEarlierProcesssWaits(t *testing.T) {
	t.Parallel()
	m := newDaemonMemory(t, daemonMemoryBudgetMiB)
	if err := m.Store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordDaemonLaunchWait(t.Context(), "left-waiter", time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	if found, _ := waiting(t, m, "left-waiter"); !found {
		t.Fatal("the fixture recorded no wait")
	}
	if err := m.ClearWaits(t.Context()); err != nil {
		t.Fatal(err)
	}
	if found, _ := waiting(t, m, "left-waiter"); found {
		t.Fatal("ClearWaits left an earlier process's wait")
	}
}

// TestDaemonMemoryWaitLeavesTheOrderWhenRefusedForGood: a waiter the budget
// later refuses for good, lowered below its size while it waits, returns the
// refusal and removes its wait, which would otherwise hold back every task
// launch until its lease lapsed.
func TestDaemonMemoryWaitLeavesTheOrderWhenRefusedForGood(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := newDaemonMemory(t, daemonMemoryBudgetMiB)
		if _, err := m.TryReserve(t.Context(), daemonWork("holder", 3072)); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := m.Wait(t.Context(), daemonWork("waiter", 2048))
			done <- err
		}()
		time.Sleep(time.Minute)
		synctest.Wait()
		if found, _ := waiting(t, m, "waiter"); !found {
			t.Fatal("the waiter recorded no wait")
		}
		recordBudget(t, m.Store, 1024)
		var never *domain.LaunchNeverFitsError
		if err := <-done; !errors.As(err, &never) {
			t.Fatalf("waiter under a lowered budget = %v, want a never-fits refusal", err)
		}
		if found, _ := waiting(t, m, "waiter"); found {
			t.Fatal("a waiter refused for good left its wait")
		}
	})
}
