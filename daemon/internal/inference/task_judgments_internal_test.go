package inference

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
)

type stoppedJudgmentDriver struct{ complete func(context.Context) error }

func (d stoppedJudgmentDriver) Complete(ctx context.Context, _ Request, _ Secret) (Response, error) {
	return Response{}, d.complete(ctx)
}

func TestTaskCancellationJudgmentReturnIsNotNativeProof(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		entered, done := make(chan struct{}), make(chan struct{})
		root := filepath.Join(t.TempDir(), "judgments")
		driver := stoppedJudgmentDriver{complete: func(ctx context.Context) error { close(entered); <-ctx.Done(); return ctx.Err() }}
		owned, err := NewTaskJudgments(root, driver)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(WithTaskOwner(t.Context(), "task", "run"))
		go func() { defer close(done); _, _ = owned.Complete(ctx, Request{SiteID: "task-name"}, "") }()
		<-entered
		cancel()
		if err := owned.ConfirmRun(t.Context(), "task", "run"); err == nil {
			t.Fatal("in-flight call confirmed")
		}
		<-done
		restarted, err := NewTaskJudgments(root, driver)
		if err != nil {
			t.Fatal(err)
		}
		if err := restarted.ConfirmRun(t.Context(), "task", "run"); err == nil {
			t.Fatal("plain Complete return invented native-process proof")
		}
	})
}

func TestTaskCancellationJudgmentQueuedBeforeProviderEntry(t *testing.T) {
	t.Parallel()
	owned, err := NewTaskJudgments(filepath.Join(t.TempDir(), "judgments"), stoppedJudgmentDriver{complete: func(context.Context) error { t.Fatal("cancelled task entered provider"); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(WithTaskOwner(t.Context(), "task", "run"))
	cancel()
	if _, err := owned.Complete(ctx, Request{SiteID: "task-name"}, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := owned.ConfirmRun(t.Context(), "task", "run"); err != nil {
		t.Fatal(err)
	}
}

func TestTaskJudgmentsWithoutADriverRefuseCallsAndStillConfirm(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "judgments")
	off, err := NewTaskJudgments(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, ctx := range []context.Context{t.Context(), WithTaskOwner(t.Context(), "task", "run")} {
		if _, err := off.Complete(ctx, Request{SiteID: "task-name"}, ""); err == nil {
			t.Fatal("a journal with no driver made a call")
		}
	}
	if err := off.ConfirmRun(t.Context(), "task", "run"); err != nil {
		t.Fatalf("a run with no records did not confirm: %v", err)
	}
	on, err := NewTaskJudgments(root, provenJudgmentDriver{quiescent: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := on.Complete(WithTaskOwner(t.Context(), "task", "run"), Request{SiteID: "task-name"}, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	restarted, err := NewTaskJudgments(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.ConfirmRun(t.Context(), "task", "run"); err == nil {
		t.Fatal("a restart with judgments off confirmed a judgment the earlier process left unproven")
	}
}

type provenJudgmentDriver struct{ quiescent bool }

func (d provenJudgmentDriver) Complete(context.Context, Request, Secret) (Response, error) {
	return Response{}, context.Canceled
}

func (d provenJudgmentDriver) CompleteAndConfirm(context.Context, Request, Secret) (Response, bool, error) {
	return Response{}, d.quiescent, context.Canceled
}

func TestTaskCancellationJudgmentPersistsConcreteProofAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, quiescent := range []bool{false, true} {
		root := filepath.Join(t.TempDir(), "judgments")
		driver := provenJudgmentDriver{quiescent: quiescent}
		owned, err := NewTaskJudgments(root, driver)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owned.Complete(WithTaskOwner(t.Context(), "task", "run"), Request{SiteID: "task-name"}, ""); err == nil {
			t.Fatal("provider failure was lost")
		}
		restarted, err := NewTaskJudgments(root, driver)
		if err != nil {
			t.Fatal(err)
		}
		if err := restarted.ConfirmRun(t.Context(), "task", "run"); (err == nil) != quiescent {
			t.Fatalf("quiescent=%v, recovered proof=%v", quiescent, err)
		}
		if err := restarted.ConfirmRun(t.Context(), "other-task", "run"); err == nil {
			t.Fatal("recovered proof was retargeted")
		}
	}
}
