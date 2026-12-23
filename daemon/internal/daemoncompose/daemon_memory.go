package daemoncompose

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

var proofPassSize = runnerio.DefaultLaunchSize(runnerio.LaunchConformance)

const proofPassVMs = 2

const (
	imageBuilderContainerID = "buildkit"
	registryPortLabel       = "ai.freeside.project-image.registry-port"
	registryReservation     = "image-registry-"
)

func recoverDaemonReservations(ctx context.Context, memory *engine.DaemonMemory, containerPath string) error {
	if err := memory.ClearWaits(ctx); err != nil {
		return fmt.Errorf("clear the daemon's memory waits: %w", err)
	}
	return sweepLeftReservations(ctx, memory, containerPath, domain.ReservationImageBuild,
		domain.ReservationImageRegistry, domain.ReservationProofPass, domain.ReservationProbe)
}

func sweepLeftReservations(
	ctx context.Context, memory *engine.DaemonMemory, containerPath string, kinds ...domain.LaunchReservationKind,
) error {
	left, err := memory.ListLeft(ctx)
	if err != nil {
		return fmt.Errorf("list the daemon's memory reservations: %w", err)
	}
	for _, reservation := range left {
		if !slices.Contains(kinds, reservation.Kind) {
			continue
		}
		proof := proveHoldsNoMemory(ctx, containerPath, reservation.Kind, reservation.InvocationID)
		if err := memory.Recovered(reservation.InvocationID).Release(ctx, proof); err != nil {
			return err
		}
	}
	return nil
}

func proveHoldsNoMemory(
	ctx context.Context, containerPath string, kind domain.LaunchReservationKind, reservation domain.InvocationID,
) error {
	containers, err := ward.NewCLIRuntime(cmp.Or(containerPath, "container")).ListContainers(ctx)
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	var holding, unread []string
	for _, container := range containers {
		switch {
		case container.State == ward.StateStopped:
		case holdsReservation(container, kind, reservation):
			holding = append(holding, container.ID)
		case !container.LabelsObserved:
			unread = append(unread, container.ID)
		}
	}
	switch {
	case len(holding) > 0:
		return fmt.Errorf("containers %s still run under the reservation", strings.Join(holding, ", "))
	case len(unread) > 0:
		return fmt.Errorf("containers %s run with no labels reported", strings.Join(unread, ", "))
	default:
		return nil
	}
}

func holdsReservation(
	container ward.ContainerSummary, kind domain.LaunchReservationKind, reservation domain.InvocationID,
) bool {
	if slices.Contains(container.Labels, ward.Label{Key: ward.ReservationLabel, Value: string(reservation)}) {
		return true
	}
	switch kind {
	case domain.ReservationImageBuild, domain.ReservationVerification:
		return container.ID == imageBuilderContainerID
	case domain.ReservationImageRegistry:
		port := strings.TrimPrefix(string(reservation), registryReservation)
		return slices.Contains(container.Labels, ward.Label{Key: registryPortLabel, Value: port})
	case domain.ReservationProofPass, domain.ReservationProbe,
		domain.ReservationExecution, domain.ReservationReview:
		return false
	}
	return false
}

type daemonWorkRunner struct {
	store         *store.Store
	running       *engine.RunningWork
	memory        *engine.DaemonMemory
	containerPath string
	containersOff bool
}

func (d daemonWorkRunner) run(
	ctx context.Context, blocker domain.RestartBlockerKind, work engine.DaemonWork, wait bool,
	fn func(context.Context) error,
) error {
	end, err := d.running.BeginUnlessDraining(ctx, d.store, blocker, engine.ReservationWork(work.ID))
	if err != nil {
		return err
	}
	defer end()
	return d.reserved(ctx, work, wait, fn)
}

func (d daemonWorkRunner) reserved(
	ctx context.Context, work engine.DaemonWork, wait bool, fn func(context.Context) error,
) (err error) {
	if d.containersOff {
		return fn(ctx)
	}
	if err := sweepLeftReservations(ctx, d.memory, d.containerPath, work.Kind); err != nil {
		return err
	}
	reserve := d.memory.TryReserve
	if wait {
		reserve = d.memory.Wait
	}
	reservation, err := reserve(ctx, work)
	if err != nil {
		return err
	}
	defer func() {
		releaseCtx := context.WithoutCancel(ctx)
		var proof error
		if reservation.Held() {
			proof = proveHoldsNoMemory(releaseCtx, d.containerPath, work.Kind, reservation.ID())
		}
		if releaseErr := reservation.Release(releaseCtx, proof); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()
	return fn(reservation.Context(ctx))
}

func reservationRefusedForGood(err error) bool {
	return errors.Is(err, domain.ErrLaunchNeverFits) || errors.Is(err, domain.ErrRuntimeOverheadUnknown)
}
