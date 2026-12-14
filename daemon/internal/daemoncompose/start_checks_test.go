package daemoncompose

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestStartChecksHoldWorkUntilTheyFinish(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openPauseStore(t)
	openCodes := func() []string {
		t.Helper()
		var codes []string
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
			for _, item := range items {
				codes = append(codes, item.HealthDiagnostic.Code)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return codes
	}
	requireOpen := func(when string, want ...string) {
		t.Helper()
		if got := openCodes(); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("%s: open health items %v, want %v", when, got, want)
		}
	}
	gate := func(b *StartupBindings) error {
		return st.Read(ctx, func(tx *store.ReadTx) error {
			return b.ProjectReadinessGate(ctx, tx, "project-widgets")
		})
	}
	if err := convergeExecutionConfiguration(ctx, st, ExecutionHostCheckFailed, "no container", nil); err != nil {
		t.Fatal(err)
	}

	killed := &StartupBindings{}
	if err := killed.checks.begin(ctx, st, true, pauseEpoch); err != nil {
		t.Fatal(err)
	}
	requireOpen("checks running", StartChecksRunningCode)
	if err := gate(killed); !errors.Is(err, domain.ErrProjectNotReady) || !strings.Contains(err.Error(), "start-up checks") {
		t.Fatalf("submission gate while checking = %v, want a refusal naming the start-up checks", err)
	}

	next := &StartupBindings{}
	if err := next.checks.begin(ctx, st, true, pauseEpoch); err != nil {
		t.Fatal(err)
	}
	requireOpen("after a start that never finished", StartChecksRunningCode)
	if err := next.checks.finish(ctx, st, pauseEpoch); err != nil {
		t.Fatal(err)
	}
	requireOpen("checks finished")
	if err := gate(next); err != nil {
		t.Fatalf("submission gate after the checks = %v", err)
	}

	if err := killed.checks.begin(ctx, st, true, pauseEpoch); err != nil {
		t.Fatal(err)
	}
	driverless := &StartupBindings{}
	if err := driverless.checks.begin(ctx, st, false, pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if err := driverless.checks.refuseWhileRunning(); err != nil {
		t.Fatalf("a start without a driver reports checks: %v", err)
	}
	if err := driverless.checks.finish(ctx, st, pauseEpoch); err != nil {
		t.Fatal(err)
	}
	requireOpen("after a start without a driver")
}

func TestUncomposedAuthorityIsRefusedWhileStartChecksRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openPauseStore(t)
	late := &StartupBindings{}
	if err := late.checks.begin(ctx, st, true, pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if late.reviewConfiguration() == "" {
		t.Fatal("an unknown review configuration reads as unset, which accepts any adoption")
	}
	_, err := late.selectedAgents()
	if !errors.Is(err, signet.ErrOperatorSettingUnavailable) || !errors.Is(err, ErrStartChecksRunning) {
		t.Fatalf("agents while checking = %v, want unavailable because of the start-up checks", err)
	}
	_, err = usageOperator{checks: &late.checks}.RefreshUsage(ctx, nil, "pool", pauseEpoch)
	if !errors.Is(err, signet.ErrUsageOperationUnavailable) || !errors.Is(err, ErrStartChecksRunning) {
		t.Fatalf("usage refresh while checking = %v, want unavailable because of the start-up checks", err)
	}
	late.claude.Store(&ClaudeComposition{ReviewConfigurationDigest: "sha256:composed"})
	if got := late.reviewConfiguration(); got != "sha256:composed" {
		t.Fatalf("composed review configuration = %q", got)
	}

	driverless := &StartupBindings{}
	if got := driverless.reviewConfiguration(); got != "" {
		t.Fatalf("review configuration without a driver = %q, want unset", got)
	}
}

func TestWorkflowCannotBindWhileATaskStopCommits(t *testing.T) {
	t.Parallel()
	late := &StartupBindings{}
	committed := false
	if err := late.CommitTaskStop(t.Context(), "task", func() error {
		if late.taskStops.TryLock() {
			late.taskStops.Unlock()
			t.Error("the workflow could bind and launch work for the task being stopped")
		}
		committed = true
		return nil
	}); err != nil || !committed {
		t.Fatalf("stop before the workflow binds: committed %v, err %v", committed, err)
	}
}

func TestSecondDrainLiftChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, drain := newDrainTestStore(t)
	if _, err := drain.Request(ctx); err != nil {
		t.Fatal(err)
	}
	drain.Build = domain.Digest("sha256:" + strings.Repeat("2", 64))
	revision := func() int64 {
		t.Helper()
		var state store.ServerState
		if err := st.Read(ctx, func(tx *store.ReadTx) (err error) {
			state, err = tx.ServerState(ctx)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return state.Revision
	}
	lift := func() {
		t.Helper()
		if err := liftUpdateDrainAtStart(ctx, drain, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}
	}
	lift()
	lifted := revision()
	lift()
	if again := revision(); again != lifted {
		t.Fatalf("second lift moved the revision from %d to %d", lifted, again)
	}
}
