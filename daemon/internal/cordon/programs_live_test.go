//go:build darwin && cgo

package cordon

import (
	"bytes"
	"os"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestLiveProgramQuestions(t *testing.T) {
	t.Parallel()
	if os.Getenv("FREESIDE_CORDON_PROGRAMS_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_PROGRAMS_LIVE_TEST=1 to ask the real programs")
	}
	cli := os.Getenv("FREESIDE_CORDON_LIVE_CLI")
	if cli == "" {
		t.Fatal("FREESIDE_CORDON_LIVE_CLI names no agent CLI")
	}
	cfg := Config{AgentCLI: cli, CodexCLI: os.Getenv("FREESIDE_CORDON_LIVE_CODEX_CLI"), Path: []string{"/usr/bin", "/bin"}}
	spec := probeSpec{Programs: askedFrom(t, cfg, askedPrograms(cfg, domain.BackendCordonedHostProcess)...)}
	var out bytes.Buffer
	if code := RunProbe([]string{spec.arg()}, &out); code != 0 {
		t.Fatalf("RunProbe = %d:\n%s", code, out.String())
	}
	t.Logf("\n%s", out.String())
	t.Run("inside a launch", func(t *testing.T) {
		f := newHostFixture(t)
		f.cfg.AgentCLI = cli
		agentDigest, err := fileSHA256(cli)
		if err != nil {
			t.Fatal(err)
		}
		f.cfg.AgentCLISHA256 = agentDigest
		if f.cfg.CodexCLI = cfg.CodexCLI; f.cfg.CodexCLI != "" {
			digest, err := fileSHA256(f.cfg.CodexCLI)
			if err != nil {
				t.Fatal(err)
			}
			f.cfg.CodexCLISHA256 = digest
		}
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
