package daemonshell

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

// tailscaledSocket is where tailscaled serves its local API on macOS when it
// runs as a root system daemon, as Homebrew's and Tailscale's open-source
// tailscaled do (`tailscaled install-system-daemon`). The Tailscale app
// serves no socket here; tailscaleCLIPaths covers it.
const tailscaledSocket = "/var/run/tailscaled.socket"

// tailscaledStatusURL asks for this node's status without its peers, which
// the daemon doesn't need and a large tailnet would make long.
const tailscaledStatusURL = "http://local-tailscaled.sock/localapi/v0/status?peers=false"

// tailscaledStatusLimit bounds the answer; without peers it is a few KiB.
const tailscaledStatusLimit = 1 << 20

// readTailscaledIPs is the gate on asking tailscaled for this host's
// Tailscale addresses over its local API socket. It sends the request only
// when two checks pass for wantUID, root in production: the kernel's
// credentials for the connected peer, which name whoever created the
// listening socket, and the owner of the socket file. A process on the
// daemon's own account, such as a cordoned run on a shared account, can't
// create a listener as root itself, but launchd creates a user agent's
// listening socket as root and gives the file to the agent's account, so
// the file's owner refuses such a socket that the peer check alone would
// pass. Neither check reads the socket's directory: macOS's /var/run is
// root-owned and writable only by root and group daemon, which is what keeps
// a run from putting a socket at that path at all. It starts no program.
func readTailscaledIPs(ctx context.Context, socket string, wantUID uint32) ([]netip.Addr, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, fmt.Errorf("dial %s returned a %T, not a unix connection", socket, conn)
	}
	uid, err := unixPeerUID(unixConn)
	if err != nil {
		return nil, fmt.Errorf("read the server's credentials: %w", err)
	}
	if uid != wantUID {
		return nil, fmt.Errorf("served by uid %d, not uid %d", uid, wantUID)
	}
	if err := socketOwnedBy(socket, wantUID); err != nil {
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return nil, err
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tailscaledStatusURL, nil)
	if err != nil {
		return nil, err
	}
	req.Close = true
	if err := req.Write(conn); err != nil {
		return nil, fmt.Errorf("send the status request: %w", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return nil, fmt.Errorf("read the status answer: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status answered %s", resp.Status)
	}
	var status struct {
		BackendState string
		Self         *struct{ TailscaleIPs []string }
	}
	if err := strictjson.DecodeReaderAllowingUnknownFields(
		resp.Body, &status, strictjson.RejectInvalidUTF8, tailscaledStatusLimit,
	); err != nil {
		return nil, fmt.Errorf("decode the status answer: %w", err)
	}
	if status.BackendState != "Running" {
		return nil, fmt.Errorf("tailscaled is %q, not Running", status.BackendState)
	}
	if status.Self == nil {
		return nil, errors.New("status answer names no node")
	}
	return parseTailscaleIPs(strings.Join(status.Self.TailscaleIPs, "\n"))
}

// socketOwnedBy refuses a path that isn't a socket owned by uid, without
// following a link.
func socketOwnedBy(socket string, uid uint32) error {
	info, err := os.Lstat(socket)
	if err != nil {
		return err
	}
	if info.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%s is not a socket", socket)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s has no owner to check", socket)
	}
	if stat.Uid != uid {
		return fmt.Errorf("%s is owned by uid %d, not uid %d", socket, stat.Uid, uid)
	}
	return nil
}
