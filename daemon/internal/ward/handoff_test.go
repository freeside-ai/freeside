package ward

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type handoffFixture struct {
	rt          *fakeRuntime
	cfg         Config
	sleeps      *int
	scratchRoot string
}

func newHandoffFixture(t *testing.T) *handoffFixture {
	t.Helper()
	sleeps := 0
	cfg := testConfig()
	cfg.ExportRoot = t.TempDir()
	cfg.PollInterval = 100 * time.Millisecond
	cfg.WriterStopTimeout = time.Second
	cfg.ExporterTimeout = time.Second
	cfg.Sleep = func(context.Context, time.Duration) error {
		sleeps++
		return nil
	}
	cfg.checkSeedWorkspace = func(context.Context, string, int, string) error { return nil }
	return &handoffFixture{rt: newFakeRuntime(t), cfg: cfg, sleeps: &sleeps}
}

func (fx *handoffFixture) isolateScratch(t *testing.T) {
	t.Helper()
	fx.scratchRoot = t.TempDir()
	fx.cfg.ScratchParent = fx.scratchRoot
	t.Setenv("TMPDIR", fx.scratchRoot)
}

func (fx *handoffFixture) backend(t *testing.T) *Backend {
	t.Helper()
	b, err := New(fx.rt, fx.cfg)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (fx *handoffFixture) codexReviewLifecycle(t *testing.T) *CodexReviewLifecycle {
	t.Helper()
	lifecycle, err := NewCodexReviewLifecycle(fx.rt, fx.cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	return lifecycle
}

func (fx *handoffFixture) run(t *testing.T) (*HandoffResult, error) {
	t.Helper()
	res, err := fx.backend(t).Handoff(context.Background(), testHandoffSpec())
	if res != nil {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	return res, err
}

func (fx *handoffFixture) seed(t *testing.T) HandoffSpec {
	t.Helper()
	root := t.TempDir()
	dir := writeSeedCheckout(t, root, testBaseSHA)
	fx.cfg.SeedRoot = root
	hs := testHandoffSpec()
	hs.Seed = WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: dir, Base: testBaseRevision()}
	return hs
}

func (fx *handoffFixture) runSeeded(t *testing.T) (*HandoffResult, error) {
	t.Helper()
	hs := fx.seed(t)
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if res != nil {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	return res, err
}

func TestHandoffChecksCanonicalSeedSnapshotBeforeLaunchingAContainer(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := fx.seed(t)
	fx.cfg.checkSeedWorkspace = func(_ context.Context, dir string, _ int, _ string) error {
		if dir == hs.Seed.SourceDir {
			t.Error("workspace check received the caller-controlled checkout")
		}
		config, err := os.ReadFile(filepath.Join(dir, ".git", "config")) //nolint:gosec // G304: injected path is the test-owned staged snapshot
		if err != nil {
			t.Fatalf("read staged git config: %v", err)
		}
		if !bytes.Contains(config, []byte("[user]\n")) {
			t.Errorf("staged git config was not canonicalized: %q", config)
		}
		return failf(CheckWorkspaceSeeding, "workspace not clean: debris.txt")
	}
	_, err := fx.backend(t).Handoff(context.Background(), hs)
	wantCheckFailure(t, err, CheckWorkspaceSeeding)
	for _, call := range fx.rt.calls {
		if strings.HasPrefix(call, "create-container ") || strings.HasPrefix(call, "start-container ") {
			t.Errorf("workspace preflight failure still launched a container: %v", fx.rt.calls)
			break
		}
	}
}

func TestHandoffRefusesASeedLargerThanTheWorkspaceVolume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		sizeMB  int64
		refused bool
	}{
		{"seed past the volume", 1, true},
		{"seed within the volume", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newHandoffFixture(t)
			hs := fx.seed(t)
			hs.WorkspaceSizeMB = tc.sizeMB
			big := bytes.Repeat([]byte("x"), 1<<20+1)
			if err := os.WriteFile(filepath.Join(hs.Seed.SourceDir, "big.bin"), big, 0o600); err != nil {
				t.Fatal(err)
			}
			res, err := fx.backend(t).Handoff(context.Background(), hs)
			if res != nil {
				t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
			}
			if !tc.refused {
				if err != nil {
					t.Fatalf("seed within the volume: %v", err)
				}
				return
			}
			wantCheckFailure(t, err, CheckWorkspaceSeeding)
			var failure *ConformanceFailure
			if !errors.As(err, &failure) || failure.Reason != "seed source exceeds the 1 MiB workspace volume" {
				t.Fatalf("refusal = %v, want it to name the 1 MiB workspace volume", err)
			}
			for _, call := range fx.rt.calls {
				if strings.HasPrefix(call, "create-container ") || strings.HasPrefix(call, "start-container ") {
					t.Fatalf("an oversized seed still launched a container: %v", fx.rt.calls)
				}
			}
		})
	}
}

func TestHandoffRejectsSourceGitConfigBeforeWorkspaceCheck(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := fx.seed(t)
	configPath := filepath.Join(hs.Seed.SourceDir, ".git", "config")
	config, err := os.ReadFile(configPath) //nolint:gosec // G304: fixture path is under the test-owned seed checkout
	if err != nil {
		t.Fatal(err)
	}
	config = append(config, []byte("\n[filter \"unexpected\"]\n\tclean = cat\n")...)
	if err := os.WriteFile(configPath, config, 0o600); err != nil { //nolint:gosec // G703: fixture path is under the test-owned seed checkout
		t.Fatal(err)
	}
	checked := false
	fx.cfg.checkSeedWorkspace = func(context.Context, string, int, string) error {
		checked = true
		return nil
	}
	_, err = fx.backend(t).Handoff(context.Background(), hs)
	wantCheckFailure(t, err, CheckWorkspaceSeeding)
	if checked {
		t.Error("workspace check ran before source Git config was rejected")
	}
	for _, call := range fx.rt.calls {
		if strings.HasPrefix(call, "create-container ") || strings.HasPrefix(call, "start-container ") {
			t.Errorf("source Git config failure still launched a container: %v", fx.rt.calls)
			break
		}
	}
}

func (fx *handoffFixture) assertReaped(t *testing.T) {
	t.Helper()
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	for name := range fx.rt.ctrs {
		t.Errorf("container %q survived teardown", name)
	}
	for name := range fx.rt.vols {
		t.Errorf("volume %q survived teardown", name)
	}
	for name := range fx.rt.nets {
		t.Errorf("network %q survived teardown", name)
	}
}

func wantCheckFailure(t *testing.T, err error, want Check) {
	t.Helper()
	var cf *ConformanceFailure
	if !errors.As(err, &cf) {
		t.Fatalf("error = %v, want ConformanceFailure", err)
	}
	if cf.Check != want {
		t.Fatalf("Check = %q, want %q (reason: %s)", cf.Check, want, cf.Reason)
	}
	if !errors.Is(err, ErrConformance) {
		t.Error("failure does not unwrap to ErrConformance")
	}
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestHandoffSuccess(t *testing.T) {
	fx := newHandoffFixture(t)
	fx.isolateScratch(t)
	res, err := fx.run(t)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}

	if res.Admission.Backend != BackendName {
		t.Errorf("Admission.Backend = %q, want %q", res.Admission.Backend, BackendName)
	}
	for _, c := range declaredCapabilities {
		if !res.Admission.Declared.Has(c) {
			t.Errorf("Admission.Declared missing %q", c)
		}
	}
	if len(res.Manifest.Entries) != 1 {
		t.Errorf("Manifest entries = %d, want 1", len(res.Manifest.Entries))
	}
	if _, err := os.Stat(filepath.Join(res.ExportDir, "manifest.json")); err != nil {
		t.Errorf("released output dir: %v", err)
	}
	if filepath.Dir(res.ExportDir) != fx.cfg.ExportRoot {
		t.Errorf("released output parent = %q, want durable root %q",
			filepath.Dir(res.ExportDir), fx.cfg.ExportRoot)
	}
	if gotRunID, ok := parseHandoffExportDirName(filepath.Base(res.ExportDir)); !ok || gotRunID != testHandoffSpec().RunID {
		t.Errorf("parseHandoffExportDirName(%q) = (%q, %v), want (%q, true)",
			filepath.Base(res.ExportDir), gotRunID, ok, testHandoffSpec().RunID)
	}
	fx.assertOnlyExportSurvives(t, res)
	fx.assertReaped(t)
}

func TestHandoffScratchCheckIgnoresForeignDirs(t *testing.T) {
	shared := t.TempDir()
	t.Setenv("TMPDIR", shared)
	foreign := filepath.Join(shared, "freeside-handoff-"+testHandoffSpec().RunID+"-tar-foreign")
	if err := os.Mkdir(foreign, 0o700); err != nil {
		t.Fatal(err)
	}

	fx := newHandoffFixture(t)
	fx.isolateScratch(t)
	res, err := fx.run(t)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	fx.assertOnlyExportSurvives(t, res)
	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("foreign scratch dir: %v", err)
	}
}

func (fx *handoffFixture) assertOnlyExportSurvives(t *testing.T, res *HandoffResult) {
	t.Helper()
	got := fx.scratchDirs(t, testHandoffSpec().RunID)
	if len(got) != 1 || got[0] != res.ExportDir {
		t.Errorf("handoff scratch left = %v, want only the output dir %s", got, res.ExportDir)
	}
}

func TestHandoffRecordsProviderOnlyAllowlist(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	res, err := fx.run(t)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	if res.Egress.Profile != domain.EgressProviderOnly ||
		!slices.Equal(res.Egress.Allowlist, []string{"provider.example:443"}) ||
		res.Egress.RegistrySetDigest != "" {
		t.Errorf("Egress = %+v, want provider_only over the provider endpoint alone", res.Egress)
	}
}

func TestHandoffRecordsProviderRegistryAllowlist(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := testRegistryHandoffSpec()
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	set, err := domain.NewRegistrySet(hs.RegistryHosts)
	if err != nil {
		t.Fatal(err)
	}
	wantDigest, err := set.Digest()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"provider.example:443", "proxy.golang.org:443", "registry.npmjs.org:443"}
	if res.Egress.Profile != domain.EgressProviderRegistry ||
		!slices.Equal(res.Egress.Allowlist, want) ||
		res.Egress.RegistrySetDigest != wantDigest || !res.Egress.HostOnly {
		t.Errorf("Egress = %+v, want provider_registry over %v with digest %s", res.Egress, want, wantDigest)
	}
	fx.assertReaped(t)
}

