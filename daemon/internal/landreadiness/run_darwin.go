//go:build darwin && arm64 && cgo

package landreadiness

/*
#include <libproc.h>
#include <spawn.h>
#include <stdlib.h>
#include <sys/resource.h>

static int launch(char *rules, int input, int output, int diagnostics, int program) {
 posix_spawnattr_t attr;
 posix_spawn_file_actions_t actions;
 if (posix_spawnattr_init(&attr)) return -1;
 if (posix_spawn_file_actions_init(&actions)) {
   posix_spawnattr_destroy(&attr);
   return -1;
 }
 char *argv[] = {"/usr/bin/sandbox-exec", "-p", rules, "/usr/bin/awk", "-f", "/dev/fd/3", NULL};
 char *env[] = {"LC_ALL=C", NULL};
 pid_t pid = -1;
 if (posix_spawnattr_setflags(&attr, POSIX_SPAWN_CLOEXEC_DEFAULT) ||
#if __MAC_OS_X_VERSION_MAX_ALLOWED >= 260000
     posix_spawn_file_actions_addchdir(&actions, "/") ||
#else
     posix_spawn_file_actions_addchdir_np(&actions, "/") ||
#endif
     posix_spawn_file_actions_adddup2(&actions, input, 0) ||
     posix_spawn_file_actions_adddup2(&actions, output, 1) ||
     posix_spawn_file_actions_adddup2(&actions, diagnostics, 2) ||
     posix_spawn_file_actions_adddup2(&actions, program, 3) ||
     posix_spawn(&pid, argv[0], &actions, &attr, argv, env)) pid = -1;
 posix_spawn_file_actions_destroy(&actions);
 posix_spawnattr_destroy(&attr);
 return pid;
}

static int memory(pid_t pid, uint64_t limit) {
 struct rusage_info_v4 usage;
 if (proc_pid_rusage(pid, RUSAGE_INFO_V4, (rusage_info_t *)&usage)) return -1;
 return usage.ri_lifetime_max_phys_footprint > limit || usage.ri_resident_size > limit;
}
*/
import "C"

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"syscall"
	"time"
	"unsafe"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"golang.org/x/sys/unix"
)

const memoryLimit = 64 << 20

func host() bool {
	build, err := unix.Sysctl("kern.osversion")
	if err != nil || build != osBuild {
		return false
	}
	for name, id := range map[string]string{"/usr/bin/awk": awkID, "/usr/bin/sandbox-exec": launcherID} {
		b, err := os.ReadFile(name)
		if err != nil || contentaddr.Sum(b) != id {
			return false
		}
	}
	return true
}

func run(ctx context.Context, input string) (string, int, error) {
	if !host() {
		return "", -1, errHold
	}
	return confined(ctx, program, input)
}

var (
	errMemory = errors.New("readiness memory limit")
	errOutput = errors.New("readiness output limit")
)

func confined(ctx context.Context, source, input string) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var child, parent [4]*os.File
	for i := range child {
		r, w, err := os.Pipe()
		if err != nil {
			return "", -1, errHold
		}
		defer func() {
			_ = r.Close()
			_ = w.Close()
		}()
		if i == 0 || i == 3 {
			child[i], parent[i] = r, w
		} else {
			child[i], parent[i] = w, r
		}
	}
	rules := C.CString(profile)
	defer C.free(unsafe.Pointer(rules))
	if ctx.Err() != nil {
		return "", -1, ctx.Err()
	}
	pid := int(C.launch(rules, C.int(child[0].Fd()), C.int(child[1].Fd()), C.int(child[2].Fd()), C.int(child[3].Fd())))
	if pid <= 0 {
		return "", -1, errHold
	}
	for _, f := range child {
		_ = f.Close()
	}
	done := make(chan error, 4)
	send := func(w *os.File, s string) {
		_, err := io.WriteString(w, s)
		_ = w.Close()
		done <- err
	}
	var stdout bytes.Buffer
	go send(parent[0], input)
	go send(parent[3], source)
	go func() { done <- readOutput(parent[1], &stdout, maxBytes, maxLines) }()
	go func() { done <- readOutput(parent[2], io.Discard, 4096, 4096) }()
	status, err := supervise(ctx, pid, done)
	if err != nil {
		return "", -1, err
	}
	return stdout.String(), status, nil
}

func readOutput(r io.Reader, w io.Writer, limit, lines int) error {
	var buf [4096]byte
	for {
		n, err := r.Read(buf[:])
		limit -= n
		lines -= bytes.Count(buf[:n], []byte{'\n'})
		if limit < 0 || lines < 0 {
			return errOutput
		}
		if _, writeErr := w.Write(buf[:n]); writeErr != nil {
			return writeErr
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func supervise(ctx context.Context, pid int, done <-chan error) (int, error) {
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	exited := false
	defer func() {
		if !exited {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			for {
				_, err := syscall.Wait4(pid, nil, 0, nil)
				if !errors.Is(err, syscall.EINTR) {
					break
				}
			}
		}
	}()
	var status syscall.WaitStatus
	for pending := 4; pending > 0 || !exited; {
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case err := <-done:
			if err != nil {
				return -1, err
			}
			pending--
		case <-tick.C:
		}
		if exited {
			continue
		}
		memory := C.memory(C.pid_t(pid), memoryLimit)
		var usage syscall.Rusage
		reaped, err := syscall.Wait4(pid, &status, syscall.WNOHANG, &usage)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			exited = errors.Is(err, syscall.ECHILD)
			return -1, errHold
		}
		exited = reaped == pid
		if memory > 0 || usage.Maxrss > memoryLimit {
			return -1, errMemory
		}
		if !exited && memory < 0 {
			return -1, errHold
		}
		if exited && (!status.Exited() || usage.Maxrss <= 0) {
			return -1, errHold
		}
	}
	return status.ExitStatus(), ctx.Err()
}
