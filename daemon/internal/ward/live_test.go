package ward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const liveImage = "docker.io/library/alpine:3.22@sha256:2c9d26f410d032d5b1525aa8a873e238b05b90c4ae8618743d4311f0cc827e37"

const liveMarker = "FREESIDE_FAKE_PROVIDER_CREDENTIAL_DO_NOT_EXPORT"

func liveExporterImage(t *testing.T) string {
	t.Helper()
	ref := os.Getenv("FREESIDE_WARD_EXPORTER_IMAGE")
	if ref == "" {
		t.Skip("exporter-image live test skipped: set FREESIDE_WARD_EXPORTER_IMAGE to the digest-pinned exporter image (scripts/build-exporter-image.sh --local-registry-port <port>)")
	}
	return ref
}

func requireExporterGit(t *testing.T, bin, ref string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	//nolint:gosec // resolved CLI path, fixed args around the probed reference
	cmd := osexec.CommandContext(ctx, bin,
		"run", "--rm", "--network", "none", "--", ref, "sh", "-c", "git --version")
	capped := procbound.NewTailBuffer(64 << 10)
	cmd.Stdout = capped
	cmd.Stderr = capped
	err := cmd.Run()
	out := string(capped.Bytes())
	if capped.Truncated() {
		out = "[output truncated at cap] " + out
	}
	if ctx.Err() != nil {
		t.Fatalf("git preflight timed out in the exporter image: %v: %s", ctx.Err(), out)
	}
	if err == nil {
		lines := strings.Split(strings.TrimSpace(out), "\n")
		t.Logf("exporter image git preflight: %s", lines[len(lines)-1])
		return
	}
	var exit *osexec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 127 {
		t.Fatalf("exporter image cannot run git; rebuild it at this revision "+
			"(scripts/build-exporter-image.sh --local-registry-port <port>) and update "+
			"FREESIDE_WARD_EXPORTER_IMAGE: %v: %s", err, out)
	}
	t.Fatalf("git preflight could not run in the exporter image: %v: %s", err, out)
}

const liveAgentControlStaging = `mkdir -p /workspace/.freeside-evidence && ` +
	`printf '\211PNG\015\012\032\012agent-evidence' > /workspace/.freeside-evidence/shot.png && ` +
	`printf '%s' '{"version":"freeside.export.evidence-source/v1","sources":[{"label":"shot","media_type":"image/png","path":".freeside-evidence/shot.png","head_binding":"head_independent","sensitivity_class":"normal","producer_invocation_id":"live-run"}]}' > /workspace/.freeside-evidence/evidence.json && ` +
	`printf '%s' '{"version":"freeside.commit-plan/v1","groups":[{"name":"all","message":"Apply live candidate","remainder":true}]}' > /workspace/.freeside-commit-plan.json`

func hostServiceIsolationProbeScript(port int) string {
	return "proxy=${HTTPS_PROXY#http://}; proxy_host=${proxy%:*}; " +
		"if nc -w 3 \"$proxy_host\" " + strconv.Itoa(port) +
		" </dev/null >/dev/null 2>&1; then exit 85; fi; "
}

type liveFreesided struct {
	port    int
	done    <-chan struct{}
	waitErr *error
}

func (p *liveFreesided) assertRunning(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		t.Fatalf("freesided listener fixture exited before the writer probe completed: %v", *p.waitErr)
	default:
	}
}