func TestHandoffProxyResolvesDeclaredRegistries(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := testRegistryHandoffSpec()
	var (
		mu     sync.Mutex
		looked []string
		dialed []string
	)
	fx.cfg.EgressLookupIP = func(_ context.Context, host string) ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		looked = append(looked, host)
		return []netip.Addr{netip.MustParseAddr("104.16.3.34")}, nil
	}
	fx.cfg.EgressDialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		dialed = append(dialed, address)
		return nil, errors.New("scripted dial refusal")
	}
	connectStatus := func(proxy, authority string) string {
		conn, err := net.DialTimeout("tcp4", proxy, time.Second)
		if err != nil {
			t.Fatalf("dial the writer's proxy: %v", err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", authority, authority); err != nil {
			t.Fatal(err)
		}
		status, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			t.Fatalf("read CONNECT response for %s: %v", authority, err)
		}
		return strings.TrimSpace(status)
	}
	statuses := map[string]string{}
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name != namesFor(hs.RunID).Agent {
			return nil
		}
		for _, env := range spec.Env {
			proxyURL, ok := strings.CutPrefix(env, "HTTPS_PROXY=")
			if !ok {
				continue
			}
			proxy, err := proxyAddress(proxyURL)
			if err != nil {
				return err
			}
			for _, authority := range []string{"registry.npmjs.org:443", "undeclared.example:443"} {
				statuses[authority] = connectStatus(proxy, authority)
			}
		}
		return nil
	}
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	if got := statuses["registry.npmjs.org:443"]; got != "HTTP/1.1 502 Bad Gateway" {
		t.Errorf("declared registry status = %q, want 502 from the scripted dial refusal", got)
	}
	if got := statuses["undeclared.example:443"]; got != "HTTP/1.1 403 Forbidden" {
		t.Errorf("undeclared authority status = %q, want 403", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(looked, []string{"registry.npmjs.org"}) || !slices.Equal(dialed, []string{"104.16.3.34:443"}) {
		t.Errorf("lookups = %v, dials = %v; want the declared registry resolved once and dialed at its address", looked, dialed)
	}
}

func TestHandoffRefusesMismatchedRegistrySetBeforeAnyObject(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*HandoffSpec){
		"provider_only with a registry set": func(hs *HandoffSpec) {
			hs.RegistryHosts = []string{"registry.npmjs.org"}
		},
		"provider_registry without a registry set": func(hs *HandoffSpec) {
			hs.Agent.EgressProfile = domain.EgressProviderRegistry
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			hs := testHandoffSpec()
			mutate(&hs)
			if _, err := fx.backend(t).Handoff(context.Background(), hs); !errors.Is(err, ErrInvalidHandoffSpec) {
				t.Fatalf("Handoff = %v, want ErrInvalidHandoffSpec", err)
			}
			if len(fx.rt.calls) != 0 {
				t.Errorf("runtime calls before the refusal: %v", fx.rt.calls)
			}
		})
	}
}

func TestHandoffRejectsRealizedAllowlistMismatch(t *testing.T) {
	t.Parallel()
	const provider, registry = "provider.example:443", "registry.npmjs.org:443"
	registrySpec := func() HandoffSpec {
		hs := testHandoffSpec()
		hs.Agent.EgressProfile = domain.EgressProviderRegistry
		hs.RegistryHosts = []string{"registry.npmjs.org"}
		return hs
	}
	for _, tc := range []struct {
		name       string
		spec       HandoffSpec
		providers  []string
		registries []string
	}{
		{"provider_only proxy admits a registry", testHandoffSpec(), []string{provider}, []string{registry}},
		{"provider_only proxy admits an extra provider", testHandoffSpec(), []string{"other.example:443", provider}, nil},
		{"provider_only proxy admits nothing", testHandoffSpec(), nil, nil},
		{"provider_registry proxy omits the registry", registrySpec(), []string{provider}, nil},
		{"provider_registry proxy admits an undeclared registry", registrySpec(), []string{provider}, []string{"other.example:443", registry}},
		{"provider_registry proxy dials the registry by name", registrySpec(), []string{provider, registry}, nil},
		{"provider_registry proxy omits the provider", registrySpec(), nil, []string{registry}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			fx.cfg.readEgressAllowlist = func(*connectProxy) ([]string, []string) {
				return tc.providers, tc.registries
			}
			res, err := fx.backend(t).Handoff(context.Background(), tc.spec)
			if res != nil {
				t.Fatal("mismatched allowlist returned a trusted result")
			}
			wantCheckFailure(t, err, CheckAgentEgress)
			names := namesFor(tc.spec.RunID)
			if slices.Contains(fx.rt.calls, "create-container "+names.Agent) {
				t.Error("writer container was created after the allowlist mismatch")
			}
			fx.assertReaped(t)
		})
	}
}

func TestHandoffVendorInstructionTopology(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := testHandoffSpec()
	body := []byte("# Host working principles\nOnly the admitted bytes.\n")
	sum := sha256.Sum256(body)
	hs.Agent.VendorInstructions = VendorInstructions{
		Vendor:  domain.AgentVendorClaude,
		Present: true,
		Digest:  domain.Digest(fmt.Sprintf("sha256:%x", sum)),
		Body:    body,
	}
	names := namesFor(hs.RunID)
	var agentSpec, exporterSpec ContainerSpec
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		switch spec.Name {
		case names.Agent:
			agentSpec = cloneContainerSpec(spec)
		case names.Exporter:
			exporterSpec = cloneContainerSpec(spec)
		}
		return nil
	}
	fx.rt.onCopyIntoContainer = func(id, hostDir, targetDir string) error {
		if id != names.InstructionSeeder || targetDir != instructionStageDir {
			return nil
		}
		entries, err := os.ReadDir(hostDir)
		if err != nil {
			return err
		}
		if len(entries) != 1 || entries[0].Name() != instructionFileName {
			return fmt.Errorf("instruction snapshot entries = %v, want only %s",
				entries, instructionFileName)
		}
		got, err := os.ReadFile( //nolint:gosec // fake-runtime callback receives a gate-owned test directory
			filepath.Join(hostDir, instructionFileName),
		)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, body) {
			return fmt.Errorf("instruction snapshot bytes changed")
		}
		return nil
	}

	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })

	if len(agentSpec.Mounts) != 4 {
		t.Fatalf("agent mounts = %+v, want workspace, credential, instructions, live-read", agentSpec.Mounts)
	}
	instructions := agentSpec.Mounts[2]
	if instructions.Source != names.Instructions ||
		instructions.Target != claudeInstructionMountTarget ||
		!instructions.ReadOnly {
		t.Errorf("instruction mount = %+v, want admitted volume read-only at %s",
			instructions, claudeInstructionMountTarget)
	}
	if len(exporterSpec.Mounts) != 1 ||
		exporterSpec.Mounts[0].Source != names.Workspace {
		t.Errorf("exporter mounts = %+v, want only the candidate workspace", exporterSpec.Mounts)
	}
	if got := fx.rt.instructionState[names.Instructions]; !bytes.Equal(got, body) {
		t.Errorf("materialized instruction bytes = %q, want exact admitted bytes", got)
	}
	fx.assertReaped(t)
}

func TestHandoffRejectsUnenforcedEgress(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.rt.onInspectNetwork = func(_ string, report NetworkReport) (NetworkReport, error) {
		report.Mode = NetworkNAT
		return report, nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckAgentEgress)
	fx.assertReaped(t)
}

func TestHandoffRejectsUndeclaredAgentAttachment(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onInspect = func(id string, report InspectReport) (InspectReport, error) {
		if id == names.Agent {
			report.Networks = []string{"default"}
			report.NetworkAttachmentCount = 1
		}
		return report, nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckControlPlaneIsolation)
	fx.assertReaped(t)
}

func TestHandoffRejectsNetworkReplacementBeforeWriterStart(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	var inspections int
	fx.rt.onInspectNetwork = func(_ string, report NetworkReport) (NetworkReport, error) {
		inspections++
		if inspections == 2 {
			report.CreationDate = "replacement"
		}
		return report, nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckAgentEgress)
	names := namesFor(testHandoffSpec().RunID)
	if fx.rt.callIndex("start-container "+names.Agent) >= 0 {
		t.Fatal("writer started after the provider network was replaced")
	}
	fx.assertReaped(t)
}

func TestHandoffNetworkCleanupFailureFailsClosed(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.rt.onDeleteNetwork = func(string) (bool, error) { return true, nil }
	res, err := fx.run(t)
	if res != nil {
		t.Fatal("cleanup-failed handoff returned a trusted result")
	}
	wantCheckFailure(t, err, CheckTeardown)
}

func TestHandoffReapsAmbiguousNetworkCreate(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.rt.createNetworkThenFail = true
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckAgentEgress)
	fx.assertReaped(t)
}

func TestHandoffRequiresNetworkAbsenceProofAfterListFailure(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	var lists int
	fx.rt.onListNetworks = func(list []NetworkSummary) ([]NetworkSummary, error) {
		lists++
		if lists <= 2 {
			return nil, errors.New("network list unavailable")
		}
		return list, nil
	}
	res, err := fx.run(t)
	if res != nil {
		t.Fatal("absence-unproven handoff returned a trusted result")
	}
	wantCheckFailure(t, err, CheckTeardown)
}

func TestArchiveCapWriterBoundary(t *testing.T) {
	t.Parallel()
	t.Run("exact fit", func(t *testing.T) {
		var dest bytes.Buffer
		w := &archiveCapWriter{dest: &dest, remaining: 8}
		if n, err := w.Write([]byte("12345678")); err != nil || n != 8 || w.overflow {
			t.Fatalf("Write = (%d, %v), overflow=%v; want exact fit", n, err, w.overflow)
		}
	})

	t.Run("one byte over", func(t *testing.T) {
		var dest bytes.Buffer
		w := &archiveCapWriter{dest: &dest, remaining: 8}
		n, err := w.Write([]byte("123456789"))
		if n != 8 || !errors.Is(err, errArchiveByteCap) || !w.overflow {
			t.Fatalf("Write = (%d, %v), overflow=%v; want capped overflow", n, err, w.overflow)
		}
		if dest.Len() != 8 {
			t.Fatalf("materialized bytes = %d, want 8", dest.Len())
		}
	})
}

func TestHandoffRootFSArchiveCap(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.cfg.MaxArchiveBytes = 2048
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckExportVerification)
	fx.assertReaped(t)
}

func TestHandoffOrderObservedState(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.runningInspects[names.Agent] = 3

	if _, err := fx.run(t); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}

	idx := func(call string) int {
		i := fx.rt.callIndex(call)
		if i < 0 {
			t.Fatalf("call %q never happened", call)
		}
		return i
	}
	createAgent := idx("create-container " + names.Agent)
	inspectAgent := idx("inspect " + names.Agent)
	startAgent := idx("start-container " + names.Agent)
	deleteAgent := idx("delete-container " + names.Agent)
	createExporter := idx("create-container " + names.Exporter)
	inspectExporter := idx("inspect " + names.Exporter)
	startExporter := idx("start-container " + names.Exporter)

	agentInspects := 0
	lastAgentInspect := -1
	fx.rt.mu.Lock()
	for i, c := range fx.rt.calls {
		if c == "inspect "+names.Agent && i < deleteAgent {
			agentInspects++
			lastAgentInspect = i
		}
	}
	fx.rt.mu.Unlock()
	if agentInspects != 5 {
		t.Errorf("agent inspected %d times before delete, want 5 (pre-start + 3 running + 1 stopped)", agentInspects)
	}
	if createAgent >= inspectAgent || inspectAgent >= startAgent {
		t.Errorf("agent allowlist not pre-execution: create %d, inspect %d, start %d",
			createAgent, inspectAgent, startAgent)
	}
	if lastAgentInspect >= deleteAgent || deleteAgent >= createExporter {
		t.Errorf("writer termination out of order: last inspect %d, delete %d, exporter create %d",
			lastAgentInspect, deleteAgent, createExporter)
	}
	if createExporter >= inspectExporter || inspectExporter >= startExporter {
		t.Errorf("check 4 not pre-execution: create %d, inspect %d, start %d",
			createExporter, inspectExporter, startExporter)
	}
}

