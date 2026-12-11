package cordonhost

import (
	"context"
	"errors"
	"fmt"
	"net"
)

func Holds(ctx context.Context, socket, launcherBuild string) ([]string, error) {
	runs, err := askHolds(ctx, socket, launcherBuild)
	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("cordonhost: ask the launcher: %w", ctx.Err())
	}
	return runs, err
}

func askHolds(ctx context.Context, socket, launcherBuild string) ([]string, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("cordonhost: connect to the launcher: %w", err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if _, err := exchangeHellos(conn, launcherBuild); err != nil {
		return nil, err
	}
	if err := writeFrame(conn, frame{Kind: kindLeftovers}); err != nil {
		return nil, err
	}
	f, err := readFrame(conn, false)
	if err != nil {
		return nil, err
	}
	if f.Kind != kindReply {
		return nil, fmt.Errorf("%w: the launcher sent a %s frame", ErrProtocol, f.Kind)
	}
	left, err := leftoversOf(f.Reply)
	if err != nil {
		return nil, err
	}
	if !left.Complete && len(left.Runs) == 0 {
		return nil, errors.New("cordonhost: the launcher couldn't read everything on its host")
	}
	return left.Runs, nil
}