func startLiveFreesided(t *testing.T) *liveFreesided {
	t.Helper()
	packageDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	moduleRoot := filepath.Clean(filepath.Join(packageDir, "..", ".."))
	binary := filepath.Join(t.TempDir(), "freesided-live-listener")
	build := osexec.Command("go", "build", "-o", binary, "./cmd/freesided") //nolint:gosec // fixed tool and test-owned output
	build.Dir = moduleRoot
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build freesided listener fixture: %v\n%s", err, output)
	}

	ntfy := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	t.Cleanup(ntfy.Close)
	root := t.TempDir()
	cmd := osexec.Command(binary, //nolint:gosec // test-built binary with fixed arguments
		"-db", filepath.Join(root, "freeside.db"),
		"-fake-driver-dir", filepath.Join(root, "driver"),
		"-listen", "127.0.0.1:0",
		"-ntfy-url", ntfy.URL,
		"-reconcile-interval", "5ms",
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("freesided stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start freesided listener fixture: %v", err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
		if waitErr != nil {
			t.Errorf("stop freesided listener fixture: %v; stderr=%s", waitErr, stderr.String())
		}
	})

	type readiness struct {
		APIURL string `json:"api_url"`
	}
	decoded := make(chan struct {
		ready readiness
		err   error
	}, 1)
	go func() {
		var ready readiness
		err := json.NewDecoder(stdout).Decode(&ready)
		decoded <- struct {
			ready readiness
			err   error
		}{ready: ready, err: err}
	}()
	var ready readiness
	select {
	case result := <-decoded:
		if result.err != nil {
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("decode freesided readiness: %v; stderr=%s", result.err, stderr.String())
		}
		ready = result.ready
	case <-time.After(5 * time.Second):
		t.Fatal("freesided did not emit readiness within 5s")
	}

	response, err := (&http.Client{Timeout: time.Second}).Get(ready.APIURL + "/sync/revision")
	if err != nil {
		t.Fatalf("reach freesided over host loopback: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("freesided loopback status = %d, want 401", response.StatusCode)
	}
	u, err := url.Parse(ready.APIURL)
	if err != nil {
		t.Fatalf("parse freesided readiness URL: %v", err)
	}
	_, portText, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split freesided readiness address: %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		t.Fatalf("freesided readiness port = %q, want 1..65535", portText)
	}
	return &liveFreesided{port: port, done: done, waitErr: &waitErr}
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveHandoffLifecycle(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("live workspace-handoff test skipped: set FREESIDE_WARD_LIVE_TEST=1 (requires macOS, Apple container 1.1.0, `container system start`, and the pinned alpine:3.22 image)")
	}
	bin, err := osexec.LookPath("container")
	if err != nil {
		t.Fatalf("container CLI not on PATH: %v", err)
	}
	if out, err := osexec.Command(bin, "image", "pull", liveImage).CombinedOutput(); err != nil { //nolint:gosec // fixed args, resolved CLI path
		t.Logf("image pull (continuing; may be cached): %v: %s", err, out)
	}

	ctx := context.Background()
	rt := NewCLIRuntime(bin)
	runID := fmt.Sprintf("live-%d", time.Now().Unix())
	names := namesFor(runID)

	credVolume := "freeside-ward-live-cred-" + runID
	seedName := "freeside-ward-live-seed-" + runID
	t.Cleanup(func() {
		for _, c := range []string{names.Agent, names.Exporter, seedName} {
			_ = rt.StopContainer(ctx, c)
			_ = rt.DeleteContainer(ctx, c)
		}
		_ = rt.DeleteNetwork(ctx, names.Network)
		_ = rt.DeleteVolume(ctx, names.Workspace)
		_ = rt.DeleteVolume(ctx, credVolume)
	})

	if err := rt.CreateVolume(ctx, credVolume, 8, []Label{{Key: "freeside.ward-live", Value: runID}}); err != nil {
		t.Fatalf("create credential volume: %v", err)
	}
	credView, err := rt.InspectVolume(ctx, credVolume)
	if err != nil {
		t.Fatalf("inspect credential volume: %v", err)
	}
	if credView.CreationDate == "" {
		t.Error("volume inspect reported no creation instant; cleanup would degrade to label evidence")
	}
	if !credView.LabelsObserved {
		t.Error("volume inspect omitted labels")
	}
	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size:            testContainerSize,
		Name:            seedName,
		Image:           liveImage,
		Command:         []string{"sh", "-c", "printf " + liveMarker + " > /credentials/token"},
		Mounts:          []Mount{{Type: MountVolume, Source: credVolume, Target: "/credentials"}},
		NetworkDisabled: true,
	}); err != nil {
		t.Fatalf("create seed container: %v", err)
	}
	seedRep, err := rt.Inspect(ctx, seedName)
	if err != nil {
		t.Fatalf("inspect seed container: %v", err)
	}
	if seedRep.CreationDate == "" {
		t.Error("container inspect reported no creation instant")
	}
	seedList, err := rt.ListContainers(ctx)
	if err != nil {
		t.Fatalf("list containers after seed create: %v", err)
	}
	seedListed := false
	for _, c := range seedList {
		if c.ID != seedName {
			continue
		}
		seedListed = true
		if c.CreationDate == "" {
			t.Error("container list reported no creation instant for the seed")
		}
		if c.CreationDate != seedRep.CreationDate {
			t.Errorf("creation instant differs between inspect (%q) and list (%q)", seedRep.CreationDate, c.CreationDate)
		}
	}
	if !seedListed {
		t.Fatal("just-created seed container missing from the container list; the creation-instant probes were skipped")
	}
	if err := rt.StartContainer(ctx, seedName); err != nil {
		t.Fatalf("start seed container: %v", err)
	}
	waitLiveStopped(t, rt, seedName)
	if err := rt.DeleteContainer(ctx, seedName); err != nil {
		t.Fatalf("delete seed container: %v", err)
	}

	scannedFiles := 0
	scanner := scannerFunc(func(_ context.Context, dir string) error {
		return filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p) //nolint:gosec // walking the gate-owned verified output
			if err != nil {
				return err
			}
			scannedFiles++
			if bytes.Contains(data, []byte(liveMarker)) {
				return fmt.Errorf("credential marker found in %s", p)
			}
			return nil
		})
	})

	cfg := Config{
		ProviderEndpoints: []string{"api.anthropic.com:443"},
		ExporterImage:     liveExporterImage(t),
		ExporterCommand:   export.HelperCommand(),
		WriterStopTimeout: 3 * time.Minute,
		ExporterTimeout:   3 * time.Minute,
		Scanner:           scanner,
	}
	b, err := New(rt, cfg)
	if err != nil {
		t.Fatal(err)
	}
	egressProbe := providerEgressProbeScript(cfg.ProviderEndpoints)
	liveDaemon := startLiveFreesided(t)
	hostIsolationProbe := hostServiceIsolationProbeScript(liveDaemon.port)
	instructionBody := []byte("FREESIDE_VENDOR_INSTRUCTION_SENTINEL\n")
	instructionSum := sha256.Sum256(instructionBody)
	instructionProbe := "test \"$(cat /root/.claude/CLAUDE.md)\" = " +
		shellQuote(strings.TrimSpace(string(instructionBody))) + " && " +
		"test \"$(find /root/.claude -mindepth 1 -maxdepth 1 -print | wc -l | tr -d ' ')\" = 1 && " +
		"if printf poisoned > /root/.claude/CLAUDE.md 2>/dev/null; then exit 31; fi; "

	res, err := b.Handoff(ctx, HandoffSpec{
		RunID:           runID,
		Class:           LaunchWriter,
		Size:            DefaultLaunchSize(LaunchWriter),
		WorkspaceSizeMB: 64,
		Seed:            WorkspaceSeed{Mode: SeedBlank},
		Agent: AgentSpec{
			Image:         liveImage,
			EgressProfile: domain.EgressProviderOnly,
			LaunchState:   LaunchStateNone,
			VendorInstructions: VendorInstructions{
				Vendor:  domain.AgentVendorClaude,
				Present: true,
				Digest:  domain.Digest(fmt.Sprintf("sha256:%x", instructionSum)),
				Body:    instructionBody,
			},
			InstructionPolicy: ClaudeInvocationInstructionPolicy(),
			Command: []string{
				"sh", "-c",
				"set -eu; " + hostIsolationProbe + egressProbe + instructionProbe +
					"cat /credentials/token > /dev/null && " +
					"echo agent-output > /workspace/result.txt && " +
					"mkdir -p /workspace/nested && " +
					"echo durable-workspace > /workspace/nested/state.txt && " +
					liveAgentControlStaging,
			},
			CredentialMounts: []CredentialMount{{
				Volume: credVolume, Target: "/credentials",
				Manifest: CredentialManifestOpaque,
			}},
		},
	})
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	liveDaemon.assertRunning(t)
	t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })

	if res.Admission.Backend != BackendName {
		t.Errorf("Admission.Backend = %q, want %q", res.Admission.Backend, BackendName)
	}

	repoPaths := map[string]bool{}
	for _, e := range res.Manifest.Entries {
		repoPaths[e.Path] = true
		if strings.HasPrefix(e.Path, ".freeside-evidence") {
			t.Errorf("repo manifest carries a reserved-subtree entry %q", e.Path)
		}
		if export.IsCommitPlanNamespacePath(e.Path) {
			t.Errorf("repo manifest carries the reserved commit-plan entry %q", e.Path)
		}
	}
	if !repoPaths["result.txt"] || !repoPaths["nested/state.txt"] {
		t.Fatalf("manifest entries = %+v, want result.txt and nested/state.txt", res.Manifest.Entries)
	}
	resultBlob := readManifestBlob(t, res, "result.txt")
	if string(resultBlob) != "agent-output\n" {
		t.Errorf("exported result.txt blob = %q, want the agent's write", resultBlob)
	}

	if !res.EvidencePresent || len(res.Evidence.Entries) != 1 || res.Evidence.Entries[0].Label != "shot" {
		t.Fatalf("evidence = present:%v %+v, want the one shot entry", res.EvidencePresent, res.Evidence)
	}
	if !res.CommitPlanPresent {
		t.Fatal("verified handoff did not report the staged commit plan")
	}
	if scannedFiles == 0 {
		t.Error("scanner hook never saw a file")
	}

	imported := importLiveExport(t, res.ExportDir)
	if len(imported.Claims) != 1 || imported.Claims[0].Label != "shot" {
		t.Errorf("imported claims = %+v, want the one shot claim", imported.Claims)
	}
	var sawResult bool
	for _, c := range imported.Changes {
		if c.Path == "result.txt" {
			sawResult = true
		}
	}
	if !sawResult {
		t.Errorf("imported changes = %+v, want result.txt added", imported.Changes)
	}
	if imported.CommitPlanNotice == nil || *imported.CommitPlanNotice != domain.CommitPlanNoticePresentButNotHonored {
		t.Errorf("commit-plan notice = %v, want %q", imported.CommitPlanNotice, domain.CommitPlanNoticePresentButNotHonored)
	}

	ctrs, err := rt.ListContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range ctrs {
		if c.ID == names.Agent || c.ID == names.Exporter {
			t.Errorf("container %q survived teardown", c.ID)
		}
	}
	vols, err := rt.ListVolumes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	credSurvives := false
	for _, v := range vols {
		if v.Name == names.Workspace {
			t.Errorf("workspace volume %q survived teardown", v.Name)
		}
		if v.Name == credVolume {
			credSurvives = true
			if v.CreationDate == "" {
				t.Error("volume list reported no creation instant for the credential volume")
			}
			if v.CreationDate != credView.CreationDate {
				t.Errorf("creation instant differs between volume inspect (%q) and list (%q)", credView.CreationDate, v.CreationDate)
			}
		}
	}
	if !credSurvives {
		t.Error("caller-owned credential volume was deleted; containment must come from detachment, not deletion")
	}

	const liveRegistryHost, undeclaredRegistry = "registry.npmjs.org", "pypi.org:443"
	registryRunID := runID + "-reg"
	registryNames := namesFor(registryRunID)
	t.Cleanup(func() {
		for _, c := range []string{registryNames.Agent, registryNames.Exporter} {
			_ = rt.StopContainer(ctx, c)
			_ = rt.DeleteContainer(ctx, c)
		}
		_ = rt.DeleteNetwork(ctx, registryNames.Network)
		_ = rt.DeleteVolume(ctx, registryNames.Workspace)
	})
	registryAuthority := net.JoinHostPort(liveRegistryHost, registryPort)
	registryProbe := providerEgressProbeScript(append(slices.Clone(cfg.ProviderEndpoints), registryAuthority)) +
		"proxy=${HTTPS_PROXY#http://}; " +
		"test \"$(printf 'CONNECT %s HTTP/1.1\\r\\nHost: %s\\r\\n\\r\\n' " + undeclaredRegistry + " " + undeclaredRegistry +
		" | nc -w 10 \"${proxy%:*}\" \"${proxy##*:}\" | head -n 1 | tr -d '\\r')\" = 'HTTP/1.1 403 Forbidden'; "
	registryRes, err := b.Handoff(ctx, HandoffSpec{
		RunID:           registryRunID,
		Class:           LaunchWriter,
		Size:            DefaultLaunchSize(LaunchWriter),
		WorkspaceSizeMB: 64,
		Seed:            WorkspaceSeed{Mode: SeedBlank},
		RegistryHosts:   []string{liveRegistryHost},
		Agent: AgentSpec{
			Image:         liveImage,
			EgressProfile: domain.EgressProviderRegistry,
			LaunchState:   LaunchStateNone,
			VendorInstructions: VendorInstructions{
				Vendor: domain.AgentVendorClaude,
			},
			InstructionPolicy: ClaudeInvocationInstructionPolicy(),
			Command: []string{
				"sh", "-c",
				"set -eu; " + registryProbe +
					"cat /credentials/token > /dev/null && " +
					"echo registry-output > /workspace/result.txt",
			},
			CredentialMounts: []CredentialMount{{
				Volume: credVolume, Target: "/credentials",
				Manifest: CredentialManifestOpaque,
			}},
		},
	})
	if err != nil {
		t.Fatalf("provider_registry Handoff = %v, want success", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(registryRes.ExportDir) })
	wantAllowlist := append(slices.Clone(cfg.ProviderEndpoints), registryAuthority)
	slices.Sort(wantAllowlist)
	if registryRes.Egress.Profile != domain.EgressProviderRegistry ||
		!slices.Equal(registryRes.Egress.Allowlist, wantAllowlist) || registryRes.Egress.RegistrySetDigest == "" {
		t.Errorf("provider_registry egress = %+v, want allowlist %v with a registry set digest",
			registryRes.Egress, wantAllowlist)
	}
	if blob := readManifestBlob(t, registryRes, "result.txt"); string(blob) != "registry-output\n" {
		t.Errorf("provider_registry result.txt = %q, want the writer's output after its probes", blob)
	}

	if err := rt.DeleteVolume(ctx, credVolume); err != nil {
		t.Errorf("delete credential volume: %v", err)
	}
}

