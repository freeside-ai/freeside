package macverify

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	portsPerSlot    = 4
	minReservedPort = 1024
	DefaultPortBase = 47000
)

var ErrReservedPortBusy = errors.New("macverify: a reserved port is in use")

type slotPortSet [portsPerSlot]int

func (s slotPortSet) String() string {
	parts := make([]string, len(s))
	for i, p := range s {
		parts[i] = strconv.Itoa(p)
	}
	return strings.Join(parts, ",")
}

func reservedPorts(base int, slots []string) map[string]slotPortSet {
	sets := make(map[string]slotPortSet, len(slots))
	for i, slot := range slots {
		var set slotPortSet
		for k := range set {
			set[k] = base + portsPerSlot*i + k
		}
		sets[slot] = set
	}
	return sets
}

func validatePortBase(base, n, ephemeralFirst int) error {
	switch {
	case base < minReservedPort:
		return fmt.Errorf("port base %d is below %d", base, minReservedPort)
	case base >= ephemeralFirst:
		return fmt.Errorf("port base %d is in the ephemeral range, which starts at %d", base, ephemeralFirst)
	}
	if last := base + portsPerSlot*n - 1; last >= ephemeralFirst {
		return fmt.Errorf("the reserved ports %d-%d reach the ephemeral range, which starts at %d", base, last, ephemeralFirst)
	}
	return nil
}

func (c Config) ReservesPort(port int) bool {
	last := c.PortBase + portsPerSlot*len(c.Slots) - 1
	return port >= c.PortBase && port <= last
}

func (c Config) ReservedPortList() []int {
	ports := make([]int, 0, portsPerSlot*len(c.Slots))
	for port := c.PortBase; port < c.PortBase+portsPerSlot*len(c.Slots); port++ {
		ports = append(ports, port)
	}
	return ports
}

func RenderPortsConf(base int, slots []string) []byte {
	sorted := slices.Sorted(slices.Values(slots))
	sets := reservedPorts(base, sorted)
	var b strings.Builder
	for _, slot := range sorted {
		b.WriteString(slot)
		for _, p := range sets[slot] {
			b.WriteString(" " + strconv.Itoa(p))
		}
		b.WriteString("\n")
	}
	return []byte(b.String())
}
