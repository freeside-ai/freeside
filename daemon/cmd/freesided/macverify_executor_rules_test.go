package main

import (
	"flag"
	"fmt"
	"slices"
	"testing"
)

func TestMacverifyExecutorFlagDefaultsMatchTheInstallCommands(t *testing.T) {
	t.Parallel()
	install, err := parseMacverifySpec("install", nil, "operator")
	if err != nil {
		t.Fatal(err)
	}
	var installed []string
	for n := 1; n <= install.SlotCount; n++ {
		installed = append(installed, fmt.Sprintf("%s%d", install.SlotPrefix, n))
	}
	flags := flag.NewFlagSet("freesided", flag.ContinueOnError)
	executor := macverifyExecutorFlags(flags)
	if err := flags.Parse(nil); err != nil {
		t.Fatal(err)
	}
	cfg := executor("127.0.0.1:7340")
	if !slices.Equal(cfg.Slots, installed) || cfg.PortBase != install.PortBase {
		t.Fatalf("executor defaults slots %v, port base %d; install defaults %v, %d",
			cfg.Slots, cfg.PortBase, installed, install.PortBase)
	}
}

func TestMacverifyExecutorListenPortIsZeroForAnAddressWithNoPort(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]int{
		"127.0.0.1:7340": 7340,
		"":               0,
		"127.0.0.1":      0,
		"127.0.0.1:http": 0,
	} {
		if got := listenPort(addr); got != want {
			t.Errorf("listenPort(%q) = %d, want %d", addr, got, want)
		}
	}
}