func readManifestBlob(t *testing.T, res *HandoffResult, path string) []byte {
	t.Helper()
	for _, e := range res.Manifest.Entries {
		if e.Path == path && e.Digest != nil {
			hexDigest := strings.TrimPrefix(string(*e.Digest), "sha256:")
			b, err := os.ReadFile(filepath.Join(res.ExportDir, "blobs", "sha256", hexDigest)) //nolint:gosec // digest from the verified manifest
			if err != nil {
				t.Fatalf("read blob for %q: %v", path, err)
			}
			return b
		}
	}
	t.Fatalf("no manifest entry for %q", path)
	return nil
}

func importLiveExport(t *testing.T, exportDir string) importer.Result {
	t.Helper()
	base := t.TempDir()
	rungitLive(t, base, "init", "-q")
	rungitLive(t, base, "commit", "-q", "--allow-empty", "-m", "base")
	head := strings.TrimSpace(rungitLive(t, base, "rev-parse", "HEAD"))
	clone := filepath.Join(t.TempDir(), "clone")
	rungitLive(t, base, "clone", "-q", "--no-hardlinks", ".", clone)
	res, err := importer.Import(context.Background(), exportDir, clone, importer.Options{
		BaseSHA:    head,
		CommitDate: time.Unix(1700000100, 0).UTC(),
	})
	if err != nil {
		t.Fatalf("importer.Import(live export): %v", err)
	}
	return res
}

