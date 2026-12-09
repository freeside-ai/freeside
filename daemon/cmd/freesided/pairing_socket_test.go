package main

import (
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
)

const testPairingSocketPrefix = "freeside-test-pairing-"

var daemonPairingSocketPrefix = pairingSocketPrefix

func init() {
	pairingSocketPrefix = testPairingSocketPrefix
}

func TestTheDaemonServesItsControlSocketUnderTheCordonsDeniedPrefix(t *testing.T) {
	t.Parallel()
	if daemonPairingSocketPrefix != cordon.ControlSocketPrefix {
		t.Fatalf("the daemon serves its control socket under %q, want the cordon's denied prefix %q",
			daemonPairingSocketPrefix, cordon.ControlSocketPrefix)
	}
	if strings.HasPrefix(testPairingSocketPrefix, cordon.ControlSocketPrefix) {
		t.Fatalf("the tests' prefix %q falls under the cordon's denied prefix %q", testPairingSocketPrefix, cordon.ControlSocketPrefix)
	}
}

func TestPairingTestsServeOutsideTheCordonsDeniedPrefix(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	p, err := newPairingControl(filepath.Join(stateDir, "freeside.db"), stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	dir := filepath.Dir(p.listener.Addr().(*net.UnixAddr).Name)
	if filepath.Dir(dir) != cordon.ControlSocketParent || !strings.HasPrefix(filepath.Base(dir), testPairingSocketPrefix) {
		t.Fatalf("socket directory %q, want one in %q under the tests' %q prefix",
			dir, cordon.ControlSocketParent, testPairingSocketPrefix)
	}
}
