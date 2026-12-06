package ward

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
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

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// handoffFixture wires a fake runtime to a backend with deterministic
// waiting: Sleep is a no-op counter, and timeouts are budgeted in whole poll
// intervals, so no test depends on wall-clock time.
type handoffFixture struct {
	rt     *fakeRuntime
	cfg    Config
	sleeps *int
	// scratchRoot is the test-owned host temp dir isolateScratch points
	// TMPDIR at; empty until then.
	scratchRoot string
}

func newHandoffFixture(t *testing.T) *handoffFixture {
	t.Helper()
	sleeps := 0
	cfg := testConfig()
	cfg.ExportRoot = t.TempDir()
	cfg.PollInterval = 100 * time.Millisecond
	cfg.WriterStopTimeout = time.Second // 10 poll attempts, with a non-flaky real deadline
	cfg.ExporterTimeout = time.Second
	cfg.Sleep = func(context.Context, time.Duration) error {
		sleeps++
		return nil
	}
	cfg.checkSeedWorkspace = func(context.Context, string, int) error { return nil }
	return &handoffFixture{rt: newFakeRuntime(t), cfg: cfg, sleeps: &sleeps}
}

// isolateScratch points TMPDIR at a directory this test owns, so the
// handoff's os.MkdirTemp("", ...) scratch lands where no other test process
// writes, and scratchDirs can attribute every match to this handoff. It is
// opt-in rather than part of newHandoffFixture because t.Setenv panics in a
// parallel test, and only the tests that inspect scratch need it.
func (fx *handoffFixture) isolateScratch(t *testing.T) {
	t.Helper()
	fx.scratchRoot = t.TempDir()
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

// seed points the fixture at a real daemon-owned checkout under a real seed
// root and returns the matching spec. The checkout is a real directory tree
// because stageSeedSource reads the host, and a fake path cannot exercise the
// containment and shape rules that are the point of it.
func (fx *handoffFixture) seed(t *testing.T) HandoffSpec {
	t.Helper()
	root := t.TempDir()
	dir := writeSeedCheckout(t, root, testBaseSHA)
	fx.cfg.SeedRoot = root
	hs := testHandoffSpec()
	hs.Seed = WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: dir, Base: testBaseRevision()}
	return hs
}

