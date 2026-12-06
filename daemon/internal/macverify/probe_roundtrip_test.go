package macverify

import (
	"net"
	"strconv"
	"syscall"
	"testing"
)

func TestTCPRoundTripLeavesNoTimeWaitOnThePort(t *testing.T) {
	t.Parallel()
	port := freePorts(t, 1)[0]
	if err := tcpRoundTrip(net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err != nil {
		t.Fatal(err)
	}
	if err := bindWithoutReuse(port); err != nil {
		t.Fatalf("a bind of port %d without SO_REUSEADDR after the round trip = %v, want the port left free", port, err)
	}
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
