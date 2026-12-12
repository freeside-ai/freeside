package claude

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

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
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

func TestLiveClaudeAdapterConformance(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_WARD_LIVE_TEST=1, FREESIDE_WARD_CLAUDE_AGENT_IMAGE, FREESIDE_WARD_EXPORTER_IMAGE, and CLAUDE_CODE_OAUTH_TOKEN; see daemon/README.md")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	launch := newLiveClaudeLaunch(ctx, t)
	result := launch.run(ctx, t)
	defer func() { _ = os.RemoveAll(result.ExportDir) }()
	task, id := launch.task, launch.id
	observed, err := JudgeConformance(result, task, id, []string{"api.anthropic.com:443"})
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(observed, adapter.LaunchCapabilities) {
		for _, entry := range result.Evidence.Entries {
			if entry.Label != "agent-transcript" {
				continue
			}
			body, readErr := conformanceBlob(result.ExportDir, export.EvidenceBlobsDirname, entry.Digest, entry.Size)
			if readErr != nil {
				t.Fatal(readErr)
			}
			for _, line := range bytes.Split(body, []byte("\n")) {
				var record map[string]json.RawMessage
				if json.Unmarshal(line, &record) != nil || string(record["type"]) != `"system"` || string(record["subtype"]) != `"init"` {
					continue
				}
				var keys []string
				for key := range record {
					keys = append(keys, key)
				}
				slices.Sort(keys)
				var session string
				_ = json.Unmarshal(record["session_id"], &session)
				var servers, plugins []json.RawMessage
				serverErr, pluginErr := json.Unmarshal(record["mcp_servers"], &servers), json.Unmarshal(record["plugins"], &plugins)
				t.Logf("init keys=%v; session matches=%t; MCP array=%t count=%d; plugin array=%t count=%d", keys, session == sessionIDFor(id), serverErr == nil && servers != nil, len(servers), pluginErr == nil && plugins != nil, len(plugins))
			}
		}
		t.Fatalf("observed %v, require %v", observed, adapter.LaunchCapabilities)
	}
}

type liveClaudeLaunch struct {
	runtime  ward.Runtime
	exporter string
	volume   string
	backend  *ward.Backend
	spec     runnerio.HandoffSpec
	task     ConformanceTask
	id       domain.InvocationID
}

func newLiveClaudeLaunch(ctx context.Context, t *testing.T) liveClaudeLaunch {
	t.Helper()
	image, exporter := os.Getenv("FREESIDE_WARD_CLAUDE_AGENT_IMAGE"), os.Getenv("FREESIDE_WARD_EXPORTER_IMAGE")
	if !strings.Contains(image, "@sha256:") || !strings.Contains(exporter, "@sha256:") {
		t.Fatal("both live-test images must be digest pinned")
	}
	token, err := runnerio.NewSetupToken([]byte(os.Getenv(tokenEnv)))
	if err != nil {
		t.Fatal("CLAUDE_CODE_OAUTH_TOKEN must contain a setup token")
	}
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
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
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
	seedRoot := t.TempDir()
	backend, err := ward.New(runtime, ward.Config{
		AgentImage: image, ExporterImage: exporter, ExporterCommand: export.HelperCommand(),
		SeedRoot: seedRoot, ExportRoot: t.TempDir(), ProviderEndpoints: []string{"api.anthropic.com:443"},
		Scanner: conformanceLiveScanner{token.Reveal()}, AuthStoreLeaser: adapters.Leaser, HandoffTimeout: 3 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	seed, err := os.MkdirTemp(seedRoot, "task-")
	if err != nil {
		t.Fatal(err)
	}
	task, err := NewConformanceTask(ctx, seed, domain.BaseRevision{
		Repo: "freeside-ai/conformance", RepositoryID: 1, BaseRef: "refs/heads/main",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := domain.InvocationID(name)
	spec, err := ConformanceHandoff(ctx, ConformanceInput{
		Task: task, InvocationID: id, Image: domain.ImageRef(image), Identity: "live-claude", Volumes: adapters.Leaser,
		RouteModelID: "claude-sonnet-4-6", NativeEffort: "low",
	})
	if err != nil {
		t.Fatal(err)
	}
	return liveClaudeLaunch{
		runtime: runtime, exporter: exporter, volume: name, backend: backend, spec: spec, task: task, id: id,
	}
}

func (l liveClaudeLaunch) run(ctx context.Context, t *testing.T) *runnerio.HandoffResult {
	t.Helper()
	result, err := l.backend.Handoff(ctx, l.spec)
	if err != nil {
		t.Fatal(err)
	}
	return result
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
	if err := os.WriteFile(filepath.Join(input, "token"), token.Reveal(), 0o600); err != nil { //nolint:gosec // test-owned private directory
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