func TestHandoffSeedsBeforeTheWriterStarts(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)

	res, err := fx.runSeeded(t)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}

	if !res.Workspace.Seeded {
		t.Error("Workspace.Seeded = false, want true")
	}
	if res.Workspace.ObservedBaseSHA != testBaseSHA {
		t.Errorf("Workspace.ObservedBaseSHA = %q, want %q", res.Workspace.ObservedBaseSHA, testBaseSHA)
	}
	if res.Workspace.Volume != names.Workspace {
		t.Errorf("Workspace.Volume = %q, want %q", res.Workspace.Volume, names.Workspace)
	}

	idx := func(call string) int {
		i := fx.rt.callIndex(call)
		if i < 0 {
			t.Fatalf("call %q never happened", call)
		}
		return i
	}
	steps := []struct {
		name string
		at   int
	}{
		{"create workspace volume", idx("create-volume " + names.Workspace)},
		{"create seeder", idx("create-container " + names.Seeder)},
		{"inspect seeder (pre-execution allowlist)", idx("inspect " + names.Seeder)},
		{"start seeder", idx("start-container " + names.Seeder)},
		{"delete seeder", idx("delete-container " + names.Seeder)},
		{"create observer", idx("create-container " + names.Observer)},
		{"inspect observer (pre-execution allowlist)", idx("inspect " + names.Observer)},
		{"start observer", idx("start-container " + names.Observer)},
		{"export observer proof", idx("export " + names.Observer)},
		{"delete observer", idx("delete-container " + names.Observer)},
		{"create agent", idx("create-container " + names.Agent)},
		{"start agent", idx("start-container " + names.Agent)},
	}
	for i := 1; i < len(steps); i++ {
		if steps[i-1].at >= steps[i].at {
			t.Errorf("%s (%d) must precede %s (%d)", steps[i-1].name, steps[i-1].at, steps[i].name, steps[i].at)
		}
	}

	fx.rt.mu.Lock()
	var copies []fakeCopy
	for _, copy := range fx.rt.copies {
		if copy.id == names.Seeder {
			copies = append(copies, copy)
		}
	}
	fx.rt.mu.Unlock()
	if len(copies) != 2 {
		t.Fatalf("recorded %d copies, want 2 (staged checkout, then sentinel)", len(copies))
	}
	if copies[0].targetDir != fx.cfg.SeedStageDir {
		t.Errorf("first copy targeted %q, want the staging dir %q", copies[0].targetDir, fx.cfg.SeedStageDir)
	}
	if copies[1].targetDir != fx.cfg.SeedReadyDir {
		t.Errorf("second copy targeted %q, want the sentinel dir %q", copies[1].targetDir, fx.cfg.SeedReadyDir)
	}
	for _, c := range copies {
		if c.targetDir == fx.cfg.WorkspaceTarget ||
			strings.HasPrefix(c.targetDir, fx.cfg.WorkspaceTarget+"/") {
			t.Errorf("copy targeted %q, inside the workspace mount, where the runtime discards it silently", c.targetDir)
		}
		if c.id != names.Seeder {
			t.Errorf("copy addressed %q, want only the seeder %q", c.id, names.Seeder)
		}
	}
	fx.assertReaped(t)
}

func TestHandoffBlankSeedTouchesNoSeeder(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)

	if _, err := fx.run(t); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	for _, call := range []string{
		"create-container " + names.Seeder,
		"start-container " + names.Seeder,
	} {
		if i := fx.rt.callIndex(call); i >= 0 {
			t.Errorf("blank seed made call %q at %d, want none", call, i)
		}
	}
	fx.rt.mu.Lock()
	n := 0
	for _, copy := range fx.rt.copies {
		if copy.id == names.Seeder {
			n++
		}
	}
	fx.rt.mu.Unlock()
	if n != 0 {
		t.Errorf("blank seed performed %d copies, want 0", n)
	}
	fx.assertReaped(t)
}

func TestHandoffSeedingFailsClosed(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	cases := []struct {
		name    string
		prepare func(t *testing.T, fx *handoffFixture, hs *HandoffSpec)
		want    Check
	}{
		{"copy reports success but seeds nothing", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.copySeedsNothing = true
		}, CheckObservedBaseIdentity},
		{"copy fails", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.onCopyIntoContainer = func(string, string, string) error { return errors.New("copy refused") }
		}, CheckWorkspaceSeeding},
		{"workspace holds a different base than declared", func(t *testing.T, fx *handoffFixture, hs *HandoffSpec) {
			root := t.TempDir()
			hs.Seed.SourceDir = writeSeedCheckout(t, root, strings.Repeat("b", 40))
			fx.cfg.SeedRoot = root
		}, CheckObservedBaseIdentity},
		{"seeder started before the gate approved it", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.onInspect = runningReport(names.Seeder)
		}, CheckWorkspaceSeeding},
		{"observer started before the gate approved it", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.onInspect = runningReport(names.Observer)
		}, CheckObservedBaseIdentity},
		{"seeder holds the workspace read-only", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.onInspect = mountRewrite(names.Seeder, func(m *Mount) { m.ReadOnly = true })
		}, CheckWorkspaceSeeding},
		{"observer holds the workspace read-write", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.onInspect = mountRewrite(names.Observer, func(m *Mount) { m.ReadOnly = false })
		}, CheckObservedBaseIdentity},
		{"seeder mounts a foreign volume", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.onInspect = mountRewrite(names.Seeder, func(m *Mount) { m.Source = "someone-elses-ws" })
		}, CheckWorkspaceSeeding},
		{"seeder has a network attachment", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
				if id == names.Seeder {
					rep.NetworkAttachmentCount = 1
				}
				return rep, nil
			}
		}, CheckWorkspaceSeeding},
		{"seeder never stops", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.runningInspects[names.Seeder] = math.MaxInt - 1
		}, CheckWorkspaceSeeding},
		{"observer never stops", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.runningInspects[names.Observer] = math.MaxInt - 1
		}, CheckObservedBaseIdentity},
		{"seeder delete reports success but leaves it listed", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			subverted := false
			fx.rt.onDeleteContainer = func(id string) (bool, error) {
				if id == names.Seeder && !subverted {
					subverted = true
					return true, nil
				}
				return false, nil
			}
		}, CheckWorkspaceSeeding},
		{"observer produces no proof", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.observerProof = func(string, []byte) []byte { return nil }
		}, CheckObservedBaseIdentity},
		{"proof omits a required key", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.observerProof = func(_ string, p []byte) []byte {
				return dropProofLine(p, baseProofDetachedKey)
			}
		}, CheckObservedBaseIdentity},
		{"proof reports no git dir", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.observerProof = func(_ string, p []byte) []byte {
				return setProofValue(p, baseProofGitDirKey, "absent")
			}
		}, CheckObservedBaseIdentity},
		{"proof reports a symbolic head", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.observerProof = func(_ string, p []byte) []byte {
				return setProofValue(p, baseProofDetachedKey, "no")
			}
		}, CheckObservedBaseIdentity},
		{"proof reports a dirty worktree", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.observerProof = func(_ string, p []byte) []byte {
				return setProofValue(p, baseProofWorktreeKey, "dirty")
			}
		}, CheckObservedBaseIdentity},
		{"proof reports replacement objects", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.observerProof = func(_ string, p []byte) []byte {
				return setProofValue(p, baseProofReplacementsKey, "present")
			}
		}, CheckObservedBaseIdentity},
		{"proof replays a foreign nonce", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.observerProof = func(_ string, p []byte) []byte {
				return setProofValue(p, baseProofNonceKey, strings.Repeat("f", 32))
			}
		}, CheckObservedBaseIdentity},
		{"proof carries an unknown key", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.observerProof = func(_ string, p []byte) []byte {
				return append(p, []byte("workspace_write=succeeded\n")...)
			}
		}, CheckObservedBaseIdentity},
		{"proof repeats a key", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.observerProof = func(_ string, p []byte) []byte {
				return append(p, fmt.Appendf(nil, "%s=%s\n", baseProofSHAKey, strings.Repeat("c", 40))...)
			}
		}, CheckObservedBaseIdentity},
		{"proof is not key=value", func(_ *testing.T, fx *handoffFixture, _ *HandoffSpec) {
			fx.rt.observerProof = func(_ string, p []byte) []byte {
				return append(p, []byte("garbage\n")...)
			}
		}, CheckObservedBaseIdentity},
		{"seed source escapes the seed root", func(t *testing.T, _ *handoffFixture, hs *HandoffSpec) {
			hs.Seed.SourceDir = writeSeedCheckout(t, t.TempDir(), testBaseSHA)
		}, CheckWorkspaceSeeding},
		{"seed source carries a symlink", func(t *testing.T, _ *handoffFixture, hs *HandoffSpec) {
			if err := os.Symlink(filepath.Join(hs.Seed.SourceDir, "README.md"),
				filepath.Join(hs.Seed.SourceDir, "link.md")); err != nil {
				t.Fatal(err)
			}
		}, CheckWorkspaceSeeding},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			hs := fx.seed(t)
			tc.prepare(t, fx, &hs)
			res, err := fx.backend(t).Handoff(context.Background(), hs)
			if res != nil {
				t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
			}
			wantCheckFailure(t, err, tc.want)
			if i := fx.rt.callIndex("start-container " + names.Agent); i >= 0 {
				t.Errorf("writer started at %d despite a failed seed", i)
			}
			fx.assertReaped(t)
		})
	}
}

func runningReport(id string) func(string, InspectReport) (InspectReport, error) {
	return func(got string, rep InspectReport) (InspectReport, error) {
		if got == id && rep.State == StateStopped {
			rep.State = StateRunning
		}
		return rep, nil
	}
}

func mountRewrite(id string, f func(*Mount)) func(string, InspectReport) (InspectReport, error) {
	return func(got string, rep InspectReport) (InspectReport, error) {
		if got == id && len(rep.Mounts) > 0 {
			f(&rep.Mounts[0])
		}
		return rep, nil
	}
}

func dropProofLine(proof []byte, key string) []byte {
	var kept []string
	for _, line := range strings.Split(string(proof), "\n") {
		if line == "" || strings.HasPrefix(line, key+"=") {
			continue
		}
		kept = append(kept, line)
	}
	return []byte(strings.Join(kept, "\n") + "\n")
}

func setProofValue(proof []byte, key, value string) []byte {
	lines := strings.Split(strings.TrimRight(string(proof), "\n"), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, key+"=") {
			lines[i] = key + "=" + value
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func TestHandoffRejectsEagerStart(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	cases := []struct {
		name      string
		container string
		check     Check
	}{
		{name: "agent", container: names.Agent, check: CheckControlPlaneIsolation},
		{name: "exporter", container: names.Exporter, check: CheckExporterAllowlist},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
				if id == tc.container {
					rep.State = StateRunning
				}
				return rep, nil
			}

			_, err := fx.run(t)
			wantCheckFailure(t, err, tc.check)
			if i := fx.rt.callIndex("start-container " + tc.container); i >= 0 {
				t.Errorf("%s was started despite being observed running before explicit start", tc.name)
			}
			fx.assertReaped(t)
		})
	}
}

func TestHandoffWriterNeverStops(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.runningInspects[names.Agent] = math.MaxInt - 1

	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
	if i := fx.rt.callIndex("create-container " + names.Exporter); i >= 0 {
		t.Error("exporter was created despite an unterminated writer")
	}
	fx.assertReaped(t)
}

