//go:build !darwin || !cgo

package cordon

import "errors"

func execDisclaimed([]string, []string) error {
	return errors.New("a disclaimed start needs macOS and cgo")
}

func responsiblePid(int) int { return -1 }
