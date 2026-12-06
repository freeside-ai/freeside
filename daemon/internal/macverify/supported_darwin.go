//go:build darwin

package macverify

import (
	"fmt"

	"golang.org/x/sys/unix"
)

const hostSupported = true

func ephemeralPortFirst() (int, error) {
	first, err := unix.SysctlUint32("net.inet.ip.portrange.first")
	if err != nil {
		return 0, fmt.Errorf("read net.inet.ip.portrange.first: %w", err)
	}
	return int(first), nil
}