// runSeeded is run() over a base_checkout seed.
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
	fx.cfg.checkSeedWorkspace = func(_ context.Context, dir string, _ int) error {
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

// A seed larger than its workspace volume is refused by name on the host,
// before any container starts. Without it the seeder's copy overflows the
// volume, the seeder's exit status is ignored, and the observer's categorical
// proof mismatch is all the operator sees (#2382's live run).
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
	fx.cfg.checkSeedWorkspace = func(context.Context, string, int) error {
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

// assertReaped proves teardown left nothing: no containers, no volumes
// (acceptance 5, asserted after success and after every induced failure).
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

// TestHandoffScratchCheckIgnoresForeignDirs: a scratch dir another process
// left in the shared temp dir, named for the same fixture run ID, neither
// fails this handoff's scratch check nor gets removed by it.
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

// assertOnlyExportSurvives requires the returned output dir to be this run's
// only scratch left: the archive dir is removed and no other handoff temp
// dir lingers. Requiring the output dir to appear proves scratchDirs scans
// ExportRoot.
func (fx *handoffFixture) assertOnlyExportSurvives(t *testing.T, res *HandoffResult) {
	t.Helper()
	got := fx.scratchDirs(t, testHandoffSpec().RunID)
	if len(got) != 1 || got[0] != res.ExportDir {
		t.Errorf("handoff scratch left = %v, want only the output dir %s", got, res.ExportDir)
	}
}

// The egress observation is read from the run's own proxy: provider_only
// reports the provider endpoints and no registry set.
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

// The writer's proxy is the registry-aware one: a declared registry is
// admitted, resolved through the configured lookup, and dialed at the address
// that lookup returned, while an undeclared authority is refused unresolved.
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
	// The writer's view: its own spec names the proxy, and the proxy is
	// already serving when the writer is created.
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

// A spec whose profile and registry set disagree is refused before the gate
// creates any runtime object.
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

// The handoff trusts what the proxy reports it enforces, not what it was
// configured with: any difference from the requested profile's allowlist
// fails closed before the writer exists.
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

	if len(agentSpec.Mounts) != 3 {
		t.Fatalf("agent mounts = %+v, want workspace, credential, instructions", agentSpec.Mounts)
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
	if slices.Contains(fx.rt.calls, "start "+names.Agent) {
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

// TestHandoffOrderObservedState is acceptance 3: the gate acts on observed
// stopped state, never on scheduling intent. The agent reports running for
// three polls; nothing writer-terminating or exporter-related may happen
// before the stopped observation, and the exporter is inspected before it
// is started (check 4 is pre-execution).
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

	// Five agent inspects: one stopped pre-start allowlist check, three
	// running polls, and the final stopped observation.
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

// TestHandoffSeedsBeforeTheWriterStarts pins the unit's central ordering
// claim: the workspace is seeded at the declared base, and the seeder's
// read-write attachment is proven released, before the writer VM is ever
// started. The final inequality (seeder absent < agent start) is the
// acceptance criterion itself, not an implementation detail.
func TestHandoffSeedsBeforeTheWriterStarts(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)

	res, err := fx.runSeeded(t)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}

	// The observation is the deliverable: the base came off the volume, in the
	// vocabulary domain.ExecutionExport.ObservedBaseSHA expects.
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
		// The observer only runs once the seeder's read-write attachment is
		// provably gone, and it reads through a read-only mount.
		{"create observer", idx("create-container " + names.Observer)},
		{"inspect observer (pre-execution allowlist)", idx("inspect " + names.Observer)},
		{"start observer", idx("start-container " + names.Observer)},
		{"export observer proof", idx("export " + names.Observer)},
		{"delete observer", idx("delete-container " + names.Observer)},
		// The attestation precedes the writer because the base is a pre-writer
		// fact: the agent may legitimately move HEAD.
		{"create agent", idx("create-container " + names.Agent)},
		{"start agent", idx("start-container " + names.Agent)},
	}
	for i := 1; i < len(steps); i++ {
		if steps[i-1].at >= steps[i].at {
			t.Errorf("%s (%d) must precede %s (%d)", steps[i-1].name, steps[i-1].at, steps[i].name, steps[i].at)
		}
	}

	// Both copies land between the seeder's start and its stop, in order: the
	// checkout first, the completion sentinel only once it is whole.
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
	// Staging into the workspace mount is the silent-failure case on the
	// reference runtime, so assert the gate never aims a copy there.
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

// TestHandoffBlankSeedTouchesNoSeeder proves the blank mode is a real no-op:
// the conformance suite runs it on every Full pass, so it must not create,
// start, or copy into anything.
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

// TestHandoffSeedingFailsClosed induces every way seeding and its attestation
// can go wrong and asserts each fails closed under the check that names it,
// leaving nothing behind.
//
// The case that matters most is "copy succeeds but seeds nothing": the
// reference runtime discards a copy aimed at a mounted volume and still exits
// 0, so a gate that believed the copy's exit status would run the writer
// against an empty workspace while reporting the declared base. Here the gate
// must refuse, and it must refuse on the attestation, not on the copy.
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
		// Only the gate's own delete is subverted; teardown's later delete is
		// left working, so the assertion is that the absence proof catches a
		// delete that reported success, not that teardown gives up.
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
		// A proof carrying another run's (or the image's) nonce proves nothing
		// about this workspace.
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
			// A refused seed must never reach the credential-bearing writer.
			if i := fx.rt.callIndex("start-container " + names.Agent); i >= 0 {
				t.Errorf("writer started at %d despite a failed seed", i)
			}
			fx.assertReaped(t)
		})
	}
}

