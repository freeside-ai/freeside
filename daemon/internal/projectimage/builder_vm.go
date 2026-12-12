package projectimage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const builderContainerID = "buildkit"

var BuilderSize = proofSize

var RegistrySize = runnerio.ContainerSize{CPUs: 4, MemoryMiB: 1024}

var ErrContainerAbsenceUnproven = errors.New("project-image container absence is unproven")

type RegistryMemory interface {
	Reserve(ctx context.Context, port int) error
	Release(ctx context.Context, port int) error
}

const builderTurnLease = "builder.lock"

type TurnBusy func() (resume func(), err error)

type turnBusyKey struct{}

func WithTurnBusy(ctx context.Context, busy TurnBusy) context.Context {
	return context.WithValue(ctx, turnBusyKey{}, busy)
}

func turnBusy(ctx context.Context) TurnBusy {
	if busy, ok := ctx.Value(turnBusyKey{}).(TurnBusy); ok && busy != nil {
		return busy
	}
	return waitForLease
}

func announceTurnWait(busy TurnBusy, output io.Writer) TurnBusy {
	return func() (func(), error) {
		resume, err := busy()
		if err == nil && output != nil {
			_, _ = fmt.Fprintln(output, "waiting for another build on this host to finish with the image builder")
		}
		return resume, err
	}
}

func (a appleBackend) acquireBuilderTurn(ctx context.Context) (func() error, error) {
	dir, err := a.leaseDir()
	if err != nil {
		return nil, err
	}
	return acquireHostLease(ctx, filepath.Join(dir, builderTurnLease), "the image builder turn", turnBusy(ctx))
}

func BuilderTurnHeld() (bool, error) {
	return appleBackend{}.builderTurnHeld()
}

func (a appleBackend) builderTurnHeld() (bool, error) {
	dir, err := a.leaseDir()
	if err != nil {
		return false, err
	}
	return hostLeaseHeld(filepath.Join(dir, builderTurnLease), "the image builder turn")
}

func (a appleBackend) startBuilder(ctx context.Context) error {
	report, exists, err := a.inspectContainer(ctx, builderContainerID)
	if err != nil {
		return fmt.Errorf("inspect image builder: %w", err)
	}
	if exists && report.Status.State == "running" {
		return nil
	}
	args := append([]string{"builder", "start"}, ward.SizeArgs(BuilderSize)...)
	output, err := a.runner.Run(ctx, commandSpec{Path: a.containerPath, Args: args})
	if err != nil {
		return errors.Join(runError("start image builder", output, err), a.stopBuilder(context.WithoutCancel(ctx)))
	}
	return nil
}

func (a appleBackend) stopBuilder(ctx context.Context) error {
	report, exists, err := a.inspectContainer(ctx, builderContainerID)
	if err == nil && exists && report.Status.State != "stopped" {
		output, stopErr := a.runner.Run(ctx, commandSpec{
			Path: a.containerPath, Args: []string{"builder", "stop"},
		})
		if stopErr != nil {
			err = runError("stop image builder", output, stopErr)
		} else {
			report, exists, err = a.inspectContainer(ctx, builderContainerID)
		}
	}
	if err == nil && exists && report.Status.State != "stopped" {
		err = fmt.Errorf("image builder is %q after its stop", report.Status.State)
	}
	if err != nil {
		return errors.Join(ErrContainerAbsenceUnproven, fmt.Errorf("prove the image builder stopped: %w", err))
	}
	return nil
}

func RecoverBuild(ctx context.Context, containerPath string, reservation domain.InvocationID) error {
	path, err := resolveExecutable(containerPath, "container")
	if err != nil {
		return errors.Join(ErrContainerAbsenceUnproven, err)
	}
	return (appleBackend{containerPath: path, runner: execRunner{}}).recoverBuild(ctx, reservation)
}

const recoverBuildTimeout = 2 * time.Minute