func TestHandoffObservationTimeoutBoundsInspect(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	cases := []struct {
		name      string
		container string
		check     Check
		setLimit  func(*Config, time.Duration)
	}{
		{
			name:      "writer",
			container: names.Agent,
			check:     CheckWriterTermination,
			setLimit:  func(c *Config, d time.Duration) { c.WriterStopTimeout = d },
		},
		{
			name:      "exporter",
			container: names.Exporter,
			check:     CheckExportVerification,
			setLimit:  func(c *Config, d time.Duration) { c.ExporterTimeout = d },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			const limit = 20 * time.Millisecond
			tc.setLimit(&fx.cfg, limit)
			fx.rt.blockInspect = tc.container

			started := time.Now()
			_, err := fx.run(t)
			wantCheckFailure(t, err, tc.check)
			if elapsed := time.Since(started); elapsed > time.Second {
				t.Errorf("Handoff returned after %s, want bounded near %s", elapsed, limit)
			}
			fx.assertReaped(t)
		})
	}
}

func TestHandoffRuntimeCannotRewriteExpectedSpec(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	cases := []struct {
		name      string
		container string
		check     Check
	}{
		{name: "writer", container: names.Agent, check: CheckControlPlaneIsolation},
		{name: "exporter", container: names.Exporter, check: CheckExporterAllowlist},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			fx.rt.onCreateContainer = func(spec ContainerSpec) error {
				if spec.Name == tc.container {
					spec.Command[0] = "runtime-rewrite"
					spec.Mounts[0].Source = "runtime-rewrite"
				}
				return nil
			}

			_, err := fx.run(t)
			wantCheckFailure(t, err, tc.check)
			fx.assertReaped(t)
		})
	}
}

func TestHandoffAgentDeleteFails(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id == names.Agent {
			return false, errors.New("runtime refused")
		}
		return false, nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
}

func TestHandoffAgentStillListed(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		return append(list, ContainerSummary{ID: names.Agent, State: StateStopped}), nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
}

func TestHandoffAmbiguousContainerCreateReaped(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	for _, id := range []string{names.Agent, names.Exporter} {
		t.Run(id, func(t *testing.T) {
			fx := newHandoffFixture(t)
			fx.rt.createThenFail = id

			if _, err := fx.run(t); err == nil {
				t.Fatal("ambiguous create returned success")
			}
			fx.assertReaped(t)
		})
	}
}

func TestHandoffAmbiguousContainerCreateReapedAfterCancellation(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	for _, id := range []string{names.Agent, names.Exporter} {
		t.Run(id, func(t *testing.T) {
			fx := newHandoffFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			fx.rt.createThenFail = id
			fx.rt.afterAmbiguousContainerCreate = cancel

			if _, err := fx.backend(t).Handoff(ctx, testHandoffSpec()); err == nil {
				t.Fatal("ambiguous canceled create returned success")
			}
			fx.assertReaped(t)
		})
	}
}

func TestHandoffAmbiguousVolumeCreateReaped(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.createVolumeThenFail = true

	if _, err := fx.run(t); err == nil {
		t.Fatal("ambiguous volume create returned success")
	}
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if _, ok := fx.rt.vols[names.Workspace]; ok {
		t.Error("workspace from ambiguous create survived teardown")
	}
	if len(fx.rt.ctrs) != 0 {
		t.Errorf("ambiguous workspace create unexpectedly touched containers: %v", fx.rt.ctrs)
	}
}

func TestHandoffAmbiguousCreateOwnershipEvidence(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	t.Run("container list falls back to inspect", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.createThenFail = names.Agent
		fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
			for i := range list {
				if list[i].ID == names.Agent {
					list[i].LabelsObserved = false
					list[i].Labels = nil
				}
			}
			return list, nil
		}

		_, err := fx.run(t)
		if err == nil {
			t.Fatal("ambiguous create returned success")
		}
		fx.assertReaped(t)
	})

	t.Run("container list and inspect both omit labels", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.createThenFail = names.Agent
		fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
			for i := range list {
				if list[i].ID == names.Agent {
					list[i].LabelsObserved = false
					list[i].Labels = nil
				}
			}
			return list, nil
		}
		fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
			if id == names.Agent {
				rep.LabelsObserved = false
				rep.Labels = nil
			}
			return rep, nil
		}

		_, err := fx.run(t)
		wantCheckFailure(t, err, CheckTeardown)
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.ctrs[names.Agent]; !ok {
			t.Error("teardown deleted an ambiguously owned container without observing its labels")
		}
	})

	t.Run("container inspect identifies another object", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.createThenFail = names.Agent
		fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
			for i := range list {
				if list[i].ID == names.Agent {
					list[i].LabelsObserved = false
					list[i].Labels = nil
				}
			}
			return list, nil
		}
		fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
			if id == names.Agent {
				rep.ID = "another-object"
			}
			return rep, nil
		}

		_, err := fx.run(t)
		wantCheckFailure(t, err, CheckTeardown)
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.ctrs[names.Agent]; !ok {
			t.Error("teardown deleted a container using another object's inspect report")
		}
	})

	t.Run("container inspect omits unrelated exporter field", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.createThenFail = names.Agent
		fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
			for i := range list {
				if list[i].ID == names.Agent {
					list[i].LabelsObserved = false
					list[i].Labels = nil
				}
			}
			return list, nil
		}
		fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
			if id == names.Agent {
				rep.AllowlistFieldsObserved = false
				rep.ImageReference = ""
			}
			return rep, nil
		}

		_, err := fx.run(t)
		if err == nil {
			t.Fatal("ambiguous create returned success")
		}
		fx.assertReaped(t)
	})

	t.Run("volume list falls back to volume inspect", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.createVolumeThenFail = true
		fx.rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
			for i := range list {
				if list[i].Name == names.Workspace {
					list[i].LabelsObserved = false
					list[i].Labels = nil
				}
			}
			return list, nil
		}

		_, err := fx.run(t)
		if err == nil {
			t.Fatal("ambiguous create returned success")
		}
		fx.assertReaped(t)
	})

	t.Run("volume list and inspect both omit labels", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.createVolumeThenFail = true
		fx.rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
			for i := range list {
				if list[i].Name == names.Workspace {
					list[i].LabelsObserved = false
					list[i].Labels = nil
				}
			}
			return list, nil
		}
		fx.rt.onInspectVolume = func(_ string, v VolumeSummary) (VolumeSummary, error) {
			v.LabelsObserved = false
			v.Labels = nil
			return v, nil
		}

		_, err := fx.run(t)
		wantCheckFailure(t, err, CheckTeardown)
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.vols[names.Workspace]; !ok {
			t.Error("teardown deleted an ambiguously owned volume without observing its labels")
		}
	})

	t.Run("volume inspect fallback proves foreign", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.createVolumeThenFail = true
		fx.rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
			for i := range list {
				if list[i].Name == names.Workspace {
					list[i].LabelsObserved = false
					list[i].Labels = nil
				}
			}
			return list, nil
		}
		fx.rt.onInspectVolume = func(_ string, v VolumeSummary) (VolumeSummary, error) {
			v.Labels = runLabels(testHandoffSpec().RunID)
			v.CreationDate = "foreign-created"
			return v, nil
		}

		_, err := fx.run(t)
		if err == nil {
			t.Fatal("ambiguous create returned success")
		}
		if strings.Contains(err.Error(), string(CheckTeardown)) {
			t.Errorf("a foreign verdict failed teardown instead of sparing: %v", err)
		}
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.vols[names.Workspace]; !ok {
			t.Error("teardown deleted a volume the fallback inspect proved foreign")
		}
	})
}

func TestHandoffAmbiguousCreateDuplicateContainerIDFailsTeardown(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.createThenFail = names.Agent
	fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		for _, cs := range list {
			if cs.ID == names.Agent {
				foreignView := ContainerSummary{
					ID: names.Agent, State: cs.State,
					Labels: runLabels(testHandoffSpec().RunID), LabelsObserved: true,
				}
				return append([]ContainerSummary{foreignView}, list...), nil
			}
		}
		return list, nil
	}

	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckTeardown)
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if _, ok := fx.rt.ctrs[names.Agent]; !ok {
		t.Error("teardown deleted a container after a contradictory duplicate-id listing")
	}
}

func TestHandoffAmbiguousCreateDuplicateVolumeNameFailsTeardown(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.createVolumeThenFail = true
	fx.rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
		for _, v := range list {
			if v.Name == names.Workspace {
				foreignView := VolumeSummary{
					Name: names.Workspace, Labels: runLabels(testHandoffSpec().RunID), LabelsObserved: true,
				}
				return append([]VolumeSummary{foreignView}, list...), nil
			}
		}
		return list, nil
	}

	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckTeardown)
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if _, ok := fx.rt.vols[names.Workspace]; !ok {
		t.Error("teardown deleted a volume after a contradictory duplicate-name listing")
	}
}

func TestHandoffUnrelatedDuplicateSummariesDoNotBlockTeardown(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		duplicate := ContainerSummary{ID: "unrelated", State: StateStopped}
		return append(list, duplicate, duplicate), nil
	}
	fx.rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
		duplicate := VolumeSummary{Name: "unrelated"}
		return append(list, duplicate, duplicate), nil
	}

	if _, err := fx.run(t); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	fx.assertReaped(t)
}

func TestHandoffListContainersError(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	listCalls := 0
	fx.rt.onListContainers = func([]ContainerSummary) ([]ContainerSummary, error) {
		listCalls++
		if listCalls == 4 {
			return nil, errors.New("apiserver down")
		}
		return []ContainerSummary{}, nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
}

func TestHandoffAgentLingersTeardownReaps(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id == names.Agent {
			return true, nil
		}
		return false, nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)

	deletes := 0
	fx.rt.mu.Lock()
	for _, c := range fx.rt.calls {
		if c == "delete-container "+names.Agent {
			deletes++
		}
	}
	fx.rt.mu.Unlock()
	if deletes < 2 {
		t.Errorf("agent delete attempted %d times; teardown did not reap the lingering credential-bearing agent", deletes)
	}
}

func TestHandoffWriterReplacedMidRunFailsCheck3(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	inspects := 0
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id != names.Agent {
			return rep, nil
		}
		inspects++
		if inspects >= 2 {
			rep.CreationDate = "replacement-created"
			rep.State = StateStopped
		}
		return rep, nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
	if i := fx.rt.callIndex("create-container " + names.Exporter); i >= 0 {
		t.Error("exporter was created after the writer's identity changed mid-run")
	}
}

func TestHandoffWorkspaceObservationFailure(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	cases := []struct {
		name string
		hook func(name string, v VolumeSummary) (VolumeSummary, error)
	}{
		{"inspect error", func(string, VolumeSummary) (VolumeSummary, error) {
			return VolumeSummary{}, errors.New("volume inspect wedged")
		}},
		{"labels omitted", func(_ string, v VolumeSummary) (VolumeSummary, error) {
			v.LabelsObserved = false
			v.Labels = nil
			return v, nil
		}},
		{"ownership label missing", func(_ string, v VolumeSummary) (VolumeSummary, error) {
			v.Labels = runLabels(testHandoffSpec().RunID)
			return v, nil
		}},
		{"wrong identity", func(_ string, v VolumeSummary) (VolumeSummary, error) {
			v.Name = "some-other-volume"
			return v, nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			fx.rt.onInspectVolume = tc.hook
			_, err := fx.run(t)
			if err == nil {
				t.Fatal("Handoff succeeded without a bound workspace identity")
			}
			if errors.Is(err, ErrConformance) {
				t.Errorf("identity observation failure reported as a conformance check: %v", err)
			}
			if i := fx.rt.callIndex("create-container " + names.Agent); i >= 0 {
				t.Error("agent was created after the workspace identity observation failed")
			}
			fx.assertReaped(t)
		})
	}
}

