package daemoncompose

import (
	"bytes"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestLaunchBoundOfAComposition(t *testing.T) {
	t.Parallel()
	bound, err := StartOptions{MemoryBudgetMiB: 4096}.launchBound(t.Context())
	if err != nil || bound != (ward.LaunchBound{BudgetMiB: 4096, RuntimeVersion: ward.RuntimeNone}) {
		t.Fatalf("scenario bound = %+v, %v", bound, err)
	}
	if _, err := (StartOptions{MemoryBudgetMiB: 1024}).launchBound(t.Context()); !errors.Is(err, domain.ErrLaunchNeverFits) {
		t.Fatalf("1024 MiB bound = %v, want a never-fits refusal", err)
	}
	bound, err = StartOptions{}.launchBound(t.Context())
	if err != nil || bound != (ward.LaunchBound{RuntimeVersion: ward.RuntimeNone}) {
		t.Fatalf("unbudgeted scenario bound = %+v, %v", bound, err)
	}
	bound, err = StartOptions{Claude: &ClaudeDriverConfig{ContainerBin: "/nonexistent/container"}}.launchBound(t.Context())
	if err != nil || bound.Budgeted() {
		t.Fatalf("unbudgeted bound = %+v, %v", bound, err)
	}
}

func TestPolicySizeBoundSkipsAnUnrecordedRuntime(t *testing.T) {
	t.Parallel()
	known := ward.LaunchBound{BudgetMiB: 4096, RuntimeVersion: "apple-container 1.1.0"}
	if got := policySizeBound(known); got != known {
		t.Fatalf("known runtime bound = %+v", got)
	}
	if got := policySizeBound(ward.LaunchBound{BudgetMiB: 4096, RuntimeVersion: "apple-container 9.9.9"}); got.Budgeted() {
		t.Fatalf("unrecorded runtime bound = %+v, want none", got)
	}
}

func TestStartupLaunchBoundPrefersTheRecordedBudget(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	declared := StartOptions{MemoryBudgetMiB: 4096}
	bound, err := declared.startupLaunchBound(t.Context(), st, nil)
	if err != nil || bound.BudgetMiB != 4096 {
		t.Fatalf("bound with none recorded = %+v, %v; want the declared 4096", bound, err)
	}
	recordBudget := func(budgetMiB int) {
		t.Helper()
		if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			return tx.RecordMemoryBudget(t.Context(), budgetMiB, time.Now().UTC())
		}); err != nil {
			t.Fatal(err)
		}
	}
	recordBudget(8192)
	var logs bytes.Buffer
	declared.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	bound, err = declared.startupLaunchBound(t.Context(), st, nil)
	if err != nil || bound != (ward.LaunchBound{BudgetMiB: 8192, RuntimeVersion: ward.RuntimeNone}) {
		t.Fatalf("bound = %+v, %v; want the recorded 8192", bound, err)
	}
	if line := logs.String(); !strings.Contains(line, "recorded_budget_mib=8192") ||
		!strings.Contains(line, "declared_budget_mib=4096") {
		t.Fatalf("start log = %q, want both budgets", line)
	}
	if bound, err := (StartOptions{}).startupLaunchBound(t.Context(), st, nil); err != nil || bound.BudgetMiB != 8192 {
		t.Fatalf("unbudgeted start bound = %+v, %v; want the recorded 8192", bound, err)
	}

	recordBudget(1024)
	_, err = declared.startupLaunchBound(t.Context(), st, nil)
	if !errors.Is(err, domain.ErrLaunchNeverFits) || !strings.Contains(err.Error(), "freesided set-memory-budget") {
		t.Fatalf("recorded 1024 MiB start = %v, want a never-fits refusal naming the command", err)
	}
	recordBudget(4096)
	projects := map[domain.ProjectID]engine.ManualInitiator{
		"project-big": {PolicyKeys: []domain.PolicyKey{{Key: ward.PolicyWriterMemoryMiB, Value: "8192"}}},
	}
	_, err = (StartOptions{MemoryBudgetMiB: 16384}).startupLaunchBound(t.Context(), st, projects)
	if !errors.Is(err, domain.ErrLaunchNeverFits) || !strings.Contains(err.Error(), "freesided set-memory-budget") ||
		!strings.Contains(err.Error(), "project-big") {
		t.Fatalf("recorded 4096 MiB start with an 8192 MiB project = %v", err)
	}
}

func TestDaemonWorkFitsRefusesABudgetTooSmallForTheDaemonsOwnWork(t *testing.T) {
	t.Parallel()
	pass := proofPassSize.MemoryMiB * proofPassVMs
	build, err := engine.BuildReservationSize(nil)
	if err != nil {
		t.Fatal(err)
	}
	need := max(pass, build.MemoryMiB+projectimage.RegistrySize.MemoryMiB)
	for budget, fits := range map[int]bool{0: true, need - 1: false, need: true} {
		err := daemonWorkFits(ward.LaunchBound{BudgetMiB: budget, RuntimeVersion: ward.RuntimeNone})
		if fits != (err == nil) || (!fits && !errors.Is(err, domain.ErrLaunchNeverFits)) {
			t.Fatalf("budget %d MiB: %v, want fits %t", budget, err, fits)
		}
	}
}