// runningReport makes one container's pre-start inspection report running.
func runningReport(id string) func(string, InspectReport) (InspectReport, error) {
	return func(got string, rep InspectReport) (InspectReport, error) {
		if got == id && rep.State == StateStopped {
			rep.State = StateRunning
		}
		return rep, nil
	}
}

// mountRewrite rewrites one container's observed workspace mount.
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

// TestHandoffRejectsEagerStart is issue #152's induced-failure regression:
// CreateContainer must leave both payloads inert until their pre-execution
// inspections pass. A runtime that reports either container running before
// StartContainer is non-conformant, and the gate must not start that payload.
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

// TestHandoffWriterNeverStops is acceptance 2/3 for check 3: a writer that
// stays running exhausts the observation budget and fails the gate; no
// exporter is ever created, and teardown still reaps everything.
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

// TestHandoffObservationTimeoutBoundsInspect proves the named writer and
// exporter timeouts are hard ceilings around runtime observation itself, not
// merely poll-count budgets that a wedged Inspect call can defeat.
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

// TestHandoffRuntimeCannotRewriteExpectedSpec treats the Runtime argument as
// an untrusted call boundary: mutating a received spec may change realized
// state, but must not rewrite the gate's expected command or mount allowlist.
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

// TestHandoffAgentStillListed: a successful delete call is not enough; the
// ID must be absent from the full listing.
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

// TestHandoffAmbiguousContainerCreateReaped proves an ambiguous agent or
// exporter create is recovered by inspecting the per-invocation ownership
// label, then reaped despite the create call reporting failure.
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

// TestHandoffAmbiguousContainerCreateReapedAfterCancellation proves
// ownership recovery happens inside teardown's detached context. The caller
// is canceled after the runtime inserts the object but before create returns;
// both agent and exporter must still be discovered by their ownership label.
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

// TestHandoffAmbiguousVolumeCreateReaped proves a CreateVolume call that
// makes the workspace and then errors is cleaned up by its unpredictable
// ownership label, even though no other runtime object was owned.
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

// TestHandoffAmbiguousCreateOwnershipEvidence proves teardown uses
// inspect when the runtime's list shape omits container labels, while still
// failing closed if neither runtime view exposes the invocation token.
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

		// The per-object volume inspect still shows this invocation's token,
		// so the ambiguously created volume is reaped on that fresh evidence.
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
		// The fallback inspect observes a token-less same-name object: a
		// colliding foreign volume, spared rather than reaped or failed on.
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

// TestHandoffAmbiguousCreateDuplicateContainerIDFailsTeardown proves a
// contradictory duplicate identity cannot make list ordering decide whether
// the invocation token was observed. No candidate is deleted, and the
// incomplete cleanup is returned as a teardown failure.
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

// TestHandoffAmbiguousCreateDuplicateVolumeNameFailsTeardown is the volume
// sibling: deletion is by name, so a labeled row cannot authorize deletion
// while a contradictory row presents the same identity.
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

// TestHandoffUnrelatedDuplicateSummariesDoNotBlockTeardown proves identity
// contradictions are scoped to the object being classified. A malformed
// unrelated pair cannot suppress cleanup of the run's owned objects.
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

// TestHandoffListContainersError: check 3's absence proof fails closed when
// the runtime cannot be listed, rather than trusting the delete call.
func TestHandoffListContainersError(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	listCalls := 0
	fx.rt.onListContainers = func([]ContainerSummary) ([]ContainerSummary, error) {
		listCalls++
		if listCalls == 3 {
			return nil, errors.New("apiserver down")
		}
		return []ContainerSummary{}, nil
	}
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckWriterTermination)
}

