package daemoncompose

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestLaunchBoundOfAComposition(t *testing.T) {
	t.Parallel()
	bound, err := StartOptions{MemoryBudgetMiB: 4096}.launchBound()
	if err != nil || bound != (runnerio.LaunchBound{BudgetMiB: 4096, RuntimeVersion: runnerio.RuntimeNone}) {
		t.Fatalf("scenario bound = %+v, %v", bound, err)
	}
	if _, err := (StartOptions{MemoryBudgetMiB: 1024}).launchBound(); !errors.Is(err, domain.ErrLaunchNeverFits) {
		t.Fatalf("1024 MiB bound = %v, want a never-fits refusal", err)
	}
	bound, err = StartOptions{}.launchBound()
	if err != nil || bound != (runnerio.LaunchBound{RuntimeVersion: runnerio.RuntimeNone}) {
		t.Fatalf("unbudgeted scenario bound = %+v, %v", bound, err)
	}
	bound, err = StartOptions{Claude: &ClaudeDriverConfig{ContainerBin: "/nonexistent/container"}}.launchBound()
	if err != nil || bound.Budgeted() {
		t.Fatalf("unbudgeted bound = %+v, %v", bound, err)
	}
}

func TestPolicySizeBoundSkipsAnUnrecordedRuntime(t *testing.T) {
	t.Parallel()
	known := runnerio.LaunchBound{BudgetMiB: 4096, RuntimeVersion: "apple-container 1.1.0"}
	if got := policySizeBound(known); got != known {
		t.Fatalf("known runtime bound = %+v", got)
	}
	if got := policySizeBound(runnerio.LaunchBound{BudgetMiB: 4096, RuntimeVersion: "apple-container 9.9.9"}); got.Budgeted() {
		t.Fatalf("unrecorded runtime bound = %+v, want none", got)
	}
}

func TestStartupLaunchBoundFitsEachProjectsPolicy(t *testing.T) {
	t.Parallel()
	projects := map[domain.ProjectID]engine.ManualInitiator{
		"project-big": {PolicyKeys: []domain.PolicyKey{{Key: runnerio.PolicyWriterMemoryMiB, Value: "8192"}}},
	}
	_, err := StartOptions{MemoryBudgetMiB: 4096, ManualProjects: projects}.startupLaunchBound()
	if !errors.Is(err, domain.ErrLaunchNeverFits) || !strings.Contains(err.Error(), "-memory-budget-mib 4096 MiB") {
		t.Fatalf("4096 MiB start with an 8192 MiB project = %v, want ErrLaunchNeverFits naming the flag", err)
	}
	if bound, err := (StartOptions{MemoryBudgetMiB: 16384, ManualProjects: projects}).startupLaunchBound(); err != nil ||
		bound.BudgetMiB != 16384 {
		t.Fatalf("16384 MiB start = %+v, %v", bound, err)
	}
}