func rungitLive(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := osexec.Command("git", args...) //nolint:gosec // fixed args, test-owned dir
	cmd.Dir = dir
	cmd.Env = append(
		scrubbedLiveGitEnv(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=fixture",
		"GIT_AUTHOR_EMAIL=fixture@test.invalid",
		"GIT_AUTHOR_DATE=1700000000 +0000",
		"GIT_COMMITTER_NAME=fixture",
		"GIT_COMMITTER_EMAIL=fixture@test.invalid",
		"GIT_COMMITTER_DATE=1700000000 +0000",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func initLiveSeedCheckout(t *testing.T, root string) string {
	t.Helper()
	dir := filepath.Join(root, "checkout")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rungitLive(t, dir, "init", "-q")
	rungitLive(t, dir, "config", "freeside.transport.repo", testBaseRevision().Repo)
	if err := os.WriteFile(
		filepath.Join(dir, filepath.FromSlash(seedRepoBindingIDPath)),
		[]byte(fmt.Sprintf("%d\n", testBaseRevision().RepositoryID)),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	return dir
}

func commitLiveSeedCheckout(t *testing.T, dir string) domain.BaseRevision {
	t.Helper()
	rungitLive(t, dir, "add", "--all")
	rungitLive(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	base := testBaseRevision()
	base.BaseSHA = strings.TrimSpace(rungitLive(t, dir, "rev-parse", "HEAD"))
	rungitLive(t, dir, "checkout", "--detach", "-q", "HEAD")
	return base
}

func scrubbedLiveGitEnv() []string {
	return append(gitenv.Scrubbed(),
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=core.excludesFile",
		"GIT_CONFIG_VALUE_0="+os.DevNull,
	)
}

func TestRungitLiveIgnoresAmbientGitDir(t *testing.T) {
	fixture := t.TempDir()
	rungitLive(t, fixture, "init", "-q")
	decoy := t.TempDir()
	rungitLive(t, decoy, "init", "-q")

	t.Setenv("GIT_DIR", filepath.Join(decoy, ".git"))
	rungitLive(t, fixture, "config", "freeside.fixture", "target")

	fixtureConfig, err := os.ReadFile(filepath.Join(fixture, ".git", "config")) //nolint:gosec // G304: fixed config path under a test-owned temp repository
	if err != nil {
		t.Fatal(err)
	}
	decoyConfig, err := os.ReadFile(filepath.Join(decoy, ".git", "config")) //nolint:gosec // G304: fixed config path under a test-owned temp repository
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fixtureConfig), "fixture = target") {
		t.Error("fixture command did not update its target repository")
	}
	if strings.Contains(string(decoyConfig), "fixture = target") {
		t.Error("fixture command inherited hostile GIT_DIR and updated the decoy repository")
	}
}

func TestRungitLiveIgnoresAmbientExcludes(t *testing.T) {
	for _, config := range []string{"xdg", "home_unset", "home_empty"} {
		t.Run(config, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", "")
			configDir := filepath.Join(home, ".config")
			switch config {
			case "xdg":
				configDir = t.TempDir()
				t.Setenv("XDG_CONFIG_HOME", configDir)
			case "home_unset":
				if err := os.Unsetenv("XDG_CONFIG_HOME"); err != nil {
					t.Fatal(err)
				}
			}
			ignoreDir := filepath.Join(configDir, "git")
			if err := os.MkdirAll(ignoreDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ignoreDir, "ignore"), []byte(".DS_Store\nambient-only.txt\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			for _, runner := range []string{"rungitLive", "shell"} {
				t.Run(runner, func(t *testing.T) {
					dir := t.TempDir()
					rungitLive(t, dir, "init", "-q")
					files := map[string]string{
						".DS_Store":                              "metadata\n",
						"ambient-only.txt":                       "visible\n",
						"repository-only.txt":                    "ignored\n",
						"local-only.txt":                         "ignored\n",
						".gitignore":                             "repository-only.txt\n",
						filepath.Join(".git", "info", "exclude"): "local-only.txt\n",
					}
					for name, content := range files {
						if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
							t.Fatal(err)
						}
					}

					runGit := func(args ...string) string {
						t.Helper()
						if runner == "rungitLive" {
							return rungitLive(t, dir, args...)
						}
						cmd := osexec.Command("sh", append([]string{"-c", `git "$@"`, "git-fixture"}, args...)...) //nolint:gosec // fixed shell script forwards test-owned Git arguments
						cmd.Dir = dir
						cmd.Env = append(scrubbedLiveGitEnv(),
							"GIT_CONFIG_GLOBAL="+os.DevNull,
							"GIT_CONFIG_SYSTEM="+os.DevNull,
							"GIT_CONFIG_NOSYSTEM=1",
						)
						out, err := cmd.CombinedOutput()
						if err != nil {
							t.Fatalf("shell git %s: %v: %s", strings.Join(args, " "), err, out)
						}
						return string(out)
					}

					runGit("add", ".DS_Store")
					if got := runGit("ls-files", "--cached"); got != ".DS_Store\n" {
						t.Errorf("staged files = %q, want .DS_Store", got)
					}
					if got := runGit("ls-files", "--others", "--exclude-standard"); got != ".gitignore\nambient-only.txt\n" {
						t.Errorf("untracked files = %q, want only .gitignore and ambient-only.txt", got)
					}
				})
			}
		})
	}
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveWorkspaceSeeding(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("live workspace-seeding test skipped: set FREESIDE_WARD_LIVE_TEST=1 (requires macOS, Apple container 1.1.0, `container system start`, and the pinned alpine:3.22 image)")
	}
	bin, err := osexec.LookPath("container")
	if err != nil {
		t.Fatalf("container CLI not on PATH: %v", err)
	}
	if out, perr := osexec.Command(bin, "image", "pull", liveImage).CombinedOutput(); perr != nil { //nolint:gosec // fixed args, resolved CLI path
		t.Logf("image pull (continuing; may be cached): %v: %s", perr, out)
	}
	ctx := context.Background()
	rt := NewCLIRuntime(bin)
	runID := fmt.Sprintf("liveseed-%d", time.Now().Unix())
	names := namesFor(runID)
	t.Cleanup(func() {
		for _, c := range []string{names.Seeder, names.Observer} {
			_ = rt.StopContainer(ctx, c)
			_ = rt.DeleteContainer(ctx, c)
		}
		_ = rt.DeleteVolume(ctx, names.Workspace)
	})

	root := t.TempDir()
	checkout := initLiveSeedCheckout(t, root)
	if err := os.WriteFile(filepath.Join(checkout, "README.md"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // the executable bit is the property under test; 0600 would defeat it
	if err := os.WriteFile(filepath.Join(checkout, "run.sh"), []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(checkout, "lost+found"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "lost+found", "tracked.txt"), []byte("tracked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := commitLiveSeedCheckout(t, checkout)
	cfg := testConfig()
	cfg.ExporterImage = liveExporterImage(t)
	requireExporterGit(t, bin, cfg.ExporterImage)
	cfg.SeedRoot = root
	cfg.PollInterval = 500 * time.Millisecond
	cfg.SeedTimeout = 2 * time.Minute
	b, err := New(rt, cfg)
	if err != nil {
		t.Fatal(err)
	}
	hs := HandoffSpec{
		RunID:           runID,
		Class:           LaunchWriter,
		Size:            DefaultLaunchSize(LaunchWriter),
		WorkspaceSizeMB: 64,
		Seed:            WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: checkout, Base: base},
		Agent: AgentSpec{
			Image:              liveImage,
			Command:            []string{"sh", "-c", "true"},
			EgressProfile:      domain.EgressProviderOnly,
			LaunchState:        LaunchStateNone,
			VendorInstructions: VendorInstructions{Vendor: domain.AgentVendorClaude},
			InstructionPolicy:  ClaudeInvocationInstructionPolicy(),
		},
	}
	label, err := newOwnershipLabel()
	if err != nil {
		t.Fatal(err)
	}
	st := &runState{ownershipLabel: label}

	if err := rt.CreateVolume(ctx, names.Workspace, hs.WorkspaceSizeMB, append(runLabels(runID), label)); err != nil {
		t.Fatalf("create workspace volume: %v", err)
	}
	st.workspace.attempted = true
	st.workspace.owned = true

	probe := names.Seeder + "-createonly"
	t.Cleanup(func() { _ = rt.DeleteContainer(ctx, probe) })
	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size: testContainerSize,
		Name: probe, Image: liveImage, Command: []string{"sh", "-c", "sleep 60"},
		NetworkDisabled: true, Labels: append(runLabels(runID), label),
	}); err != nil {
		t.Fatalf("create probe container: %v", err)
	}
	if err := rt.CopyIntoContainer(ctx, probe, checkout, cfg.SeedStageDir); err == nil {
		t.Error("copy into a created-but-never-started container succeeded; the seeder need not execute and the design's trust argument should be revisited")
	}
	if err := rt.DeleteContainer(ctx, probe); err != nil {
		t.Fatalf("delete probe container: %v", err)
	}

	if err := b.seedWorkspace(ctx, hs, names, st); err != nil {
		t.Fatalf("seedWorkspace: %v", err)
	}
	observed, err := b.observeSeededBase(ctx, hs, names, st)
	if err != nil {
		t.Fatalf("observeSeededBase: %v", err)
	}
	if observed != base.BaseSHA {
		t.Errorf("observed base = %q, want %q", observed, base.BaseSHA)
	}

	wrong := hs
	wrong.Seed.Base.BaseSHA = strings.Repeat("b", 40)
	if _, err := b.observeSeededBase(ctx, wrong, names, st); err == nil {
		t.Error("observeSeededBase accepted a base the workspace does not hold")
	} else {
		wantCheckFailure(t, err, CheckObservedBaseIdentity)
	}

	if st.seedTreeDigest == "" {
		t.Fatal("host computed no tree digest for a seeded workspace")
	}
	tampered := st.seedTreeDigest
	st.seedTreeDigest = strings.Repeat("a", 64)
	if _, err := b.observeSeededBase(ctx, hs, names, st); err == nil {
		t.Error("observeSeededBase accepted a workspace whose tree digest does not match the verified source")
	} else {
		wantCheckFailure(t, err, CheckObservedBaseIdentity)
	}
	if !st.observer.owned {
		t.Fatal("tree-digest mismatch failed before the observer was created; the negative probe did not exercise the proof")
	}
	if err := rt.DeleteContainer(ctx, names.Observer); err != nil {
		t.Fatalf("delete observer after expected digest refusal: %v", err)
	}
	st.observer = objectClaim{}
	st.seedTreeDigest = tampered

	plantSymlinkOnWorkspace(t, rt, names, runID)
	if _, err := b.observeSeededBase(ctx, hs, names, st); err == nil {
		t.Error("observeSeededBase accepted a workspace carrying an unapproved symlink")
	} else {
		wantCheckFailure(t, err, CheckObservedBaseIdentity)
	}
	if !st.observer.owned {
		t.Fatal("symlink refusal failed before the observer was created; the negative probe did not exercise the proof")
	}
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveWorkerGitIdentity(t *testing.T) {
	const requirements = "set FREESIDE_WARD_LIVE_TEST=1, FREESIDE_WARD_EXPORTER_IMAGE, FREESIDE_WARD_CLAUDE_AGENT_IMAGE, and FREESIDE_WARD_CODEX_AGENT_IMAGE (requires macOS, Apple container 1.1.0, and `container system start`)"
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" ||
		os.Getenv("FREESIDE_WARD_EXPORTER_IMAGE") == "" ||
		os.Getenv("FREESIDE_WARD_CLAUDE_AGENT_IMAGE") == "" ||
		os.Getenv("FREESIDE_WARD_CODEX_AGENT_IMAGE") == "" {
		t.Skip("live worker Git identity test skipped: " + requirements)
	}
	bin, err := osexec.LookPath("container")
	if err != nil {
		t.Fatalf("container CLI not on PATH: %v", err)
	}

	providers := []struct {
		name     string
		imageEnv string
	}{
		{name: "claude", imageEnv: "FREESIDE_WARD_CLAUDE_AGENT_IMAGE"},
		{name: "codex", imageEnv: "FREESIDE_WARD_CODEX_AGENT_IMAGE"},
	}
	for _, provider := range providers {
		t.Run(provider.name, func(t *testing.T) {
			agentImage := os.Getenv(provider.imageEnv)
			rt := NewCLIRuntime(bin)
			root := t.TempDir()
			checkout := initLiveSeedCheckout(t, root)
			if err := os.WriteFile(filepath.Join(checkout, "README.md"), []byte("fixture\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			base := commitLiveSeedCheckout(t, checkout)
			cfg := testConfig()
			cfg.ExporterImage = liveExporterImage(t)
			requireExporterGit(t, bin, cfg.ExporterImage)
			cfg.SeedRoot = root
			cfg.PollInterval = 500 * time.Millisecond
			cfg.WriterStopTimeout = 2 * time.Minute
			cfg.ExporterTimeout = 2 * time.Minute
			b, err := New(rt, cfg)
			if err != nil {
				t.Fatal(err)
			}
			workspace := shellQuote(cfg.WorkspaceTarget)
			otherRepo := shellQuote("/other-repo")
			otherProof := shellQuote("/tmp/freeside-other-repo-proof.txt")
			workerCommand := "set -eu; " +
				"if git -C " + otherRepo + " status > " + otherProof + " 2>&1; then exit 91; fi; " +
				"grep -F 'detected dubious ownership' " + otherProof + " > /dev/null; " +
				"printf '%s\\n' checkpoint > " + workspace + "/checkpoint.txt; " +
				"git -C " + workspace + " add checkpoint.txt; " +
				"git -C " + workspace + " commit -m 'worker checkpoint'; " +
				"test \"$(git -C " + workspace + " log -1 --format=%an)\" = " + shellQuote(seedWorkerGitName) + "; " +
				"test \"$(git -C " + workspace + " log -1 --format=%ae)\" = " + shellQuote(seedWorkerGitEmail)

			runID := fmt.Sprintf(
				"git-id-%s-%s",
				provider.name,
				strconv.FormatInt(time.Now().UnixNano(), 36),
			)
			result, err := b.Handoff(context.Background(), HandoffSpec{
				RunID:           runID,
				Class:           LaunchWriter,
				Size:            DefaultLaunchSize(LaunchWriter),
				WorkspaceSizeMB: 64,
				Seed: WorkspaceSeed{
					Mode: SeedBaseCheckout, SourceDir: checkout, Base: base,
				},
				Agent: AgentSpec{
					Image: agentImage,
					Env: []string{
						"GIT_CONFIG_COUNT=1",
						"GIT_CONFIG_KEY_0=safe.directory",
						"GIT_CONFIG_VALUE_0=" + cfg.WorkspaceTarget,
					},
					EgressProfile: domain.EgressProviderOnly,
					LaunchState:   LaunchStateNone,
					VendorInstructions: VendorInstructions{
						Vendor: domain.AgentVendorClaude,
					},
					InstructionPolicy: ClaudeInvocationInstructionPolicy(),
					Command: []string{
						"sh", "-c",
						"set -eu; mkdir " + otherRepo + "; git -C " + otherRepo + " init -q; touch " + otherRepo + "/foreign.txt; " +
							"find " + otherRepo + " -mindepth 1 -maxdepth 1 -exec chown -hR 1001:1001 {} +; " +
							"chown 0:0 " + otherRepo + "; chmod 1777 " + otherRepo + "; " +
							"find " + workspace + " -mindepth 1 -maxdepth 1 -exec chown -hR 1001:1001 {} +; " +
							"chown 0:0 " + workspace + "; chmod 1777 " + workspace + "; " +
							"setpriv --reuid=1001 --regid=1001 --clear-groups --inh-caps=-all --ambient-caps=-all " +
							"--bounding-set=-all --no-new-privs sh -c " + shellQuote(workerCommand),
					},
				},
			})
			if err != nil {
				t.Fatalf("gate-mediated commit in %s image: %v", provider.name, err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(result.ExportDir) })
			checkpointExported := false
			for _, entry := range result.Manifest.Entries {
				if entry.Path == "checkpoint.txt" && entry.Kind == export.EntryRegular {
					checkpointExported = true
				}
			}
			if !checkpointExported {
				t.Errorf("exported entries = %#v, want regular checkpoint.txt", result.Manifest.Entries)
			}
		})
	}
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveSeedRefusesWorktreelessCheckout(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("live workspace-seeding test skipped: set FREESIDE_WARD_LIVE_TEST=1")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "checkout")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte(testBaseSHA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.SeedRoot = root
	_, err := stageSeedSource(
		cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir(),
	)
	wantCheckFailure(t, err, CheckWorkspaceSeeding)
}

func plantSymlinkOnWorkspace(t *testing.T, rt Runtime, names handoffNames, runID string) {
	t.Helper()
	ctx := context.Background()
	id := "freeside-ward-live-plant-" + runID
	t.Cleanup(func() { _ = rt.DeleteContainer(ctx, id) })
	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size:            testContainerSize,
		Name:            id,
		Image:           liveImage,
		Command:         []string{"sh", "-c", "ln -s /etc/hostname /workspace/planted.link"},
		NetworkDisabled: true,
		Mounts:          []Mount{{Type: MountVolume, Source: names.Workspace, Target: "/workspace"}},
	}); err != nil {
		t.Fatalf("create plant container: %v", err)
	}
	if err := rt.StartContainer(ctx, id); err != nil {
		t.Fatalf("start plant container: %v", err)
	}
	waitLiveStopped(t, rt, id)
	if err := rt.DeleteContainer(ctx, id); err != nil {
		t.Fatalf("delete plant container: %v", err)
	}
}

func waitLiveStopped(t *testing.T, rt Runtime, id string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		rep, err := rt.Inspect(context.Background(), id)
		if err != nil {
			t.Fatalf("inspect %s: %v", id, err)
		}
		if rep.State == StateStopped {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s still %q after 2m", id, rep.State)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveLeasedMutationAndReadOnlyProbe(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("live leased-mutation test skipped: set FREESIDE_WARD_LIVE_TEST=1 (requires macOS, Apple container 1.1.0, `container system start`, and the pinned alpine:3.22 image)")
	}
	bin, err := osexec.LookPath("container")
	if err != nil {
		t.Fatalf("container CLI not on PATH: %v", err)
	}
	if out, err := osexec.Command(bin, "image", "pull", liveImage).CombinedOutput(); err != nil { //nolint:gosec // fixed args, resolved CLI path
		t.Logf("image pull (continuing; may be cached): %v: %s", err, out)
	}

	ctx := context.Background()
	rt := NewCLIRuntime(bin)
	runID := fmt.Sprintf("live-lease-%d", time.Now().Unix())
	names := namesFor(runID)
	leasedVolume := "freeside-ward-live-lease-" + runID
	roVolume := "freeside-ward-live-ro-" + runID
	seedName := "freeside-ward-live-seed-" + runID
	const rewrittenMarker = "FREESIDE_FAKE_REFRESHED_CREDENTIAL_DO_NOT_EXPORT"
	t.Cleanup(func() {
		for _, c := range []string{names.Agent, names.Exporter, names.CredObsPre, names.CredObsPost, seedName} {
			_ = rt.StopContainer(ctx, c)
			_ = rt.DeleteContainer(ctx, c)
		}
		_ = rt.DeleteNetwork(ctx, names.Network)
		_ = rt.DeleteVolume(ctx, names.Workspace)
		_ = rt.DeleteVolume(ctx, leasedVolume)
		_ = rt.DeleteVolume(ctx, roVolume)
	})

	for _, vol := range []string{leasedVolume, roVolume} {
		if err := rt.CreateVolume(ctx, vol, 8, []Label{{Key: "freeside.ward-live", Value: runID}}); err != nil {
			t.Fatalf("create credential volume %s: %v", vol, err)
		}
	}
	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size:  testContainerSize,
		Name:  seedName,
		Image: liveImage,
		Command: []string{
			"sh", "-c",
			"printf " + liveMarker + " > /lease/token && printf " + liveMarker + " > /ro/token",
		},
		Mounts: []Mount{
			{Type: MountVolume, Source: leasedVolume, Target: "/lease"},
			{Type: MountVolume, Source: roVolume, Target: "/ro"},
		},
		NetworkDisabled: true,
	}); err != nil {
		t.Fatalf("create seed container: %v", err)
	}
	if err := rt.StartContainer(ctx, seedName); err != nil {
		t.Fatalf("start seed container: %v", err)
	}
	waitLiveStopped(t, rt, seedName)
	if err := rt.DeleteContainer(ctx, seedName); err != nil {
		t.Fatalf("delete seed container: %v", err)
	}

	scanner := scannerFunc(func(_ context.Context, dir string) error {
		return filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p) //nolint:gosec // walking the gate-owned verified output
			if err != nil {
				return err
			}
			if bytes.Contains(data, []byte(liveMarker)) || bytes.Contains(data, []byte(rewrittenMarker)) {
				return fmt.Errorf("credential marker found in %s", p)
			}
			return nil
		})
	})

	leaser := &fakeLeaser{volume: leasedVolume}
	cfg := Config{
		ProviderEndpoints: []string{"api.anthropic.com:443"},
		ExporterImage:     liveExporterImage(t),
		ExporterCommand:   export.HelperCommand(),
		WriterStopTimeout: 3 * time.Minute,
		ExporterTimeout:   3 * time.Minute,
		Scanner:           scanner,
		AuthStoreLeaser:   leaser,
	}
	b, err := New(rt, cfg)
	if err != nil {
		t.Fatal(err)
	}

	res, err := b.Handoff(ctx, HandoffSpec{
		RunID:           runID,
		Class:           LaunchWriter,
		Size:            DefaultLaunchSize(LaunchWriter),
		WorkspaceSizeMB: 64,
		Seed:            WorkspaceSeed{Mode: SeedBlank},
		AuthStoreLease:  &AuthStoreLeaseClaim{AuthIdentityID: "live-identity", Holder: "live-holder"},
		Agent: AgentSpec{
			Image:         liveImage,
			EgressProfile: domain.EgressProviderOnly,
			LaunchState:   LaunchStateNone,
			VendorInstructions: VendorInstructions{
				Vendor: domain.AgentVendorClaude,
			},
			InstructionPolicy: ClaudeInvocationInstructionPolicy(),
			Command: []string{
				"sh", "-c",
				"set -eu; " +
					"cat /lease/token > /dev/null && " +
					"printf " + rewrittenMarker + " > /lease/token && sync && " +
					"if printf probe > /ro/probe 2>/dev/null; then echo writable > /workspace/ro-probe.txt; " +
					"else echo read-only > /workspace/ro-probe.txt; fi && " +
					"echo agent-output > /workspace/result.txt",
			},
			CredentialMounts: []CredentialMount{
				{
					Volume: leasedVolume, Target: "/lease",
					Manifest: CredentialManifestOpaque, Writable: true,
				},
				{
					Volume: roVolume, Target: "/ro",
					Manifest: CredentialManifestOpaque,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })

	obs := res.AuthStore
	if !obs.Leased || !obs.Mutated || obs.PreDigest == obs.PostDigest {
		t.Errorf("AuthStore = %+v, want an attested mutation", obs)
	}
	if !leaser.released {
		t.Error("lease was not released after the writer was proven absent")
	}
	probe := readManifestBlob(t, res, "ro-probe.txt")
	if string(probe) != "read-only\n" {
		t.Errorf("ro-probe.txt = %q, want the refused write recorded as read-only", probe)
	}
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveConcurrentReadHeldWriters(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("live concurrent read-hold test skipped: set FREESIDE_WARD_LIVE_TEST=1 (requires macOS, Apple container 1.1.0, `container system start`, and the pinned alpine:3.22 image)")
	}
	bin, err := osexec.LookPath("container")
	if err != nil {
		t.Fatalf("container CLI not on PATH: %v", err)
	}
	if out, err := osexec.Command(bin, "image", "pull", liveImage).CombinedOutput(); err != nil { //nolint:gosec // fixed args, resolved CLI path
		t.Logf("image pull (continuing; may be cached): %v: %s", err, out)
	}

	ctx := context.Background()
	rt := NewCLIRuntime(bin)
	stamp := time.Now().Unix()
	runIDs := []string{fmt.Sprintf("live-read-a-%d", stamp), fmt.Sprintf("live-read-b-%d", stamp)}
	credVolume := fmt.Sprintf("freeside-ward-live-token-%d", stamp)
	seedName := fmt.Sprintf("freeside-ward-live-token-seed-%d", stamp)
	t.Cleanup(func() {
		for _, runID := range runIDs {
			names := namesFor(runID)
			for _, c := range []string{names.Agent, names.Exporter, names.CredObsPre, names.CredObsPost} {
				_ = rt.StopContainer(ctx, c)
				_ = rt.DeleteContainer(ctx, c)
			}
			_ = rt.DeleteNetwork(ctx, names.Network)
			_ = rt.DeleteVolume(ctx, names.Workspace)
		}
		_ = rt.StopContainer(ctx, seedName)
		_ = rt.DeleteContainer(ctx, seedName)
		_ = rt.DeleteVolume(ctx, credVolume)
	})

	if err := rt.CreateVolume(ctx, credVolume, 8, []Label{{Key: "freeside.ward-live", Value: credVolume}}); err != nil {
		t.Fatalf("create credential volume: %v", err)
	}
	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size:  testContainerSize,
		Name:  seedName,
		Image: liveImage,
		Command: []string{
			"sh", "-c",
			"rm -rf /cred/lost+found && printf " + liveMarker + " > /cred/token && chmod 0400 /cred/token",
		},
		Mounts:          []Mount{{Type: MountVolume, Source: credVolume, Target: "/cred"}},
		NetworkDisabled: true,
	}); err != nil {
		t.Fatalf("create seed container: %v", err)
	}
	if err := rt.StartContainer(ctx, seedName); err != nil {
		t.Fatalf("start seed container: %v", err)
	}
	waitLiveStopped(t, rt, seedName)
	if err := rt.DeleteContainer(ctx, seedName); err != nil {
		t.Fatalf("delete seed container: %v", err)
	}

	leaser := &fakeLeaser{volume: credVolume}
	b, err := New(rt, Config{
		ProviderEndpoints: []string{"api.anthropic.com:443"},
		ExporterImage:     liveExporterImage(t),
		ExporterCommand:   export.HelperCommand(),
		WriterStopTimeout: 3 * time.Minute,
		ExporterTimeout:   3 * time.Minute,
		Scanner:           markerScanner{},
		AuthStoreLeaser:   leaser,
	})
	if err != nil {
		t.Fatal(err)
	}

	type outcome struct {
		res *HandoffResult
		err error
	}
	outcomes := make([]outcome, len(runIDs))
	done := make(chan int, len(runIDs))
	for i, runID := range runIDs {
		go func() {
			res, err := b.Handoff(ctx, HandoffSpec{
				RunID:           runID,
				Class:           LaunchWriter,
				Size:            DefaultLaunchSize(LaunchWriter),
				WorkspaceSizeMB: 64,
				Seed:            WorkspaceSeed{Mode: SeedBlank},
				AuthStoreLease: &AuthStoreLeaseClaim{
					AuthIdentityID: "live-identity", Holder: domain.InvocationID("holder-" + runID),
				},
				Agent: AgentSpec{
					Image:              liveImage,
					EgressProfile:      domain.EgressProviderOnly,
					LaunchState:        LaunchStateNone,
					VendorInstructions: VendorInstructions{Vendor: domain.AgentVendorClaude},
					InstructionPolicy:  ClaudeInvocationInstructionPolicy(),
					Command: []string{
						"sh", "-c",
						"set -eu; date +%s > /workspace/start.txt; " +
							"test -s /cred/token; " +
							"if printf probe > /cred/probe 2>/dev/null; then echo writable; else echo read-only; fi > /workspace/probe.txt; " +
							"sleep 45; date +%s > /workspace/end.txt",
					},
					CredentialMounts: []CredentialMount{{
						Volume: credVolume, Target: "/cred", Manifest: CredentialManifestSetupToken,
					}},
				},
			})
			outcomes[i] = outcome{res, err}
			done <- i
		}()
	}
	for range runIDs {
		<-done
	}

	var starts, ends [2]int64
	for i, o := range outcomes {
		if o.err != nil {
			t.Fatalf("Handoff %s = %v, want success beside the other read hold", runIDs[i], o.err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(o.res.ExportDir) })
		if obs := o.res.AuthStore; !obs.Leased || !obs.Shared || obs.Mutated {
			t.Errorf("%s AuthStore = %+v, want an unmutated shared read window", runIDs[i], obs)
		}
		if probe := readManifestBlob(t, o.res, "probe.txt"); string(probe) != "read-only\n" {
			t.Errorf("%s probe.txt = %q, want the mount read-only", runIDs[i], probe)
		}
		starts[i] = liveEpoch(t, readManifestBlob(t, o.res, "start.txt"))
		ends[i] = liveEpoch(t, readManifestBlob(t, o.res, "end.txt"))
	}
	if starts[0] >= ends[1] || starts[1] >= ends[0] {
		t.Fatalf("writer intervals [%d,%d] and [%d,%d] do not overlap; the runtime did not run both read-only attaches at once",
			starts[0], ends[0], starts[1], ends[1])
	}
	if n := leaser.liveReadHolds(); n != 0 {
		t.Errorf("live read holds after both handoffs = %d, want 0", n)
	}
}