// TestHandoffAgentLingersTeardownReaps: when the agent delete reports
// success but the container is still listed (a lying runtime, the exact
// case check 3 catches), the credential-bearing agent must not leak: the
// liveness flag stays set until absence is proven, so teardown re-attempts
// to reap it rather than trusting the delete.
func TestHandoffAgentLingersTeardownReaps(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id == names.Agent {
			return true, nil // report success, leave the container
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

// TestHandoffWriterReplacedMidRunFailsCheck3: check 3's stopped observation
// is proof about the one VM the gate started, bound by the creation
// fingerprint captured at create time. A same-name container observed with a
// different creation identity mid-wait (a delete-and-recreate while the gate
// polls) can never satisfy the wait, even when it reports stopped.
func TestHandoffWriterReplacedMidRunFailsCheck3(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	inspects := 0
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id != names.Agent {
			return rep, nil
		}
		// The first inspect is the pre-start observation that captures the
		// real fingerprint; later polls observe the replacement.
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

// TestHandoffWorkspaceObservationFailure: the post-create volume observation
// binds the workspace claim to the one volume just made. When it fails, or
// cannot show this invocation's ownership label on the observed object, the
// run fails before the credential-bearing agent is ever created; the owned
// name is still reaped from fresh teardown evidence.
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
		// A report for another volume must fail even when it carries the
		// token: a fingerprint bound to the wrong object would make cleanup
		// misclassify this run's own workspace later.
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

// TestHandoffExporterAllowlistViolation is acceptance 2 for check 4 through
// the full lifecycle: the runtime reports an extra mount on the exporter,
// and the gate fails before the exporter ever executes.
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

// TestHandoffExporterPayloadMismatch proves check 4 binds approval to the
// runtime-observed image and argv, not only the mounts around the helper the
// gate requested. A substituted helper never starts.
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

// TestHandoffExporterNeverStops: an exporter that hangs exhausts its budget
// and fails the export check.
func TestHandoffExporterNeverStops(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.runningInspects[names.Exporter] = math.MaxInt - 1
	_, err := fx.run(t)
	wantCheckFailure(t, err, CheckExportVerification)
	fx.assertReaped(t)
}

// TestHandoffIgnoresMissingProof documents that check 5 is decoupled from the
// per-handoff path: an exported rootfs without the proof file still completes,
// because the exporter now runs only the trusted helper (which emits the
// channels but no environment proof) and check 5 is attested by the conformance
// probe (TestSuiteInExporterProbe*) instead. Check 4's inspect-before-execute
// still covers the mount topology on every handoff.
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

// TestHandoffScannerRefusal is acceptance 2 for check 7 through the full
// lifecycle.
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

// TestHandoffPanicRemovesOutput proves a panic after the output dir is created
// (for example a typed-nil scanner that panics when called) still removes the
// unscanned output on unwind: the deferred cleanup keys off an explicit success
// flag, not the named err, which is still nil during a panic.
//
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

// TestHandoffTeardownFailure: everything passes but the workspace volume
// cannot be deleted; the gate still fails, no result is released, and the
// verified output dir is cleaned (the caller gets nil and cannot own it).
//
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

// TestHandoffVolumeSurvives: a delete call that silently does nothing is
// caught by the labeled-volume sweep.
func TestHandoffVolumeSurvives(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.rt.onDeleteVolume = func(string) (bool, error) {
		return true, nil // pretend success, leave the volume
	}
	res, err := fx.run(t)
	wantCheckFailure(t, err, CheckTeardown)
	if res != nil {
		t.Error("survived volume still released a result")
	}
}

// TestHandoffContainerSurvives: a container delete that reports success but
// leaves the container is caught by teardown's re-listing sweep, mirroring
// the volume case. Teardown proves absence, never trusting the delete call.
func TestHandoffContainerSurvives(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	// The exporter delete lies: it reports success but leaves the container.
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		return id == names.Exporter, nil
	}
	res, err := fx.run(t)
	wantCheckFailure(t, err, CheckTeardown)
	if res != nil {
		t.Error("survived container still released a result")
	}
}

// TestHandoffWorkspaceVolumeSurvivesUnlabeled: a workspace volume that
// survives teardown with its label dropped is still flagged by name, so an
// unlabeled survivor holding agent-written data cannot pass as reaped.
func TestHandoffWorkspaceVolumeSurvivesUnlabeled(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onDeleteVolume = func(string) (bool, error) {
		return true, nil // report success, leave the volume
	}
	fx.rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
		// The workspace volume survives but with no labels.
		return []VolumeSummary{{Name: names.Workspace}}, nil
	}
	res, err := fx.run(t)
	wantCheckFailure(t, err, CheckTeardown)
	if res != nil {
		t.Error("unlabeled surviving workspace volume still released a result")
	}
}

// TestHandoffPreservesCredentialVolumeWithRunLabel proves labels are not
// ownership evidence. A provisioner may label every resource for a run,
// including caller-owned credential volumes; teardown must still delete only
// the workspace volume the gate created.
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

// TestHandoffTeardownListVolumesError: teardown fails closed when it cannot
// list volumes to prove nothing was left behind.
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

// TestHandoffScratchDirCleaned: a failed run leaves no scratch directory in
// the host temp dir. The scratch dir holds the raw exporter rootfs archive
// and extracted output, plausibly the very credential a refused scan
// withheld; it must not persist.
//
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

// scratchDirs lists this run's handoff scratch directories in both roots the
// handoff writes to: the isolated host temp dir, which holds the archive and
// the other os.MkdirTemp("", "freeside-handoff-<runID>-...") scratch, and
// cfg.ExportRoot, which holds the output dir ("freeside-handoff-<runID>-out-*").
// It fails the test unless isolateScratch ran and TMPDIR still points at its
// root, so no caller can read another process's scratch as its own.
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

// TestHandoffPrimaryErrorRetainedWithTeardownFailure proves incomplete
// cleanup is surfaced without masking the primary check failure.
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

// TestHandoffTeardownBounded proves teardown runs under its own deadline: a
// runtime call that blocks past TeardownTimeout still lets Handoff return
// (as a teardown failure) rather than hanging, even though teardown is
// detached from the caller's cancellation.
func TestHandoffTeardownBounded(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.cfg.TeardownTimeout = 50 * time.Millisecond
	// The exporter delete (reached only in teardown) blocks until its own
	// context is done, modeling a wedged runtime call.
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

// TestHandoffNoReapBeforeClaim: a failure before the first create (here an
// invalid credential mount, caught by validateAgentSpec) must not let
// teardown reap by name, since this invocation created nothing and the names
// could belong to another live run sharing the RunID.
func TestHandoffNoReapBeforeClaim(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	// Simulate another live run already owning these names.
	fx.rt.ctrs[names.Agent] = &fakeCtr{started: true, created: "foreign-created-agent"}
	fx.rt.vols[names.Workspace] = &fakeVol{labels: runLabels(testHandoffSpec().RunID), created: "foreign-created-ws"}

	spec := testHandoffSpec()
	// A relative credential target passes HandoffSpec.validate but fails
	// validateAgentSpec, which runs before anything is created.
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
	// It must not have even listed/deleted (no reap attempt at all).
	for _, c := range fx.rt.calls {
		if c == "delete-container "+names.Agent || c == "delete-volume "+names.Workspace {
			t.Errorf("teardown attempted a reap before the run claimed its names: %q", c)
		}
	}
}

// TestHandoffVolumeCollisionDoesNotClaimNames proves an ordinary
// already-exists failure does not authorize teardown. The colliding objects
// lack this invocation's unpredictable workspace ownership label and all
// belong to another live run.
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

// TestHandoffContainerCollisionsDoNotClaimNames closes the per-object sibling
// class: owning the workspace does not confer ownership of an independently
// colliding agent or exporter name. A fresh listing without this invocation's
// ownership label leaves the foreign container untouched.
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

// TestHandoffAgentProvenAbsentIsNotReapedAgain pins the proven-absent state.
// Once the owned agent was deleted and absent from the full listing, a
// foreign same-name container appearing later must not inherit teardown
// authority from the completed create.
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

// TestHandoffOwnedContainerReapedWhenListFails proves an unrelated malformed
// list row cannot leave a successfully-created, credential-mounted agent
// restartable. The list error still fails teardown, but exact owned cleanup
// falls back to inspect, stop, and delete before the absence re-list.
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
		{name: "agent unknown state", containerID: names.Agent, failListCall: 3, unknownState: true},
		// The two instruction-role absence proofs precede the agent's
		// ordinary absence proof; the exporter teardown listing follows it.
		{name: "exporter unknown state", containerID: names.Exporter, failListCall: 4, unknownState: true},
		{name: "stop errors after stopping", containerID: names.Agent, failListCall: 3, stopErrorAfterStop: true},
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

// TestHandoffAmbiguousContainerReapedWhenListFails proves that when the full
// container list is unavailable (an unrelated malformed row), an ambiguous
// create is still reaped by exact name once a direct inspect proves this
// invocation's ownership label. Without it, a broken sibling row could leave
// the credential-mounted writer restartable.
func TestHandoffAmbiguousContainerReapedWhenListFails(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	cases := []struct {
		id           string
		failListCall int
	}{
		// Two instruction-role absence proofs precede the writer. The
		// exporter's create additionally follows the writer-absence listing.
		{id: names.Agent, failListCall: 3},
		{id: names.Exporter, failListCall: 4},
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

// TestHandoffAmbiguousContainerLeftWhenListFailsAndUnowned proves the exact
// counterweight: with the full list unavailable, an ambiguous create whose
// direct inspect does not carry this invocation's ownership label is a possible
// foreign same-name object and is left untouched, never deleted by name alone.
func TestHandoffAmbiguousContainerLeftWhenListFailsAndUnowned(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.createThenFail = names.Agent
	listCalls := 0
	fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		listCalls++
		if listCalls == 3 {
			return nil, errors.New("unrelated malformed list row")
		}
		// Strip our label from every later view so the object reads as foreign
		// through both the list and the inspect fallback.
		for i := range list {
			if list[i].ID == names.Agent {
				list[i].Labels = nil
			}
		}
		return list, nil
	}
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == names.Agent {
			rep.Labels = nil // labels observed, but the ownership token absent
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

// TestHandoffAgentOwnershipDowngradedAfterDeleteUncertainty proves that once
// the gate's own DeleteContainer succeeds but absence cannot be proven (the
// writer-absence list errors on an unrelated row), the agent claim is
// downgraded to label-gated: if a foreign actor recycles the deterministic
// agent name before teardown, teardown must not reap that same-name stranger by
// identity alone. Without the downgrade, teardown reaps it label-free.
func TestHandoffAgentOwnershipDowngradedAfterDeleteUncertainty(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	// A recycled object under the deterministic name, lacking this invocation's
	// ownership label (labels observed, none match).
	foreign := ContainerSummary{ID: names.Agent, State: StateStopped, LabelsObserved: true, Labels: nil}
	listCalls := 0
	fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		listCalls++
		if listCalls == 3 {
			// Writer-absence verify: our delete already succeeded, but the full
			// list errors, so absence cannot be proven this call.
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

// TestHandoffBoundsWedgedWriterStart proves the overall handoff budget bounds a
// runtime that wedges launching the credential VM: StartContainer never
// returns, but the deadline cuts it, Handoff fails, and deferred teardown
// (detached from the budget) still reaps the agent, so the VM cannot stay live
// indefinitely.
func TestHandoffBoundsWedgedWriterStart(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	// Leave enough room for the fake's deterministic preparation even on a
	// loaded CI host; the named StartContainer remains the operation that must
	// consume the handoff budget.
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

// TestClassifyEvidence pins the classifier every destructive decision routes
// through. The fingerprint dominates when both sides report a creation
// instant; otherwise the unpredictable ownership label decides; an
// observation that can show neither proves nothing.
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
		// Instants are coarse (second granularity), so a match alone must
		// never prove ours: a same-second no-label replacement would match.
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

// TestHandoffTeardownSparesReplacedObjects is the core #138 property: a
// successful create does not authorize destroying whatever later holds the
// name. Each subtest replaces one successfully created object (an external
// delete-and-recreate) before deferred teardown observes it; teardown must
// leave the replacement untouched and not report it as a survivor.
func TestHandoffTeardownSparesReplacedObjects(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)

	t.Run("agent", func(t *testing.T) {
		fx := newHandoffFixture(t)
		replaced := false
		fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
			if id == names.Agent && rep.State == StateRunning && !replaced {
				replaced = true
				// External actor deletes and recreates the running writer's
				// name; the inspect that would have observed our object fails.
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
		// A list row whose instant differs from the captured fingerprint
		// proves foreign even when the row omits labels: no inspect fallback
		// is needed, so a failing inspect cannot fail teardown into touching
		// (or blocking on) the replacement.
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
			// External actor deletes and recreates the workspace volume while
			// the export is in flight; the export fails, teardown runs.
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

// TestHandoffFingerprintlessRuntimeStillGatesByToken: on a runtime that
// reports no creation instants, the unpredictable token is the whole
// evidence and is still required at every step. A same-name replacement
// observed mid-wait cannot satisfy check 3 even when it reports stopped, and
// teardown leaves it untouched.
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
			// External delete-and-recreate while the gate polls: this very
			// poll already observes the replacement, which reports stopped
			// and carries the run label but not the unpredictable token.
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

// TestHandoffDeleteWindowReplacementCountsAbsent is the confirmed #138 bug:
// a foreign same-name container appearing between the happy-path agent
// delete and its absence proof used to fail the run while the agent claim
// stayed owned, so deferred teardown destroyed the replacement. The
// replacement now counts as absent, the run proceeds, and the claim is
// cleared so teardown never touches the name again.
func TestHandoffDeleteWindowReplacementCountsAbsent(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id != names.Agent {
			return false, nil
		}
		// The delete lands, and an external actor recreates the name inside
		// the delete-to-absence window.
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

// TestHandoffReplacementSparedWhenListFails: even when the teardown listing
// is unavailable, the owned-name fallback reap is evidence-gated. A direct
// inspect that proves the name now holds a foreign replacement withholds the
// delete; an inspect that can prove nothing withholds it too and fails
// teardown.
func TestHandoffReplacementSparedWhenListFails(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)

	t.Run("agent foreign", func(t *testing.T) {
		fx := newHandoffFixture(t)
		fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
		listCalls := 0
		fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
			listCalls++
			if listCalls == 3 {
				// The list fails, and the lingering writer's name is replaced
				// before the fallback inspect observes it.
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
			if listCalls == 3 {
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

// TestHandoffCancelled: a cancelled context aborts the wait, fails the gate,
// and teardown still reaps everything (it runs detached from the caller's
// cancellation).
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

// TestHandoffRuntimeErrorsFailClosed: representative runtime failures at
// each lifecycle step yield an error, never a partial result.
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

// TestHandoffSleepBudget: the wait loop spends its budget in whole poll
// intervals through the injected Sleep — no wall-clock dependence. Agent:
// three running polls, so three sleeps before the stopped observation.
// Exporter: one running poll (the fake default), so one sleep.
func TestHandoffSleepBudget(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	names := namesFor(testHandoffSpec().RunID)
	fx.rt.runningInspects[names.Agent] = 3
	if _, err := fx.run(t); err != nil {
		t.Fatalf("Handoff = %v", err)
	}
	if *fx.sleeps != 6 {
		t.Errorf("sleeps = %d, want 6", *fx.sleeps)
	}
}

// TestHandoffWaitStoppedCeilingBudget: a stop timeout that is not a whole
// multiple of the poll interval must still spend its full budget. Flooring
// timeout/PollInterval drops the final partial interval (950ms/100ms yields 9
// attempts instead of 10), giving up one poll early; the agent stops on the
// tenth observation, so the run succeeds only when the attempt count rounds up.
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
