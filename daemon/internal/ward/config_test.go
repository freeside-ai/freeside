package ward

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func TestConfigDefaults(t *testing.T) {
	t.Parallel()
	cfg := Config{}.withDefaults()
	if cfg.WorkspaceTarget != "/workspace" || cfg.HandoffDir != "/handoff" || cfg.ProofPath != "/handoff-proof.txt" {
		t.Errorf("path defaults = %q %q %q, want /workspace /handoff /handoff-proof.txt",
			cfg.WorkspaceTarget, cfg.HandoffDir, cfg.ProofPath)
	}
	if cfg.WriterStopTimeout == 0 || cfg.ExporterTimeout == 0 || cfg.PollInterval == 0 || cfg.Sleep == nil {
		t.Error("timing defaults not filled")
	}
	if cfg.MaxExportBytes == 0 || cfg.MaxArchiveBytes == 0 || cfg.MaxExportEntries == 0 || cfg.MaxManifestBytes == 0 {
		t.Error("resource-limit defaults not filled")
	}
}

// TestDefaultExportFitsEntryCap pins the exporter's blob-count budget under
// the ward's handoff entry cap with room for the output's directories,
// manifest, commit plan, and evidence channel. Without it, a workspace whose
// build output holds more than the cap's worth of files fails the whole
// handoff instead of omitting blobs the importer can judge (#3347).
func TestDefaultExportFitsEntryCap(t *testing.T) {
	t.Parallel()
	const reserve = 1_000
	cfg := Config{}.withDefaults()
	if export.DefaultMaxBlobs+reserve > cfg.MaxExportEntries {
		t.Fatalf("export.DefaultMaxBlobs %d + reserve %d > MaxExportEntries %d",
			export.DefaultMaxBlobs, reserve, cfg.MaxExportEntries)
	}
}

func TestConfigWriterStopTimeoutOverridePreserved(t *testing.T) {
	t.Parallel()
	// A production implementation can legitimately run longer than the 10m
	// default; the operator's override must survive withDefaults, or the run is
	// aborted at the writer-termination handoff with a context deadline.
	const custom = 45 * time.Minute
	cfg := Config{WriterStopTimeout: custom}.withDefaults()
	if cfg.WriterStopTimeout != custom {
		t.Errorf("WriterStopTimeout = %v, want %v (operator override must survive withDefaults)",
			cfg.WriterStopTimeout, custom)
	}
	// The overall handoff backstop derives from WriterStopTimeout, so a larger
	// writer budget must widen it and stay larger than the inner wait, keeping
	// WriterStopTimeout the deadline that fires first.
	if cfg.HandoffTimeout <= cfg.WriterStopTimeout {
		t.Errorf("HandoffTimeout = %v, want > WriterStopTimeout %v", cfg.HandoffTimeout, cfg.WriterStopTimeout)
	}
}

