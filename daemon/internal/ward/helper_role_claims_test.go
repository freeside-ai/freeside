package ward

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestHelperRoleStartAttachedReplacesThePlainStartAndFailsAsAStart(t *testing.T) {
	t.Parallel()
	n := helperRoleTestName
	t.Run("replaces", func(t *testing.T) {
		t.Parallel()
		fx, ops, role := newHelperRoleTest(t)
		role.startAttached = func(ctx context.Context) error {
			fx.rt.mu.Lock()
			fx.rt.record("start-attached")
			fx.rt.mu.Unlock()
			return fx.rt.StartContainer(ctx, n)
		}
		if err := ops.runHelperRole(t.Context(), role); err != nil {
			t.Fatalf("runHelperRole = %v, want success", err)
		}
		want := []string{
			"create-container " + n, "inspect " + n, "start-attached", "start-container " + n, "after-start",
			"inspect " + n, "inspect " + n, "read-proof", "check-proof",
			"delete-container " + n, "list-containers",
		}
		if !slices.Equal(fx.rt.calls, want) {
			t.Errorf("calls = %q, want %q", fx.rt.calls, want)
		}
	})
	t.Run("failure", func(t *testing.T) {
		t.Parallel()
		fx, ops, role := newHelperRoleTest(t)
		injected := errors.New("injected")
		wrapped := errors.New("wrapped")
		role.wrapRuntimeFailure = func(err error) error { return fmt.Errorf("%w: %w", wrapped, err) }
		role.startAttached = func(context.Context) error { return injected }
		err := ops.runHelperRole(t.Context(), role)
		var cf *ConformanceFailure
		if !errors.Is(err, wrapped) || !errors.As(err, &cf) || cf.Check != CheckControlPlaneIsolation || !errors.Is(cf.Err, injected) {
			t.Errorf("error = %v, want the wrapped %s start failure caused by the injected error", err, CheckControlPlaneIsolation)
		}
		if fx.rt.callIndex("start-container "+n) >= 0 || fx.rt.callIndex("after-start") >= 0 {
			t.Errorf("a failed attached start still started or ran afterStart: %q", fx.rt.calls)
		}
	})
}
