package cordonhost

import (
	"context"
	"errors"
	"fmt"
	"net"
)

// Holds lists the runs the launcher at socket has that are or may yet be
// alive, for a check on the host itself before its build is replaced (plan
// §5.7, Host states). An empty list with no error says the launcher holds no
// launch. A run that ended isn't listed, whether or not the daemon has read
// its end, since its end and export outlive the launcher. Nor is a device
// something left behind, which isn't a launch, or one of the suite's probes.
//
// build must be the launcher's: a check asks the launcher it's about, so it
// runs from the build installed beside it. The list says nothing of what the
// launcher takes next, so it settles only while the daemon is on another
// build and sends it nothing.
//
// Tier A: the fleet replaces a host's build on an empty list, and a path that
// skips a live run here lets that happen under it. A report that isn't
// complete and names no run is an error, never an empty list.
func Holds(ctx context.Context, socket, build string) ([]string, error) {
	runs, err := askHolds(ctx, socket, build)
	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("cordonhost: ask the launcher: %w", ctx.Err())
	}
	return runs, err
}

func askHolds(ctx context.Context, socket, build string) ([]string, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("cordonhost: connect to the launcher: %w", err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if _, err := exchangeHellos(conn, build); err != nil {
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
