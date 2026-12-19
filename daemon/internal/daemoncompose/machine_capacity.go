package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func (cfg StartOptions) startupLaunchBound(
	ctx context.Context, st *store.Store, manualProjects map[domain.ProjectID]engine.ManualInitiator,
) (runnerio.LaunchBound, error) {
	var (
		recordedMiB int
		recorded    bool
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		recordedMiB, recorded, err = tx.MemoryBudget(ctx)
		return err
	}); err != nil {
		return runnerio.LaunchBound{}, err
	}
	source := "-memory-budget-mib"
	if recorded {
		if recordedMiB != cfg.MemoryBudgetMiB && cfg.Logger != nil {
			cfg.Logger.Info("recorded memory budget overrides the declared one",
				"recorded_budget_mib", recordedMiB, "declared_budget_mib", cfg.MemoryBudgetMiB,
				"change_with", "freesided set-memory-budget")
		}
		cfg.MemoryBudgetMiB = recordedMiB
		source = "recorded memory budget (change it with freesided set-memory-budget)"
	}
	bound, err := cfg.launchBound(ctx)
	if err == nil {
		err = RequireManualProjectsFit(manualProjects, bound)
	}
	if errors.Is(err, domain.ErrLaunchNeverFits) {
		return runnerio.LaunchBound{}, fmt.Errorf("%s %d MiB: %w", source, cfg.MemoryBudgetMiB, err)
	}
	return bound, err
}

func (cfg StartOptions) launchBound(ctx context.Context) (runnerio.LaunchBound, error) {
	if cfg.MemoryBudgetMiB <= 0 {
		if cfg.Claude != nil {
			return runnerio.LaunchBound{}, nil
		}
		return runnerio.LaunchBound{RuntimeVersion: runnerio.RuntimeNone}, nil
	}
	bound := runnerio.LaunchBound{BudgetMiB: cfg.MemoryBudgetMiB, RuntimeVersion: runnerio.RuntimeNone}
	usesContainers := cfg.Claude != nil && !cfg.Claude.containersOff
	if usesContainers {
		version, err := ward.NewCLIRuntime(cfg.Claude.ContainerBin).Version(ctx)
		if err != nil {
			return runnerio.LaunchBound{}, err
		}
		bound.RuntimeVersion = version
	}
	for _, class := range runnerio.AllLaunchClasses {
		if _, err := policySizeBound(bound).Reservation(runnerio.DefaultLaunchSize(class)); err != nil {
			return runnerio.LaunchBound{}, fmt.Errorf("a default %s launch: %w", class, err)
		}
	}
	if usesContainers {
		if err := daemonWorkFits(policySizeBound(bound)); err != nil {
			return runnerio.LaunchBound{}, err
		}
	}
	return bound, nil
}

func daemonWorkFits(bound runnerio.LaunchBound) error {
	build, err := engine.BuildReservationSize(nil)
	if err != nil {
		return err
	}
	for _, together := range []struct {
		name string
		work []engine.DaemonWork
	}{
		{"proof pass", []engine.DaemonWork{
			{Kind: domain.ReservationProofPass, ID: "start-check", Size: proofPassSize, VMs: proofPassVMs},
		}},
		{"image build beside its loopback registry", []engine.DaemonWork{
			{Kind: domain.ReservationImageBuild, ID: "start-check", Size: build, VMs: 1},
			{Kind: domain.ReservationImageRegistry, ID: "start-check-registry", Size: projectimage.RegistrySize, VMs: 1},
		}},
	} {
		var sizeMiB, overheadMiB int
		for _, work := range together.work {
			reservation, ok, err := bound.DaemonReservation(work.ID, work.Kind, work.Size, work.VMs)
			if err != nil || !ok {
				return err
			}
			sizeMiB += reservation.MemoryMiB
			overheadMiB += reservation.OverheadMiB
		}
		if sizeMiB+overheadMiB > bound.BudgetMiB {
			return fmt.Errorf("a default %s: %w", together.name, &domain.LaunchNeverFitsError{
				SizeMiB: sizeMiB, OverheadMiB: overheadMiB, BudgetMiB: bound.BudgetMiB,
			})
		}
	}
	return nil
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