func TestConfigValidate(t *testing.T) {
	t.Parallel()
	if err := testConfig().validate(); err != nil {
		t.Fatalf("valid fixture: validate() = %v, want nil", err)
	}

	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"missing provider endpoints", func(c *Config) { c.ProviderEndpoints = nil }},
		{"wildcard provider endpoint", func(c *Config) { c.ProviderEndpoints = []string{"*.example.com:443"} }},
		{"IP provider endpoint", func(c *Config) { c.ProviderEndpoints = []string{"127.0.0.1:443"} }},
		{"duplicate provider endpoint", func(c *Config) { c.ProviderEndpoints = []string{"provider.example:443", "provider.example:443"} }},
		{"negative egress proxy timeout", func(c *Config) { c.EgressProxyTimeout = -time.Second }},
		{"missing exporter image", func(c *Config) { c.ExporterImage = "" }},
		{"tag-only exporter image", func(c *Config) { c.ExporterImage = "example.test/exporter:latest" }},
		{"short exporter digest", func(c *Config) { c.ExporterImage = "example.test/exporter@sha256:abc" }},
		{"missing exporter command", func(c *Config) { c.ExporterCommand = nil }},
		{"relative workspace target", func(c *Config) { c.WorkspaceTarget = "workspace" }},
		{"relative handoff dir", func(c *Config) { c.HandoffDir = "handoff" }},
		{"relative export root", func(c *Config) { c.ExportRoot = "exports" }},
		{"relative proof path", func(c *Config) { c.ProofPath = "handoff-proof.txt" }},
		{"trailing slash handoff dir", func(c *Config) { c.HandoffDir = "/handoff/" }},
		{"dotdot in workspace target", func(c *Config) { c.WorkspaceTarget = "/workspace/../etc" }},
		{"double slash proof path", func(c *Config) { c.ProofPath = "/handoff-proof//x" }},
		{"root workspace target", func(c *Config) { c.WorkspaceTarget = "/" }},
		{"nil scanner", func(c *Config) { c.Scanner = nil }},
		{"proof inside workspace", func(c *Config) { c.ProofPath = c.WorkspaceTarget + "/proof.txt" }},
		{"handoff inside workspace", func(c *Config) { c.HandoffDir = c.WorkspaceTarget + "/out" }},
		{"proof equals handoff", func(c *Config) { c.ProofPath = c.HandoffDir }},
		{"workspace inside handoff", func(c *Config) { c.WorkspaceTarget = c.HandoffDir + "/ws" }},
		{"comma in workspace target", func(c *Config) { c.WorkspaceTarget = "/workspace,type=bind" }},
		{"negative writer timeout", func(c *Config) { c.WriterStopTimeout = -time.Second }},
		{"negative exporter timeout", func(c *Config) { c.ExporterTimeout = -time.Second }},
		{"negative poll interval", func(c *Config) { c.PollInterval = -time.Millisecond }},
		{"negative teardown timeout", func(c *Config) { c.TeardownTimeout = -time.Second }},
		{"negative max export bytes", func(c *Config) { c.MaxExportBytes = -1 }},
		{"negative max archive bytes", func(c *Config) { c.MaxArchiveBytes = -1 }},
		{"negative max export entries", func(c *Config) { c.MaxExportEntries = -1 }},
		{"negative max manifest bytes", func(c *Config) { c.MaxManifestBytes = -1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			tc.mutate(&cfg)
			if err := cfg.validate(); !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("validate() = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

func TestSleepContextCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("sleepContext on cancelled ctx = %v, want context.Canceled", err)
	}
	if err := sleepContext(context.Background(), time.Nanosecond); err != nil {
		t.Errorf("sleepContext(1ns) = %v, want nil", err)
	}
}

func TestConfigDefaultsAreTheDocumentedValues(t *testing.T) {
	t.Parallel()
	cfg := Config{}.withDefaults()
	durations := []struct {
		name      string
		got, want time.Duration
	}{
		{"EgressProxyTimeout", cfg.EgressProxyTimeout, 15 * time.Second},
		{"SeedTimeout", cfg.SeedTimeout, 5 * time.Minute},
		{"WriterStopTimeout", cfg.WriterStopTimeout, 10 * time.Minute},
		{"DefaultWriterStopTimeout", DefaultWriterStopTimeout, 10 * time.Minute},
		{"StallInterval", cfg.StallInterval, 5 * time.Minute},
		{"DefaultStallInterval", DefaultStallInterval, 5 * time.Minute},
		{"ExporterTimeout", cfg.ExporterTimeout, 5 * time.Minute},
		{"TeardownTimeout", cfg.TeardownTimeout, 2 * time.Minute},
		{"HandoffTimeout", cfg.HandoffTimeout, 10*time.Minute + 5*time.Minute + 6*5*time.Minute + 15*time.Minute},
		{"PollInterval", cfg.PollInterval, 500 * time.Millisecond},
	}
	for _, d := range durations {
		if d.got != d.want {
			t.Errorf("%s = %v, want %v", d.name, d.got, d.want)
		}
	}
	paths := map[string][2]string{
		"SeedStageDir":  {cfg.SeedStageDir, "/seed"},
		"SeedReadyDir":  {cfg.SeedReadyDir, "/seed-ready"},
		"BaseProofPath": {cfg.BaseProofPath, "/handoff-base.txt"},
		"CredProofPath": {cfg.CredProofPath, "/handoff-cred.txt"},
	}
	for name, p := range paths {
		if p[0] != p[1] {
			t.Errorf("%s = %q, want %q", name, p[0], p[1])
		}
	}
	limits := []struct {
		name      string
		got, want int64
	}{
		{"MaxSeedBytes", cfg.MaxSeedBytes, 512 << 20},
		{"MaxSeedEntries", int64(cfg.MaxSeedEntries), 100_000},
		{"MaxExportBytes", cfg.MaxExportBytes, 2 << 30},
		{"MaxArchiveBytes", cfg.MaxArchiveBytes, 4 << 30},
		{"MaxExportEntries", int64(cfg.MaxExportEntries), 10_000},
		{"MaxManifestBytes", cfg.MaxManifestBytes, 64 << 20},
	}
	for _, l := range limits {
		if l.got != l.want {
			t.Errorf("%s = %d, want %d", l.name, l.got, l.want)
		}
	}
}

func TestConfigRefusesAgentImageThatIsSetButNotDigestPinned(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.AgentImage = "example.test/agent:latest"
	if err := cfg.validate(); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("tag-only AgentImage: validate() = %v, want ErrInvalidConfig", err)
	}
	cfg.AgentImage = "example.test/agent@sha256:" + strings.Repeat("1", 64)
	if err := cfg.validate(); err != nil {
		t.Errorf("pinned AgentImage: validate() = %v, want nil", err)
	}
}

func TestConfigRefusesSeedStagingInsideTheWorkspaceMount(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*Config){
		"stage dir":  func(c *Config) { c.SeedStageDir = c.WorkspaceTarget + "/seed" },
		"ready dir":  func(c *Config) { c.SeedReadyDir = c.WorkspaceTarget + "/seed-ready" },
		"base proof": func(c *Config) { c.BaseProofPath = c.WorkspaceTarget + "/base.txt" },
		"cred proof": func(c *Config) { c.CredProofPath = c.WorkspaceTarget + "/cred.txt" },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig()
			mutate(&cfg)
			if err := cfg.validate(); !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("validate() = %v, want ErrInvalidConfig", err)
			}
		})
	}
}
