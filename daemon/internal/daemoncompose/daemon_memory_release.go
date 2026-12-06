package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
)

type DaemonMemoryRelease struct {
	Reservations []DaemonMemoryReservation `json:"reservations"`
}

type DaemonMemoryReservation struct {
	ReservationID domain.InvocationID          `json:"reservation_id"`
	Kind          domain.LaunchReservationKind `json:"kind"`
	MemoryMiB     int                          `json:"memory_mib"`
	Released      bool                         `json:"released"`
	Reason        string                       `json:"reason,omitempty"`
}

func releaseDaemonMemory(
	ctx context.Context, memory *engine.DaemonMemory, rebuild *engine.ProjectImageRebuild,
	containerPath string, reservationID domain.InvocationID,
) (DaemonMemoryRelease, error) {
	report := DaemonMemoryRelease{Reservations: []DaemonMemoryReservation{}}
	if memory == nil {
		return report, errors.New("this daemon tracks no daemon memory reservations")
	}
	releasable, err := memory.ListReleasable(ctx)
	if err != nil {
		return report, fmt.Errorf("list the daemon's memory reservations: %w", err)
	}
	if reservationID != "" {
		var matched []domain.LaunchReservation
		for _, reservation := range releasable {
			if reservation.InvocationID == reservationID {
				matched = append(matched, reservation)
				break
			}
		}
		if len(matched) == 0 {
			return report, fmt.Errorf(
				"reservation %q is not one this command can release: it must be an open daemon reservation that no running work holds",
				reservationID)
		}
		releasable = matched
	}
	for _, reservation := range releasable {
		row := DaemonMemoryReservation{
			ReservationID: reservation.InvocationID,
			Kind:          reservation.Kind,
			MemoryMiB:     reservation.TotalMiB(),
		}
		switch reservation.Kind {
		case domain.ReservationImageBuild:
			outcome, err := rebuild.RecoverLeftBuild(ctx, reservation.InvocationID)
			if errors.Is(err, engine.ErrLeftBuildNotFound) && reservationID == "" {
				continue
			}
			if err != nil {
				return report, err
			}
			switch {
			case outcome.Released:
				row.Released = true
			case outcome.Busy:
				row.Reason = engine.ErrProjectImageBuilderBusy.Error()
			default:
				row.Reason = flattenProofReason(outcome.ProofErr)
			}
		case domain.ReservationImageRegistry:
			settled, err := releaseLeftRegistry(ctx, memory, rebuild, containerPath, reservation)
			if err != nil {
				return report, err
			}
			row = settled
		case domain.ReservationProofPass, domain.ReservationProbe:
			checked, _ := proveLeftNonBuildReservation(ctx, containerPath, reservation)
			if err := memory.Recovered(reservation.InvocationID).Release(ctx, checked.err); err != nil {
				return report, err
			}
			if checked.err == nil {
				row.Released = true
			} else {
				row.Reason = flattenProofReason(checked.err)
			}
		case domain.ReservationExecution, domain.ReservationReview, domain.ReservationVerification:
			return report, fmt.Errorf("reservation %q has run kind %s, which cannot be released as daemon memory",
				reservation.InvocationID, reservation.Kind)
		}
		report.Reservations = append(report.Reservations, row)
	}
	return report, nil
}

func releaseLeftRegistry(
	ctx context.Context, memory *engine.DaemonMemory, rebuild *engine.ProjectImageRebuild,
	containerPath string, reservation domain.LaunchReservation,
) (DaemonMemoryReservation, error) {
	row := DaemonMemoryReservation{
		ReservationID: reservation.InvocationID,
		Kind:          reservation.Kind,
		MemoryMiB:     reservation.TotalMiB(),
	}
	err := rebuild.WithExclusiveBuildGate(func() error {
		checked, _ := proveLeftNonBuildReservation(ctx, containerPath, reservation)
		if checked.running {
			row.Reason = "loopback registry container is still running"
			return nil
		}
		if err := memory.Recovered(reservation.InvocationID).Release(ctx, checked.err); err != nil {
			return err
		}
		if checked.err == nil {
			row.Released = true
		} else {
			row.Reason = flattenProofReason(checked.err)
		}
		return nil
	})
	if errors.Is(err, engine.ErrProjectImageBuilderBusy) {
		row.Reason = engine.ErrProjectImageBuilderBusy.Error()
		return row, nil
	}
	return row, err
}

func flattenProofReason(err error) string {
	if err == nil {
		return ""
	}
	return strings.ReplaceAll(err.Error(), "\n", "; ")
}
