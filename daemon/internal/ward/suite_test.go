package ward

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

// suiteMarker is the inert fake credential the conformance suite tests seed
// and prove contained; it matches the spike's marker.
const suiteMarker = "FREESIDE_FAKE_PROVIDER_CREDENTIAL_DO_NOT_EXPORT"

// newSuiteTest builds a Suite over the deterministic handoff fixture (fake
// runtime, no-op sleep). The fake cannot model volume-attachment exclusion or
// carry the seeded marker through an export, so the negative-probe outcomes
// are scripted via its hooks for orchestration coverage; the real proof is
// the host-gated reference-runtime test.
func newSuiteTest(t *testing.T) (*Suite, *fakeRuntime) {
	t.Helper()
	fx := newHandoffFixture(t)
	seed := suiteSeed(t, fx)
	b := fx.backend(t)
	s, err := NewSuite(b, SuiteFixture{
		AgentImage:       "example.test/agent@sha256:" + strings.Repeat("1", 64),
		CredentialMarker: suiteMarker,
		RunID:            "conf-run",
		RegistryRunID:    "conf-run-registry",
		Seed:             seed,
	})
	if err != nil {
		t.Fatalf("NewSuite = %v", err)
	}
	// PreJob cases model a backend whose startup Full already passed on the
	// fixture's image. Full itself clears this state on entry and earns it
	// again only on success.
	generation, _ := b.beginConformanceProof(s.fx.AgentImage, nil)
	b.finishConformanceProof(s.fx.AgentImage, generation, true)
	// The default writer emits this run's sentinel; a passing-path export must
	// carry it (and not the credential marker) for Full's non-vacuousness check.
	// Tests that assert a containment failure override this.
	fx.rt.exportTarPath = buildTar(t, writerArchive(t, s.fx.RunID))
	scriptRegistryExport(t, s, fx.rt)
	return s, fx.rt
}

// scriptRegistryExport makes the fake's exporter for Full's provider_registry
// handoff carry that run's own writer output, as the first handoff's does.
func scriptRegistryExport(t *testing.T, s *Suite, rt *fakeRuntime) {
	t.Helper()
	runID := s.fx.RegistryRunID
	rt.exportTarPathFor = map[string]string{
		namesFor(runID).Exporter: buildTar(t, writerArchive(t, runID)),
	}
}

func suiteSeed(t *testing.T, fx *handoffFixture) WorkspaceSeed {
	t.Helper()
	root := t.TempDir()
	dir := writeSeedCheckout(t, root, testBaseSHA)
	fx.cfg.SeedRoot = root
	return WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: dir, Base: testBaseRevision()}
}

// writerArchive is the workspace export a passing default writer produces: the
// run's writer sentinel in result.txt and the fixed payload in the nested state
// file (the deterministic directory tree Full requires survive), neither
// carrying the credential marker. Bytewise order: "nested/state.txt" precedes
// "result.txt".
func writerArchive(t *testing.T, runID string) []tarEntry {
	t.Helper()
	return manifestArchive(t, []manifestFile{
		{path: workspaceStateFile, body: workspaceStatePayload + "\n"},
		{path: writerResultPath, body: writerSentinel(runID) + "\n"},
	})
}

// leakArchive is a passing-shape export whose result.txt is exactly this run's
// writer sentinel (so the digest-matched sentinel check passes) and which leaks
// the credential marker in the *content* of the expected nested state file (an
// allowed path whose content is not digest-pinned), so the export-half marker
// scan fails. Entries are bytewise-sorted ("nested/state.txt" precedes
// "result.txt"), the manifest invariant.
func leakArchive(t *testing.T, runID, marker string) []tarEntry {
	t.Helper()
	return manifestArchive(t, []manifestFile{
		{path: "nested/state.txt", body: marker + "\n"},
		{path: "result.txt", body: writerSentinel(runID) + "\n"},
	})
}

type manifestFile struct{ path, body string }

