package macverify

import (
	"math/rand/v2"
	"net"
	"strconv"
	"syscall"
	"testing"
)

//nolint:paralleltest // Serial: a child another test forks briefly holds this test's sockets, which keeps the port busy.
func TestTCPRoundTripLeavesNoTimeWaitOnThePort(t *testing.T) {
	port := portBelowEphemeralRanges(t)
	if err := tcpRoundTrip(net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err != nil {
		t.Fatal(err)
	}
	if err := bindWithoutReuse(port); err != nil {
		t.Fatalf("a bind of port %d without SO_REUSEADDR after the round trip = %v, want the port left free", port, err)
	}
}

const (
	portBelowEphemeralRangesFirst = 20000
	portBelowEphemeralRangesCount = 10000
	portBelowEphemeralRangesTries = 50
)

func portBelowEphemeralRanges(t *testing.T) int {
	t.Helper()
	var lastErr error
	for range portBelowEphemeralRangesTries {
		port := portBelowEphemeralRangesFirst + rand.IntN(portBelowEphemeralRangesCount) //nolint:gosec // G404: picks a test port, not security-sensitive
		if lastErr = bindWithoutReuse(port); lastErr == nil {
			return port
		}
	}
	t.Fatalf("no port in %d-%d took a bind without SO_REUSEADDR after %d tries, last error %v",
		portBelowEphemeralRangesFirst, portBelowEphemeralRangesFirst+portBelowEphemeralRangesCount-1, portBelowEphemeralRangesTries, lastErr)
	return 0
}

func bindWithoutReuse(port int) error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		return err
	}
	defer func() { _ = syscall.Close(fd) }()
	return syscall.Bind(fd, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
}

func TestExchangeUDPPassesOnlyAnAnswerCarryingTheQueryID(t *testing.T) {
	t.Parallel()
	if err := exchangeUDP(udpAnswerer(t)); err != nil {
		t.Fatalf("exchangeUDP with an answer = %v, want nil", err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, 512)
		n, addr, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		buf[0] ^= 0xff
		_, _ = conn.WriteTo(buf[:n], addr)
	}()
	if err := exchangeUDP(conn.LocalAddr().String()); err == nil {
		t.Fatal("exchangeUDP with an answer to another query = nil, want an error")
	}
}