func TestHandoffExporterAllowlistViolation(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == names.Exporter {
			rep.Mounts = append(rep.Mounts, Mount{
				Type: MountVolume, Source: "provider-cred", Target: "/credentials", ReadOnly: true,
			})
		}
		return rep, nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckExporterAllowlist)
	if i := fx.rt.callIndex("start-container " + names.Exporter); i >= 0 {
		t.Error("exporter was started despite a failed pre-execution inspection")
	}
	fx.assertReaped(t)
}

func TestHandoffExporterPayloadMismatch(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	cases := []struct {
		name   string
		mutate func(*InspectReport)
	}{
		{"image digest", func(rep *InspectReport) {
			name, _, _ := strings.Cut(rep.ImageReference, "@")
			rep.ImageReference = name + "@sha256:" + strings.Repeat("1", 64)
		}},
		{"command", func(rep *InspectReport) { rep.Command = []string{"/bin/other"} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
				if id == names.Exporter {
					tc.mutate(&rep)
				}
				return rep, nil
			}
			_, err := fx.run(t)
			wantCheckFailure(t, err, CheckExporterAllowlist)
			if i := fx.rt.callIndex("start-container " + names.Exporter); i >= 0 {
				t.Error("exporter was started despite a mismatched inspected payload")
			}
			fx.assertReaped(t)
		})
	}
}

func TestHandoffExporterNeverStops(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.runningInspects[names.Exporter] = math.MaxInt - 1
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckExportVerification)
	fx.assertReaped(t)
}

func TestHandoffIgnoresMissingProof(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	entries := fixtureArchive(t)
	fx.rt.exportTarPath = buildTar(t, append(entries[:3:3], entries[4:]...))
	res, err := fx.run(t)
	if err != nil {
		t.Fatalf("handoff = %v, want success without a proof file", err)
	}
	if res == nil {
		t.Fatal("nil result from a proof-less handoff")
	}
	fx.assertReaped(t)
}

func TestHandoffScannerRefusal(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.cfg.Scanner = scannerFunc(func(context.Context, string) error {
		return errors.New("marker found")
	})
	res, err := fx.run(t)
	wantCheckFailure(t, err, CheckExportVerification)
	if res != nil {
		t.Error("refused export still released a result")
	}
	fx.assertReaped(t)
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestHandoffPanicRemovesOutput(t *testing.T) {
	fx := newHandoffFixture(t)
	runID := testHandoffSpec().RunID
	fx.cfg.Scanner = scannerFunc(func(context.Context, string) error {
		panic("scanner boom")
	})
	fx.isolateScratch(t)
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Error("panicking scanner did not propagate a panic")
			}
		}()
		_, _ = fx.backend(t).Handoff(context.Background(), testHandoffSpec())
	}()
	if left := fx.scratchDirs(t, runID); len(left) > 0 {
		t.Errorf("panic unwind leaked unscanned output dir(s): %v", left)
	}
	fx.assertReaped(t)
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestHandoffTeardownFailure(t *testing.T) {
	fx := newHandoffFixture(t)
	runID := testHandoffSpec().RunID
	fx.rt.onDeleteVolume = func(string) (bool, error) {
		return true, errors.New("volume busy")
	}
	fx.isolateScratch(t)
	res, err := fx.run(t)
	wantCheckFailure(t, err, CheckTeardown)
	if res != nil {
		t.Error("teardown failure still released a result")
	}
	if left := fx.scratchDirs(t, runID); len(left) > 0 {
		t.Errorf("teardown failure after a good export leaked output dir(s): %v", left)
	}
}

func TestHandoffVolumeSurvives(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.rt.onDeleteVolume = func(string) (bool, error) {
		return true, nil
	}
	res, err := fx.run(t)
	wantCheckFailure(t, err, CheckTeardown)
	if res != nil {
		t.Error("survived volume still released a result")
	}
}

func TestHandoffContainerSurvives(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		return id == names.Exporter, nil
	}
	res, err := fx.run(t)
	wantCheckFailure(t, err, CheckTeardown)
	if res != nil {
		t.Error("survived container still released a result")
	}
}

func TestHandoffWorkspaceVolumeSurvivesUnlabeled(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onDeleteVolume = func(string) (bool, error) {
		return true, nil
	}
	fx.rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
		return []VolumeSummary{{Name: names.Workspace}}, nil
	}
	res, err := fx.run(t)
	wantCheckFailure(t, err, CheckTeardown)
	if res != nil {
		t.Error("unlabeled surviving workspace volume still released a result")
	}
}

func TestHandoffPreservesCredentialVolumeWithRunLabel(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	credentialVolume := hs.Agent.CredentialMounts[0].Volume
	fx.rt.vols[credentialVolume] = &fakeVol{labels: runLabels(hs.RunID), created: "caller-created"}

	if _, err := fx.run(t); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}

	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if _, ok := fx.rt.vols[credentialVolume]; !ok {
		t.Error("teardown deleted caller-owned credential volume sharing the run label")
	}
	if _, ok := fx.rt.vols[names.Workspace]; ok {
		t.Error("workspace volume survived teardown")
	}
	for _, call := range fx.rt.calls {
		if call == "delete-volume "+credentialVolume {
			t.Errorf("teardown attempted to delete caller-owned credential volume: %q", call)
		}
	}
}

func TestHandoffTeardownListVolumesError(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.rt.onListVolumes = func([]VolumeSummary) ([]VolumeSummary, error) {
		return nil, errors.New("apiserver down")
	}
	res, err := fx.run(t)
	wantCheckFailure(t, err, CheckTeardown)
	if res != nil {
		t.Error("unverifiable teardown still released a result")
	}
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestHandoffScratchDirCleaned(t *testing.T) {
	fx := newHandoffFixture(t)
	fx.cfg.Scanner = scannerFunc(func(context.Context, string) error {
		return errors.New("marker found")
	})
	runID := testHandoffSpec().RunID
	fx.isolateScratch(t)
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckExportVerification)
	if left := fx.scratchDirs(t, runID); len(left) > 0 {
		t.Errorf("failed run leaked scratch dir(s): %v", left)
	}
}

func (fx *handoffFixture) scratchDirs(t *testing.T, runID string) []string {
	t.Helper()
	if fx.scratchRoot == "" || os.TempDir() != fx.scratchRoot {
		t.Fatalf("scratchDirs needs isolateScratch: scratch root %q, os.TempDir() %q",
			fx.scratchRoot, os.TempDir())
	}
	var matches []string
	for _, root := range []string{fx.scratchRoot, fx.cfg.ExportRoot} {
		found, err := filepath.Glob(filepath.Join(root, "freeside-handoff-"+runID+"-*"))
		if err != nil {
			t.Fatal(err)
		}
		matches = append(matches, found...)
	}
	return matches
}

func TestHandoffPrimaryErrorRetainedWithTeardownFailure(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
	fx.rt.onDeleteVolume = func(string) (bool, error) {
		return true, errors.New("volume busy")
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
	if !strings.Contains(err.Error(), string(CheckTeardown)) {
		t.Errorf("joined error omitted teardown failure: %v", err)
	}
}

func TestHandoffTeardownBounded(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.cfg.TeardownTimeout = 50 * time.Millisecond
	fx.rt.blockDelete = namesFor(testHandoffSpec().RunID).Exporter

	done := make(chan error, 1)
	go func() {
		_, err := fx.backend(t).Handoff(context.Background(), testHandoffSpec())
		done <- err
	}()
	select {
	case err := <-done:
		wantCheckFailure(t, err, CheckTeardown)
	case <-time.After(10 * time.Second):
		t.Fatal("Handoff did not return; teardown was not bounded")
	}
}

func TestHandoffNoReapBeforeClaim(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.ctrs[names.Agent] = &fakeCtr{started: true, created: "foreign-created-agent"}
	fx.rt.vols[names.Workspace] = &fakeVol{labels: runLabels(testHandoffSpec().RunID), created: "foreign-created-ws"}

	spec := testHandoffSpec()
	spec.Agent.CredentialMounts = []CredentialMount{{
		Volume: "cred", Target: "relative", Manifest: CredentialManifestOpaque,
	}}
	_, err := fx.backend(t).Handoff(context.Background(), spec)
	if !errors.Is(err, ErrConformance) {
		t.Fatalf("Handoff = %v, want a conformance failure before any create", err)
	}

	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if _, ok := fx.rt.ctrs[names.Agent]; !ok {
		t.Error("teardown reaped another run's container despite creating nothing")
	}
	if _, ok := fx.rt.vols[names.Workspace]; !ok {
		t.Error("teardown reaped another run's volume despite creating nothing")
	}
	for _, c := range fx.rt.calls {
		if c == "delete-container "+names.Agent || c == "delete-volume "+names.Workspace {
			t.Errorf("teardown attempted a reap before the run claimed its names: %q", c)
		}
	}
}

func TestHandoffVolumeCollisionDoesNotClaimNames(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	fx.rt.vols[names.Workspace] = &fakeVol{labels: runLabels(hs.RunID), created: "foreign-created-ws"}
	fx.rt.ctrs[names.Agent] = &fakeCtr{started: true, created: "foreign-created-agent"}
	fx.rt.ctrs[names.Exporter] = &fakeCtr{created: "foreign-created-exporter"}

	if _, err := fx.backend(t).Handoff(context.Background(), hs); err == nil {
		t.Fatal("workspace collision returned success")
	}

	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if _, ok := fx.rt.vols[names.Workspace]; !ok {
		t.Error("teardown deleted another run's colliding workspace")
	}
	if _, ok := fx.rt.ctrs[names.Agent]; !ok {
		t.Error("teardown deleted another run's colliding agent")
	}
	if _, ok := fx.rt.ctrs[names.Exporter]; !ok {
		t.Error("teardown deleted another run's colliding exporter")
	}
	for _, call := range fx.rt.calls {
		if strings.HasPrefix(call, "delete-") || strings.HasPrefix(call, "stop-") {
			t.Errorf("teardown attempted to reap a colliding run: %q", call)
		}
	}
}

func TestHandoffContainerCollisionsDoNotClaimNames(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	for _, id := range []string{names.Agent, names.Exporter} {
		t.Run(id, func(t *testing.T) {
			fx := newHandoffFixture(t)
			foreign := &fakeCtr{spec: ContainerSpec{Labels: runLabels(testHandoffSpec().RunID)}}
			if id == names.Agent {
				foreign.started = true
			}
			fx.rt.ctrs[id] = foreign

			if _, err := fx.run(t); err == nil {
				t.Fatal("container collision returned success")
			}

			fx.rt.mu.Lock()
			defer fx.rt.mu.Unlock()
			if _, ok := fx.rt.ctrs[id]; !ok {
				t.Errorf("teardown deleted foreign colliding container %q", id)
			}
			if len(fx.rt.vols) != 0 {
				t.Errorf("owned workspace survived failed handoff: %v", fx.rt.vols)
			}
			for _, call := range fx.rt.calls {
				if call == "delete-container "+id || call == "stop-container "+id {
					t.Errorf("teardown attempted to reap foreign colliding container: %q", call)
				}
			}
		})
	}
}

func TestHandoffAgentProvenAbsentIsNotReapedAgain(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name == names.Exporter {
			fx.rt.ctrs[names.Agent] = &fakeCtr{
				spec:    ContainerSpec{Labels: runLabels(testHandoffSpec().RunID)},
				started: true,
			}
		}
		return nil
	}

	if _, err := fx.run(t); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}

	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if _, ok := fx.rt.ctrs[names.Agent]; !ok {
		t.Error("teardown reaped a foreign agent after the owned agent was proven absent")
	}
	deletes := 0
	for _, call := range fx.rt.calls {
		if call == "delete-container "+names.Agent {
			deletes++
		}
	}
	if deletes != 1 {
		t.Errorf("agent delete attempts = %d, want exactly the owned agent's delete", deletes)
	}
	delete(fx.rt.ctrs, names.Agent)
}

