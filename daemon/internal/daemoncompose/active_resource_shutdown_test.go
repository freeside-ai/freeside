package daemoncompose

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestActiveResourceRunWakesForNewReadyItem(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	observed := make(chan struct{}, 1)
	reconciler := ActiveResourceReconciler{
		Store: st,
		Pull: func(context.Context, string, int) (publish.PullObservation, error) {
			select {
			case observed <- struct{}{}:
			default:
			}
			return exactPull("open", false), nil
		},
		Now: func() time.Time { return time.Now().UTC() },
	}

	const (
		defaultInterval  = 10 * time.Second
		operatorInterval = 10 * time.Millisecond
	)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- reconciler.Run(ctx, defaultInterval, operatorInterval, slog.New(slog.DiscardHandler))
	}()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Error("Run did not stop after cancellation")
		}
	}()

	time.Sleep(20 * time.Millisecond)
	capturedRunWithCriterion(t, st, "run-wake-ready", "item-wake-ready", domain.CompletionBoundPRMerged, nil)
	select {
	case <-observed:
	case <-time.After(defaultInterval / 2):
		t.Fatal("new ready item waited for the idle cadence")
	}
}

func TestActiveResourceRunStopsOnAFailedPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ran := make(chan error, 1)
		go func() {
			ran <- ActiveResourceReconciler{}.Run(ctx, DefaultActiveResourceInterval, OperatorActiveResourceInterval, nil)
		}()
		synctest.Wait()
		select {
		case err := <-ran:
			if err == nil || !strings.Contains(err.Error(), "not fully configured") {
				t.Fatalf("Run = %v; want the unconfigured pass's error", err)
			}
		default:
			cancel()
			t.Fatalf("Run kept running after a failed pass; it returned %v once canceled", <-ran)
		}
	})
}
