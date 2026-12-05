package daemonshell

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// serveFakeTailscaled serves answer as tailscaled's status on a new socket
// owned by the test's account.
func serveFakeTailscaled(t *testing.T, code int, answer string) string {
	t.Helper()
	socket := shortSocketPath(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/localapi/v0/status" || r.URL.Query().Get("peers") != "false" {
			http.Error(w, "unexpected request "+r.URL.String(), http.StatusNotFound)
			return
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, answer)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return socket
}

// ownUID is the test process's uid in the type the reader takes.
func ownUID(t *testing.T) uint32 {
	t.Helper()
	uid := os.Getuid()
	if uid < 0 {
		t.Fatalf("uid %d", uid)
	}
	return uint32(uid) //nolint:gosec // G115: checked non-negative above.
}

// shortSocketPath names a socket in a new directory short enough for a unix
// socket path, which macOS limits to 104 bytes.
func shortSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "tsd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

func TestReadTailscaledIPs(t *testing.T) {
	t.Parallel()
	self := ownUID(t)
	tests := []struct {
		name    string
		code    int
		answer  string
		want    []string
		refusal string
	}{
		{
			name: "running", code: http.StatusOK,
			answer: `{"BackendState":"Running","Self":{"TailscaleIPs":["100.81.194.61","fd7a:115c:a1e0::6939:c23e"]}}`,
			want:   []string{"100.81.194.61", "fd7a:115c:a1e0::6939:c23e"},
		},
		{
			name: "not yet running", code: http.StatusOK,
			answer: `{"BackendState":"Starting","Self":{"TailscaleIPs":[]}}`, refusal: `"Starting", not Running`,
		},
		{
			name: "address outside Tailscale's ranges", code: http.StatusOK,
			answer: `{"BackendState":"Running","Self":{"TailscaleIPs":["192.168.1.2"]}}`, refusal: "unsupported address",
		},
		{name: "no node", code: http.StatusOK, answer: `{"BackendState":"Running"}`, refusal: "names no node"},
		{name: "error status", code: http.StatusForbidden, answer: "denied", refusal: "403"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			socket := serveFakeTailscaled(t, tt.code, tt.answer)
			got, err := readTailscaledIPs(context.Background(), socket, self)
			if tt.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tt.refusal) {
					t.Fatalf("readTailscaledIPs = %v, %v; want an error containing %q", got, err, tt.refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := make([]netip.Addr, 0, len(tt.want))
			for _, addr := range tt.want {
				want = append(want, netip.MustParseAddr(addr))
			}
			if !slices.Equal(got, want) {
				t.Fatalf("readTailscaledIPs = %v; want %v", got, want)
			}
		})
	}
}

// A server on the daemon's own account, as a cordoned run on a shared account
// would be, is never asked: the reader refuses it before sending a byte.
func TestReadTailscaledIPsRefusesAServerThatIsNotRoot(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("a root test's own server is root")
	}
	socket := shortSocketPath(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	received := make(chan int, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			received <- -1
			return
		}
		defer func() { _ = conn.Close() }()
		// The reader closes its end when it returns, so this ends at EOF.
		n, _ := io.Copy(io.Discard, conn)
		received <- int(n)
	}()

	got, err := readTailscaledIPs(context.Background(), socket, 0)
	if err == nil || !strings.Contains(err.Error(), "not uid 0") {
		t.Fatalf("readTailscaledIPs = %v, %v; want a refusal of a non-root server", got, err)
	}
	if n := <-received; n != 0 {
		t.Fatalf("the non-root server received %d bytes; want none", n)
	}
}

// launchd creates a user agent's listening socket as root, so its peer
// credentials say uid 0; the file it hands the agent's account is refused.
func TestSocketOwnedByRefusesASocketTheAccountOwns(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("a root test's own socket is root's")
	}
	socket := shortSocketPath(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := socketOwnedBy(socket, ownUID(t)); err != nil {
		t.Fatalf("socketOwnedBy(own uid) = %v", err)
	}
	if err := socketOwnedBy(socket, 0); err == nil || !strings.Contains(err.Error(), "not uid 0") {
		t.Fatalf("socketOwnedBy(root) = %v; want a refusal", err)
	}
	plain := filepath.Join(filepath.Dir(socket), "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := socketOwnedBy(plain, ownUID(t)); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("socketOwnedBy(regular file) = %v; want a refusal", err)
	}
}

func TestSocketOwnedByRefusesALinkToASocket(t *testing.T) {
	t.Parallel()
	socket := shortSocketPath(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	link := filepath.Join(filepath.Dir(socket), "link")
	if err := os.Symlink(socket, link); err != nil {
		t.Fatal(err)
	}
	if err := socketOwnedBy(link, ownUID(t)); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("socketOwnedBy(link to a socket) = %v; want a refusal", err)
	}
}

func TestReadTailscaledIPsWithoutASocket(t *testing.T) {
	t.Parallel()
	_, err := readTailscaledIPs(context.Background(), filepath.Join(t.TempDir(), "missing"), 0)
	if err == nil {
		t.Fatal("readTailscaledIPs with no socket succeeded")
	}
}
