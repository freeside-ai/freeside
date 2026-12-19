package claudetest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

type conformanceLiveScanner struct{ token []byte }

func (s conformanceLiveScanner) Scan(ctx context.Context, dir string) error {
	return filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		body, err := os.ReadFile(path) //nolint:gosec // gate-verified export in private test directory
		if err != nil {
			return err
		}
		if bytes.Contains(body, s.token) {
			return fmt.Errorf("%w: setup token appeared in export", runnerio.ErrOutputScanRefused)
		}
		return nil
	})
}

type Fixture struct {
	runtime  ward.Runtime
	backend  *ward.Backend
	exporter string
	Volume   string
	Volumes  *credential.StoreLeaser
}

func New(
	ctx context.Context, t *testing.T, st *store.Store, seedRoot, image, exporter string, token runnerio.SetupToken,
) *Fixture {
	t.Helper()
	bin, err := exec.LookPath("container")
	if err != nil {
		t.Fatal(err)
	}
	runtime := ward.NewCLIRuntime(bin)
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	name := "freeside-adapter-live-" + hex.EncodeToString(nonce[:])
	adapters, err := wardstore.New(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.CreateVolume(ctx, name, 2, nil); err != nil {
		t.Fatal(err)
	}
	before, err := runtime.InspectVolume(ctx, name)
	if err != nil || !before.LabelsObserved || before.CreationDate == "" {
		t.Fatalf("cannot establish credential-volume ownership: %s", name)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), time.Minute)
		defer done()
		now, err := runtime.InspectVolume(cleanup, name)
		if err != nil || !now.LabelsObserved || now.CreationDate != before.CreationDate || !slices.Equal(now.Labels, before.Labels) {
			t.Errorf("credential volume ownership changed; retained %s", name)
			return
		}
		if err := runtime.DeleteVolume(cleanup, name); err != nil {
			t.Errorf("remove test credential volume %s: %v", name, err)
		}
	})
	seedLiveCredentialVolume(ctx, t, runtime, exporter, name, token)
	recordLiveVolumeEnrollment(ctx, t, st, name, token)
	backend, err := ward.New(runtime, ward.Config{
		AgentImage: image, ExporterImage: exporter, ExporterCommand: export.HelperCommand(),
		SeedRoot: seedRoot, ExportRoot: t.TempDir(), ProviderEndpoints: []string{"api.anthropic.com:443"},
		Scanner: conformanceLiveScanner{token.Reveal()}, AuthStoreLeaser: adapters.Leaser, HandoffTimeout: 3 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &Fixture{runtime: runtime, backend: backend, exporter: exporter, Volume: name, Volumes: adapters.Leaser}
}

func (f *Fixture) Handoff(ctx context.Context, spec runnerio.HandoffSpec) (*runnerio.HandoffResult, error) {
	return f.backend.Handoff(ctx, spec)
}

func (f *Fixture) Observe(ctx context.Context) (runnerio.SetupTokenIntegrity, error) {
	return ward.ObserveSetupTokenIntegrity(ctx, f.runtime, f.exporter, f.Volume, nil)
}

func seedLiveCredentialVolume(
	ctx context.Context, t *testing.T, runtime ward.Runtime, exporter, volume string, token runnerio.SetupToken,
) {
	t.Helper()
	input, ready := filepath.Join(t.TempDir(), "input"), filepath.Join(t.TempDir(), "ready")
	for _, dir := range []string{input, ready} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(input, "token"), token.Reveal(), 0o600); err != nil {
		t.Fatal("stage the setup token")
	}
	if err := os.WriteFile(filepath.Join(ready, "ready"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	seeder := volume + "-seed"
	if err := runtime.CreateContainer(ctx, ward.ContainerSpec{
		Name: seeder, Image: exporter, Size: runnerio.DefaultLaunchSize(runnerio.LaunchConformance), NetworkDisabled: true,
		Mounts: []ward.Mount{{Type: ward.MountVolume, Source: volume, Target: "/credential-volume"}},
		Command: []string{"sh", "-c", "set -e; n=0; while [ ! -f /credential-ready/ready ]; do n=$((n+1)); " +
			"[ \"$n\" -le 60 ] || exit 1; sleep 1; done; rm -rf /credential-volume/lost+found; " +
			"cp /credential-input/token /credential-volume/token; chown 0:0 /credential-volume /credential-volume/token; " +
			"chmod 0755 /credential-volume; chmod 0400 /credential-volume/token; sync"},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), time.Minute)
		defer done()
		_ = runtime.StopContainer(cleanup, seeder)
		if err := runtime.DeleteContainer(cleanup, seeder); err != nil {
			t.Errorf("remove test credential seeder %s: %v", seeder, err)
		}
	})
	if err := runtime.StartContainer(ctx, seeder); err != nil {
		t.Fatal(err)
	}
	for _, staged := range []struct{ source, target string }{
		{input, "/credential-input"}, {ready, "/credential-ready"},
	} {
		if err := runtime.CopyIntoContainer(ctx, seeder, staged.source, staged.target); err != nil {
			t.Fatal(err)
		}
	}
	for {
		report, err := runtime.Inspect(ctx, seeder)
		if err != nil {
			t.Fatal(err)
		}
		if report.State == ward.StateStopped {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("credential seeder %s is still %q", seeder, report.State)
		case <-time.After(500 * time.Millisecond):
		}
	}
	if err := ward.InspectCredentialVolumeManifest(
		ctx, runtime, exporter, volume, runnerio.CredentialManifestSetupToken, nil,
	); err != nil {
		t.Fatal(err)
	}
}

