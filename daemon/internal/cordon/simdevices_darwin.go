package cordon

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// processes reads the account's live processes from the kernel. A zombie
// holds nothing of its device, so it isn't listed; a process still exiting
// is.
func (systemSimulator) processes() ([]simProcess, error) {
	kinfo, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	uid := uint32(os.Getuid()) //nolint:gosec // G115: a uid is never negative
	var procs []simProcess
	for i := range kinfo {
		k := &kinfo[i]
		if k.Proc.P_stat == zombieState || (k.Eproc.Pcred.P_ruid != uid && k.Eproc.Ucred.Uid != uid) {
			continue
		}
		p := simProcess{
			pid: int(k.Proc.P_pid), ppid: int(k.Eproc.Ppid),
			start: k.Proc.P_starttime.Sec*1_000_000 + int64(k.Proc.P_starttime.Usec),
			name:  unix.ByteSliceToString(k.Proc.P_comm[:]),
		}
		if p.name == launchdSim {
			args, err := processArgs(p.pid)
			if err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, syscall.EIO) {
				return nil, fmt.Errorf("read process %d's arguments: %w", p.pid, err)
			}
			// The kernel answers EINVAL for a process that is exiting or gone.
			// It stays listed with no device, which holds until it isn't.
			p.device = simulatorDevice(args)
		}
		procs = append(procs, p)
	}
	return procs, nil
}

// zombieState is darwin's SZOMB, from <sys/proc.h>.
const zombieState = 5

func processArgs(pid int) ([]string, error) {
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, err
	}
	return parseProcessArgs(buf)
}

// parseProcessArgs reads KERN_PROCARGS2: the argument count, the
// executable's path and its NUL padding, then the arguments, each ended by
// a NUL. The environment follows and is left alone.
func parseProcessArgs(buf []byte) ([]string, error) {
	if len(buf) < 4 {
		return nil, errors.New("the argument area is too short")
	}
	argc := binary.NativeEndian.Uint32(buf)
	rest := string(buf[4:])
	_, rest, ok := strings.Cut(rest, "\x00")
	if !ok {
		return nil, errors.New("the argument area has no executable path")
	}
	rest = strings.TrimLeft(rest, "\x00")
	var args []string
	for range argc {
		arg, after, ok := strings.Cut(rest, "\x00")
		if !ok {
			return nil, errors.New("the argument area ends inside an argument")
		}
		args, rest = append(args, arg), after
	}
	return args, nil
}

// deviceData matches the device directory in a launchd_sim's arguments,
// which name its bootstrap file under the device's data directory, whatever
// set the device is in.
var deviceData = regexp.MustCompile(`/([0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12})/data/`)

// simulatorDevice is the one device a launchd_sim's arguments name, or
// empty when they name none or more than one.
func simulatorDevice(args []string) string {
	var device string
	for _, arg := range args {
		for _, m := range deviceData.FindAllStringSubmatch(arg, -1) {
			id := strings.ToUpper(m[1])
			if device != "" && device != id {
				return ""
			}
			device = id
		}
	}
	return device
}
