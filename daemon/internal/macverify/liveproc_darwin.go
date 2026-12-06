//go:build darwin

package macverify

import (
	"fmt"

	"golang.org/x/sys/unix"
)

const stateZombie = 5

func uidOwnsProcess(uid int) (bool, error) {
	for _, name := range []string{"kern.proc.uid", "kern.proc.ruid"} {
		procs, err := unix.SysctlKinfoProcSlice(name, uid)
		if err != nil {
			return false, fmt.Errorf("list processes of uid %d (%s): %w", uid, name, err)
		}
		for _, p := range procs {
			if p.Proc.P_stat != stateZombie {
				return true, nil
			}
		}
	}
	return false, nil
}