func (a appleBackend) recoverBuild(ctx context.Context, reservation domain.InvocationID) error {
	releaseTurn, err := a.acquireBuilderTurn(ctx)
	if err != nil {
		return errors.Join(ErrContainerAbsenceUnproven, err)
	}
	bounded, cancel := context.WithTimeoutCause(ctx, recoverBuildTimeout,
		fmt.Errorf("recovery of build %s ran past its %s bound", reservation, recoverBuildTimeout))
	defer cancel()
	err = a.stopBuilder(bounded)
	if releaseErr := releaseTurn(); releaseErr != nil {
		err = errors.Join(err, ErrContainerAbsenceUnproven, fmt.Errorf("release the image builder turn: %w", releaseErr))
	}
	var labeled []string
	if err == nil && bounded.Err() == nil {
		labeled, err = a.labeledContainers(bounded, ward.ReservationLabel, string(reservation))
	}
	if err == nil {
		for _, id := range labeled {
			if bounded.Err() != nil {
				break
			}
			output, deleteErr := a.runner.Run(bounded, commandSpec{
				Path: a.containerPath, Args: []string{"delete", "--force", id},
			})
			if deleteErr != nil && (bounded.Err() != nil || !containerDeletionAbsent(output, id)) {
				err = errors.Join(err, runError("delete container "+id+" left by build "+string(reservation), output, deleteErr))
			}
		}
	}
	if err == nil && len(labeled) > 0 && bounded.Err() == nil {
		var left []string
		if left, err = a.labeledContainers(bounded, ward.ReservationLabel, string(reservation)); err == nil && len(left) > 0 {
			err = fmt.Errorf("containers %s left by build %s remain after their deletion",
				strings.Join(left, ", "), reservation)
		}
	}
	if bounded.Err() != nil {
		err = errors.Join(context.Cause(bounded), err)
	}
	if err != nil && !errors.Is(err, ErrContainerAbsenceUnproven) {
		err = errors.Join(ErrContainerAbsenceUnproven, err)
	}
	return err
}

func RegistryHoldsNoMemory(ctx context.Context, containerPath string, port int) (bool, error) {
	path, err := resolveExecutable(containerPath, "container")
	if err != nil {
		return false, err
	}
	reports, err := (appleBackend{containerPath: path, runner: execRunner{}}).
		labeledReports(ctx, registryPortLabel, strconv.Itoa(port))
	if err != nil {
		return false, err
	}
	for _, report := range reports {
		if report.Status.State != "stopped" {
			return false, nil
		}
	}
	return true, nil
}

func (a appleBackend) labeledContainers(ctx context.Context, key, value string) ([]string, error) {
	reports, err := a.labeledReports(ctx, key, value)
	ids := make([]string, 0, len(reports))
	for _, report := range reports {
		ids = append(ids, report.ID)
	}
	return ids, err
}

func (a appleBackend) labeledReports(ctx context.Context, key, value string) ([]containerInspect, error) {
	output, runErr := a.runner.Run(ctx, commandSpec{
		Path: a.containerPath, Args: []string{"list", "--all", "--format", "json"},
	})
	if runErr != nil {
		return nil, runError("list containers", output, runErr)
	}
	var reports []containerInspect
	if err := decodeStrictJSON(output.bytes, &reports); err != nil {
		return nil, fmt.Errorf("decode container list: %w", err)
	}
	var labeled []containerInspect
	for _, listed := range reports {
		if !validContainerID(listed.ID) || listed.Configuration.ID != listed.ID {
			return nil, fmt.Errorf("container list returned invalid container identity %q", listed.ID)
		}
		if err := ctx.Err(); err != nil {
			return nil, context.Cause(ctx)
		}
		report, exists, err := a.inspectContainer(ctx, listed.ID)
		if err != nil {
			return nil, err
		}
		if exists && report.Configuration.Labels[key] == value {
			labeled = append(labeled, report)
		}
	}
	return labeled, nil
}

func absenceUnproven(err error) error {
	if err == nil {
		return nil
	}
	return errors.Join(ErrContainerAbsenceUnproven, err)
}

func RegistryReservationID(port int) domain.InvocationID {
	return domain.InvocationID("image-registry-" + strconv.Itoa(port))
}

func registryContext(ctx context.Context, port int) context.Context {
	return ward.WithLaunchReservation(ctx, RegistryReservationID(port))
}

func (a appleBackend) reserveRegistry(ctx context.Context, port int) error {
	if a.registryMemory == nil {
		return nil
	}
	if err := a.registryMemory.Reserve(ctx, port); err != nil {
		return fmt.Errorf("reserve memory for the loopback registry on port %d: %w", port, err)
	}
	return nil
}

func (a appleBackend) releaseRegistry(ctx context.Context, port int) error {
	if a.registryMemory == nil {
		return nil
	}
	if err := a.registryMemory.Release(ctx, port); err != nil {
		return fmt.Errorf("release memory for the loopback registry on port %d: %w", port, err)
	}
	return nil
}

func ContainersHoldingMemory(ctx context.Context, containerPath string, reservation domain.InvocationID) ([]string, error) {
	path, err := resolveExecutable(containerPath, "container")
	if err != nil {
		return nil, err
	}
	reports, err := (appleBackend{containerPath: path, runner: execRunner{}}).
		labeledReports(ctx, ward.ReservationLabel, string(reservation))
	if err != nil {
		return nil, err
	}
	var holding []string
	for _, report := range reports {
		if report.Status.State != "stopped" {
			holding = append(holding, report.ID)
		}
	}
	return holding, nil
}
