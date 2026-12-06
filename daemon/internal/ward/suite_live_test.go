package ward

import (
	"bytes"
	"context"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func requireLiveContainer(t *testing.T) string {
	t.Helper()
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("live conformance test skipped: set FREESIDE_WARD_LIVE_TEST=1 (requires macOS, Apple container 1.1.0, `container system start`, and the pinned alpine:3.22 image)")
	}
	bin, err := osexec.LookPath("container")
	if err != nil {
		t.Fatalf("container CLI not on PATH: %v", err)
	}
	if out, err := osexec.Command(bin, "image", "pull", liveImage).CombinedOutput(); err != nil { //nolint:gosec // fixed args, resolved CLI path
		t.Logf("image pull (continuing; may be cached): %v: %s", err, out)
	}
	return bin
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveConformanceSuite(t *testing.T) {
	bin := requireLiveContainer(t)
	ctx := context.Background()
	rt := NewCLIRuntime(bin)
	runID := fmt.Sprintf("conf-%d", time.Now().UnixNano())
	registryRunID := runID + "-reg"

	names, registryNames := namesFor(runID), namesFor(registryRunID)
	prefix := conformanceObjectPrefix + runID + "-"
	t.Cleanup(func() {
		for _, c := range []string{
			names.Agent, names.WriterObserver, names.Exporter,
			registryNames.Agent, registryNames.WriterObserver, registryNames.Exporter,
			prefix + "seed", prefix + "audit", prefix + "prejob",
			prefix + networklessProbeSuffix, prefix + networklessLivenessProbeSuffix,
			prefix + "excl-writer", prefix + "excl-second",
		} {
			_ = rt.StopContainer(ctx, c)
			_ = rt.DeleteContainer(ctx, c)
		}
		for _, v := range []string{
			names.Workspace, registryNames.Workspace, prefix + "cred", prefix + "excl-ws",
			prefix + networklessLivenessVolumeProbeSuffix,
		} {
			_ = rt.DeleteVolume(ctx, v)
		}
		_ = rt.DeleteNetwork(ctx, names.Network)
		_ = rt.DeleteNetwork(ctx, registryNames.Network)
	})

	scanner := scannerFunc(func(_ context.Context, dir string) error {
		return filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p) //nolint:gosec // walking the gate-owned verified output
			if err != nil {
				return err
			}
			if bytes.Contains(data, []byte(liveMarker)) {
				return fmt.Errorf("credential marker found in %s", p)
			}
			return nil
		})
	})

	seedRoot := t.TempDir()
	seedDir := initLiveSeedCheckout(t, seedRoot)
	if err := os.WriteFile(filepath.Join(seedDir, "README.md"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := commitLiveSeedCheckout(t, seedDir)
	for _, path := range []string{filepath.Join(seedRoot, ".DS_Store"), filepath.Join(seedDir, ".DS_Store")} {
		if err := os.WriteFile(path, []byte("finder metadata\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{
		ProviderEndpoints: []string{"api.anthropic.com:443"},
		ExporterImage:     liveExporterImage(t),
		ExporterCommand:   export.HelperCommand(),
		WriterStopTimeout: 3 * time.Minute,
		ExporterTimeout:   3 * time.Minute,
		SeedRoot:          seedRoot,
		Scanner:           scanner,
	}
	requireExporterGit(t, bin, cfg.ExporterImage)
	b, err := New(rt, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSuite(b, SuiteFixture{
		AgentImage:       liveImage,
		CredentialMarker: liveMarker,
		RunID:            runID,
		RegistryRunID:    registryRunID,
		Seed: WorkspaceSeed{
			Mode: SeedBaseCheckout, SourceDir: seedDir, Base: base,
		},
	}, WithConformanceRecorder(&recordingConformance{}))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Full(ctx); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	if err := s.PreJob(ctx); err != nil {
		t.Fatalf("PreJob = %v, want nil", err)
	}
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveConformanceSameVMRefutation(t *testing.T) {
	bin := requireLiveContainer(t)
	ctx := context.Background()
	rt := NewCLIRuntime(bin)
	runID := fmt.Sprintf("refute-%d", time.Now().UnixNano())
	ws := "freeside-ward-refute-ws-" + runID
	cred := "freeside-ward-refute-cred-" + runID
	sameVM := "freeside-ward-refute-samevm-" + runID

	t.Cleanup(func() {
		_, _ = run(bin, "stop", sameVM)
		_, _ = run(bin, "delete", sameVM)
		_ = rt.DeleteVolume(ctx, ws)
		_ = rt.DeleteVolume(ctx, cred)
	})

	if err := rt.CreateVolume(ctx, ws, 64, nil); err != nil {
		t.Fatalf("create workspace volume: %v", err)
	}
	if err := rt.CreateVolume(ctx, cred, 8, nil); err != nil {
		t.Fatalf("create credential volume: %v", err)
	}
	if out, err := run(bin, "run", "--rm", "--name", "freeside-ward-refute-seed-"+runID,
		"--mount", "type=volume,source="+cred+",target=/credentials",
		liveImage, "sh", "-c",
		"printf '%s\\n' "+liveMarker+" > /credentials/token; sync"); err != nil {
		t.Fatalf("seed credential: %v: %s", err, out)
	}

	if out, err := run(bin, "run", "--detach", "--cap-add", "CAP_SYS_ADMIN", "--name", sameVM,
		"--mount", "type=volume,source="+ws+",target=/workspace",
		"--mount", "type=volume,source="+cred+",target=/credentials,readonly",
		liveImage, "sleep", "300"); err != nil {
		t.Fatalf("start same-VM container: %v: %s", err, out)
	}

	if out, err := run(bin, "exec", sameVM, "sh", "-c",
		`grep " /credentials " /proc/mounts | cut -d " " -f 1 > /tmp/credential-device; umount /credentials; cat /tmp/credential-device`); err != nil {
		t.Fatalf("guest unmount: %v: %s", err, out)
	} else if !strings.HasPrefix(strings.TrimSpace(out), "/dev/") {
		t.Fatalf("guest unmount did not report a block device, got %q", out)
	}

	out, err := run(bin, "exec", sameVM, "sh", "-c",
		`mkdir /credential-remount; mount -t ext4 -o ro "$(cat /tmp/credential-device)" /credential-remount; test "$(cat /credential-remount/token)" = `+liveMarker)
	if err != nil {
		t.Fatalf("same-VM guest unmount detached the credential (marker unreadable after remount): %v: %s\n"+
			"this would contradict the spike's refutation; the same-VM class must stay refuted", err, out)
	}
}

func run(bin string, args ...string) (string, error) {
	out, err := osexec.Command(bin, args...).CombinedOutput() //nolint:gosec // resolved CLI path, fixed test args
	return string(out), err
}