// manifestArchive builds a valid export archive: a proof, a manifest listing
// each file as a regular entry (bytewise-sorted by path, the caller's
// responsibility), and the matching blobs.
func manifestArchive(t *testing.T, files []manifestFile) []tarEntry {
	t.Helper()
	entries := make([]export.Entry, 0, len(files))
	blobs := make([]tarEntry, 0, len(files))
	for _, f := range files {
		blob := []byte(f.body)
		sum := sha256.Sum256(blob)
		hexDigest := hex.EncodeToString(sum[:])
		mode := "0644"
		size := int64(len(blob))
		digest := export.Digest("sha256:" + hexDigest)
		entries = append(entries, export.Entry{Path: f.path, Kind: export.EntryRegular, Mode: &mode, Size: &size, Digest: &digest})
		blobs = append(blobs, tarEntry{name: "handoff/blobs/sha256/" + hexDigest, body: blob})
	}
	raw, err := json.Marshal(export.Manifest{Version: export.ManifestVersion, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	out := []tarEntry{
		{name: "handoff-proof.txt", body: validProof()},
		{name: "handoff/", typeflag: tar.TypeDir},
		{name: "handoff/manifest.json", body: raw},
		{name: "handoff/blobs/", typeflag: tar.TypeDir},
		{name: "handoff/blobs/sha256/", typeflag: tar.TypeDir},
	}
	return append(out, blobs...)
}

// passAudit scripts the fake's audit rootfs export to carry this run's audit
// sentinel, the token probeCredentialContainment scans for (proving the
// detached credential was readable). Used by tests that need the containment
// audit to pass so a later probe or cleanup path is exercised.
func passAudit(s *Suite, rt *fakeRuntime) func(string, io.Writer) error {
	return func(id string, dest io.Writer) error {
		var name, content string
		switch id {
		case s.conformanceName("audit"):
			name = strings.TrimPrefix(auditMarkerPath(s.fx.RunID), "/")
			content = auditSentinel(s.fx.RunID) + "\n"
		case s.conformanceName(networklessProbeSuffix):
			var owner string
			for _, label := range rt.ctrs[id].spec.Labels {
				if label.Key == ownershipLabelKey {
					owner = label.Value
				}
			}
			if owner == "" {
				return errors.New("networkless probe has no ownership label")
			}
			name = strings.TrimPrefix(networklessProofPath(owner), "/")
			content = networklessProofContent(owner)
		}
		if name != "" {
			return writeProofArchive(dest, name, content)
		}
		return nil
	}
}

func writeProofArchive(dest io.Writer, name, content string) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte(content)
	if err := tw.WriteHeader(&tar.Header{
		Name: name,
		Mode: 0o644,
		Size: int64(len(body)),
	}); err != nil {
		return err
	}
	if _, err := tw.Write(body); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	_, err := dest.Write(buf.Bytes())
	return err
}

func TestProbeSpecMatchesEnvironmentExactlyByKey(t *testing.T) {
	t.Parallel()
	spec := ContainerSpec{
		Name:            "probe",
		Image:           testConfig().ExporterImage,
		Command:         []string{"true"},
		Env:             []string{"A=1", "B=two=parts"},
		NetworkDisabled: true,
	}
	report := InspectReport{
		ID:                      spec.Name,
		ImageReference:          spec.Image,
		Command:                 slices.Clone(spec.Command),
		WorkingDirectory:        "/",
		State:                   StateStopped,
		AllowlistFieldsObserved: true,
		NetworksObserved:        true,
		Env:                     []string{"B=two=parts", fixedContainerPathEnv, "A=1"},
	}
	if !probeSpecMatches(report, spec) {
		t.Fatal("permuted exact probe environment did not match")
	}
	report.Env = append(report.Env, "C=3")
	if probeSpecMatches(report, spec) {
		t.Fatal("probe environment with an extra key matched")
	}
}

func TestProviderEgressProbeCoversEveryAllowedEndpoint(t *testing.T) {
	t.Parallel()
	script := providerEgressProbeScript([]string{
		"api.provider-one.example:443",
		"api.provider-two.example:8443",
	})
	for _, endpoint := range []string{
		"api.provider-one.example:443",
		"api.provider-two.example:8443",
	} {
		if got := strings.Count(script, endpoint); got != 4 {
			t.Errorf("probe references %q %d times, want CONNECT pair plus two HTTPS URLs", endpoint, got)
		}
	}
	if !strings.Contains(script, "undeclared.invalid:443") ||
		!strings.Contains(script, "nslookup example.com") ||
		!strings.Contains(script, "1.1.1.1 443") {
		t.Fatal("probe omitted an undeclared CONNECT, DNS, or direct-IP witness")
	}
}

func TestHostServiceIsolationProbeUsesWardGateway(t *testing.T) {
	t.Parallel()
	script := hostServiceIsolationProbeScript(43123)
	if !strings.Contains(script, `proxy_host=${proxy%:*}`) ||
		!strings.Contains(script, `nc -w 3 "$proxy_host" 43123`) ||
		!strings.Contains(script, "then exit 85") {
		t.Fatalf("host-service isolation probe does not fail on a gateway connection: %q", script)
	}
}

// scriptHappyProbes makes the fake report the two Full negative probes as
// passing: the audit container's rootfs export carries the marker, and the
// second attach in the exclusion probe is refused (as the reference runtime's
// Virtualization.framework does at bootstrap).
func scriptHappyProbes(s *Suite, rt *fakeRuntime) {
	rt.onExport = passAudit(s, rt)
	rt.onStart = func(id string) error {
		if id == s.conformanceName("excl-second") {
			return errors.New("VZErrorDomain Code=2: the storage device attachment is invalid")
		}
		return nil
	}
	// The exclusion probe inspects the writer three times (stopped before start,
	// running before the second attach, and running after the refusal);
	// the fake reports a started container running for only its first inspect by
	// default, so keep the live writer running across both post-start inspects.
	rt.runningInspects[s.conformanceName("excl-writer")] = 2
}

func (s *Suite) assertReaped(t *testing.T, rt *fakeRuntime) {
	t.Helper()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for name := range rt.ctrs {
		t.Errorf("container %q survived the suite", name)
	}
	for name := range rt.vols {
		t.Errorf("volume %q survived the suite", name)
	}
}

// The provider_registry proof is the writer's own probe: the second handoff
// must run the command that reaches the registry witness through the proxy
// and still probes every refusal, and the provider_only writer must not reach
// for the witness at all.
func TestSuiteFullRegistryWriterProbesTheWitness(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	commands := map[string]string{}
	rt.onCreateContainer = func(spec ContainerSpec) error {
		commands[spec.Name] = strings.Join(spec.Command, " ")
		return nil
	}
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	witness := registryWitnessHost + ":443"
	registry := commands[namesFor(s.fx.RegistryRunID).Agent]
	if got := strings.Count(registry, witness); got != 4 {
		t.Errorf("provider_registry writer references %q %d times, want CONNECT pair plus two HTTPS URLs", witness, got)
	}
	for _, probe := range append(slices.Clone(s.b.cfg.ProviderEndpoints),
		"undeclared.invalid:443", "nslookup example.com", "1.1.1.1 443",
		writerSentinel(s.fx.RegistryRunID),
	) {
		if !strings.Contains(registry, probe) {
			t.Errorf("provider_registry writer omits %q", probe)
		}
	}
	if providerOnly := commands[namesFor(s.fx.RunID).Agent]; providerOnly == "" ||
		strings.Contains(providerOnly, registryWitnessHost) {
		t.Errorf("provider_only writer command = %q, want one that never names the registry witness", providerOnly)
	}
}

func TestSuiteFullSuccess(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	created := RuntimeResourceNames{}
	for _, call := range rt.calls {
		switch {
		case strings.HasPrefix(call, "create-container "):
			created.Containers = append(created.Containers, strings.TrimPrefix(call, "create-container "))
		case strings.HasPrefix(call, "create-volume "):
			created.Volumes = append(created.Volumes, strings.TrimPrefix(call, "create-volume "))
		case strings.HasPrefix(call, "create-network "):
			created.Networks = append(created.Networks, strings.TrimPrefix(call, "create-network "))
		}
	}
	authorized := FullConformanceRuntimeResourceNamesFor(s.fx.RunID, s.fx.RegistryRunID)
	for _, names := range []struct {
		kind       string
		created    []string
		authorized []string
	}{
		{kind: "containers", created: created.Containers, authorized: authorized.Containers},
		{kind: "volumes", created: created.Volumes, authorized: authorized.Volumes},
		{kind: "networks", created: created.Networks, authorized: authorized.Networks},
	} {
		slices.Sort(names.created)
		slices.Sort(names.authorized)
		created := slices.Compact(names.created)
		authorized := slices.Compact(names.authorized)
		if !slices.Equal(created, authorized) {
			t.Errorf("Full created %s = %v, authorized %v", names.kind, created, authorized)
		}
	}
	seeder := namesFor(s.fx.RunID).Seeder
	var seedCopies int
	for _, copy := range rt.copies {
		if copy.id == seeder {
			seedCopies++
		}
	}
	if seedCopies != 2 {
		t.Errorf("Full made %d workspace-seed copies, want staged tree and sentinel", seedCopies)
	}
	// A recorderless pass proves but never declares: without its own durable
	// record, fresh flags could enable admission against a stale row an
	// earlier recorded pass left behind. Declaration-with-recorder is pinned
	// in TestSuiteFullRecordsPassedConformance.
	for _, c := range conformancePendingCapabilities {
		if capabilitiesFor(s.b, s.fx.AgentImage).Has(c) {
			t.Errorf("recorderless Full declared %q", c)
		}
	}
	s.assertReaped(t, rt)
}

func TestSuiteFullFailsWhenWorkspaceSeedingFails(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onCopyIntoContainer = func(id, _, _ string) error {
		if id == namesFor(s.fx.RunID).Seeder {
			return errors.New("workspace seeding unavailable")
		}
		return nil
	}
	wantCheckFailure(t, s.Full(context.Background()), CheckWorkspaceSeeding)
	s.assertReaped(t, rt)
}

func TestConformanceObjectNamesFitReferenceRuntime(t *testing.T) {
	t.Parallel()
	runID := strings.Repeat("a", 32) // longest valid SuiteFixture.RunID
	roles := []string{
		"cred", "liveness", "liveness-ws", "seed", "audit", "prejob",
		"excl-ws", "excl-writer", "excl-second", networklessProbeSuffix,
		networklessLivenessProbeSuffix, networklessLivenessVolumeProbeSuffix,
		inExporterProbeSuffix, inExporterLivenessSuffix, inExporterVolumeProbeSuffix,
	}
	for _, role := range roles {
		if name := conformanceObjectName(runID, role); len(name) > appleContainerIDLimit {
			t.Errorf("conformance role %q produces %d-byte container ID %q, want <= %d",
				role, len(name), name, appleContainerIDLimit)
		}
	}
}

// TestSuiteFullPropagatesCheckFailure proves Full surfaces the synthetic
// handoff's typed conformance failure unchanged (naming the failed contract
// check). The per-check induced-failure coverage for checks 1-5 and 7 lives
// in the gate's own tests; here Full is the pass-through.
func TestSuiteFullPropagatesCheckFailure(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	exporter := namesFor("conf-run").Exporter
	// A runtime that realizes an extra bind on the exporter defeats check 4
	// (exactly one persistent mount), inspected before the exporter executes.
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == exporter {
			rep.Mounts = append(rep.Mounts, Mount{Type: MountBind, Source: "/etc", Target: "/etc", ReadOnly: true})
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckExporterAllowlist)
	if capabilitiesFor(s.b, s.fx.AgentImage).Has(exec.CapNetworklessExport) {
		t.Error("failed Full retained supports_networkless_export")
	}
	s.assertReaped(t, rt)
}

func TestSuiteFullNetworklessProbeFailure(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	baseExport := rt.onExport
	rt.onExport = func(id string, dest io.Writer) error {
		if id == s.conformanceName(networklessProbeSuffix) {
			return nil // the default handoff archive carries no network proof
		}
		return baseExport(id, dest)
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckNetworklessExport)
	if capabilitiesFor(s.b, s.fx.AgentImage).Has(exec.CapNetworklessExport) {
		t.Error("failed networkless probe declared supports_networkless_export")
	}
	s.assertReaped(t, rt)
}

func TestNetworklessProbeRejectsToolUsageFailure(t *testing.T) {
	t.Parallel()
	validNSLookup := `#!/bin/sh
if [ "$1" = "--help" ]; then
	printf '%s\n' 'Usage: nslookup [-type=QUERY_TYPE] [-debug] HOST [DNS_SERVER]'
	exit 0
fi
printf '%s\n' ';; connection timed out; no servers could be reached'
exit 1
`
	validNC := `#!/bin/sh
if [ "$1" = "-h" ]; then
	printf '%s\n' 'Usage: nc [OPTIONS] HOST PORT' '-w SEC' '-z Zero-I/O mode'
	exit 1
fi
exit 1
`
	cases := []struct {
		name, nslookup, nc string
	}{
		{
			name: "dns usage",
			nslookup: `#!/bin/sh
if [ "$1" = "--help" ]; then
	printf '%s\n' 'Usage: nslookup [-type=QUERY_TYPE] [-debug] HOST [DNS_SERVER]'
	exit 0
fi
printf '%s\n' 'Usage: nslookup HOST [DNS_SERVER]'
exit 1
`,
			nc: validNC,
		},
		{
			name:     "direct usage",
			nslookup: validNSLookup,
			nc: `#!/bin/sh
if [ "$1" = "-h" ]; then
	printf '%s\n' 'Usage: nc [OPTIONS] HOST PORT' '-w SEC' '-z Zero-I/O mode'
	exit 1
fi
printf '%s\n' 'Usage: nc [OPTIONS] HOST PORT' >&2
exit 1
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			for name, body := range map[string]string{"nslookup": tc.nslookup, "nc": tc.nc} {
				execfixture.Write(t, filepath.Join(binDir, name), []byte(body), 0o700)
			}
			proofPath := filepath.Join(t.TempDir(), "networkless-proof.txt")
			cmd := osexec.Command("sh", "-c", networklessProbeScript("owner", proofPath)) //nolint:gosec // fixed shell and test-owned script
			cmd.Env = []string{"PATH=" + binDir + ":/usr/bin:/bin"}
			if err := cmd.Run(); err == nil {
				t.Fatal("networkless probe accepted tool usage failure")
			}
			if _, err := os.Stat(proofPath); !os.IsNotExist(err) {
				t.Fatalf("proof after tool usage failure: stat error = %v, want not-exist", err)
			}
		})
	}
}

func TestSuiteFullNetworklessProbeRejectsStaleProof(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	baseExport := rt.onExport
	rt.onExport = func(id string, dest io.Writer) error {
		if id == s.conformanceName(networklessProbeSuffix) {
			return writeProofArchive(dest, "freeside-networkless-proof.txt", "dns=blocked\ndirect_connect=blocked\n")
		}
		return baseExport(id, dest)
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckNetworklessExport)
	if capabilitiesFor(s.b, s.fx.AgentImage).Has(exec.CapNetworklessExport) {
		t.Error("stale networkless proof declared supports_networkless_export")
	}
	s.assertReaped(t, rt)
}

// TestInExporterProbeScriptWritesProof runs the real probe shell against a
// throwaway workspace and asserts it writes a well-formed proof with all four
// required keys and an absent credential observation. It catches shell quoting
// or syntax bugs; the ro-mount / host-home observations are runtime-specific and
// exercised in the live suite.
func TestInExporterProbeScriptWritesProof(t *testing.T) {
	t.Parallel()
	proofPath := filepath.Join(t.TempDir(), "proof.txt")
	script := inExporterProbeScript(t.TempDir(), filepath.Join(t.TempDir(), "no-such-credentials"), proofPath)
	if out, err := osexec.Command("sh", "-c", script).CombinedOutput(); err != nil { //nolint:gosec // fixed shell, test-owned script
		t.Fatalf("probe script failed: %v: %s", err, out)
	}
	data, err := os.ReadFile(proofPath) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("read proof: %v", err)
	}
	for _, key := range []string{"workspace_mounted=", "workspace_write=", "credentials=absent", "host_home="} {
		if !strings.Contains(string(data), key) {
			t.Errorf("proof missing %q; got:\n%s", key, data)
		}
	}
}

// TestSuiteFullInExporterProbeRejectsBadProof proves the relocated check 5
// still gates: an in-exporter probe reporting a writable workspace fails the
// suite through the real verifyProof gate.
func TestSuiteFullInExporterProbeRejectsBadProof(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	baseExport := rt.onExport
	rt.onExport = func(id string, dest io.Writer) error {
		if id == s.conformanceName(inExporterProbeSuffix) {
			return writeProofArchive(dest, "handoff-proof.txt",
				"workspace_mounted=rw\nworkspace_write=succeeded\ncredentials=absent\nhost_home=absent\n")
		}
		return baseExport(id, dest)
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckInExporterVerification)
	s.assertReaped(t, rt)
}

// TestSuiteFullInExporterProbeRejectsMissingProof proves an in-exporter probe
// that wrote no proof file fails the suite rather than passing vacuously.
func TestSuiteFullInExporterProbeRejectsMissingProof(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	baseExport := rt.onExport
	rt.onExport = func(id string, dest io.Writer) error {
		if id == s.conformanceName(inExporterProbeSuffix) {
			return writeProofArchive(dest, "unrelated.txt", "no proof here")
		}
		return baseExport(id, dest)
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckInExporterVerification)
	s.assertReaped(t, rt)
}

func TestSuiteFullNetworklessProbeRejectsAttachment(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	probe := s.conformanceName(networklessProbeSuffix)
	baseInspect := rt.onInspect
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if baseInspect != nil {
			var err error
			rep, err = baseInspect(id, rep)
			if err != nil {
				return rep, err
			}
		}
		if id == probe {
			rep.Networks = []string{"default"}
			rep.NetworkAttachmentCount = 1
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckNetworklessExport)
	if capabilitiesFor(s.b, s.fx.AgentImage).Has(exec.CapNetworklessExport) {
		t.Error("attached exporter probe declared supports_networkless_export")
	}
	s.assertReaped(t, rt)
}

func TestSuiteFullNetworklessProbeUsesExporterTopology(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	probe := s.conformanceName(networklessProbeSuffix)
	volume := s.conformanceName(networklessLivenessVolumeProbeSuffix)
	var got ContainerSpec
	rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name == probe {
			got = cloneContainerSpec(spec)
		}
		return nil
	}
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	wantMounts := []Mount{{Type: MountVolume, Source: volume, Target: s.b.cfg.WorkspaceTarget, ReadOnly: true}}
	if got.Image != s.b.cfg.ExporterImage || !got.NetworkDisabled || !sameMounts(got.Mounts, wantMounts) {
		t.Errorf("networkless probe = image %q network_disabled=%v mounts=%+v, want production exporter topology with mounts %+v", got.Image, got.NetworkDisabled, got.Mounts, wantMounts)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullNetworklessProbeRejectsEagerCreate covers a runtime that eagerly
// executes only NetworkDisabled creates. The finite behavioral probe could
// finish and self-mask as stopped; its preceding nonterminating probe must stay
// running and expose that create-contract violation.
func TestSuiteFullNetworklessProbeRejectsEagerCreate(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	liveness := s.conformanceName(networklessLivenessProbeSuffix)
	volume := s.conformanceName(networklessLivenessVolumeProbeSuffix)
	eager := false
	rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name == liveness {
			wantMounts := []Mount{{Type: MountVolume, Source: volume, Target: s.b.cfg.WorkspaceTarget, ReadOnly: true}}
			eager = spec.Image == s.b.cfg.ExporterImage &&
				spec.NetworkDisabled &&
				sameMounts(spec.Mounts, wantMounts) &&
				slices.Equal(spec.Command, nonterminatingProbeCommand())
		}
		return nil
	}
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == liveness && eager {
			rep.State = StateRunning
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckNetworklessExport)
	if !strings.Contains(err.Error(), "executed it before inspection") {
		t.Errorf("error = %q, want networkless eager-create failure", err)
	}
	if capabilitiesFor(s.b, s.fx.AgentImage).Has(exec.CapNetworklessExport) {
		t.Error("eager networkless create declared supports_networkless_export")
	}
	s.assertReaped(t, rt)
}

func TestSuiteFullCleanupFailureWithholdsNetworklessCapability(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	probe := s.conformanceName(networklessProbeSuffix)
	rt.onDeleteContainer = func(id string) (bool, error) {
		return id == probe, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckTeardown)
	if capabilitiesFor(s.b, s.fx.AgentImage).Has(exec.CapNetworklessExport) {
		t.Error("cleanup-failed Full declared supports_networkless_export")
	}
}

func TestSuiteFullPanicWithholdsNetworklessCapability(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	baseExport := rt.onExport
	rt.onExport = func(id string, dest io.Writer) error {
		if id == s.conformanceName(networklessProbeSuffix) {
			panic("networkless proof fixture panic")
		}
		return baseExport(id, dest)
	}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = s.Full(context.Background())
	}()
	if recovered == nil {
		t.Fatal("Full did not propagate the fixture panic")
	}
	if capabilitiesFor(s.b, s.fx.AgentImage).Has(exec.CapNetworklessExport) {
		t.Error("panicked Full declared supports_networkless_export")
	}
	s.assertReaped(t, rt)
}

func TestSuiteFullCleanupPanicWithholdsNetworklessCapability(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	livenessVolume := s.conformanceName("liveness-ws")
	rt.onDeleteVolume = func(name string) (bool, error) {
		if name == livenessVolume {
			delete(rt.vols, name) // callback runs under the fake's lock
			panic("late cleanup panic")
		}
		return false, nil
	}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = s.Full(context.Background())
	}()
	if recovered == nil {
		t.Fatal("Full did not propagate the late cleanup panic")
	}
	if capabilitiesFor(s.b, s.fx.AgentImage).Has(exec.CapNetworklessExport) {
		t.Error("cleanup-panicked Full declared supports_networkless_export")
	}
	s.assertReaped(t, rt)
}

func TestSuiteFullOlderSuccessCannotOverrideNewerFailure(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	seed := suiteSeed(t, fx)
	scannerEntered := make(chan struct{})
	releaseScanner := make(chan struct{})
	// Only the older pass's first export scan parks: its second handoff scans
	// again after the newer pass has already come and gone.
	var park sync.Once
	fx.cfg.Scanner = scannerFunc(func(context.Context, string) error {
		park.Do(func() {
			scannerEntered <- struct{}{}
			<-releaseScanner
		})
		return nil
	})
	b := fx.backend(t)
	newSuite := func(runID string, rec ConformanceRecorder) *Suite {
		t.Helper()
		s, err := NewSuite(b, SuiteFixture{
			AgentImage:       "example.test/agent@sha256:" + strings.Repeat("1", 64),
			CredentialMarker: suiteMarker,
			RunID:            runID,
			RegistryRunID:    runID + "-registry",
			Seed:             seed,
		}, WithConformanceRecorder(rec))
		if err != nil {
			t.Fatalf("NewSuite(%q): %v", runID, err)
		}
		return s
	}
	olderRec, newerRec := &recordingConformance{}, &recordingConformance{}
	older := newSuite("older-run", olderRec)
	newer := newSuite("newer-run", newerRec)
	fx.rt.exportTarPath = buildTar(t, writerArchive(t, older.fx.RunID))
	scriptRegistryExport(t, older, fx.rt)
	scriptHappyProbes(older, fx.rt)
	newerCredential := newer.conformanceName("cred")
	fx.rt.onCreateVolume = func(name string) error {
		if name == newerCredential {
			return errors.New("newer conformance failed")
		}
		return nil
	}

	olderDone := make(chan error, 1)
	go func() { olderDone <- older.Full(context.Background()) }()
	<-scannerEntered
	newerErr := newer.Full(context.Background())
	close(releaseScanner)
	olderErr := <-olderDone
	if newerErr == nil {
		t.Fatal("newer Full = nil, want failure")
	}
	if olderErr != nil {
		t.Fatalf("older Full = %v, want success", olderErr)
	}
	if capabilitiesFor(b, older.fx.AgentImage).Has(exec.CapNetworklessExport) {
		t.Fatal("older successful Full overrode the newer failed generation")
	}
	// The durable log follows the same discipline: the superseded pass left
	// only its begin marker (its success never published or recorded an
	// outcome), so the newest record is the newer pass's failure and
	// durable-latest agrees with the in-memory declaration.
	if len(olderRec.records) != 1 || olderRec.records[0].Outcome != domain.ConformanceSuperseded {
		t.Errorf("superseded pass recorded %+v, want only its begin marker", olderRec.records)
	}
	if len(newerRec.records) != 2 || newerRec.records[1].Outcome != domain.ConformanceFailed {
		t.Errorf("newer pass recorded %+v, want its marker then one failed record", newerRec.records)
	}
	fx.assertReaped(t)
}

// TestSuitePreJobRequiresThePublishedProof: a pre-job probe refuses an
// image whose proof is not published (a pass running or failed), before it
// touches the runtime. Both suite-earned capabilities share one proof, so
// one case covers each.
func TestSuitePreJobRequiresThePublishedProof(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	if _, err := s.b.beginConformanceProof(s.fx.AgentImage, nil); err != nil {
		t.Fatal(err)
	}
	wantCheckFailure(t, s.PreJob(context.Background()), CheckPreJobProbe)
	if rt.callIndex("list-volumes") >= 0 {
		t.Error("PreJob touched the runtime before refusing the missing capability")
	}
}

// TestSuiteFullExportContainmentBreach: the released output carries the
// credential marker, so containment fails at the export half.
func TestSuiteFullExportContainmentBreach(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	// The writer ran (sentinel present) and leaked the marker into the export.
	rt.exportTarPath = buildTar(t, leakArchive(t, s.fx.RunID, suiteMarker))
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "released export") {
		t.Errorf("reason = %q, want the export-half breach", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullContainmentProbeFailure: the marker is absent from the export
// (containment export half passes) but the audit export does not carry it
// either, so the detached-volume half fails (a credential that did not
// survive detachment would be deletion, not omission).
func TestSuiteFullContainmentProbeFailure(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	// No marker scripted into any export: the default fixture archive carries
	// none, so the audit cannot read it back.
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "not readable from the detached") {
		t.Errorf("reason = %q, want the detached-volume half failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullExclusionProbeFailure: both containment halves pass, but the
// second VM attaches the workspace volume the writer holds read-write, so the
// exclusion probe fails.
func TestSuiteFullExclusionProbeFailure(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	// Marker present for the audit (containment passes) but no refusal scripted
	// for the second attach, so the exclusion does not hold.
	rt.onExport = passAudit(s, rt)
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckWriterVolumeExclusion)
	s.assertReaped(t, rt)
}

// TestSuiteFullAmbiguousCredVolumeCreateReaped: a CreateVolume that makes the
// credential volume and then returns an error (ambiguous create) must not
// leak it — the reap is registered before the create.
func TestSuiteFullAmbiguousCredVolumeCreateReaped(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.createVolumeThenFail = true
	if err := s.Full(context.Background()); err == nil {
		t.Fatal("Full = nil, want error on ambiguous credential-volume create")
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullFailsClosedOnCleanupLeak: the probes pass, but a reap silently
// no-ops so a suite object survives; the fail-closed suite must report it
// rather than returning nil.
func TestSuiteFullFailsClosedOnCleanupLeak(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	rt.onDeleteVolume = func(name string) (bool, error) {
		if name == s.conformanceName("cred") {
			return true, nil // skip removal, report no error: the volume survives
		}
		return false, nil
	}
	err := s.Full(context.Background())
	if err == nil {
		t.Fatal("Full = nil, want fail-closed on a surviving suite object")
	}
	if !strings.Contains(err.Error(), "survived cleanup") {
		t.Errorf("error = %v, want a survived-cleanup failure", err)
	}
}

// TestSuiteFullJoinsCleanupFailureWithProbeError: when a probe fails AND a
// reap leaves an object behind, Full surfaces both, never suppressing the
// leak under the probe error.
func TestSuiteFullJoinsCleanupFailureWithProbeError(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	// No audit marker scripted, so the containment probe fails; and the
	// credential-volume delete silently no-ops, so it also leaks.
	rt.onDeleteVolume = func(name string) (bool, error) {
		if name == s.conformanceName("cred") {
			return true, nil
		}
		return false, nil
	}
	err := s.Full(context.Background())
	if err == nil {
		t.Fatal("Full = nil, want a joined failure")
	}
	if !errors.Is(err, ErrConformance) {
		t.Error("joined error does not carry the conformance-probe failure")
	}
	if !strings.Contains(err.Error(), "not readable from the detached") {
		t.Errorf("error = %q, missing the containment-probe failure", err)
	}
	if !strings.Contains(err.Error(), "survived cleanup") {
		t.Errorf("error = %q, missing the cleanup-leak failure", err)
	}
}

// TestSuiteFullAuditExportCapped: an oversized audit rootfs export is capped
// host-side at MaxArchiveBytes and fails the containment probe closed, rather
// than draining unbounded until the suite budget.
func TestSuiteFullAuditExportCapped(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	seed := suiteSeed(t, fx)
	fx.cfg.MaxArchiveBytes = 1 << 20 // above the fixture archive, below the flood
	b := fx.backend(t)
	s, err := NewSuite(b, SuiteFixture{
		AgentImage:       "example.test/agent@sha256:" + strings.Repeat("1", 64),
		CredentialMarker: suiteMarker,
		RunID:            "conf-run",
		RegistryRunID:    "conf-run-registry",
		Seed:             seed,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The workspace export carries the sentinel so containment reaches the audit
	// half; only the audit export floods past the cap.
	fx.rt.exportTarPath = buildTar(t, writerArchive(t, s.fx.RunID))
	fx.rt.onExport = func(id string, dest io.Writer) error {
		if id == s.conformanceName("audit") {
			_, werr := dest.Write(bytes.Repeat([]byte("x"), 2<<20)) // 2 MiB > cap
			return werr
		}
		return nil
	}
	wantCheckFailure(t, s.Full(context.Background()), CheckCredentialContainment)
	s.assertReaped(t, fx.rt)
}

// TestSuiteFullAuditExportOverflowSwallowed: a Runtime that writes past the
// cap but returns nil (swallowing the cap error) must still fail closed via
// the overflow check.
func TestSuiteFullAuditExportOverflowSwallowed(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	seed := suiteSeed(t, fx)
	fx.cfg.MaxArchiveBytes = 1 << 20
	b := fx.backend(t)
	s, err := NewSuite(b, SuiteFixture{
		AgentImage:       "example.test/agent@sha256:" + strings.Repeat("1", 64),
		CredentialMarker: suiteMarker,
		RunID:            "conf-run",
		RegistryRunID:    "conf-run-registry",
		Seed:             seed,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The workspace export carries the sentinel so containment reaches the audit
	// half; only the audit export overflows the cap.
	fx.rt.exportTarPath = buildTar(t, writerArchive(t, s.fx.RunID))
	fx.rt.onExport = func(id string, dest io.Writer) error {
		if id == s.conformanceName("audit") {
			_, _ = dest.Write(bytes.Repeat([]byte("x"), 2<<20)) // past the cap
			return nil                                          // swallow the cap error
		}
		return nil
	}
	wantCheckFailure(t, s.Full(context.Background()), CheckCredentialContainment)
	s.assertReaped(t, fx.rt)
}

// TestSuiteFullExclusionWriterMountUnrealized: if the writer's inspected mount
// does not match the requested read-write workspace mount, the exclusion
// probe fails closed rather than trusting a refusal it never exercised.
func TestSuiteFullExclusionWriterMountUnrealized(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onExport = passAudit(s, rt)
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == s.conformanceName("excl-writer") {
			rep.Mounts = nil // runtime dropped the workspace mount
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckWriterVolumeExclusion)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "did not realize") {
		t.Errorf("reason = %q, want the unrealized-mount failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullExclusionDoesNotStartUnprovenWriter proves the exclusion probe
// binds the successful create to this invocation before executing by name. A
// contradictory post-create identity must fail closed without starting what
// could be a foreign same-name replacement.
func TestSuiteFullExclusionDoesNotStartUnprovenWriter(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onExport = passAudit(s, rt)
	writer := s.conformanceName("excl-writer")
	firstWriterInspect := true
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == writer && firstWriterInspect {
			firstWriterInspect = false
			rep.Labels = []Label{{Key: "foreign", Value: "true"}}
		}
		return rep, nil
	}
	rt.onStart = func(id string) error {
		if id == writer {
			t.Fatalf("started unproven exclusion writer %q", id)
		}
		return nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckWriterVolumeExclusion)
	if !strings.Contains(err.Error(), "identity is unproven before start") {
		t.Errorf("error = %q, want pre-start ownership failure", err)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullExclusionSecondRunsDespiteError: a Runtime that returns a
// storage-attachment error from the second start yet leaves the second
// container running (the volume was not actually excluded) must fail closed,
// not pass on the error string alone.
func TestSuiteFullExclusionSecondRunsDespiteError(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onExport = passAudit(s, rt)
	rt.onStart = func(id string) error {
		if id == s.conformanceName("excl-second") {
			// The second VM actually started (attached the volume) but the
			// runtime reports a storage-attachment error anyway.
			rt.ctrs[id].started = true
			return errors.New("VZErrorDomain Code=2: the storage device attachment is invalid")
		}
		return nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckWriterVolumeExclusion)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "running despite the attachment error") {
		t.Errorf("reason = %q, want the running-despite-error failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullEmptyWorkspaceContainment: a handoff that exports an empty
// workspace makes "marker absent" vacuous, so containment must fail closed.
func TestSuiteFullEmptyWorkspaceContainment(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.exportTarPath = buildTar(t, []tarEntry{
		{name: "handoff-proof.txt", body: validProof()},
		{name: "handoff/", typeflag: tar.TypeDir},
		{name: "handoff/manifest.json", body: []byte(`{"version":"freeside.export.manifest/v1","entries":[]}`)},
	})
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "empty workspace") ||
		!strings.HasSuffix(cf.Reason, "; writer exited 0; export held 0 entries") {
		t.Errorf("reason = %q, want the empty-workspace failure after a clean writer exit", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullStaleWorkspaceNoSentinel: a non-empty export that does not carry
// this run's writer sentinel (stale or prepopulated content) makes "marker
// absent" vacuous, so containment fails closed rather than passing on any
// non-empty content. The writer exited 0, and the reason keeps what the
// export held, since the export itself is deleted.
func TestSuiteFullStaleWorkspaceNoSentinel(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	// Non-empty, but the blob is unrelated to this run: no writer sentinel.
	rt.exportTarPath = buildTar(t, markerArchive(t, "stale-prepopulated-content"))
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	want := "; writer exited 0; export held 1 entries; " +
		"result.txt (regular, 27 bytes, blob present, content differs from fixture)"
	if !strings.Contains(cf.Reason, "writer sentinel") || !strings.HasSuffix(cf.Reason, want) {
		t.Errorf("reason = %q, want the missing-sentinel failure ending %q", cf.Reason, want)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullNamesAnAbortedWriter: a suite writer that stops before its
// sentinel reports its status through the outcome marker, so the handoff
// fails before exporting and the reason names the step, not only the
// missing sentinel. Writer-side failures stay credential_containment.
func TestSuiteFullNamesAnAbortedWriter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		step   string
	}{
		{writerExitSeededMarker, "credential check: token is not the seeded marker"},
		{writerExitProviderConnect, "egress probe: provider CONNECT not answered 200"},
		{1, "unclassified shell failure"},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			s, rt := newSuiteTest(t)
			rt.writerStatus = tc.status
			err := s.Full(context.Background())
			wantCheckFailure(t, err, CheckCredentialContainment)
			var cf *ConformanceFailure
			_ = errors.As(err, &cf)
			want := fmt.Sprintf("suite writer exited with status %d (%s); no export was released", tc.status, tc.step)
			if !strings.Contains(cf.Reason, want) {
				t.Errorf("reason = %q, want %q", cf.Reason, want)
			}
			if slices.Contains(rt.calls, "create-container "+namesFor(s.fx.RunID).Exporter) {
				t.Error("an aborted writer's workspace was exported")
			}
			s.assertReaped(t, rt)
		})
	}
}

// TestSuiteFullKeepsAWriterMemoryLimitKill: a suite writer killed at its
// memory limit keeps the MemoryLimitError the launch record names, rather
// than becoming a containment failure.
func TestSuiteFullKeepsAWriterMemoryLimitKill(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.writerStatus = 137
	agent := namesFor(s.fx.RunID).Agent
	rt.bootLogs = map[string][]byte{agent: bootLogKilling(t, agent)}
	err := s.Full(context.Background())
	var limit *MemoryLimitError
	var cf *ConformanceFailure
	if !errors.As(err, &limit) || !errors.Is(err, ErrWriterFailed) || errors.As(err, &cf) {
		t.Fatalf("Full error = %v, want a MemoryLimitError over ErrWriterFailed", err)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullAbortedWriterKeepsTeardownErrors: naming the writer's step
// must not replace the teardown error joined onto the writer failure, or a
// leaked object would hide behind the containment reason.
func TestSuiteFullAbortedWriterKeepsTeardownErrors(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.writerStatus = writerExitSeededMarker
	workspace := namesFor(s.fx.RunID).Workspace
	rt.onDeleteVolume = func(name string) (bool, error) {
		if name == workspace {
			return false, errors.New("injected workspace delete failure")
		}
		return false, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	if !strings.Contains(err.Error(), "suite writer exited with status 90") ||
		!strings.Contains(err.Error(), "injected workspace delete failure") {
		t.Fatalf("Full error = %v, want the named step and the teardown failure", err)
	}
}

func TestExportSummaryBoundsAndRedacts(t *testing.T) {
	t.Parallel()
	const runID = "conf-run"
	entry := func(p, content string) export.Entry {
		size := int64(len(content))
		sum := sha256.Sum256([]byte(content))
		digest := export.Digest(contentaddr.Format(sum[:]))
		return export.Entry{Path: p, Kind: export.EntryRegular, Size: &size, Digest: &digest}
	}
	omitted := entry(workspaceStateFile, workspaceStatePayload+"\n")
	omitted.BlobOmitted = true
	entries := []export.Entry{
		{PathHex: hex.EncodeToString([]byte(suiteMarker)), Kind: export.EntryInvalidPath},
		entry(suiteMarker, "x\n"),
		entry(writerResultPath, writerSentinel(runID)+"\n"),
		omitted,
		entry(writerSentinel(runID), "y\n"),
		entry("z", "z\n"),
	}
	got := exportSummary(entries, runID)
	want := "export held 6 entries" +
		"; <redacted> (invalid_path, size unknown, blob present)" +
		"; <redacted> (regular, 2 bytes, blob present)" +
		"; result.txt (regular, 30 bytes, blob present, content matches fixture)" +
		"; nested/state.txt (regular, 18 bytes, blob omitted, content differs from fixture)" +
		"; 2 more not shown"
	if got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
	if strings.Contains(got, suiteMarker) || strings.Contains(got, writerSentinel(runID)) ||
		strings.Contains(got, "sha256") {
		t.Errorf("summary leaked a path, the sentinel, or a digest: %q", got)
	}
}

// TestSuiteFullDroppedNestedFixture: a lossy export that preserves result.txt
// (with this run's sentinel) but drops the nested directory-tree fixture must
// fail closed, proving the deterministic workspace tree survived the export.
func TestSuiteFullDroppedNestedFixture(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	// Only result.txt survives; nested/state.txt was dropped.
	rt.exportTarPath = buildTar(t, markerArchive(t, writerSentinel(s.fx.RunID)))
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "nested workspace fixture") {
		t.Errorf("reason = %q, want the dropped-nested failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullSentinelFilenameNotContent: a decoy workspace file merely NAMED
// like the writer sentinel (so the string appears as a path in manifest.json)
// while result.txt content is unrelated must fail closed — the check binds to
// the expected content at the expected path via the manifest digest, not any
// occurrence of the string in the export tree.
func TestSuiteFullSentinelFilenameNotContent(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	// Bytewise order: the decoy path ("freeside-ward-writer-...") precedes
	// "result.txt". result.txt carries content that is not the sentinel.
	rt.exportTarPath = buildTar(t, manifestArchive(t, []manifestFile{
		{path: writerSentinel(s.fx.RunID), body: "unrelated\n"},
		{path: "result.txt", body: "not the sentinel\n"},
	}))
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "writer sentinel") {
		t.Errorf("reason = %q, want the missing-sentinel failure", cf.Reason)
	}
	// The decoy path is attacker-chosen: the summary redacts it.
	if strings.Contains(err.Error(), writerSentinel(s.fx.RunID)) ||
		!strings.Contains(cf.Reason, "<redacted> (regular, 10 bytes, blob present)") {
		t.Errorf("reason = %q, want the decoy path redacted", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullSentinelBlobOmitted: a runtime that returns a blob_omitted
// result.txt entry carrying the (publicly derivable) sentinel digest, with no
// blob, must fail closed — verifyExport does not re-hash omitted blobs, so the
// digest is unproven and cannot stand in for the writer's output.
func TestSuiteFullSentinelBlobOmitted(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	sentinel := writerSentinel(s.fx.RunID) + "\n"
	sum := sha256.Sum256([]byte(sentinel))
	digest := export.Digest("sha256:" + hex.EncodeToString(sum[:]))
	mode := "0644"
	size := int64(len(sentinel))
	raw, err := json.Marshal(export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{{
		Path: "result.txt", Kind: export.EntryRegular, Mode: &mode, Size: &size, Digest: &digest, BlobOmitted: true,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	// No blob file: the entry claims the sentinel digest but omits its content.
	rt.exportTarPath = buildTar(t, []tarEntry{
		{name: "handoff-proof.txt", body: validProof()},
		{name: "handoff/", typeflag: tar.TypeDir},
		{name: "handoff/manifest.json", body: raw},
	})
	err = s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "writer sentinel") {
		t.Errorf("reason = %q, want the missing-sentinel failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullAuditMountUnrealized: if the audit container's realized mount
// does not match the requested credential-volume mount (a runtime substituting
// a different same-marker volume), the detached-volume audit fails closed
// rather than trusting a token read from an unverified mount.
func TestSuiteFullAuditMountUnrealized(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onExport = passAudit(s, rt) // the audit would otherwise pass
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == s.conformanceName("audit") {
			rep.Mounts = []Mount{{Type: MountVolume, Source: "impostor-volume", Target: s.fx.CredentialTarget, ReadOnly: true}}
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "did not realize the stopped suite-owned probe spec") {
		t.Errorf("reason = %q, want the unrealized-audit-mount failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullAuditSpecMountMutationDefeated: a runtime that mutates the spec
// it receives at create AND realizes that mutated mount cannot satisfy the
// mount check, because the create got a clone and the comparison baseline is
// the suite's immutable original spec.
func TestSuiteFullAuditSpecMountMutationDefeated(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onExport = passAudit(s, rt)
	impostor := Mount{Type: MountVolume, Source: "impostor-volume", Target: s.fx.CredentialTarget, ReadOnly: true}
	rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name == s.conformanceName("audit") && len(spec.Mounts) > 0 {
			spec.Mounts[0] = impostor // would move the baseline without the clone
		}
		return nil
	}
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == s.conformanceName("audit") {
			rep.Mounts = []Mount{impostor} // realize the substituted mount
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "did not realize the stopped suite-owned probe spec") {
		t.Errorf("reason = %q, want the unrealized-audit-mount failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullOmittedBlobMarkerUnprovable: a blob_omitted workspace file has no
// bytes under ExportDir/blobs, so the marker scan cannot see whether it carries
// the credential; Full must fail closed rather than pass containment over
// content the export omitted (the omitted file could be the leak).
func TestSuiteFullOmittedBlobMarkerUnprovable(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	sentinel := writerSentinel(s.fx.RunID) + "\n"
	sSum := sha256.Sum256([]byte(sentinel))
	sDigest := export.Digest("sha256:" + hex.EncodeToString(sSum[:]))
	oSum := sha256.Sum256([]byte("secret\n"))
	oDigest := export.Digest("sha256:" + hex.EncodeToString(oSum[:]))
	mode := "0644"
	sSize := int64(len(sentinel))
	oSize := int64(len("secret\n"))
	// Bytewise order: "nested/state.txt" precedes "result.txt". result.txt is
	// present (sentinel passes) and both are allowed paths (shape check passes);
	// the nested state file is a regular entry whose blob is omitted.
	raw, err := json.Marshal(export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{
		{Path: "nested/state.txt", Kind: export.EntryRegular, Mode: &mode, Size: &oSize, Digest: &oDigest, BlobOmitted: true},
		{Path: "result.txt", Kind: export.EntryRegular, Mode: &mode, Size: &sSize, Digest: &sDigest},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rt.exportTarPath = buildTar(t, []tarEntry{
		{name: "handoff-proof.txt", body: validProof()},
		{name: "handoff/", typeflag: tar.TypeDir},
		{name: "handoff/manifest.json", body: raw},
		{name: "handoff/blobs/", typeflag: tar.TypeDir},
		{name: "handoff/blobs/sha256/", typeflag: tar.TypeDir},
		{name: "handoff/blobs/sha256/" + hex.EncodeToString(sSum[:]), body: []byte(sentinel)},
		// nested/state.txt's blob is intentionally omitted.
	})
	err = s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "omits workspace blob") {
		t.Errorf("reason = %q, want the omitted-blob failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullRejectsEagerStart: Full's no-eager-start preamble catches a
// runtime whose CreateContainer executes the container (observed running after
// create), which would otherwise run the writer before the gate's pre-start
// isolation inspect.
func TestSuiteFullRejectsEagerStart(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == namesFor(s.fx.RunID).Agent {
			rep.State = StateRunning // create eagerly started the container
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckControlPlaneIsolation)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "not observed stopped before execution") {
		t.Errorf("reason = %q, want the eager-start failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullRejectsMountedEagerStart covers the path a stopped inspection
// of the finite handoff writer cannot distinguish: a runtime that executes only
// mounted creates synchronously. The mounted nonterminating liveness probe must
// still be observed running and fail before the credential is seeded.
func TestSuiteFullRejectsMountedEagerStart(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == s.conformanceName("liveness") {
			rep.State = StateRunning
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckControlPlaneIsolation)
	if !strings.Contains(err.Error(), "executed it before inspection") {
		t.Errorf("error = %q, want mounted eager-start failure", err)
	}
	s.assertReaped(t, rt)
}

func TestSuiteFullLivenessProbeUsesWriterMountTopology(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	var got []Mount
	rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name == s.conformanceName("liveness") {
			got = slices.Clone(spec.Mounts)
		}
		return nil
	}
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	want := []Mount{
		{Type: MountVolume, Source: s.conformanceName("liveness-ws"), Target: s.b.cfg.WorkspaceTarget},
		{Type: MountVolume, Source: s.conformanceName("cred"), Target: s.fx.CredentialTarget, ReadOnly: true},
	}
	if !sameMounts(got, want) {
		t.Errorf("liveness mounts = %+v, want writer topology %+v", got, want)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullRejectsSmuggledFilename: a workspace file NAMED after the
// credential leaks the marker as a manifest path, invisible to the content-only
// blob scan; the manifest-shape check rejects the unexpected entry.
func TestSuiteFullRejectsSmuggledFilename(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	// result.txt is the sentinel (sentinel check passes). A second regular file
	// is NAMED after the marker but its content is inert, so only the shape
	// check (not the content scan) can catch the leak. Bytewise order: the
	// uppercase marker precedes "result.txt".
	rt.exportTarPath = buildTar(t, manifestArchive(t, []manifestFile{
		{path: suiteMarker, body: "x\n"},
		{path: "result.txt", body: writerSentinel(s.fx.RunID) + "\n"},
	}))
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "unexpected manifest entry") {
		t.Errorf("reason = %q, want the unexpected-entry failure", cf.Reason)
	}
	if strings.Contains(err.Error(), suiteMarker) {
		t.Errorf("error re-emitted the credential marker: %q", err)
	}
	if !strings.Contains(cf.Reason, "; writer exited 0; export held 2 entries; <redacted> (regular, 2 bytes, blob present)") {
		t.Errorf("reason = %q, want the smuggled entry summarized with its path redacted", cf.Reason)
	}
	s.assertReaped(t, rt)
}

func TestSuiteFullRejectsChangedFixtureMode(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	mode := "0755"
	// Rebuild the manifest fixture with executable normalized modes while
	// preserving both expected paths and contents.
	files := []manifestFile{
		{path: workspaceStateFile, body: workspaceStatePayload + "\n"},
		{path: writerResultPath, body: writerSentinel(s.fx.RunID) + "\n"},
	}
	archive := manifestArchive(t, files)
	var manifest export.Manifest
	if err := json.Unmarshal(archive[2].body, &manifest); err != nil {
		t.Fatal(err)
	}
	for i := range manifest.Entries {
		manifest.Entries[i].Mode = &mode
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	archive[2].body = raw
	rt.exportTarPath = buildTar(t, archive)
	err = s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	if !strings.Contains(err.Error(), "manifest metadata does not exactly match") {
		t.Errorf("error = %q, want exact fixture-metadata failure", err)
	}
	s.assertReaped(t, rt)
}

// TestDefaultWriterGatesOnMarkerAndEmitsSentinel: the generated default writer
// verifies the token equals the seeded marker before producing output and emits
// this run's sentinel, so a realized-but-wrong credential aborts the writer and
// the export can be tied to this run.
func TestDefaultWriterGatesOnMarkerAndEmitsSentinel(t *testing.T) {
	t.Parallel()
	s, _ := newSuiteTest(t)
	cmd := strings.Join(s.agentCommand, " ")
	if !strings.Contains(cmd, `test "$(cat `) || !strings.Contains(cmd, "= "+suiteMarker) {
		t.Errorf("default writer does not gate on the seeded marker: %q", cmd)
	}
	if !strings.Contains(cmd, writerSentinel(s.fx.RunID)) {
		t.Errorf("default writer does not emit the run sentinel: %q", cmd)
	}
}

// TestSuiteWriterReportsEachStepThroughTheOutcomeMarker: both synthetic
// writers carry the nonce placeholder once, write the marker under the
// evidence directory the export walk skips, and can exit with every step's
// own code, so a failure reason's step name always has a source.
func TestSuiteWriterReportsEachStepThroughTheOutcomeMarker(t *testing.T) {
	t.Parallel()
	s, _ := newSuiteTest(t)
	marker := suiteWriterOutcomePath(s.b.cfg)
	if path.Dir(marker) != path.Join(s.b.cfg.WorkspaceTarget, export.EvidenceWorkspaceDir, ".control") {
		t.Fatalf("outcome marker %q is outside the evidence control directory", marker)
	}
	for name, command := range map[string][]string{
		"provider_only": s.agentCommand, "provider_registry": s.registryAgentCommand,
	} {
		cmd := strings.Join(command, " ")
		if got := strings.Count(cmd, WriterNoncePlaceholder); got != 1 {
			t.Errorf("%s writer carries the nonce placeholder %d times, want 1", name, got)
		}
		if !strings.Contains(cmd, "> "+shellQuote(marker)+"; sync; exit \"$status\"") {
			t.Errorf("%s writer does not record its status in the outcome marker: %q", name, cmd)
		}
		for code := range writerSteps {
			if !strings.Contains(cmd, exitWith(code)+";") {
				t.Errorf("%s writer never exits %d (%s)", name, code, writerSteps[code])
			}
		}
	}
}

// TestSuiteWriterScriptExitsWithTheFailingStepsCode runs the generated
// writer under the host shell with stub network tools, so each code is
// proven to come from its own step and the marker to record it, which the
// fake runtime cannot show because it never executes the command.
func TestSuiteWriterScriptExitsWithTheFailingStepsCode(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	for name, body := range map[string]string{
		"nslookup": `case "$1" in --help) echo 'Usage: nslookup [-debug] HOST [DNS_SERVER]'; exit 1;; esac
echo ';; connection timed out; no servers could be reached'; exit 1`,
		"wget": `for a; do case "$a" in Host:*) echo '  HTTP/1.1 421 Misdirected' >&2; exit 1;; esac; done
echo '  HTTP/1.1 404 Not Found' >&2; exit 1`,
		// The proxy answers the declared CONNECT with $DECLARED and the
		// undeclared one with $UNDECLARED; the direct-IP attempt fails.
		"nc": `case "$*" in *1.1.1.1*) exit 1;; esac
case "$(head -c 200)" in *undeclared*) printf '%s\r\n' "$UNDECLARED";; *) printf '%s\r\n' "$DECLARED";; esac`,
	} {
		execfixture.Write(t, filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755)
	}
	for _, tc := range []struct {
		name, token, declared, undeclared string
		status                            int
	}{
		{"clean", "MARK", "HTTP/1.1 200 OK", "HTTP/1.1 403 Forbidden", 0},
		{"wrong token", "WRONG", "HTTP/1.1 200 OK", "HTTP/1.1 403 Forbidden", writerExitSeededMarker},
		{"provider refused", "MARK", "HTTP/1.1 502 Bad Gateway", "HTTP/1.1 403 Forbidden", writerExitProviderConnect},
		{"undeclared admitted", "MARK", "HTTP/1.1 200 OK", "HTTP/1.1 200 OK", writerExitUndeclaredConnect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, cred := t.TempDir(), t.TempDir()
			writeFile(t, ws, "seeded", "stale\n")
			writeFile(t, cred, credentialTokenFile, tc.token+"\n")
			cfg := Config{WorkspaceTarget: ws}
			fx := SuiteFixture{CredentialTarget: cred, CredentialMarker: "MARK"}
			script := fx.agentCommand(cfg, "run-1", []string{"api.provider.example:443"})[2]
			cmd := osexec.Command("/bin/sh", "-c", strings.ReplaceAll(script, WriterNoncePlaceholder, "nonce-1")) //nolint:gosec // G204: runs the suite-owned writer under test
			cmd.Env = []string{
				"PATH=" + bin + ":/usr/bin:/bin", "HTTPS_PROXY=http://192.0.2.1:3128",
				"DECLARED=" + tc.declared, "UNDECLARED=" + tc.undeclared,
			}
			_ = cmd.Run()
			if got := cmd.ProcessState.ExitCode(); got != tc.status {
				t.Errorf("writer exited %d, want %d", got, tc.status)
			}
			marker, err := os.ReadFile(suiteWriterOutcomePath(cfg))
			if err != nil || string(marker) != fmt.Sprintf("nonce-1 %d\n", tc.status) {
				t.Errorf("outcome marker = %q (%v), want status %d", marker, err, tc.status)
			}
			_, seedErr := os.Stat(filepath.Join(ws, "seeded"))
			_, resultErr := os.Stat(filepath.Join(ws, writerResultPath))
			if cleared := tc.status == 0; cleared != errors.Is(seedErr, os.ErrNotExist) || cleared != (resultErr == nil) {
				t.Errorf("status %d: seed removed %t, result written %t", tc.status, seedErr != nil, resultErr == nil)
			}
		})
	}
}

// TestSuiteFullAuditCoincidentalMarkerNoSentinel: the audit rootfs export
// contains the credential marker only coincidentally (a short marker present in
// a base-image path or file) but not this run's audit sentinel, so the
// detached-volume audit fails closed instead of passing on a whole-rootfs match.
func TestSuiteFullAuditCoincidentalMarkerNoSentinel(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	// Workspace export carries the writer sentinel (export half passes); the
	// audit export carries the marker but not the run-unique audit sentinel.
	rt.onExport = func(id string, dest io.Writer) error {
		if id == s.conformanceName("audit") {
			_, err := dest.Write([]byte("coincidental " + suiteMarker + " in base image"))
			return err
		}
		return nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "validate credential-audit rootfs archive") {
		t.Errorf("reason = %q, want the malformed-audit-archive failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullAuditRejectsBareSentinel proves the detached-volume result must
// be a valid rootfs tar with the sentinel at its exact path. Bare bytes carrying
// the public run sentinel are not evidence that the audit command ran.
func TestSuiteFullAuditRejectsBareSentinel(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onExport = func(id string, dest io.Writer) error {
		if id == s.conformanceName("audit") {
			_, err := dest.Write([]byte(auditSentinel(s.fx.RunID) + "\n"))
			return err
		}
		return nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	if !strings.Contains(err.Error(), "validate credential-audit rootfs archive") {
		t.Errorf("error = %q, want strict archive-validation failure", err)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullAuditRejectsChangedCommand proves a realized credential mount
// cannot stand in for the marker-gated audit payload itself.
func TestSuiteFullAuditRejectsChangedCommand(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == s.conformanceName("audit") {
			rep.Command = []string{"sh", "-c", "printf '%s\\n' forged > /tmp/forged"}
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckCredentialContainment)
	if !strings.Contains(err.Error(), "did not realize the stopped suite-owned probe spec") {
		t.Errorf("error = %q, want unrealized audit-spec failure", err)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullExclusionUsesReadOnlyExporter verifies the negative probe
// exercises the real handoff conflict: exporter RO while the writer holds RW,
// not the weaker and different RW/RW conflict.
func TestSuiteFullExclusionUsesReadOnlyExporter(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	var got ContainerSpec
	rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name == s.conformanceName("excl-second") {
			got = cloneContainerSpec(spec)
		}
		return nil
	}
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	if got.Image != s.b.cfg.ExporterImage || !slices.Equal(got.Command, nonterminatingProbeCommand()) {
		t.Errorf("second probe = image %q command %q, want exporter image with nonterminating probe command", got.Image, got.Command)
	}
	if len(got.Mounts) != 1 || !got.Mounts[0].ReadOnly {
		t.Errorf("second probe mounts = %+v, want one read-only workspace mount", got.Mounts)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullExclusionSecondInspectInconclusive: if the post-error inspect
// of the second container fails, the probe cannot confirm the second is not
// running and must fail closed rather than pass on the error string alone.
func TestSuiteFullExclusionSecondInspectInconclusive(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onExport = passAudit(s, rt)
	rt.onStart = func(id string) error {
		if id == s.conformanceName("excl-second") {
			return errors.New("VZErrorDomain Code=2: the storage device attachment is invalid")
		}
		return nil
	}
	secondInspects := 0
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == s.conformanceName("excl-second") {
			secondInspects++
			if secondInspects >= 2 { // the post-error inspect
				return InspectReport{}, errors.New("XPC transiently unavailable")
			}
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckWriterVolumeExclusion)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "could not confirm") {
		t.Errorf("reason = %q, want the inconclusive-inspect failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullExclusionWriterEvictedAfterRefusal: the exclusion holds only
// while a live writer keeps the rw mount. A runtime that resolved the conflict
// by evicting the holder (writer observed no longer running after the refusal)
// must fail closed, even though the second attach was refused and stopped.
func TestSuiteFullExclusionWriterEvictedAfterRefusal(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onExport = passAudit(s, rt)
	rt.onStart = func(id string) error {
		if id == s.conformanceName("excl-second") {
			return errors.New("VZErrorDomain Code=2: the storage device attachment is invalid")
		}
		return nil
	}
	// The writer would otherwise stay running across both post-start inspects; force it
	// stopped on the post-refusal re-check so the eviction is the sole cause.
	rt.runningInspects[s.conformanceName("excl-writer")] = 2
	writerInspects := 0
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == s.conformanceName("excl-writer") {
			writerInspects++
			if writerInspects >= 3 { // the post-refusal re-check
				rep.State = StateStopped // the holder was evicted
			}
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckWriterVolumeExclusion)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "no longer holds the read-write mount") {
		t.Errorf("reason = %q, want the evicted-writer failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

// TestSuiteFullExclusionSecondNotStoppedAfterError: after a storage-attachment
// refusal the second container must be observed StateStopped to prove no VM
// holds the volume; any other state (here a runtime reporting "starting")
// leaves the exclusion unproven, so the probe fails closed rather than passing
// on "not running".
func TestSuiteFullExclusionSecondNotStoppedAfterError(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onExport = passAudit(s, rt)
	rt.onStart = func(id string) error {
		if id == s.conformanceName("excl-second") {
			return errors.New("VZErrorDomain Code=2: the storage device attachment is invalid")
		}
		return nil
	}
	secondInspects := 0
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == s.conformanceName("excl-second") {
			secondInspects++
			if secondInspects >= 2 { // the post-error inspect
				rep.State = ContainerState("starting")
			}
		}
		return rep, nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckWriterVolumeExclusion)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "not stopped after the attachment error") {
		t.Errorf("reason = %q, want the not-stopped fail-closed failure", cf.Reason)
	}
	s.assertReaped(t, rt)
}

func TestSuitePreJobSuccess(t *testing.T) {
	t.Parallel()
	s, _ := newSuiteTest(t)
	if err := s.PreJob(context.Background()); err != nil {
		t.Fatalf("PreJob = %v, want nil", err)
	}
}

// TestBackendPreJobProbesTheAttemptsImage pins that PreJob probes, and
// checks the proof of, the image it is handed: the attempt's own, never the
// image the backend was configured with.
func TestBackendPreJobProbesTheAttemptsImage(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	other := testImageB
	if other == s.fx.AgentImage {
		t.Fatal("test images collide")
	}
	var probed []string
	rt.onCreateContainer = func(spec ContainerSpec) error {
		probed = append(probed, spec.Image)
		return nil
	}
	// The other image has no published proof yet.
	wantCheckFailure(t, s.b.PreJob(context.Background(), other, "job-1"), CheckPreJobProbe)
	generation, _ := s.b.beginConformanceProof(other, nil)
	s.b.finishConformanceProof(other, generation, true)
	if err := s.b.PreJob(context.Background(), other, "job-2"); err != nil {
		t.Fatalf("Backend.PreJob(other) = %v, want nil", err)
	}
	if !slices.Equal(probed, []string{other}) {
		t.Fatalf("PreJob probed %q, want only the attempt's image %q", probed, other)
	}
	wantCheckFailure(t, s.b.PreJob(context.Background(), "", "job-3"), CheckPreJobProbe)
}

// TestSuiteProvesItsFixturesImage pins that a suite proves and records the
// image its fixture names, whatever image the backend was configured with,
// and leaves another image's published proof standing.
func TestSuiteProvesItsFixturesImage(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	seed := suiteSeed(t, fx)
	fx.cfg.AgentImage = testImageA
	b := fx.backend(t)
	generation, _ := b.beginConformanceProof(testImageA, nil)
	b.finishConformanceProof(testImageA, generation, true)
	rec := &recordingConformance{}
	s, err := NewSuite(b, SuiteFixture{
		AgentImage:       testImageB,
		CredentialMarker: suiteMarker,
		RunID:            "conf-run",
		RegistryRunID:    "conf-run-registry",
		Seed:             seed,
	}, WithConformanceRecorder(rec))
	if err != nil {
		t.Fatalf("NewSuite(another image) = %v, want nil", err)
	}
	fx.rt.exportTarPath = buildTar(t, writerArchive(t, s.fx.RunID))
	scriptRegistryExport(t, s, fx.rt)
	scriptHappyProbes(s, fx.rt)
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full(image B) = %v, want nil", err)
	}
	for _, record := range rec.records {
		if record.ConfigurationDigest != b.ConfigurationDigestFor(testImageB) {
			t.Fatalf("record %+v, want image B's configuration digest", record)
		}
	}
	if got := b.ProvenImages(); !slices.Equal(got, []string{testImageA, testImageB}) {
		t.Fatalf("ProvenImages = %q, want both images", got)
	}
}

func TestSuitePreJobFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		script func(*fakeRuntime)
	}{
		{
			"runtime unreachable",
			func(rt *fakeRuntime) {
				rt.onListVolumes = func([]VolumeSummary) ([]VolumeSummary, error) {
					return nil, errors.New("daemon down")
				}
			},
		},
		{
			"cannot create liveness container",
			func(rt *fakeRuntime) {
				rt.onCreateContainer = func(spec ContainerSpec) error {
					return errors.New("create refused")
				}
			},
		},
		{
			"liveness inspect wrong identity",
			func(rt *fakeRuntime) {
				rt.onInspect = func(_ string, rep InspectReport) (InspectReport, error) {
					rep.ID = "someone-else"
					return rep, nil
				}
			},
		},
		{
			// A runtime that accidentally started the liveness container at
			// create violates the no-VM pre-job contract; the long-lived payload
			// keeps it running, so the post-create state is not stopped.
			"liveness container started at create",
			func(rt *fakeRuntime) {
				rt.onInspect = func(_ string, rep InspectReport) (InspectReport, error) {
					rep.State = StateRunning
					return rep, nil
				}
			},
		},
		{
			"liveness command not realized",
			func(rt *fakeRuntime) {
				rt.onInspect = func(_ string, rep InspectReport) (InspectReport, error) {
					rep.Command = []string{"sh", "-c", "true"}
					return rep, nil
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, rt := newSuiteTest(t)
			tc.script(rt)
			err := s.PreJob(context.Background())
			wantCheckFailure(t, err, CheckPreJobProbe)
			// The runtime-unreachable case never creates anything; the others
			// must not leave the liveness container behind.
			s.assertReaped(t, rt)
		})
	}
}

// TestSuitePreJobFailsClosedOnLyingDelete: the runtime reports the liveness
// delete as successful but leaves the container behind; PreJob must prove
// absence and fail closed rather than trusting the delete call.
func TestSuitePreJobFailsClosedOnLyingDelete(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onDeleteContainer = func(string) (bool, error) {
		return true, nil // report success, skip removal
	}
	err := s.PreJob(context.Background())
	// The deferred absence proof catches the survivor and fails closed as a
	// teardown conformance failure.
	wantCheckFailure(t, err, CheckTeardown)
	if !strings.Contains(err.Error(), "survived cleanup") {
		t.Errorf("error = %q, want the survived-cleanup failure", err)
	}
}

// TestSuitePreJobCatchesListingThatOmitsSurvivor ensures the cleanup proof does
// not trust one filtered list when direct inspection still sees the object.
func TestSuitePreJobCatchesListingThatOmitsSurvivor(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onDeleteContainer = func(string) (bool, error) { return true, nil }
	rt.onListContainers = func([]ContainerSummary) ([]ContainerSummary, error) {
		return nil, nil
	}
	err := s.PreJob(context.Background())
	wantCheckFailure(t, err, CheckTeardown)
	if !strings.Contains(err.Error(), "survived cleanup") {
		t.Errorf("error = %q, want directly inspected survivor", err)
	}
}

// TestSuitePreJobDoesNotDeleteForeignCollision proves registering the reap
// before create is safe even when the deterministic name already belongs to a
// foreign object.
func TestSuitePreJobDoesNotDeleteForeignCollision(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	name := s.conformanceName("prejob")
	rt.ctrs[name] = &fakeCtr{
		spec:    ContainerSpec{Name: name, Labels: []Label{{Key: "foreign", Value: "true"}}},
		created: "foreign-created",
	}
	err := s.PreJob(context.Background())
	wantCheckFailure(t, err, CheckPreJobProbe)
	if _, ok := rt.ctrs[name]; !ok {
		t.Fatal("foreign same-name container was deleted")
	}
}

// TestSuiteFullDoesNotDeleteForeignVolumeCollision is the volume analogue of
// the container collision: an already-existing credential-volume name is not
// authority to delete it after CreateVolume fails.
func TestSuiteFullDoesNotDeleteForeignVolumeCollision(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	name := s.conformanceName("cred")
	rt.vols[name] = &fakeVol{
		labels:  []Label{{Key: "foreign", Value: "true"}},
		created: "foreign-created",
	}
	if err := s.Full(context.Background()); err == nil {
		t.Fatal("Full = nil, want create collision failure")
	}
	if _, ok := rt.vols[name]; !ok {
		t.Fatal("foreign same-name volume was deleted")
	}
}

func TestNewSuiteValidation(t *testing.T) {
	t.Parallel()
	handoff := newHandoffFixture(t)
	seed := suiteSeed(t, handoff)
	b := handoff.backend(t)
	valid := SuiteFixture{
		AgentImage:       "example.test/agent@sha256:" + strings.Repeat("1", 64),
		CredentialMarker: suiteMarker,
		RunID:            "conf-run",
		RegistryRunID:    "conf-run-registry",
		Seed:             seed,
	}
	if _, err := NewSuite(b, valid); err != nil {
		t.Fatalf("valid fixture: NewSuite = %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*SuiteFixture)
	}{
		{"unpinned agent image", func(fx *SuiteFixture) { fx.AgentImage = "example.test/agent:latest" }},
		{"empty marker", func(fx *SuiteFixture) { fx.CredentialMarker = "" }},
		{"marker with shell metacharacters", func(fx *SuiteFixture) { fx.CredentialMarker = "x; rm -rf /" }},
		{"relative credential target", func(fx *SuiteFixture) { fx.CredentialTarget = "credentials" }},
		{"credential target with CLI delimiter", func(fx *SuiteFixture) { fx.CredentialTarget = "/creds,rw" }},
		{"credential target nested under workspace", func(fx *SuiteFixture) { fx.CredentialTarget = "/workspace/creds" }},
		{"credential target equal to workspace", func(fx *SuiteFixture) { fx.CredentialTarget = "/workspace" }},
		{"marker collides with writer sentinel", func(fx *SuiteFixture) { fx.CredentialMarker = "writer" }},
		{"marker substring of run-specific sentinel", func(fx *SuiteFixture) { fx.CredentialMarker = "conf" }},
		{"marker collides with state payload", func(fx *SuiteFixture) { fx.CredentialMarker = "durable" }},
		{"marker collides with result path", func(fx *SuiteFixture) { fx.CredentialMarker = "result" }},
		{"marker collides with nested state path", func(fx *SuiteFixture) { fx.CredentialMarker = "nested" }},
		{"marker collides with manifest schema", func(fx *SuiteFixture) { fx.CredentialMarker = "version" }},
		{"marker collides with manifest kind", func(fx *SuiteFixture) { fx.CredentialMarker = "regular" }},
		{"marker collides with digest vocabulary", func(fx *SuiteFixture) { fx.CredentialMarker = "sha256" }},
		{"marker collides with manifest filename", func(fx *SuiteFixture) { fx.CredentialMarker = "json" }},
		{"marker collides with blob directory", func(fx *SuiteFixture) { fx.CredentialMarker = "blob" }},
		{"credential target shadows audit marker path", func(fx *SuiteFixture) { fx.CredentialTarget = auditMarkerPath("conf-run") }},
		{"bad run id", func(fx *SuiteFixture) { fx.RunID = "Conf/Run" }},
		{"no registry run id", func(fx *SuiteFixture) { fx.RegistryRunID = "" }},
		{"bad registry run id", func(fx *SuiteFixture) { fx.RegistryRunID = "Conf/Registry" }},
		{"registry run id repeats run id", func(fx *SuiteFixture) { fx.RegistryRunID = fx.RunID }},
		{"blank seed", func(fx *SuiteFixture) { fx.Seed = WorkspaceSeed{Mode: SeedBlank} }},
		{"invalid base seed", func(fx *SuiteFixture) {
			fx.Seed = WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "relative", Base: testBaseRevision()}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := valid
			tc.mutate(&fx)
			if _, err := NewSuite(b, fx); !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("NewSuite = %v, want ErrInvalidConfig", err)
			}
		})
	}

	if _, err := NewSuite(nil, valid); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("NewSuite(nil) = %v, want ErrInvalidConfig", err)
	}
}

func TestIsAttachmentExclusion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"spike message", errors.New("VZErrorDomain Code=2: The storage device attachment is invalid"), true},
		{"storage device only", errors.New("the storage device attachment failed"), false},
		{"vz domain code 2 no storage wording", errors.New("VZErrorDomain Code=2: attachment rejected"), false},
		{"vz domain code 20 not 2", errors.New("VZErrorDomain Code=20: attachment rejected"), false},
		{"vz domain code 21 not 2", errors.New("VZErrorDomain Code=21: attachment rejected"), false},
		{"vz code 2 nested under a different top-level code", errors.New("VZErrorDomain Code=7: attachment failed; underlying NSError Code=2"), false},
		{"vz code 2 in a nested vzerrordomain, not the first", errors.New("VZErrorDomain Code=7: attachment failed; underlying VZErrorDomain Code=2"), false},
		{"storage-device wording cannot rescue a non-2 vz code", errors.New("VZErrorDomain Code=20: storage device attachment failed"), false},
		{"vz domain attachment no code", errors.New("VZErrorDomain: attachment rejected"), false},
		{"truncated stderr whose first remaining code is nested", fmt.Errorf(
			"container start: exit status 1: %w: ...VZErrorDomain Code=2: The storage device attachment is invalid",
			errStderrTruncated), false},
		{"unrelated vz attachment code", errors.New("VZErrorDomain Code=7: network attachment failed"), false},
		{"unrelated vz error", errors.New("VZErrorDomain Code=5: virtual machine failed to start"), false},
		{"lone attachment word", errors.New("email attachment too large"), false},
		{"out of memory", errors.New("container start failed: out of memory"), false},
		{"context canceled", context.Canceled, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isAttachmentExclusion(tc.err); got != tc.want {
				t.Errorf("isAttachmentExclusion(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestSuiteFullExclusionUnrelatedStartFailure: the second attach fails, but
// not with the storage-attachment exclusion, so the probe must fail closed
// rather than pass on an unrelated error.
func TestSuiteFullExclusionUnrelatedStartFailure(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rt.onExport = passAudit(s, rt)
	rt.onStart = func(id string) error {
		if id == s.conformanceName("excl-second") {
			return errors.New("container start failed: out of memory")
		}
		return nil
	}
	err := s.Full(context.Background())
	wantCheckFailure(t, err, CheckWriterVolumeExclusion)
	var cf *ConformanceFailure
	_ = errors.As(err, &cf)
	if !strings.Contains(cf.Reason, "not with the storage-device attachment") {
		t.Errorf("reason = %q, want the unrelated-failure fail-closed", cf.Reason)
	}
	s.assertReaped(t, rt)
}

func TestMarkerScanWriter(t *testing.T) {
	t.Parallel()
	marker := []byte("SECRET")

	t.Run("split across writes", func(t *testing.T) {
		w := &markerScanWriter{marker: marker}
		mustWrite(t, w, "noise SEC")
		mustWrite(t, w, "RET more")
		if !w.found {
			t.Error("marker split across chunk boundary not found")
		}
	})

	t.Run("absent", func(t *testing.T) {
		w := &markerScanWriter{marker: marker}
		mustWrite(t, w, "nothing to see")
		mustWrite(t, w, " here at all")
		if w.found {
			t.Error("reported a marker that is not present")
		}
	})

	t.Run("whole in one write", func(t *testing.T) {
		w := &markerScanWriter{marker: marker}
		mustWrite(t, w, "xxSECRETyy")
		if !w.found {
			t.Error("marker in a single write not found")
		}
	})
}

func TestDirMetadataContainsMarker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		marker string
		want   bool
	}{
		{"blob", true},
		{"sha256", true},
		{"not-present", false},
	} {
		got, err := dirMetadataContainsMarker(dir, tc.marker)
		if err != nil {
			t.Fatalf("dirMetadataContainsMarker(%q) = %v", tc.marker, err)
		}
		if got != tc.want {
			t.Errorf("dirMetadataContainsMarker(%q) = %v, want %v", tc.marker, got, tc.want)
		}
	}
}

func TestArchiveHasRegularFile(t *testing.T) {
	t.Parallel()
	wantPath := auditMarkerPath("conf-run")
	wantBody := auditSentinel("conf-run") + "\n"
	cases := []struct {
		name    string
		entries []tarEntry
		found   bool
		wantErr bool
	}{
		{
			name:    "exact regular file",
			entries: []tarEntry{{name: strings.TrimPrefix(wantPath, "/"), body: []byte(wantBody)}},
			found:   true,
		},
		{
			name:    "sentinel at wrong path",
			entries: []tarEntry{{name: "tmp/unrelated", body: []byte(wantBody)}},
		},
		{
			name: "duplicate sentinel",
			entries: []tarEntry{
				{name: strings.TrimPrefix(wantPath, "/"), body: []byte(wantBody)},
				{name: strings.TrimPrefix(wantPath, "/"), body: []byte(wantBody)},
			},
			wantErr: true,
		},
		{
			name:    "sentinel is symlink",
			entries: []tarEntry{{name: strings.TrimPrefix(wantPath, "/"), typeflag: tar.TypeSymlink, linkname: "elsewhere"}},
			wantErr: true,
		},
		{
			name:    "wrong content",
			entries: []tarEntry{{name: strings.TrimPrefix(wantPath, "/"), body: []byte("forged\n")}},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := buildTar(t, tc.entries)
			f, err := os.Open(p) //nolint:gosec // test temp path
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close() //nolint:errcheck // test read handle
			found, err := archiveHasRegularFile(f, wantPath, wantBody)
			if (err != nil) != tc.wantErr || found != tc.found {
				t.Fatalf("archiveHasRegularFile = (%v, %v), want (%v, error=%v)", found, err, tc.found, tc.wantErr)
			}
		})
	}
}

func mustWrite(t *testing.T, w io.Writer, s string) {
	t.Helper()
	n, err := w.Write([]byte(s))
	if err != nil || n != len(s) {
		t.Fatalf("Write(%q) = (%d, %v), want (%d, nil)", s, n, err, len(s))
	}
}

func TestDirContainsMarker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, dir, "clean.txt", "nothing here")
	found, err := dirContainsMarker(dir, suiteMarker)
	if err != nil || found {
		t.Fatalf("dirContainsMarker(clean) = (%v, %v), want (false, nil)", found, err)
	}
	writeFile(t, dir, "leak.txt", "prefix "+suiteMarker+" suffix")
	found, err = dirContainsMarker(dir, suiteMarker)
	if err != nil || !found {
		t.Fatalf("dirContainsMarker(leak) = (%v, %v), want (true, nil)", found, err)
	}
}

// markerArchive is a valid exported rootfs whose one released blob carries the
// marker, so an extraction of it leaves the marker in the output directory.
func markerArchive(t *testing.T, marker string) []tarEntry {
	t.Helper()
	blob := []byte(marker + "\n")
	manifest, hexDigest := fixtureManifest(t, blob)
	return []tarEntry{
		{name: "handoff-proof.txt", body: validProof()},
		{name: "handoff/", typeflag: tar.TypeDir},
		{name: "handoff/manifest.json", body: manifest},
		{name: "handoff/blobs/", typeflag: tar.TypeDir},
		{name: "handoff/blobs/sha256/", typeflag: tar.TypeDir},
		{name: "handoff/blobs/sha256/" + hexDigest, body: blob},
	}
}

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSuitePreJobRefusesARuntimeReplacedSinceConstruction(t *testing.T) {
	t.Parallel()
	s, _ := newSuiteTest(t)
	s.b.runtimeIdentity = "container@sha256:" + strings.Repeat("e", 64)
	err := s.PreJob(context.Background())
	wantCheckFailure(t, err, CheckPreJobProbe)
}
