//go:build darwin && arm64 && cgo

package cleanupprojection

/*
#include <libproc.h>
#include <errno.h>
#include <sys/resource.h>
#include <spawn.h>
#include <stdlib.h>
#include <unistd.h>

extern int sandbox_check(pid_t, const char *, int, ...);

static int confined(void) {
 return sandbox_check(getpid(), NULL, 0);
}

static int launch(char *profile, int input, int output, int errors, int program, pid_t *pid) {
 char *args[] = {"/usr/bin/sandbox-exec", "-p", profile, "/usr/bin/awk", "-f", "/dev/fd/3", NULL};
 char *env[] = {"LC_ALL=C", NULL};
 posix_spawnattr_t attr;
 posix_spawn_file_actions_t actions;
 if (posix_spawnattr_init(&attr)) return -1;
 if (posix_spawn_file_actions_init(&actions)) {
   posix_spawnattr_destroy(&attr);
   return -1;
 }
 int failed = posix_spawnattr_setflags(&attr, POSIX_SPAWN_CLOEXEC_DEFAULT)
   || posix_spawn_file_actions_addchdir(&actions, "/")
   || posix_spawn_file_actions_adddup2(&actions, input, 0)
   || posix_spawn_file_actions_adddup2(&actions, output, 1)
   || posix_spawn_file_actions_adddup2(&actions, errors, 2)
   || posix_spawn_file_actions_adddup2(&actions, program, 3)
   || posix_spawn(pid, args[0], &actions, &attr, args, env);
 posix_spawn_file_actions_destroy(&actions);
 posix_spawnattr_destroy(&attr);
 return failed;
}

static long long resident(pid_t pid) {
 struct rusage_info_v0 info;
 if (proc_pid_rusage(pid, RUSAGE_INFO_V0, (rusage_info_t *)&info) == 0) return info.ri_resident_size;
 return errno == ESRCH ? 0 : -errno;
}
*/
import "C"

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unsafe"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"golang.org/x/sys/unix"
)

func (e evaluator) host() error {
	build, err := unix.Sysctl("kern.osversion")
	confined := C.confined()
	if err != nil || confined < 0 {
		return ErrHeld
	}
	if e.Host != "darwin/arm64/"+build || confined != 0 {
		return ErrUnsupported
	}
	for path, digest := range map[string]string{"/usr/bin/awk": e.Awk, "/usr/bin/sandbox-exec": e.Sandbox} {
		data, err := os.ReadFile(path)
		if err != nil || contentaddr.Hex(contentaddr.Sum(data)) != digest {
			return ErrHeld
		}
	}
	return nil
}

func (e evaluator) run(ctx context.Context, program, facts string) (string, int, error) {
	if ctx.Err() != nil || program == "" || len(facts) > maxBytes || strings.Count(facts, "\n") > maxLines {
		return "", -1, ErrHeld
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(e.Seconds)*time.Second)
	defer cancel()
	var pipes [4][2]*os.File
	for i := range pipes {
		r, w, err := os.Pipe()
		if err != nil {
			return "", -1, err
		}
		defer func() { _ = r.Close(); _ = w.Close() }()
		if r.Fd() < 3 || w.Fd() < 3 {
			return "", -1, ErrHeld
		}
		pipes[i] = [2]*os.File{r, w}
	}
	profile := C.CString(e.profile)
	defer C.free(unsafe.Pointer(profile))
	var pid C.pid_t
	in, out, diagnostic, code := pipes[0][0], pipes[1][1], pipes[2][1], pipes[3][0]
	if C.launch(profile, C.int(in.Fd()), C.int(out.Fd()), C.int(diagnostic.Fd()), C.int(code.Fd()), &pid) != 0 {
		return "", -1, ErrHeld
	}
	for _, f := range []*os.File{in, out, diagnostic, code} {
		_ = f.Close()
	}
	writes := make(chan error, 2)
	for f, s := range map[*os.File]string{pipes[0][1]: facts, pipes[3][1]: program} {
		go func() {
			_, err := io.WriteString(f, s)
			writes <- errors.Join(err, f.Close())
		}()
	}
	diagnostics := make(chan bool, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(pipes[2][0], 1))
		if err != nil || len(b) != 0 {
			cancel()
			diagnostics <- true
			return
		}
		diagnostics <- false
	}()
	output := make(chan []byte, 1)
	go func() {
		reader := bufio.NewReader(io.LimitReader(pipes[1][0], maxBytes+1))
		var data []byte
		for i := 0; ; i++ {
			line, err := reader.ReadBytes('\n')
			if errors.Is(err, io.EOF) && len(line) == 0 {
				output <- data
				return
			}
			if err != nil || i == maxLines || len(data)+len(line) > maxBytes {
				cancel()
				output <- nil
				return
			}
			data = append(data, line...)
		}
	}()
	status, err := e.wait(ctx, pid)
	data, failed := <-output, <-diagnostics
	writeErr := errors.Join(<-writes, <-writes)
	if err != nil || failed || writeErr != nil || ctx.Err() != nil || len(data) == 0 {
		return "", -1, errors.Join(ErrHeld, err, writeErr, ctx.Err())
	}
	return string(data), status, nil
}

func (e evaluator) wait(ctx context.Context, pid C.pid_t) (int, error) {
	ticker := time.NewTicker(time.Duration(e.SampleMilliseconds) * time.Millisecond)
	defer ticker.Stop()
	var usage unix.Rusage
	var status unix.WaitStatus
	for {
		rss := C.resident(pid)
		done, err := unix.Wait4(int(pid), &status, unix.WNOHANG, &usage)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return -1, err
		}
		if done != 0 {
			if !status.Exited() || usage.Maxrss <= 0 || usage.Maxrss > int64(e.ResidentBytes) {
				return -1, fmt.Errorf("evaluator exit %v, peak %d", status, usage.Maxrss)
			}
			return status.ExitStatus(), nil
		}
		if rss >= 0 && rss <= C.longlong(e.ResidentBytes) {
			select {
			case <-ticker.C:
				continue
			case <-ctx.Done():
			}
		}
		_ = unix.Kill(int(pid), unix.SIGKILL)
		for {
			_, err = unix.Wait4(int(pid), &status, 0, &usage)
			if !errors.Is(err, unix.EINTR) {
				return -1, fmt.Errorf("resident memory limit or sample failure (%d bytes)", rss)
			}
		}
	}
}
