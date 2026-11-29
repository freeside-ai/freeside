//go:build !darwin

package cordon

import "errors"

// ReadMemoryPressure refuses: the level is macOS's, and a host that can't
// read it takes no new launch.
func ReadMemoryPressure() (MemoryPressure, error) {
	return 0, errors.New("cordon: the memory pressure level needs macOS")
}
