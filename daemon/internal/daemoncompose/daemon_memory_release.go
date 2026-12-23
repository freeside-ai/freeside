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
	ctx context.Context, memory *engine.DaemonMemory, containerPath string,
	reservationID domain.InvocationID,
) (DaemonMemoryRelease, error) {
	report := DaemonMemoryRelease{Reservations: []DaemonMemoryReservation{}}
	if memory == nil {
		return report, errors.New("this daemon tracks no daemon memory reservations")
	}
	left, err := memory.ListLeft(ctx)
	if err != nil {
		return report, fmt.Errorf("list the daemon's memory reservations: %w", err)
	}
	if reservationID != "" {
		var matched []domain.LaunchReservation
		for _, reservation := range left {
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
		left = matched
	}
	for _, reservation := range left {
		row := DaemonMemoryReservation{
			ReservationID: reservation.InvocationID,
			Kind:          reservation.Kind,
			MemoryMiB:     reservation.TotalMiB(),
		}
		proof := proveHoldsNoMemory(ctx, containerPath, reservation.Kind, reservation.InvocationID)
		if err := memory.Recovered(reservation.InvocationID).Release(ctx, proof); err != nil {
			return report, err
		}
		row.Released, row.Reason = proof == nil, flattenProofReason(proof)
		report.Reservations = append(report.Reservations, row)
	}
	return report, nil
}

func flattenProofReason(err error) string {
	if err == nil {
		return ""
	}
	return strings.ReplaceAll(err.Error(), "\n", "; ")
}