func TestHandoffOwnedContainerReapedWhenListFails(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	cases := []struct {
		name               string
		containerID        string
		failListCall       int
		unknownState       bool
		stopErrorAfterStop bool
	}{
		{name: "agent unknown state", containerID: names.Agent, failListCall: 4, unknownState: true},
		{name: "exporter unknown state", containerID: names.Exporter, failListCall: 5, unknownState: true},
		{name: "stop errors after stopping", containerID: names.Agent, failListCall: 4, stopErrorAfterStop: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			fx.rt.runningInspects[tc.containerID] = math.MaxInt - 1
			listCalls := 0
			fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
				listCalls++
				if listCalls == tc.failListCall {
					return nil, errors.New("unrelated malformed list row")
				}
				return list, nil
			}
			fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
				if tc.unknownState && id == tc.containerID && listCalls >= tc.failListCall {
					rep.State = ContainerState("unknown")
				}
				return rep, nil
			}
			fx.rt.onStop = func(id string) error {
				if !tc.stopErrorAfterStop || id != tc.containerID {
					return nil
				}
				fx.rt.ctrs[id].stopped = true
				return errors.New("stop response lost after effect")
			}

			_, err := fx.run(t)
			if err == nil || !strings.Contains(err.Error(), string(CheckTeardown)) {
				t.Fatalf("Handoff = %v, want joined teardown failure", err)
			}
			fx.assertReaped(t)
			fx.rt.mu.Lock()
			defer fx.rt.mu.Unlock()
			wantCalls := []string{
				"inspect " + tc.containerID,
				"stop-container " + tc.containerID,
				"delete-container " + tc.containerID,
				"list-containers",
			}
			next := 0
			for _, call := range fx.rt.calls {
				if next < len(wantCalls) && call == wantCalls[next] {
					next++
				}
			}
			if next != len(wantCalls) {
				t.Errorf("runtime calls %v do not contain ordered cleanup sequence %v", fx.rt.calls, wantCalls)
			}
		})
	}
}

func TestHandoffAmbiguousContainerReapedWhenListFails(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	cases := []struct {
		id           string
		failListCall int
	}{
		{id: names.Agent, failListCall: 4},
		{id: names.Exporter, failListCall: 5},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			fx := newHandoffFixture(t)
			fx.rt.createThenFail = tc.id
			listCalls := 0
			fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
				listCalls++
				if listCalls == tc.failListCall {
					return nil, errors.New("unrelated malformed list row")
				}
				return list, nil
			}

			_, err := fx.run(t)
			if err == nil || !strings.Contains(err.Error(), string(CheckTeardown)) {
				t.Fatalf("Handoff = %v, want joined teardown failure", err)
			}
			fx.assertReaped(t)
			fx.rt.mu.Lock()
			defer fx.rt.mu.Unlock()
			wantCalls := []string{"inspect " + tc.id, "delete-container " + tc.id, "list-containers"}
			next := 0
			for _, call := range fx.rt.calls {
				if next < len(wantCalls) && call == wantCalls[next] {
					next++
				}
			}
			if next != len(wantCalls) {
				t.Errorf("runtime calls %v do not contain ordered cleanup sequence %v", fx.rt.calls, wantCalls)
			}
		})
	}
}

func TestHandoffAmbiguousContainerLeftWhenListFailsAndUnowned(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.createThenFail = names.Agent
	listCalls := 0
	fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		listCalls++
		if listCalls == 4 {
			return nil, errors.New("unrelated malformed list row")
		}
		for i := range list {
			if list[i].ID == names.Agent {
				list[i].Labels = nil
			}
		}
		return list, nil
	}
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == names.Agent {
			rep.Labels = nil
		}
		return rep, nil
	}

	_, err := fx.run(t)
	if err == nil || !strings.Contains(err.Error(), string(CheckTeardown)) {
		t.Fatalf("Handoff = %v, want teardown failure from the list error", err)
	}
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if _, ok := fx.rt.ctrs[names.Agent]; !ok {
		t.Error("teardown deleted an unowned same-name container after a list failure")
	}
	for _, call := range fx.rt.calls {
		if call == "delete-container "+names.Agent {
			t.Errorf("teardown issued %q for an object without the ownership label", call)
		}
	}
}

func TestHandoffAgentOwnershipDowngradedAfterDeleteUncertainty(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	foreign := ContainerSummary{ID: names.Agent, State: StateStopped, LabelsObserved: true, Labels: nil}
	listCalls := 0
	fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		listCalls++
		if listCalls == 4 {
			return nil, errors.New("unrelated malformed list row")
		}
		return append(list, foreign), nil
	}

	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	deletes := 0
	for _, call := range fx.rt.calls {
		if call == "delete-container "+names.Agent {
			deletes++
		}
	}
	if deletes != 1 {
		t.Errorf("agent delete-container calls = %d, want 1 (only the gate's own delete; teardown must not reap the recycled foreign name): %v", deletes, fx.rt.calls)
	}
}

func TestHandoffBoundsWedgedWriterStart(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.cfg.HandoffTimeout = time.Second
	fx.rt.blockStart = names.Agent

	_, err := fx.run(t)
	if err == nil {
		t.Fatal("wedged writer start returned success")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded from the handoff budget", err)
	}
	fx.assertReaped(t)
}

func TestHandoffOwnedWorkspaceReapedWhenListFails(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
	listCalls := 0
	fx.rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
		listCalls++
		if listCalls == 1 {
			return nil, errors.New("unrelated malformed volume row")
		}
		return list, nil
	}

	_, err := fx.run(t)
	if err == nil || !strings.Contains(err.Error(), string(CheckTeardown)) {
		t.Fatalf("Handoff = %v, want joined teardown failure", err)
	}
	fx.assertReaped(t)
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	wantDelete := "delete-volume " + names.Workspace
	for _, call := range fx.rt.calls {
		if call == wantDelete {
			return
		}
	}
	t.Errorf("runtime calls %v do not contain %q", fx.rt.calls, wantDelete)
}

func TestClassifyEvidence(t *testing.T) {
	t.Parallel()
	owner := Label{Key: ownershipLabelKey, Value: "token"}
	ours := []Label{{Key: labelKey, Value: "run-1"}, owner}
	foreign := []Label{{Key: labelKey, Value: "run-1"}}
	cases := []struct {
		name           string
		claim          objectClaim
		date           string
		labels         []Label
		labelsObserved bool
		want           objectEvidence
	}{
		{"fingerprint and labels match", objectClaim{fingerprint: "c1"}, "c1", ours, true, evidenceOurs},
		{"different creation instant is a replacement", objectClaim{fingerprint: "c1"}, "c2", ours, true, evidenceForeign},
		{"replacement even with copied labels", objectClaim{fingerprint: "c1"}, "c2", ours, true, evidenceForeign},
		{"matching instant without the token is contradictory", objectClaim{fingerprint: "c1"}, "c1", foreign, true, evidenceUnprovable},
		{"matching instant with unobserved labels", objectClaim{fingerprint: "c1"}, "c1", nil, false, evidenceUnprovable},
		{"different instant with unobserved labels", objectClaim{fingerprint: "c1"}, "c2", nil, false, evidenceForeign},
		{"no observed instant falls back to the token", objectClaim{fingerprint: "c1"}, "", ours, true, evidenceOurs},
		{"no observed instant and no token", objectClaim{fingerprint: "c1"}, "", foreign, true, evidenceForeign},
		{"no observed instant and unobserved labels", objectClaim{fingerprint: "c1"}, "", nil, false, evidenceUnprovable},
		{"no fingerprint falls back to the token", objectClaim{}, "c9", ours, true, evidenceOurs},
		{"no fingerprint and no token", objectClaim{}, "c9", foreign, true, evidenceForeign},
		{"no fingerprint and unobserved labels", objectClaim{}, "c9", nil, false, evidenceUnprovable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyEvidence(tc.claim, owner, tc.date, tc.labels, tc.labelsObserved)
			if got != tc.want {
				t.Errorf("classifyEvidence = %q, want %q", got, tc.want)
			}
			if !got.valid() {
				t.Errorf("classifyEvidence returned invalid evidence %q", got)
			}
		})
	}
	for _, e := range AllObjectEvidence {
		if !e.valid() {
			t.Errorf("registered evidence %q is not valid", e)
		}
	}
	if objectEvidence("").valid() {
		t.Error("zero-value evidence is valid")
	}
}

func TestHandoffTeardownSparesReplacedObjects(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)

	t.Run("agent", func(t *testing.T) {
		fx := newHandoffFixture(t)
		replaced := false
		fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
			if id == names.Agent && rep.State == StateRunning && !replaced {
				replaced = true
				fx.rt.ctrs[names.Agent] = &fakeCtr{created: "external-replacement"}
				return InspectReport{}, errors.New("inspect wedged")
			}
			return rep, nil
		}
		_, err := fx.run(t)
		wantCheckFailure(t, err, CheckWriterTermination)
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.ctrs[names.Agent]; !ok {
			t.Error("teardown deleted the foreign same-name replacement")
		}
		for _, call := range fx.rt.calls {
			if call == "stop-container "+names.Agent || call == "delete-container "+names.Agent {
				t.Errorf("teardown acted on the replaced agent name: %q", call)
			}
		}
	})

	t.Run("agent foreign by instant alone", func(t *testing.T) {
		fx := newHandoffFixture(t)
		replaced := false
		fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
			if id != names.Agent {
				return rep, nil
			}
			if rep.State == StateRunning && !replaced {
				replaced = true
				fx.rt.ctrs[names.Agent] = &fakeCtr{created: "external-replacement"}
			}
			if replaced {
				return InspectReport{}, errors.New("inspect wedged")
			}
			return rep, nil
		}
		fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
			for i := range list {
				if list[i].ID == names.Agent {
					list[i].LabelsObserved = false
					list[i].Labels = nil
				}
			}
			return list, nil
		}
		_, err := fx.run(t)
		wantCheckFailure(t, err, CheckWriterTermination)
		if strings.Contains(err.Error(), string(CheckTeardown)) {
			t.Errorf("the foreign row forced a needless inspect fallback into a teardown failure: %v", err)
		}
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.ctrs[names.Agent]; !ok {
			t.Error("teardown deleted the foreign same-name replacement")
		}
		for _, call := range fx.rt.calls {
			if call == "stop-container "+names.Agent || call == "delete-container "+names.Agent {
				t.Errorf("teardown acted on the replaced agent name: %q", call)
			}
		}
	})

	t.Run("exporter", func(t *testing.T) {
		fx := newHandoffFixture(t)
		replaced := false
		fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
			if id == names.Exporter && rep.State == StateRunning && !replaced {
				replaced = true
				fx.rt.ctrs[names.Exporter] = &fakeCtr{created: "external-replacement"}
				return InspectReport{}, errors.New("inspect wedged")
			}
			return rep, nil
		}
		_, err := fx.run(t)
		wantCheckFailure(t, err, CheckExportVerification)
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.ctrs[names.Exporter]; !ok {
			t.Error("teardown deleted the foreign same-name replacement")
		}
		for _, call := range fx.rt.calls {
			if call == "stop-container "+names.Exporter || call == "delete-container "+names.Exporter {
				t.Errorf("teardown acted on the replaced exporter name: %q", call)
			}
		}
		if _, ok := fx.rt.vols[names.Workspace]; ok {
			t.Error("owned workspace volume survived teardown")
		}
	})

	t.Run("volume", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.onExport = func(string, io.Writer) error {
			fx.rt.vols[names.Workspace] = &fakeVol{created: "external-replacement"}
			return errors.New("export wedged")
		}
		_, err := fx.run(t)
		if err == nil {
			t.Fatal("wedged export returned success")
		}
		if strings.Contains(err.Error(), string(CheckTeardown)) {
			t.Errorf("replacement made teardown fail instead of counting as absent: %v", err)
		}
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.vols[names.Workspace]; !ok {
			t.Error("teardown deleted the foreign same-name replacement volume")
		}
		for _, call := range fx.rt.calls {
			if call == "delete-volume "+names.Workspace {
				t.Errorf("teardown acted on the replaced workspace name: %q", call)
			}
		}
		if _, ok := fx.rt.ctrs[names.Exporter]; ok {
			t.Error("owned exporter survived teardown")
		}
	})
}

