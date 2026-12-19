package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func closedUpkeepStore(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return st
}

func failingUpkeep(st *store.Store, repositoryID int64, starts *int) *engine.ImageUpkeep {
	return &engine.ImageUpkeep{
		Store: st, RepositoryID: repositoryID,
		ReadTip: func(context.Context) (string, error) {
			*starts++
			return "", errors.New("tip unreadable")
		},
	}
}

func runTrigger(t *testing.T, trigger *imageUpkeepTrigger) string {
	t.Helper()
	var logs lockedBuffer
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		trigger.Run(ctx, slog.New(slog.NewTextHandler(&logs, nil)))
	}()
	synctest.Wait()
	cancel()
	<-done
	return logs.String()
}

func TestImageUpkeepTriggerRunsTheStartPassThenTheNewestTip(t *testing.T) {
	t.Parallel()
	st := closedUpkeepStore(t)
	synctest.Test(t, func(t *testing.T) {
		starts := 0
		trigger := newImageUpkeepTrigger(failingUpkeep(st, 42, &starts))
		for _, tip := range []string{"older", "newer"} {
			if err := trigger.tipAdvanced(t.Context(), domain.RepositoryTipObservation{
				RepositoryID: 42, TipSHA: tip,
			}); err != nil {
				t.Fatal(err)
			}
		}
		if err := trigger.tipAdvanced(t.Context(), domain.RepositoryTipObservation{RepositoryID: 7, TipSHA: "x"}); !errors.Is(
			err, domain.ErrRepositoryIdentityMismatch) {
			t.Fatalf("a tip of an unserved repository = %v, want refused", err)
		}
		got := runTrigger(t, trigger)
		if starts != 1 || !strings.Contains(got, "image upkeep start pass failed") ||
			strings.Count(got, "image upkeep tip pass failed") != 1 || !strings.Contains(got, "tip_sha=newer") {
			t.Fatalf("starts = %d, logs:\n%s\nwant one start pass, then one pass at the newer tip", starts, got)
		}
	})
}

func TestScheduledUpkeepPassOfOneRepositoryDoesNotWaitOnAnothers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		reached := make(chan struct{})
		upkeeps := imageUpkeeps{
			{loop: repositoryLoop{Repo: "owner/stuck"}, upkeep: &engine.ImageUpkeep{
				ReadTip: func(context.Context) (string, error) {
					<-release
					return "", errors.New("tip unreadable")
				},
			}},
			{loop: repositoryLoop{Repo: "owner/quick"}, upkeep: &engine.ImageUpkeep{
				ReadTip: func(context.Context) (string, error) {
					close(reached)
					return "", errors.New("tip unreadable")
				},
			}},
		}
		done := make(chan error, 1)
		go func() { done <- upkeeps.runScheduled(t.Context(), slog.New(slog.DiscardHandler)) }()
		synctest.Wait()
		select {
		case <-reached:
		default:
			t.Error("owner/quick's pass waited on owner/stuck's")
		}
		close(release)
		err := <-done
		if err == nil || !strings.Contains(err.Error(), "owner/stuck") || !strings.Contains(err.Error(), "owner/quick") {
			t.Fatalf("runScheduled = %v, want both repositories' failures", err)
		}
	})
}

func TestImageUpkeepTriggerRunsAPassPerWake(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var first, second int
		trigger := newImageUpkeepTrigger(failingUpkeep(nil, 42, &first), failingUpkeep(nil, 43, &second))
		trigger.Wake()
		trigger.Wake()
		got := runTrigger(t, trigger)
		if first != 2 || second != 2 || strings.Count(got, "image upkeep adoption pass failed") != 2 {
			t.Fatalf("starts = %d and %d, logs:\n%s\nwant each repository's start pass and one pass for the wakes",
				first, second, got)
		}
	})
}

func TestImageUpkeepTriggerRunsEachRepositoryApart(t *testing.T) {
	t.Parallel()
	st := closedUpkeepStore(t)
	synctest.Test(t, func(t *testing.T) {
		stuck := &engine.ImageUpkeep{
			Store: st, RepositoryID: 42,
			ReadTip: func(ctx context.Context) (string, error) {
				<-ctx.Done()
				return "", ctx.Err()
			},
		}
		starts := 0
		trigger := newImageUpkeepTrigger(stuck, failingUpkeep(st, 43, &starts))
		if err := trigger.tipAdvanced(t.Context(), domain.RepositoryTipObservation{RepositoryID: 43, TipSHA: "tip"}); err != nil {
			t.Fatal(err)
		}
		got := runTrigger(t, trigger)
		if starts != 1 || !strings.Contains(got, "repository_id=43") ||
			strings.Count(got, "image upkeep tip pass failed") != 1 || strings.Contains(got, "repository_id=42") {
			t.Fatalf("starts = %d, logs:\n%s\nwant repository 43's passes while 42's is stuck", starts, got)
		}
	})
}
