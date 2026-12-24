package daemoncompose

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func (cfg StartOptions) startupLaunchBound() (runnerio.LaunchBound, error) {
	bound, err := cfg.launchBound()
	if err == nil {
		err = RequireManualProjectsFit(cfg.ManualProjects, bound)
	}
	if errors.Is(err, domain.ErrLaunchNeverFits) {
		return runnerio.LaunchBound{}, fmt.Errorf("-memory-budget-mib %d MiB: %w", cfg.MemoryBudgetMiB, err)
	}
	return bound, err
}

func (cfg StartOptions) launchBound() (runnerio.LaunchBound, error) {
	if cfg.MemoryBudgetMiB <= 0 {
		return runnerio.LaunchBound{RuntimeVersion: runnerio.RuntimeNone}, nil
	}
	bound := runnerio.LaunchBound{BudgetMiB: cfg.MemoryBudgetMiB, RuntimeVersion: runnerio.RuntimeNone}
	for _, class := range runnerio.AllLaunchClasses {
		if _, err := policySizeBound(bound).Reservation(runnerio.DefaultLaunchSize(class)); err != nil {
			return runnerio.LaunchBound{}, fmt.Errorf("a default %s launch: %w", class, err)
		}
	}
	return bound, nil
}

func logLaunchBound(logger *slog.Logger, bound runnerio.LaunchBound) {
	if logger == nil || !bound.Budgeted() {
		return
	}
	attrs := []any{"budget_mib", bound.BudgetMiB, "runtime", bound.RuntimeVersion}
	if overhead, ok := runnerio.VMOverheadMiB(bound.RuntimeVersion); ok {
		attrs = append(attrs, "vm_overhead_mib", overhead)
	} else {
		attrs = append(attrs, "vm_overhead_mib", "unrecorded")
	}
	logger.Info("machine capacity", attrs...)
}

func policySizeBound(bound runnerio.LaunchBound) runnerio.LaunchBound {
	if _, ok := runnerio.VMOverheadMiB(bound.RuntimeVersion); !ok {
		return runnerio.LaunchBound{}
	}
	return bound
}