type markerScanner struct{}

func (markerScanner) Scan(_ context.Context, dir string) error {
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
}

func liveEpoch(t *testing.T, b []byte) int64 {
	t.Helper()
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		t.Fatalf("parse writer timestamp %q: %v", b, err)
	}
	return n
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveWriterBuildCacheIsolation(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("live writer build-cache test skipped: set FREESIDE_WARD_LIVE_TEST=1")
	}
	bin, err := osexec.LookPath("container")
	if err != nil {
		t.Fatalf("container CLI not on PATH: %v", err)
	}
	if out, err := osexec.Command(bin, "image", "pull", liveImage).CombinedOutput(); err != nil { //nolint:gosec // fixed args, resolved CLI path
		t.Logf("image pull (continuing; may be cached): %v: %s", err, out)
	}

	ctx := context.Background()
	rt := NewCLIRuntime(bin)
	runID := fmt.Sprintf("live-cache-%d", time.Now().Unix())
	names := namesFor(runID)
	t.Cleanup(func() {
		for _, c := range []string{names.Seeder, names.Observer, names.BuildCacheSeeder, names.LiveReadSeeder, names.Agent, names.Exporter} {
			_ = rt.StopContainer(ctx, c)
			_ = rt.DeleteContainer(ctx, c)
		}
		_ = rt.DeleteNetwork(ctx, names.Network)
		_ = rt.DeleteVolume(ctx, names.Workspace)
		_ = rt.DeleteVolume(ctx, names.BuildCache)
		_ = rt.DeleteVolume(ctx, names.LiveRead)
		_ = rt.DeleteVolume(ctx, names.Instructions)
	})

	storeDir := filepath.Join(t.TempDir(), "build-caches")
	caches, err := buildcache.Open(storeDir, nil)
	if err != nil {
		t.Fatalf("open build cache store: %v", err)
	}
	seedCacheWork := t.TempDir()
	if err := os.MkdirAll(filepath.Join(seedCacheWork, buildcache.GoBuildDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(seedCacheWork, buildcache.LintDir), 0o700); err != nil {
		t.Fatal(err)
	}
	const seededContent = "trusted-cache-entry\n"
	if err := os.WriteFile(filepath.Join(seedCacheWork, buildcache.GoBuildDir, "seeded.txt"), []byte(seededContent), 0o600); err != nil {
		t.Fatal(err)
	}
	record, err := caches.Put(ctx, seedCacheWork, buildcache.Binding{
		RepositoryID:    42,
		CommitSHA:       strings.Repeat("a", 40),
		ImageID:         domain.Digest("sha256:" + strings.Repeat("1", 64)),
		ToolchainDigest: domain.Digest("sha256:" + strings.Repeat("2", 64)),
	}, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("put build cache: %v", err)
	}

	root := t.TempDir()
	checkout := initLiveSeedCheckout(t, root)
	if err := os.WriteFile(filepath.Join(checkout, "README.md"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := commitLiveSeedCheckout(t, checkout)

	cfg := testConfig()
	cfg.ExporterImage = liveExporterImage(t)
	requireExporterGit(t, bin, cfg.ExporterImage)
	cfg.SeedRoot = root
	cfg.ExportRoot = t.TempDir()
	cfg.PollInterval = 500 * time.Millisecond
	cfg.SeedTimeout = 2 * time.Minute
	cfg.WriterStopTimeout = 3 * time.Minute
	cfg.ExporterTimeout = 3 * time.Minute
	b, err := New(rt, cfg)
	if err != nil {
		t.Fatal(err)
	}

	var unpackedDir string
	source := buildCacheSourceFunc(func(ctx context.Context, dir string) (domain.Digest, error) {
		unpackedDir = dir
		if err := caches.Unpack(ctx, record, dir); err != nil {
			return "", err
		}
		return record.Digest, nil
	})
	res, err := b.Handoff(ctx, HandoffSpec{
		RunID:           runID,
		Class:           LaunchWriter,
		Size:            DefaultLaunchSize(LaunchWriter),
		WorkspaceSizeMB: 64,
		Seed:            WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: checkout, Base: base},
		BuildCache:      source,
		Agent: AgentSpec{
			Image:              liveImage,
			EgressProfile:      domain.EgressProviderOnly,
			LaunchState:        LaunchStateNone,
			VendorInstructions: VendorInstructions{Vendor: domain.AgentVendorClaude},
			InstructionPolicy:  ClaudeInvocationInstructionPolicy(),
			Command: []string{
				"sh", "-c",
				"set -eu; " +
					"test \"$GOCACHE\" = " + shellQuote(WriterBuildCacheTarget+"/"+buildcache.GoBuildDir) + "; " +
					"test \"$GOLANGCI_LINT_CACHE\" = " + shellQuote(WriterBuildCacheTarget+"/"+buildcache.LintDir) + "; " +
					"cat \"$GOCACHE/seeded.txt\" > /workspace/cache-seen.txt; " +
					"printf 'mutated-by-writer\\n' > \"$GOCACHE/seeded.txt\"; " +
					"printf 'writer-only\\n' > \"$GOCACHE/writer-new.txt\"; " +
					"sync",
			},
		},
	})
	if err != nil {
		t.Fatalf("Handoff = %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })

	if got := string(readManifestBlob(t, res, "cache-seen.txt")); got != seededContent {
		t.Errorf("writer saw %q in seeded cache, want %q", got, seededContent)
	}
	if unpackedDir == "" {
		t.Fatal("build cache unpack was not invoked")
	}
	if _, err := os.Stat(unpackedDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("host copy %q still exists after handoff: %v", unpackedDir, err)
	}
	if _, err := os.Stat(filepath.Dir(unpackedDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("host copy parent %q still exists after handoff: %v", filepath.Dir(unpackedDir), err)
	}

	verifyDir := filepath.Join(t.TempDir(), "verify")
	if err := caches.Unpack(ctx, record, verifyDir); err != nil {
		t.Fatalf("stored cache unpack failed after writer wrote to its copy: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(verifyDir, buildcache.GoBuildDir, "seeded.txt")) //nolint:gosec // test-owned unpacked cache path
	if err != nil {
		t.Fatalf("read verified cache entry: %v", err)
	}
	if string(got) != seededContent {
		t.Errorf("stored cache entry changed to %q, want %q", got, seededContent)
	}
	if _, err := os.Stat(filepath.Join(verifyDir, buildcache.GoBuildDir, "writer-new.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("writer file reached the stored cache: %v", err)
	}
}
