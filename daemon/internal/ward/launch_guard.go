package ward

import (
	"context"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type launchReservationKey struct{}

func WithLaunchReservation(ctx context.Context, id domain.InvocationID) context.Context {
	return context.WithValue(ctx, launchReservationKey{}, id)
}

func LaunchReservationFrom(ctx context.Context) (domain.InvocationID, bool) {
	id, ok := ctx.Value(launchReservationKey{}).(domain.InvocationID)
	return id, ok && id != ""
}

const ReservationLabel = "ai.freeside.reservation"

func ReservationLabelArgs(ctx context.Context) []string {
	id, ok := LaunchReservationFrom(ctx)
	if !ok {
		return nil
	}
	return []string{"--label", ReservationLabel + "=" + string(id)}
}