func TestHandoffFingerprintlessRuntimeStillGatesByToken(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	replaced := false
	fx.rt.onInspectVolume = func(_ string, v VolumeSummary) (VolumeSummary, error) {
		v.CreationDate = ""
		return v, nil
	}
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		rep.CreationDate = ""
		if id == names.Agent && rep.State == StateRunning && !replaced {
			replaced = true
			fx.rt.ctrs[names.Agent] = &fakeCtr{created: "external-replacement"}
			rep.Labels = runLabels(testHandoffSpec().RunID)
			rep.State = StateStopped
		}
		return rep, nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if _, ok := fx.rt.ctrs[names.Agent]; !ok {
		t.Error("the token-less replacement was deleted on a fingerprintless runtime")
	}
	for _, call := range fx.rt.calls {
		if call == "stop-container "+names.Agent || call == "delete-container "+names.Agent {
			t.Errorf("the replaced agent name was acted on: %q", call)
		}
	}
}

func TestHandoffDeleteWindowReplacementCountsAbsent(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id != names.Agent {
			return false, nil
		}
		delete(fx.rt.ctrs, id)
		fx.rt.ctrs[id] = &fakeCtr{created: "external-replacement"}
		return true, nil
	}
	res, err := fx.run(t)
	if err != nil {
		t.Fatalf("Handoff = %v, want success despite a delete-window replacement", err)
	}
	if res == nil {
		t.Fatal("successful handoff returned no result")
	}
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if _, ok := fx.rt.ctrs[names.Agent]; !ok {
		t.Error("teardown deleted the replacement that appeared in the delete-to-absence window")
	}
	deletes := 0
	for _, call := range fx.rt.calls {
		if call == "delete-container "+names.Agent {
			deletes++
		}
		if call == "stop-container "+names.Agent {
			t.Errorf("the replaced agent name was stopped: %q", call)
		}
	}
	if deletes != 1 {
		t.Errorf("agent delete issued %d times, want exactly the happy-path delete", deletes)
	}
}

func TestHandoffReplacementSparedWhenListFails(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)

	t.Run("agent foreign", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
		listCalls := 0
		fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
			listCalls++
			if listCalls == 4 {
				fx.rt.ctrs[names.Agent] = &fakeCtr{created: "external-replacement"}
				return nil, errors.New("unrelated malformed list row")
			}
			return list, nil
		}
		_, err := fx.run(t)
		if err == nil || !strings.Contains(err.Error(), string(CheckTeardown)) {
			t.Fatalf("Handoff = %v, want joined teardown failure", err)
		}
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.ctrs[names.Agent]; !ok {
			t.Error("list-failure fallback deleted the foreign replacement")
		}
		for _, call := range fx.rt.calls {
			if call == "stop-container "+names.Agent || call == "delete-container "+names.Agent {
				t.Errorf("list-failure fallback acted on the replaced agent name: %q", call)
			}
		}
	})

	t.Run("agent unprovable", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
		listCalls := 0
		fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
			listCalls++
			if listCalls == 4 {
				return nil, errors.New("unrelated malformed list row")
			}
			return list, nil
		}
		fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
			if id == names.Agent && listCalls >= 1 {
				rep.CreationDate = ""
				rep.LabelsObserved = false
				rep.Labels = nil
			}
			return rep, nil
		}
		_, err := fx.run(t)
		if err == nil || !strings.Contains(err.Error(), string(CheckTeardown)) {
			t.Fatalf("Handoff = %v, want joined teardown failure", err)
		}
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.ctrs[names.Agent]; !ok {
			t.Error("an unprovable inspect still deleted the owned name")
		}
		for _, call := range fx.rt.calls {
			if call == "delete-container "+names.Agent {
				t.Errorf("unprovable evidence still issued a delete: %q", call)
			}
		}
	})

	t.Run("volume foreign", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
		listCalls := 0
		fx.rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
			listCalls++
			if listCalls == 1 {
				fx.rt.vols[names.Workspace] = &fakeVol{created: "external-replacement"}
				return nil, errors.New("unrelated malformed volume row")
			}
			return list, nil
		}
		_, err := fx.run(t)
		if err == nil || !strings.Contains(err.Error(), string(CheckTeardown)) {
			t.Fatalf("Handoff = %v, want joined teardown failure", err)
		}
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		if _, ok := fx.rt.vols[names.Workspace]; !ok {
			t.Error("list-failure fallback deleted the foreign replacement volume")
		}
		for _, call := range fx.rt.calls {
			if call == "delete-volume "+names.Workspace {
				t.Errorf("list-failure fallback acted on the replaced workspace name: %q", call)
			}
		}
	})
}

func TestHandoffInvalidSpec(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	spec := testHandoffSpec()
	spec.RunID = "NOT-VALID"
	_, err := fx.backend(t).Handoff(context.Background(), spec)
	if !errors.Is(err, ErrInvalidHandoffSpec) {
		t.Fatalf("Handoff = %v, want ErrInvalidHandoffSpec", err)
	}
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if len(fx.rt.calls) != 0 {
		t.Errorf("invalid spec still touched the runtime: %v", fx.rt.calls)
	}
}

func TestHandoffCancelled(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
	ctx, cancel := context.WithCancel(context.Background())
	fx.cfg.Sleep = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	_, err := fx.backend(t).Handoff(ctx, testHandoffSpec())
	if err == nil {
		t.Fatal("cancelled handoff returned success")
	}
	fx.assertReaped(t)
}

func TestHandoffRuntimeErrorsFailClosed(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	cases := []struct {
		name string
		set  func(fx *handoffFixture)
	}{
		{"create volume fails", func(fx *handoffFixture) {
			fx.rt.onCreateVolume = func(string) error { return errors.New("disk full") }
		}},
		{"create agent fails", func(fx *handoffFixture) {
			fx.rt.onCreateContainer = func(spec ContainerSpec) error {
				if spec.Name == names.Agent {
					return errors.New("image missing")
				}
				return nil
			}
		}},
		{"start agent fails", func(fx *handoffFixture) {
			fx.rt.onStart = func(id string) error {
				if id == names.Agent {
					return errors.New("boot failure")
				}
				return nil
			}
		}},
		{"inspect fails", func(fx *handoffFixture) {
			fx.rt.onInspect = func(string, InspectReport) (InspectReport, error) {
				return InspectReport{}, errors.New("apiserver down")
			}
		}},
		{"export fails", func(fx *handoffFixture) {
			fx.rt.onExport = func(string, io.Writer) error { return errors.New("io error") }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHandoffFixture(t)
			tc.set(fx)
			res, err := fx.run(t)
			if err == nil {
				t.Fatal("runtime failure returned success")
			}
			if res != nil {
				t.Error("runtime failure still released a result")
			}
		})
	}
}

func TestHandoffSleepBudget(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.runningInspects[names.Agent] = 3
	if _, err := fx.run(t); err != nil {
		t.Fatalf("Handoff = %v", err)
	}
	if *fx.sleeps != 7 {
		t.Errorf("sleeps = %d, want 7", *fx.sleeps)
	}
}

func TestHandoffWaitStoppedCeilingBudget(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.cfg.WriterStopTimeout = 950 * time.Millisecond
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.runningInspects[names.Agent] = 9
	if _, err := fx.run(t); err != nil {
		t.Fatalf("Handoff with a non-multiple stop timeout = %v, want success", err)
	}
}

func exitedReadError(call, stderr string) error {
	return &runtimeReadExit{err: fmt.Errorf("container %s: exit status 1", call), stderr: []byte(stderr)}
}

func TestHandoffSurvivesTransientReadFailures(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	const transient = 3
	for _, id := range []string{names.Agent, names.Exporter, names.Observer} {
		t.Run("inspect "+id, func(t *testing.T) {
			t.Parallel()
			fx := newHandoffFixture(t)
			seen, failed := 0, 0
			fx.rt.onInspect = func(got string, rep InspectReport) (InspectReport, error) {
				if got != id {
					return rep, nil
				}
				seen++
				if seen > 1 && failed < transient {
					failed++
					return InspectReport{}, exitedReadError("inspect", "")
				}
				return rep, nil
			}
			if _, err := fx.runSeeded(t); err != nil {
				t.Fatalf("Handoff after %d transient inspect failures = %v, want success", failed, err)
			}
			if failed != transient {
				t.Fatalf("inspect of %s failed %d times, want %d", id, failed, transient)
			}
		})
	}
	t.Run("list", func(t *testing.T) {
		t.Parallel()
		fx := newHandoffFixture(t)
		failed := 0
		fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
			tearingDown := slices.ContainsFunc(list, func(c ContainerSummary) bool {
				return c.ID == names.Exporter && c.State == StateStopped
			})
			if tearingDown && failed < transient {
				failed++
				return nil, exitedReadError("list", "")
			}
			return list, nil
		}
		if _, err := fx.runSeeded(t); err != nil {
			t.Fatalf("Handoff after %d transient list failures = %v, want success", failed, err)
		}
		if failed != transient {
			t.Fatalf("list failed %d times, want %d", failed, transient)
		}
	})
}

func TestHandoffPersistentReadFailureFailsTheSameCheck(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	const stderr = "XPC interrupted near github_pat_" + "0123456789abcdefghijklmnop"
	screened := domain.ScreenFailureEvidence(stderr)
	if screened == stderr {
		t.Fatal("the stderr fixture carries no credential the screen redacts")
	}
	cases := []struct {
		name     string
		err      error
		attempts int
		logged   int
	}{
		{"exited", exitedReadError("inspect", stderr), runtimeReadRetries + 1, runtimeReadRetries + 1},
		{"unmarked", errors.New("container inspect: exit status 1"), 1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newHandoffFixture(t)
			var logs bytes.Buffer
			fx.cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
			fx.rt.runningInspects[names.Agent] = 1
			sawRunning, attempts := false, 0
			fx.rt.onInspect = func(got string, rep InspectReport) (InspectReport, error) {
				if got != names.Agent {
					return rep, nil
				}
				sawRunning = sawRunning || rep.State == StateRunning
				if sawRunning && rep.State == StateStopped {
					attempts++
					return InspectReport{}, tc.err
				}
				return rep, nil
			}
			_, err := fx.run(t)
			wantCheckFailure(t, err, CheckWriterTermination)
			if !strings.HasSuffix(err.Error(), "inspect: container inspect: exit status 1") {
				t.Errorf("error = %q, want today's inspect text", err)
			}
			if attempts != tc.attempts {
				t.Errorf("stopped-agent inspect ran %d times, want %d", attempts, tc.attempts)
			}
			logged := 0
			for line := range bytes.Lines(logs.Bytes()) {
				var rec struct {
					Msg     string
					Target  string
					Attempt int
					Stderr  string
				}
				if err := json.Unmarshal(line, &rec); err != nil {
					t.Fatalf("decode log line %q: %v", line, err)
				}
				if rec.Msg != "container runtime read failed" {
					continue
				}
				logged++
				if rec.Target != names.Agent || rec.Attempt != logged || rec.Stderr != screened {
					t.Errorf("failed-read log = %+v, want target %s, attempt %d, stderr %q",
						rec, names.Agent, logged, screened)
				}
			}
			if logged != tc.logged {
				t.Errorf("logged %d failed reads, want %d", logged, tc.logged)
			}
		})
	}
}

