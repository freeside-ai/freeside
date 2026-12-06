package procbound

import (
	"errors"
	"os"
	"syscall"
)

func KillGroup(pgid int) error {
	err := syscall.Kill(-pgid, syscall.SIGKILL)
	switch {
	case errors.Is(err, syscall.ESRCH):
		return os.ErrProcessDone
	case errors.Is(err, syscall.EPERM):
		done, lookupErr := groupOnlyZombies(pgid)
		if lookupErr != nil {
			return errors.Join(err, lookupErr)
		}
		if done {
			return os.ErrProcessDone
		}
		return err
	default:
		return err
	}
}
