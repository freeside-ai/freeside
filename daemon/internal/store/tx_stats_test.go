package store

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

//go:noinline
func txStatsCallerWrite(ctx context.Context, s *Store) error {
	return s.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.ServerState(ctx)
		return err
	})
}

//go:noinline
func txStatsCallerWriteInternal(ctx context.Context, s *Store) error {
	return s.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.ServerState(ctx)
		return err
	})
}

//go:noinline
func txStatsCallerRead(ctx context.Context, s *Store) error {
	return s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ServerState(ctx)
		return err
	})
}

//go:noinline
func txStatsCallerReadWithRecipeScope(ctx context.Context, s *Store) error {
	return s.ReadWithRecipeScope(ctx, nil, func(tx *ReadTx) error {
		_, err := tx.ServerState(ctx)
		return err
	})
}

//go:noinline
func txStatsCallerReadUsage(ctx context.Context, s *Store) error {
	return s.ReadUsage(ctx, func(*UsageReadTx) error {
		return nil
	})
}

//go:noinline
func txStatsCallerDirectReadCauseRows(ctx context.Context, s *Store) error {
	_, err := s.ReadCauseRows(ctx, "")
	return err
}

//go:noinline
func txStatsCallerDirectReadComprehension(ctx context.Context, s *Store) error {
	return s.ReadComprehension(ctx, func(*ComprehensionReadTx) error {
		return nil
	})
}

//go:noinline
func txStatsCallerDirectReadReadyShare(ctx context.Context, s *Store) error {
	_, err := s.ReadReadyShareRows(ctx, "")
	return err
}

