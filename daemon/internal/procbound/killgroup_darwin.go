//go:build darwin

package procbound

import (
	"fmt"

	"golang.org/x/sys/unix"
)

const stateZombie = 5

func groupOnlyZombies(pgid int) (bool, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return false, fmt.Errorf("list process group %d: %w", pgid, err)
	}
	states := make([]int8, len(procs))
	for i, p := range procs {
		states[i] = p.Proc.P_stat
	}
	return onlyZombies(states), nil
}

func onlyZombies(states []int8) bool {
	for _, s := range states {
		if s != stateZombie {
			return false
		}
	}
	return true
}
