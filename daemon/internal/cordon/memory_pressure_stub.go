//go:build !darwin

package cordon

import "errors"

func ReadMemoryPressure() (MemoryPressure, error) {
	return 0, errors.New("cordon: the memory pressure level needs macOS")
}
