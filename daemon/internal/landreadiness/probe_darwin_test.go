//go:build darwin && arm64 && cgo

package landreadiness

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func probe(t *testing.T) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "probe")
	if out, err := exec.CommandContext(t.Context(), "/usr/bin/clang", "testdata/probe.c", "-o", path).CombinedOutput(); err != nil { //nolint:gosec // G204: compile the fixed probe in the test's private directory
		t.Fatalf("%v: %s", err, out)
	}
	file, err := os.CreateTemp(dir, "canary")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	args := []string{path, file.Name(), strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)}
	rules := strings.ReplaceAll(profile, "/usr/bin/awk", path)
	for _, check := range []struct {
		args []string
		want string
	}{
		{args, "1111111"},
		{append([]string{"/usr/bin/sandbox-exec", "-p", rules}, args...), "0000000"},
	} {
		cmd := exec.CommandContext(t.Context(), check.args[0], check.args[1:]...) //nolint:gosec // G204: run only the test binary and its Seatbelt control with test-owned paths
		cmd.Env = []string{"LC_ALL=C"}
		out, err := cmd.Output()
		if err != nil || string(out) != check.want {
			t.Fatalf("read/write/network/service/fork/spawn/list: %s, want %s, %v", out, check.want, err)
		}
	}
	fd, err := unix.FcntlInt(file.Fd(), unix.F_DUPFD, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	code := fmt.Sprintf(`BEGIN {
 for (k in ENVIRON) if (k != "LC_ALL") exit 1
 if (ENVIRON["LC_ALL"] != "C") exit 2
 if ((getline x < "/dev/fd/%d") >= 0) exit 3
 if (system("/usr/bin/true") == 0) exit 4
 print "isolated"
 }`, fd)
	out, status, err := confined(t.Context(), code, "")
	if err != nil || status != 0 || out != "isolated\n" {
		t.Fatalf("AWK isolation %d %q %v", status, out, err)
	}
}
