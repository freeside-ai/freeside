//go:build darwin && cgo

package cordon

/*
#include <dlfcn.h>
#include <errno.h>
#include <spawn.h>
#include <stdlib.h>
#include <sys/resource.h>
#include <sys/types.h>

// The descriptor limit this process started with. Go raises its own before
// main and gives a child it starts the old one back, so a start that goes
// around Go must too.
static struct rlimit cordon_started_files;
static int cordon_started_files_err = -1;

__attribute__((constructor)) static void cordon_read_started_files(void) {
	cordon_started_files_err = getrlimit(RLIMIT_NOFILE, &cordon_started_files);
}

// The attribute is private, so it is found when it is needed: a system
// without it starts nothing rather than starting something that isn't
// disclaimed.
static int cordon_exec_disclaimed(const char *path, char *const argv[], char *const envp[]) {
	int (*disclaim)(posix_spawnattr_t *, int) = dlsym(RTLD_DEFAULT, "responsibility_spawnattrs_setdisclaim");
	if (disclaim == NULL) {
		return ENOSYS;
	}
	posix_spawnattr_t attr;
	int err = posix_spawnattr_init(&attr);
	if (err != 0) {
		return err;
	}
	struct rlimit raised;
	int lowered = cordon_started_files_err == 0 && getrlimit(RLIMIT_NOFILE, &raised) == 0
		&& setrlimit(RLIMIT_NOFILE, &cordon_started_files) == 0;
	if (!lowered) {
		err = EINVAL;
	}
	if (err == 0) {
		err = posix_spawnattr_setflags(&attr, POSIX_SPAWN_SETEXEC);
	}
	if (err == 0 && disclaim(&attr, 1) != 0) {
		err = ENOSYS;
	}
	if (err == 0) {
		err = posix_spawn(NULL, path, NULL, &attr, argv, envp);
	}
	if (lowered) {
		setrlimit(RLIMIT_NOFILE, &raised);
	}
	posix_spawnattr_destroy(&attr);
	return err;
}

static pid_t cordon_responsible_pid(pid_t pid) {
	pid_t (*responsible)(pid_t) = dlsym(RTLD_DEFAULT, "responsibility_get_pid_responsible_for_pid");
	return responsible == NULL ? -1 : responsible(pid);
}
*/
import "C"

import (
	"fmt"
	"syscall"
	"unsafe"
)

// execDisclaimed replaces this process with argv[0], started with disclaimed
// responsibility: macOS charges the program's permissions to the program
// itself and not to whatever this process was charged to. The pid, process
// group, and open descriptors stay this process's. It returns only when it
// fails.
func execDisclaimed(argv, env []string) error {
	cArgv, freeArgv := cStrings(argv)
	defer freeArgv()
	cEnv, freeEnv := cStrings(env)
	defer freeEnv()
	if errno := C.cordon_exec_disclaimed(cArgv[0], &cArgv[0], &cEnv[0]); errno != 0 {
		return fmt.Errorf("start %s disclaimed: %w", argv[0], syscall.Errno(errno))
	}
	return nil
}

// cStrings is list as a null-terminated C array.
func cStrings(list []string) ([]*C.char, func()) {
	array := make([]*C.char, 0, len(list)+1)
	for _, s := range list {
		array = append(array, C.CString(s))
	}
	array = append(array, nil)
	return array, func() {
		for _, s := range array {
			C.free(unsafe.Pointer(s))
		}
	}
}

// responsiblePid is the process macOS charges pid's permissions to, and -1
// when the system can't say.
func responsiblePid(pid int) int { return int(C.cordon_responsible_pid(C.pid_t(pid))) }