func recordLiveVolumeEnrollment(
	ctx context.Context, t *testing.T, st *store.Store, volume string, token runnerio.SetupToken,
) {
	t.Helper()
	const (
		identity   = domain.AuthIdentityID("live-claude")
		enrollment = domain.ClientEnrollmentID("live-claude/claude_code")
		account    = "operator-live-test"
	)
	digest := domain.Digest(contentaddr.Sum(token.Reveal()))
	now := time.Now().UTC()
	enrollments := credential.NewEnrollmentStore(st)
	lease, err := enrollments.Begin(ctx, domain.AuthIdentity{
		ID: identity, Provider: domain.AuthProviderClaude, AccountBinding: account,
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "live-test",
		Interim: domain.InterimClientFacts{AuthStoreVolume: volume, RefreshStrategy: domain.RefreshOnDemand},
	}, runnerio.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: enrollment, AuthIdentityID: identity, HarnessClient: domain.HarnessClientClaudeCode,
			Route: "claude-direct", AuthMethod: domain.AuthMethodSetupToken,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true, AccountBinding: account,
		},
		Binding: domain.LeaseGenerationBinding{
			EnrollmentID: enrollment, AuthStoreVolume: volume, StoreManifestDigest: &digest,
		},
	}, "live-claude-enrollment", now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enrollments.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: enrollment, AuthStoreVolume: volume, StoreManifestDigest: &digest,
		LeaseFence: lease.Fence, AccountBinding: account, RecordedAt: now,
	}, now); err != nil {
		t.Fatal(err)
	}
	adapters, err := wardstore.New(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(ctx, identity, "live-claude-enrollment", lease.Fence, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func RunNetworklessProbe(t *testing.T, input map[string][]byte) []byte {
	t.Helper()
	image := os.Getenv("FREESIDE_PROMPT_IMAGE")
	if !strings.Contains(image, "@sha256:") {
		t.Fatal("a cached digest-pinned image is required")
	}
	acquisition, err := os.ReadFile(os.Getenv("FREESIDE_RIG_ACQUISITION")) //nolint:gosec // explicit operator-selected acquisition file for this opt-in probe
	if err != nil {
		t.Fatal("read rig acquisition:", err)
	}
	var rig struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(acquisition, &rig); err != nil {
		t.Fatal("decode rig acquisition:", err)
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	name := "freeside-handoff-c" + hex.EncodeToString(random[:])[:31] + "-observer"
	if _, err := daemonlock.BindRigRuntimeResources(os.Getenv("FREESIDE_STATE_DIR"), rig.Token, []string{name}, nil, nil); err != nil {
		t.Fatal("register probe resource:", err)
	}
	authorization, err := daemonlock.AuthorizeRig(os.Getenv("FREESIDE_STATE_DIR"), rig.Token)
	if err != nil {
		t.Fatal("hold probe authorization:", err)
	}
	t.Cleanup(func() {
		if err := authorization.Close(); err != nil {
			t.Error(err)
		}
	})
	bin, err := exec.LookPath("container")
	if err != nil {
		t.Fatal(err)
	}
	rt := ward.NewCLIRuntime(bin)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	labels := []ward.Label{{Key: "freeside.prompt-probe", Value: name}}
	spec := ward.ContainerSpec{
		Name: name, Image: image, NetworkDisabled: true, Labels: labels,
		Size:    runnerio.DefaultLaunchSize(runnerio.LaunchConformance),
		Command: []string{"sh", "-c", "n=0; while [ ! -f /probe-ready/ready ]; do n=$((n+1)); [ \"$n\" -lt 90 ] || exit 1; sleep 1; done; exec node /probe/probe.cjs"},
	}
	if err := rt.CreateContainer(ctx, spec); err != nil {
		t.Fatal(err)
	}
	before, err := rt.Inspect(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if !before.LabelsObserved || !slices.Equal(before.Labels, labels) || before.CreationDate == "" {
		t.Fatal("probe ownership unproved; leave resource for rig recovery")
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), time.Minute)
		defer done()
		rep, err := rt.Inspect(cleanup, name)
		if err != nil || rep.CreationDate != before.CreationDate || !rep.LabelsObserved || !slices.Equal(rep.Labels, labels) {
			t.Error("probe ownership changed; leave resource for rig recovery")
			return
		}
		if rep.State != ward.StateStopped {
			if err := rt.StopContainer(cleanup, name); err != nil {
				t.Error(err)
				return
			}
		}
		if err := rt.DeleteContainer(cleanup, name); err != nil {
			t.Error(err)
			return
		}
		containers, err := rt.ListContainers(cleanup)
		if err != nil {
			t.Error(err)
			return
		}
		for _, container := range containers {
			if container.ID == name {
				t.Error("probe remains after cleanup")
			}
		}
	})
	if !before.AllowlistFieldsObserved || !before.NetworksObserved || before.NetworkAttachmentCount != 0 || len(before.Mounts) != 0 || before.SSH || len(before.PublishedPorts) != 0 || len(before.PublishedSockets) != 0 {
		t.Fatal("probe must have no network, mounts, forwarding or publication")
	}
	inputDir, ready := t.TempDir(), t.TempDir()
	for name, body := range input {
		if err := os.WriteFile(filepath.Join(inputDir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ready, "ready"), []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rt.StartContainer(ctx, name); err != nil {
		t.Fatal(err)
	}
	if err := rt.CopyIntoContainer(ctx, name, inputDir, "/probe"); err != nil {
		t.Fatal(err)
	}
	if err := rt.CopyIntoContainer(ctx, name, ready, "/probe-ready"); err != nil {
		t.Fatal(err)
	}
	poll := time.NewTicker(250 * time.Millisecond)
	defer poll.Stop()
	for {
		rep, err := rt.Inspect(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if rep.CreationDate != before.CreationDate || !rep.LabelsObserved || !slices.Equal(rep.Labels, labels) {
			t.Fatal("probe ownership changed while awaiting completion")
		}
		if rep.State == ward.StateStopped {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("probe completion:", ctx.Err())
		case <-poll.C:
		}
	}
	cmd := exec.CommandContext(ctx, bin, "logs", name) //nolint:gosec // resolved CLI, fixed operation, fixture-owned container
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := procbound.Run(cmd, procbound.DefaultWaitDelay); err != nil {
		t.Fatalf("read synthetic probe: %v", err)
	}
	return output.Bytes()
}
