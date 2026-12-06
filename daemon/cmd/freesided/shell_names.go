package main

import (
	"net/netip"

	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
)

const serverShutdownBudget = daemonshell.ServerShutdownBudget

func readTailscaleIPs() ([]netip.Addr, error) { return daemonshell.ReadTailscaleIPs() }

func loopbackTwinListenAddress(address string) (string, bool, error) {
	return daemonshell.LoopbackTwinListenAddress(address)
}
