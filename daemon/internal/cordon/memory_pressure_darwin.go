package cordon

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func ReadMemoryPressure() (MemoryPressure, error) {
	level, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return 0, fmt.Errorf("cordon: read the memory pressure level: %w", err)
	}
	return MemoryPressure(level), nil
}