func TestHandoffMisidentifiedPreExecutionReportNeverBindsTheFingerprint(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	for _, id := range []string{names.Agent, names.Exporter} {
		t.Run(id, func(t *testing.T) {
			fx := newHandoffFixture(t)
			misreported := false
			fx.rt.onInspect = func(got string, rep InspectReport) (InspectReport, error) {
				if got == id && !misreported {
					misreported = true
					rep.ID = "another-object"
					rep.CreationDate = "misreported-instant"
				}
				return rep, nil
			}
			if _, err := fx.run(t); err == nil {
				t.Fatal("Handoff accepted a pre-execution report for another object")
			}
			if !misreported {
				t.Fatal("the pre-execution inspect was not exercised")
			}
			fx.assertReaped(t)
		})
	}
}

func TestHandoffContradictoryCompleteRowIsNeverReinspectedIntoOwnership(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		return id == names.Agent, nil
	}
	fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		for i := range list {
			if list[i].ID == names.Agent {
				list[i].Labels = slices.DeleteFunc(slices.Clone(list[i].Labels), func(l Label) bool {
					return l.Key == ownershipLabelKey
				})
			}
		}
		return list, nil
	}

	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	deletes := 0
	for _, call := range fx.rt.calls {
		if call == "delete-container "+names.Agent {
			deletes++
		}
	}
	if deletes != 1 {
		t.Errorf("agent delete issued %d times, want only the run's own delete: a fully observed contradictory row must not earn an inspect that re-proves ownership", deletes)
	}
	delete(fx.rt.ctrs, names.Agent)
}

func TestHandoffCallerRewritingItsSpecAfterValidationCannotChangeTheWriter(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	validated := hs.Agent.Command[0]
	fx.rt.onInspectVolume = func(_ string, v VolumeSummary) (VolumeSummary, error) {
		hs.Agent.Command[0] = "caller-rewrite"
		return v, nil
	}
	var launched []string
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name == names.Agent {
			launched = slices.Clone(spec.Command)
		}
		return nil
	}

	if _, err := fx.runSpec(t, hs); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	if len(launched) == 0 || launched[0] != validated {
		t.Errorf("writer launched with command %q, want the validated %q: the caller's later rewrite reached the runtime", launched, validated)
	}
	fx.assertReaped(t)
}

func TestHandoffBuildCacheSeedingAndColdFallback(t *testing.T) {
	t.Parallel()
	t.Run("seeded", func(t *testing.T) {
		t.Parallel()
		fx := newHandoffFixture(t)
		hs := fx.seed(t)
		names := namesFor(hs.RunID)
		storeRoot := t.TempDir()
		storeFS, err := os.OpenRoot(storeRoot)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = storeFS.Close() })
		wantBody := []byte("warm\n")
		if err := storeFS.WriteFile("archive-entry", wantBody, 0o600); err != nil {
			t.Fatal(err)
		}
		wantDigest := domain.Digest("sha256:" + strings.Repeat("a", 64))
		hs.BuildCache = buildCacheSourceFunc(func(_ context.Context, dir string) (domain.Digest, error) {
			if err := os.Mkdir(dir, 0o700); err != nil {
				return "", err
			}
			body, err := storeFS.ReadFile("archive-entry")
			if err != nil {
				return "", err
			}
			unpackFS, err := os.OpenRoot(dir)
			if err != nil {
				return "", err
			}
			defer func() { _ = unpackFS.Close() }()
			if err := unpackFS.MkdirAll(buildcache.GoBuildDir, 0o700); err != nil {
				return "", err
			}
			if err := unpackFS.WriteFile(filepath.Join(buildcache.GoBuildDir, "entry"), body, 0o600); err != nil {
				return "", err
			}
			return wantDigest, nil
		})

		var agentSpec, exporterSpec, seederSpec ContainerSpec
		fx.rt.onCreateContainer = func(spec ContainerSpec) error {
			switch spec.Name {
			case names.Agent:
				agentSpec = cloneContainerSpec(spec)
			case names.Exporter:
				exporterSpec = cloneContainerSpec(spec)
			case names.BuildCacheSeeder:
				seederSpec = cloneContainerSpec(spec)
			}
			return nil
		}
		var copiedHostDirs []string
		fx.rt.onCopyIntoContainer = func(id, hostDir, targetDir string) error {
			if id == names.BuildCacheSeeder && targetDir == fx.cfg.SeedStageDir {
				copiedHostDirs = append(copiedHostDirs, hostDir)
				hostFS, err := os.OpenRoot(hostDir)
				if err != nil {
					t.Errorf("open seeder host copy: %v", err)
					return nil
				}
				defer func() { _ = hostFS.Close() }()
				got, err := hostFS.ReadFile(filepath.Join(buildcache.GoBuildDir, "entry"))
				if err != nil {
					t.Errorf("seeder host copy missing unpacked entry: %v", err)
				} else if !bytes.Equal(got, wantBody) {
					t.Errorf("seeder host copy entry = %q, want %q", got, wantBody)
				}
			}
			return nil
		}

		res, err := fx.backend(t).Handoff(context.Background(), hs)
		if res != nil {
			t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
		}
		if err != nil {
			t.Fatalf("Handoff = %v, want success", err)
		}
		fx.assertReaped(t)

		wantMount := Mount{Type: MountVolume, Source: names.BuildCache, Target: WriterBuildCacheTarget}
		if !slices.Contains(agentSpec.Mounts, wantMount) {
			t.Errorf("agent mounts = %+v, want build-cache mount %+v", agentSpec.Mounts, wantMount)
		}
		for _, wantEnv := range writerBuildCacheEnv {
			if !slices.Contains(agentSpec.Env, wantEnv) {
				t.Errorf("agent env = %q, want %q", agentSpec.Env, wantEnv)
			}
		}
		for _, m := range exporterSpec.Mounts {
			if m.Source == names.BuildCache || m.Target == WriterBuildCacheTarget {
				t.Errorf("exporter mounted build cache: %+v", exporterSpec.Mounts)
			}
		}
		if seederSpec.Name != names.BuildCacheSeeder || !seederSpec.NetworkDisabled || len(seederSpec.Env) != 0 {
			t.Errorf("seeder spec = %+v, want credential-free, network-free %q", seederSpec, names.BuildCacheSeeder)
		}
		if len(copiedHostDirs) != 1 {
			t.Fatalf("seeder copied %d host dirs, want 1: %q", len(copiedHostDirs), copiedHostDirs)
		}
		if strings.HasPrefix(copiedHostDirs[0], storeRoot+string(filepath.Separator)) || copiedHostDirs[0] == storeRoot {
			t.Errorf("seeder received store path %q directly", copiedHostDirs[0])
		}
		if _, err := os.Stat(copiedHostDirs[0]); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("host copy %q still exists after handoff: %v", copiedHostDirs[0], err)
		}
		if _, err := os.Stat(filepath.Dir(copiedHostDirs[0])); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("host copy parent %q still exists after handoff: %v", filepath.Dir(copiedHostDirs[0]), err)
		}
		gotStore, err := storeFS.ReadFile("archive-entry")
		if err != nil {
			t.Fatalf("store entry after handoff: %v", err)
		}
		if !bytes.Equal(gotStore, wantBody) {
			t.Errorf("store entry after handoff = %q, want %q", gotStore, wantBody)
		}
	})

	t.Run("unpack error goes cold", func(t *testing.T) {
		t.Parallel()
		fx := newHandoffFixture(t)
		hs := fx.seed(t)
		names := namesFor(hs.RunID)
		var unpackedDir string
		hs.BuildCache = buildCacheSourceFunc(func(_ context.Context, dir string) (domain.Digest, error) {
			unpackedDir = dir
			return "", buildcache.ErrCacheRefused
		})

		var agentSpec ContainerSpec
		fx.rt.onCreateContainer = func(spec ContainerSpec) error {
			if spec.Name == names.BuildCacheSeeder {
				t.Error("build-cache seeder created after unpack refusal")
			}
			if spec.Name == names.Agent {
				agentSpec = cloneContainerSpec(spec)
			}
			return nil
		}
		fx.rt.onCreateVolume = func(name string) error {
			if name == names.BuildCache {
				t.Error("build-cache volume created after unpack refusal")
			}
			return nil
		}

		res, err := fx.backend(t).Handoff(context.Background(), hs)
		if res != nil {
			t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
		}
		if err != nil {
			t.Fatalf("Handoff = %v, want cold success", err)
		}
		fx.assertReaped(t)
		if unpackedDir == "" {
			t.Fatal("unpack was not called")
		}
		if _, err := os.Stat(filepath.Dir(unpackedDir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("host copy parent %q survived unpack refusal: %v", filepath.Dir(unpackedDir), err)
		}

		for _, m := range agentSpec.Mounts {
			if m.Source == names.BuildCache || m.Target == WriterBuildCacheTarget {
				t.Errorf("cold agent mounted build cache: %+v", agentSpec.Mounts)
			}
		}
		for _, e := range agentSpec.Env {
			if strings.HasPrefix(e, "GOCACHE=") || strings.HasPrefix(e, "GOLANGCI_LINT_CACHE=") {
				t.Errorf("cold agent carried build-cache env %q", e)
			}
		}
	})

	t.Run("seeder failure fails handoff and removes host copy", func(t *testing.T) {
		t.Parallel()
		fx := newHandoffFixture(t)
		hs := fx.seed(t)
		names := namesFor(hs.RunID)
		var unpackedDir string
		hs.BuildCache = buildCacheSourceFunc(func(_ context.Context, dir string) (domain.Digest, error) {
			unpackedDir = dir
			if err := os.Mkdir(dir, 0o700); err != nil {
				return "", err
			}
			if err := os.MkdirAll(filepath.Join(dir, buildcache.GoBuildDir), 0o700); err != nil {
				return "", err
			}
			return domain.Digest("sha256:" + strings.Repeat("b", 64)), nil
		})
		fx.rt.onCreateContainer = func(spec ContainerSpec) error {
			if spec.Name == names.BuildCacheSeeder {
				return errors.New("scripted seeder create failure")
			}
			return nil
		}
		_, err := fx.backend(t).Handoff(context.Background(), hs)
		wantCheckFailure(t, err, CheckWorkspaceSeeding)
		fx.assertReaped(t)
		if unpackedDir == "" {
			t.Fatal("unpack was not called")
		}
		if _, err := os.Stat(filepath.Dir(unpackedDir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("host copy parent %q survived seeder failure: %v", filepath.Dir(unpackedDir), err)
		}
	})
}
