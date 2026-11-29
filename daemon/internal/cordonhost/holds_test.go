package cordonhost

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
)

// Only a complete report that names no run says a launcher holds no launch.
// Which runs the backend names, and that an ended one isn't among them, is
// the backend's own test.
func TestHolds(t *testing.T) {
	t.Parallel()
	const device = "00000000-0000-0000-0000-00000000000A"
	unread := errors.New("simctl failed")
	for _, tc := range []struct {
		name   string
		left   cordon.Leftovers
		err    error
		staged []string
		want   []string
		ok     bool
	}{
		{name: "nothing", left: cordon.Leftovers{Complete: true}, ok: true},
		{name: "a live run", left: cordon.Leftovers{Complete: true, Runs: []string{"run-1"}}, want: []string{"run-1"}, ok: true},
		{name: "a staged seed", left: cordon.Leftovers{Complete: true}, staged: []string{"run-2"}, want: []string{"run-2"}, ok: true},
		{name: "devices alone", left: cordon.Leftovers{Complete: true, Marked: []string{device}, Running: []string{device}}, ok: true},
		{name: "a live run beside what can't be read", left: cordon.Leftovers{Runs: []string{"run-1"}}, err: unread, want: []string{"run-1"}, ok: true},
		{name: "nothing named, and not all read", left: cordon.Leftovers{}, err: unread},
		{name: "a malformed report", left: cordon.Leftovers{Complete: true, Runs: []string{"../run"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := serve(t, "build", &fakeServed{
				digest:    digestOf("config"),
				leftovers: func(context.Context) (cordon.Leftovers, error) { return tc.left, tc.err },
			})
			for _, name := range tc.staged {
				if err := os.Mkdir(filepath.Join(s.seeds, name), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			got, err := Holds(t.Context(), s.socket, "build")
			if (err == nil) != tc.ok || !slices.Equal(got, tc.want) {
				t.Fatalf("Holds = %v, %v; want %v, ok %t", got, err, tc.want, tc.ok)
			}
			if kinds := s.kinds(); !slices.Equal(kinds, []kind{kindHello, kindLeftovers}) {
				t.Fatalf("the launcher read %v, want one hello and one question", kinds)
			}
		})
	}
}

// What doesn't answer, or answers wrongly, never reads as no launch.
func TestHoldsCannotTell(t *testing.T) {
	t.Parallel()
	other := serve(t, "build-b", &fakeServed{digest: digestOf("config")})
	if got, err := Holds(t.Context(), other.socket, "build-a"); !errors.Is(err, ErrBuildMismatch) || got != nil {
		t.Fatalf("Holds of another build = %v, %v; want ErrBuildMismatch", got, err)
	}
	if kinds := other.kinds(); !slices.Equal(kinds, []kind{kindHello}) {
		t.Fatalf("the other build read %v, want the hello alone", kinds)
	}
	if got, err := Holds(t.Context(), filepath.Join(shortDir(t), "none.sock"), "build"); err == nil {
		t.Fatalf("Holds with no launcher = %v, want an error", got)
	}
	if got, err := Holds(t.Context(), newRawLauncher(t, rawResponse{reply: &replyBody{}}).socket, "build"); !errors.Is(err, ErrProtocol) {
		t.Fatalf("Holds of an empty reply = %v, %v; want ErrProtocol", got, err)
	}

	// One that accepts and never answers holds the check until ctx ends.
	socket := filepath.Join(shortDir(t), "silent.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	accepted := make(chan net.Conn, 1)
	go func() {
		if conn, err := ln.Accept(); err == nil {
			accepted <- conn
			cancel()
		}
	}()
	got, err := Holds(ctx, socket, "build")
	if !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("Holds of a silent launcher = %v, %v; want the context's end", got, err)
	}
	_ = (<-accepted).Close()
}
