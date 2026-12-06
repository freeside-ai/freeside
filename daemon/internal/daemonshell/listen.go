package daemonshell

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	osexec "os/exec"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

var (
	tailscaleIPv4 = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleIPv6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

const tailscaleIPTimeout = 5 * time.Second

var ErrTailscaleAddressAbsent = errors.New("the Tailscale address is not assigned to this host")

func ListenPrivileged(addr string) (net.Listener, error) {
	return ListenPrivilegedReading(addr, ReadTailscaleIPs)
}

func ListenPrivilegedReading(addr string, tailscaleIPs func() ([]netip.Addr, error)) (net.Listener, error) {
	return listenPrivilegedWith(
		addr,
		func(network string, resolved *net.TCPAddr) (net.Listener, error) {
			return net.ListenTCP(network, resolved)
		},
		tailscaleIPs,
	)
}

func listenPrivilegedWith(
	addr string,
	bind func(string, *net.TCPAddr) (net.Listener, error),
	tailscaleIPs func() ([]netip.Addr, error),
) (net.Listener, error) {
	resolved, err := ResolveListenAddress(addr, tailscaleIPs)
	if err != nil {
		return nil, err
	}
	network := "tcp6"
	if resolved.IP.To4() != nil {
		network = "tcp4"
	}
	listener, err := bind(network, resolved)
	if err != nil {
		return nil, fmt.Errorf("listen %q: %w", addr, err)
	}
	bound, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !bound.IP.Equal(resolved.IP) {
		_ = listener.Close()
		return nil, fmt.Errorf("listen %q bound unexpected address %q", addr, listener.Addr())
	}
	return listener, nil
}

func ResolveListenAddress(addr string, tailscaleIPs func() ([]netip.Addr, error)) (*net.TCPAddr, error) {
	resolved, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("resolve listen address %q: %w", addr, err)
	}
	if resolved.IP == nil || resolved.IP.IsUnspecified() || resolved.Zone != "" {
		return nil, fmt.Errorf("listen %q resolved to an unsupported address %q", addr, resolved)
	}
	if !resolved.IP.IsLoopback() {
		if !isTailscaleIP(resolved.IP) {
			return nil, fmt.Errorf("listen %q resolved to non-loopback, non-Tailscale address %q", addr, resolved)
		}
		addrs, err := tailscaleIPs()
		if err != nil {
			return nil, fmt.Errorf("query Tailscale addresses for listener %q: %w: %w", addr, ErrTailscaleAddressAbsent, err)
		}
		if !tailscaleOwnsIP(resolved.IP, addrs) {
			return nil, fmt.Errorf("listen %q resolved to address %q not reported by Tailscale: %w",
				addr, resolved, ErrTailscaleAddressAbsent)
		}
	}
	return resolved, nil
}

func loopbackTwinAddr(bound *net.TCPAddr) (*net.TCPAddr, bool) {
	if bound == nil || bound.IP.IsLoopback() {
		return nil, false
	}
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: bound.Port}, true
}

func ListenLoopbackTwin(
	primary net.Listener,
	bind func(string, *net.TCPAddr) (net.Listener, error),
) (net.Listener, error) {
	bound, ok := primary.Addr().(*net.TCPAddr)
	if !ok {
		return nil, fmt.Errorf("primary listener address %q is not a TCP address", primary.Addr())
	}
	twinAddr, ok := loopbackTwinAddr(bound)
	if !ok {
		return nil, nil
	}
	listener, err := bind("tcp4", twinAddr)
	if err != nil {
		return nil, fmt.Errorf("listen loopback twin %q: %w", twinAddr, err)
	}
	loopbackBound, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !loopbackBound.IP.IsLoopback() || loopbackBound.Port != bound.Port {
		_ = listener.Close()
		return nil, fmt.Errorf("loopback twin bound unexpected address %q, want loopback at port %d",
			listener.Addr(), bound.Port)
	}
	return listener, nil
}

func LoopbackTwinListenAddress(address string) (string, bool, error) {
	resolved, err := net.ResolveTCPAddr("tcp", address)
	if err != nil {
		return "", false, fmt.Errorf("resolve listen address %q: %w", address, err)
	}
	twin, ok := loopbackTwinAddr(resolved)
	if !ok {
		return "", false, nil
	}
	return twin.String(), true, nil
}

func ConnectionModeOf(bound net.Addr) (domain.ConnectionMode, error) {
	tcp, ok := bound.(*net.TCPAddr)
	if !ok {
		return "", fmt.Errorf("listener address %q is not a TCP address", bound)
	}
	switch {
	case tcp.IP.IsLoopback():
		return domain.ConnectionLoopback, nil
	case isTailscaleIP(tcp.IP):
		return domain.ConnectionTailscale, nil
	}
	return "", fmt.Errorf("listener address %q is neither loopback nor Tailscale-owned", bound)
}

func isTailscaleIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	return isTailscaleAddr(addr)
}

func ReadTailscaleIPs() ([]netip.Addr, error) {
	socketCtx, cancelSocket := context.WithTimeout(context.Background(), tailscaleIPTimeout)
	addrs, socketErr := readTailscaledIPs(socketCtx, tailscaledSocket, 0)
	cancelSocket()
	if socketErr == nil {
		return addrs, nil
	}
	addrs, cliErr := readTailscaleCLIIPs()
	if cliErr == nil {
		return addrs, nil
	}
	return nil, fmt.Errorf("tailscaled socket %s: %w; %w; run tailscaled as a root system daemon "+
		"(Homebrew: sudo tailscaled install-system-daemon) or install the Tailscale app",
		tailscaledSocket, socketErr, cliErr)
}

func readTailscaleCLIIPs() ([]netip.Addr, error) {
	cli, err := chooseTailscaleCLI(tailscaleCLIPaths)
	if err != nil {
		return nil, fmt.Errorf("tailscale ip: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), tailscaleIPTimeout)
	defer cancel()

	cmd := osexec.CommandContext(ctx, cli, "ip") //nolint:gosec // G204: cli comes only from tailscaleCLIPaths.
	procbound.Bind(cmd, procbound.DefaultWaitDelay)
	defer procbound.Reap(cmd)
	output, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("tailscale ip: %w", ctx.Err())
		}
		return nil, fmt.Errorf("tailscale ip: %w", err)
	}
	return parseTailscaleIPs(string(output))
}

func parseTailscaleIPs(output string) ([]netip.Addr, error) {
	fields := strings.Fields(output)
	if len(fields) == 0 {
		return nil, errors.New("tailscale ip returned no addresses")
	}
	addrs := make([]netip.Addr, 0, len(fields))
	for _, field := range fields {
		addr, err := netip.ParseAddr(field)
		if err != nil || addr.Zone() != "" || !isTailscaleAddr(addr) {
			return nil, fmt.Errorf("tailscale ip returned unsupported address %q", field)
		}
		addrs = append(addrs, addr.Unmap())
	}
	return addrs, nil
}

func tailscaleOwnsIP(ip net.IP, addrs []netip.Addr) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	for _, assigned := range addrs {
		if assigned.Unmap() == addr {
			return true
		}
	}
	return false
}

func isTailscaleAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	return tailscaleIPv4.Contains(addr) || tailscaleIPv6.Contains(addr)
}
