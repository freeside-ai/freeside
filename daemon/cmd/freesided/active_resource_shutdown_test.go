package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func idleActiveResourceReconciler(t *testing.T) daemoncompose.ActiveResourceReconciler {
	t.Helper()
	return daemoncompose.ActiveResourceReconciler{
		Store: schedTestStore(t),
		Pull: func(context.Context, string, int) (publish.PullObservation, error) {
			return publish.PullObservation{}, errors.New("no ready item should reach an observer")
		},
		Now: func() time.Time { return time.Now().UTC() },
	}
}

func runIdlePasses(t *testing.T, level string) []map[string]string {
	t.Helper()
	var out bytes.Buffer
	logger, err := newLogger(&out, level)
	if err != nil {
		t.Fatalf("newLogger(%q): %v", level, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	reconciler := idleActiveResourceReconciler(t)
	go func() { done <- reconciler.Run(ctx, time.Millisecond, time.Millisecond, logger) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run reported %v for a canceled loop; a clean stop must not "+
				"reach the daemon's fatal channel", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	return logRecords(t, out.String())
}

func TestCancellationStopsTheReconcilerCleanly(t *testing.T) {
	t.Parallel()
	records := runIdlePasses(t, defaultLogLevel)
	if len(recordsWhere(records, "level", "ERROR")) != 0 {
		t.Fatalf("a clean stop logged at error severity: %v", records)
	}
}

func TestDefaultLevelEmitsNoPerPassRecords(t *testing.T) {
	t.Parallel()
	quiet := runIdlePasses(t, defaultLogLevel)
	for _, record := range quiet {
		if strings.Contains(record["msg"], "pass complete") {
			t.Fatalf("the default level emitted a per-pass record: %v", record)
		}
	}
	if len(quiet) > 4 {
		t.Fatalf("got %d records at the default level over many passes, want only lifetime records: %v",
			len(quiet), quiet)
	}

	verbose := runIdlePasses(t, "debug")
	if len(recordsWhere(verbose, "level", "DEBUG")) == 0 {
		t.Fatalf("debug suppressed the per-pass records it exists to enable: %v", verbose)
	}
}

func TestActiveResourceRunUsesOperatorActiveCadence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := schedTestStore(t)
		item := capturedRunWithCriterion(
			t, st, "run-active-cadence", "item-active-cadence",
			domain.CompletionBoundPRMerged, nil,
		)
		var merged atomic.Bool
		reconciler := daemoncompose.ActiveResourceReconciler{
			Store: st,
			Pull: func(context.Context, string, int) (publish.PullObservation, error) {
				if merged.Load() {
					return exactPull("closed", true), nil
				}
				return exactPull("open", false), nil
			},
			Now: func() time.Time { return time.Now().UTC() },
		}

		var out lockedBuffer
		logger, err := newLogger(&out, "debug")
		if err != nil {
			t.Fatal(err)
		}
		const (
			defaultInterval  = 10 * time.Second
			operatorInterval = 10 * time.Millisecond
		)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- reconciler.Run(ctx, defaultInterval, operatorInterval, logger)
		}()
		stop := func() {
			cancel()
			if done == nil {
				return
			}
			if err := <-done; err != nil {
				t.Errorf("Run: %v", err)
			}
			done = nil
		}
		defer stop()

		synctest.Wait()
		passCount := func() int {
			return len(recordsWhere(logRecords(t, out.String()), "msg", "active resource pass complete"))
		}
		baseline := passCount()
		if baseline == 0 {
			t.Fatal("Run did not reconcile immediately")
		}
		for pass := 1; pass <= 3; pass++ {
			synctest.Sleep(operatorInterval - time.Nanosecond)
			if got := passCount(); got != baseline+pass-1 {
				t.Fatalf("passes before operator tick %d = %d, want %d", pass, got, baseline+pass-1)
			}
			synctest.Sleep(time.Nanosecond)
			if got := passCount(); got != baseline+pass {
				t.Fatalf("passes at operator tick %d = %d, want %d", pass, got, baseline+pass)
			}
		}
		if got := readActiveItem(t, st, item.ID); got.ItemVersion != item.ItemVersion {
			t.Fatalf("unchanged active passes changed item version to %d, want %d",
				got.ItemVersion, item.ItemVersion)
		}
		if facts := activePullFacts(t, st, 424242, 450); len(facts) != 1 {
			t.Fatalf("unchanged active passes recorded %d pull facts, want 1: %+v", len(facts), facts)
		}
		assertNoActiveCompletion(t, st, item)

		merged.Store(true)
		synctest.Sleep(operatorInterval)
		if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusResolved {
			t.Fatalf("item status after merge tick = %s, want resolved", got.Status)
		}
		completedPasses := passCount()
		if completedPasses != baseline+4 {
			t.Fatalf("passes after merge tick = %d, want %d", completedPasses, baseline+4)
		}

		synctest.Sleep(3 * operatorInterval)
		if got := passCount(); got != completedPasses {
			t.Fatalf("passes after cadence release = %d, want %d", got, completedPasses)
		}
		stop()

		if facts := activePullFacts(t, st, 424242, 450); len(facts) != 2 || facts[0].Merged || !facts[1].Merged {
			t.Fatalf("completion pull facts = %+v, want one open and one merged", facts)
		}
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			completion, err := tx.GetWorkUnitCompletion(
				t.Context(), domain.WorkUnitIDForRun(*item.Subject.RunID),
			)
			if err != nil {
				return err
			}
			if completion.MergeCommitSHA != "deadbeef" {
				t.Fatalf("completion = %+v", completion)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		records := logRecords(t, out.String())
		if engaged := recordsWhere(records, "msg", "operator-active cadence engaged"); len(engaged) != 1 {
			t.Fatalf("engaged records = %v, want exactly one", engaged)
		}
		if released := recordsWhere(records, "msg", "operator-active cadence released"); len(released) != 1 {
			t.Fatalf("released records = %v, want exactly one", released)
		}
		passes := recordsWhere(records, "msg", "active resource pass complete")
		if len(passes) < 4 {
			t.Fatalf("pass records = %v, want startup, unchanged, and completion passes", passes)
		}
		for _, record := range passes {
			if record["level"] != "DEBUG" {
				t.Fatalf("per-pass record escaped debug level: %v", record)
			}
		}
	})
}
