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

const tailscaledSocket = "/var/run/tailscaled.socket"

const tailscaledStatusURL = "http://local-tailscaled.sock/localapi/v0/status?peers=false"

const tailscaledStatusLimit = 1 << 20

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