func TestTxStatsRecordsEveryKindAndCallerAttribution(t *testing.T) {
	t.Parallel()
	s := openTemplateStore(t, Options{})
	ctx := t.Context()

	type entry struct {
		kind     TxKind
		wantFunc string
		call     func(context.Context, *Store) error
	}
	entries := []entry{
		{TxKindWrite, "txStatsCallerWrite", txStatsCallerWrite},
		{TxKindWriteInternal, "txStatsCallerWriteInternal", txStatsCallerWriteInternal},
		{TxKindRead, "txStatsCallerRead", txStatsCallerRead},
		{TxKindReadWithRecipeScope, "txStatsCallerReadWithRecipeScope", txStatsCallerReadWithRecipeScope},
		{TxKindReadUsage, "txStatsCallerReadUsage", txStatsCallerReadUsage},
		{TxKindDirectRead, "txStatsCallerDirectReadCauseRows", txStatsCallerDirectReadCauseRows},
		{TxKindDirectRead, "txStatsCallerDirectReadComprehension", txStatsCallerDirectReadComprehension},
		{TxKindDirectRead, "txStatsCallerDirectReadReadyShare", txStatsCallerDirectReadReadyShare},
	}

	const callsPerEntry = 4
	var wg sync.WaitGroup
	errs := make(chan error, len(entries)*callsPerEntry)
	for _, e := range entries {
		for range callsPerEntry {
			wg.Add(1)
			go func(e entry) {
				defer wg.Done()
				if err := e.call(ctx, s); err != nil {
					errs <- err
				}
			}(e)
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	rollbackErr := errors.New("intentional rollback")
	if err := s.Write(ctx, func(*WriteTx) error { return rollbackErr }); !errors.Is(err, rollbackErr) {
		t.Fatalf("rollback write = %v, want %v", err, rollbackErr)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Read(canceledCtx, func(*ReadTx) error { return nil }); err == nil {
		t.Fatal("canceled read succeeded, want begin error")
	}

	for _, kind := range AllTxKinds {
		if !kind.valid() {
			t.Errorf("kind %q reported invalid", kind)
		}
	}
	if TxKind("").valid() {
		t.Error("zero TxKind reported valid")
	}

	snap := s.TxStats()
	byKind := make(map[TxKind]TxKindStats, len(snap.Kinds))
	for _, k := range snap.Kinds {
		byKind[k.Kind] = k
	}
	wantCommitsByKind := map[TxKind]int64{}
	for _, e := range entries {
		wantCommitsByKind[e.kind] += callsPerEntry
	}
	for kind, wantCommits := range wantCommitsByKind {
		got, ok := byKind[kind]
		if !ok {
			t.Fatalf("missing kind %q in snapshot", kind)
		}
		if got.Commits != wantCommits {
			t.Errorf("kind %s commits = %d, want %d", kind, got.Commits, wantCommits)
		}
		if got.Count == 0 || got.Wait.Count == 0 || got.Hold.Count == 0 {
			t.Errorf("kind %s counts = %+v, want nonzero", kind, got)
		}
		if got.Wait.TotalNS == 0 || got.Wait.MaxNS == 0 || got.Hold.TotalNS == 0 || got.Hold.MaxNS == 0 {
			t.Errorf("kind %s durations = wait:%+v hold:%+v, want nonzero totals and max", kind, got.Wait, got.Hold)
		}
		if len(got.Wait.Quantiles) != 3 || len(got.Hold.Quantiles) != 3 {
			t.Errorf("kind %s quantile lengths = (%d, %d), want (3, 3)", kind, len(got.Wait.Quantiles), len(got.Hold.Quantiles))
		}
	}
	if byKind[TxKindWrite].Rollbacks != 1 {
		t.Errorf("write rollbacks = %d, want 1", byKind[TxKindWrite].Rollbacks)
	}
	if byKind[TxKindRead].BeginErrors != 1 {
		t.Errorf("read begin_errors = %d, want 1", byKind[TxKindRead].BeginErrors)
	}
	if byKind[TxKindRead].Count != callsPerEntry {
		t.Errorf("read count = %d, want %d (ReadWithRecipeScope must not double-count as read)", byKind[TxKindRead].Count, callsPerEntry)
	}
	if byKind[TxKindReadWithRecipeScope].Count != callsPerEntry {
		t.Errorf("read_with_recipe_scope count = %d, want %d", byKind[TxKindReadWithRecipeScope].Count, callsPerEntry)
	}

	callerNames := make(map[string]int64, len(snap.TopCallers))
	for _, caller := range snap.TopCallers {
		callerNames[caller.Function] += caller.Count
	}
	for _, e := range entries {
		matched := false
		for fn, count := range callerNames {
			if strings.HasSuffix(fn, "."+e.wantFunc) && count == callsPerEntry {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("caller attribution missing %s with count %d; got callers %+v", e.wantFunc, callsPerEntry, snap.TopCallers)
		}
	}

	held := make(chan struct{})
	release := make(chan struct{})
	holderDone := make(chan error, 1)
	waiterDone := make(chan error, 1)
	go func() {
		holderDone <- s.Write(ctx, func(*WriteTx) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	go func() {
		waiterDone <- s.Read(ctx, func(*ReadTx) error { return nil })
	}()
	for s.DBStats().WaitCount == 0 {
		select {
		case err := <-waiterDone:
			close(release)
			holderErr := <-holderDone
			t.Fatalf("second transaction completed without pool wait (waiter=%v, holder=%v, WaitCount=0)", err, holderErr)
		default:
			runtime.Gosched()
		}
	}
	close(release)
	if err := <-holderDone; err != nil {
		t.Fatal(err)
	}
	if err := <-waiterDone; err != nil {
		t.Fatal(err)
	}
}

func TestTxStatsCapsCallerCardinalityWithOverflow(t *testing.T) {
	t.Parallel()
	s := openTemplateStore(t, Options{})
	s.txStats.maxCallers = 2
	s.txStats.topK = 2
	ctx := t.Context()

	noop := func(*ReadTx) error { return nil }
	if err := s.Read(ctx, noop); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(ctx, noop); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(ctx, noop); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(ctx, noop); err != nil {
		t.Fatal(err)
	}

	snap := s.TxStats()
	if len(snap.TopCallers) != 2 {
		t.Fatalf("top_callers len = %d, want 2", len(snap.TopCallers))
	}
	if snap.CallerOverflow == nil {
		t.Fatal("caller_overflow = nil, want non-nil overflow bucket")
	}
	if snap.CallerOverflow.Count != 2 {
		t.Fatalf("caller_overflow count = %d, want 2", snap.CallerOverflow.Count)
	}
	total := snap.CallerOverflow.Count
	for _, c := range snap.TopCallers {
		total += c.Count
	}
	if total != 4 {
		t.Fatalf("total attributed calls = %d, want 4", total)
	}
}

func TestTxStatsOmitsSQLArguments(t *testing.T) {
	t.Parallel()
	s := openTemplateStore(t, Options{})
	ctx := t.Context()
	const sentinel = "SENTINEL_SECRET_SQL_ARG_4673"

	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID:          domain.DeviceID("dev-" + sentinel),
			DisplayName: sentinel,
			Status:      domain.DeviceActive,
			PairedAt:    time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			Scope:       domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatal(err)
	}

	body, err := json.Marshal(s.TxStats())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), sentinel) {
		t.Fatalf("TxStats JSON leaked sentinel SQL argument: %s", body)
	}
}
