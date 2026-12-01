//go:build !darwin || !cgo

package cordon

import "errors"

// A disclaimed start exists only on macOS with cgo.
func execDisclaimed([]string, []string) error {
	return errors.New("a disclaimed start needs macOS and cgo")
}

func responsiblePid(int) int { return -1 }
