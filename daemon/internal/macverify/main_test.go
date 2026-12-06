package macverify

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == probeCommand[1] && os.Args[2] == probeCommand[2] {
		os.Exit(RunProbe(os.Args[3:], os.Stdout))
	}
	os.Exit(m.Run())
}
