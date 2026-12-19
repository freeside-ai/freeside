package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var proofPassSize = runnerio.DefaultLaunchSize(runnerio.LaunchConformance)

const proofPassVMs = 2

func recoverDaemonReservations(
	ctx context.Context, memory *engine.DaemonMemory, rebuild *engine.ProjectImageRebuild,
	containerPath string,
) (*engine.ProjectImageRebuild, error) {
	if err := memory.ClearWaits(ctx); err != nil {
		return nil, fmt.Errorf("clear the daemon's memory waits: %w", err)
	}
	if err := sweepLeftReservations(ctx, memory, containerPath, domain.ReservationImageRegistry,
		domain.ReservationProofPass, domain.ReservationProbe); err != nil {
		return nil, err
	}
	if rebuild != nil {
		if err := rebuild.MarkLeftLaneBuilds(ctx, memory.Store); err != nil {
			return nil, err
		}
	} else {
		rebuild = &engine.ProjectImageRebuild{
			Memory: memory,
			RecoverBuild: func(ctx context.Context, id domain.InvocationID) error {
				return projectimage.RecoverBuild(ctx, containerPath, id)
			},
		}
	}
	logger := memory.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	ctx = projectimage.WithTurnBusy(ctx, func() (func(), error) {
		logger.Warn("start is waiting for another build on this host to finish with the image builder, " +
			"to recover a build an earlier daemon left")
		return func() { logger.Info("start's wait for the image builder ended") }, nil
	})
	if err := rebuild.RecoverLeftBuilds(ctx); err != nil {
		return nil, err
	}
	return rebuild, nil
}

type leftReservationProof struct {
	running bool
	err     error
}

func proveLeftNonBuildReservation(
	ctx context.Context, containerPath string, reservation domain.LaunchReservation,
) (leftReservationProof, bool) {
	switch reservation.Kind {
	case domain.ReservationImageRegistry:
		free, err := registryHoldsNoMemory(ctx, containerPath, reservation.InvocationID)
		if err == nil && !free {
			return leftReservationProof{running: true}, true
		}
		return leftReservationProof{err: err}, true
	case domain.ReservationProofPass, domain.ReservationProbe:
		return leftReservationProof{err: proveHoldsNoMemory(ctx, containerPath, reservation.InvocationID)}, true
	case domain.ReservationImageBuild,
		domain.ReservationExecution, domain.ReservationReview, domain.ReservationVerification:
		return leftReservationProof{}, false
	}
	return leftReservationProof{}, false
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
		checked, ok := proveLeftNonBuildReservation(ctx, containerPath, reservation)
		if !ok || checked.running {
			continue
		}
		if err := memory.Recovered(reservation.InvocationID).Release(ctx, checked.err); err != nil {
			return err
		}
	}
	return nil
}

func proveHoldsNoMemory(ctx context.Context, containerPath string, reservation domain.InvocationID) error {
	holding, err := projectimage.ContainersHoldingMemory(ctx, containerPath, reservation)
	if err == nil && len(holding) > 0 {
		err = fmt.Errorf("containers %s still run under the reservation", strings.Join(holding, ", "))
	}
	return err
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
			proof = proveHoldsNoMemory(releaseCtx, d.containerPath, reservation.ID())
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

func registryHoldsNoMemory(ctx context.Context, containerPath string, id domain.InvocationID) (bool, error) {
	port, err := strconv.Atoi(strings.TrimPrefix(string(id), "image-registry-"))
	if err != nil || projectimage.RegistryReservationID(port) != id {
		return false, fmt.Errorf("registry reservation %q names no port", id)
	}
	return projectimage.RegistryHoldsNoMemory(ctx, containerPath, port)
}

type registryMemory struct{ memory *engine.DaemonMemory }

func (r registryMemory) Reserve(ctx context.Context, port int) error {
	_, err := r.memory.TryReserve(ctx, engine.DaemonWork{
		Kind: domain.ReservationImageRegistry, ID: projectimage.RegistryReservationID(port),
		Size: projectimage.RegistrySize, VMs: 1,
	})
	return err
}

func (r registryMemory) Release(ctx context.Context, port int) error {
	return r.memory.Recovered(projectimage.RegistryReservationID(port)).Release(ctx, nil)
}
