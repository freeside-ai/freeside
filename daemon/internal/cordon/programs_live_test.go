//go:build darwin && cgo

package cordon

import (
	"bytes"
	"os"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestLiveProgramQuestions asks the real programs, the agent CLI that
// FREESIDE_CORDON_LIVE_CLI names and the three shells. On a host where none
// holds an approval, each answers that it holds neither, outside any launch
// and from a probe launch under the rule file. It makes no model call: the
// CLI has no credential, and ends at "Not logged in" once its hook has run.
// It puts no prompt up. Run it on every CLI version bump, since the CLI's
// answer depends on its hook running without a login.
func TestLiveProgramQuestions(t *testing.T) {
	t.Parallel()
	if os.Getenv("FREESIDE_CORDON_PROGRAMS_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_PROGRAMS_LIVE_TEST=1 to ask the real programs")
	}
	cli := os.Getenv("FREESIDE_CORDON_LIVE_CLI")
	if cli == "" {
		t.Fatal("FREESIDE_CORDON_LIVE_CLI names no agent CLI")
	}
	cfg := Config{AgentCLI: cli, Path: []string{"/usr/bin", "/bin"}}
	spec := probeSpec{Programs: askedFrom(t, cfg, askedPrograms(cfg, domain.BackendCordonedHostProcess)...)}
	var out bytes.Buffer
	if code := RunProbe([]string{spec.arg()}, &out); code != 0 {
		t.Fatalf("RunProbe = %d:\n%s", code, out.String())
	}
	t.Logf("\n%s", out.String())
	t.Run("inside a launch", func(t *testing.T) {
		f := newHostFixture(t)
		f.cfg.AgentCLI = cli
		b, err := New(f.cfg, moduleSeeder{})
		if err != nil {
			t.Fatal(err)
		}
		b.programs = askedPrograms(f.cfg, domain.BackendCordonedHostProcess)
		if err := b.programRefusal(t.Context()); err != nil {
			t.Fatalf("programRefusal = %v", err)
		}
	})
}
