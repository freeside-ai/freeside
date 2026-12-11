package ward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

type scannerFunc func(ctx context.Context, dir string) error

func (f scannerFunc) Scan(ctx context.Context, dir string) error { return f(ctx, dir) }

type buildCacheSourceFunc func(ctx context.Context, dir string) (domain.Digest, error)

func (f buildCacheSourceFunc) Unpack(ctx context.Context, dir string) (domain.Digest, error) {
	return f(ctx, dir)
}

func testConfig() Config {
	return Config{
		ProviderEndpoints: []string{"provider.example:443"},
		ExporterImage:     "example.test/exporter@sha256:" + strings.Repeat("0", 64),
		ExporterCommand:   export.HelperCommand(),
		Scanner:           scannerFunc(func(context.Context, string) error { return nil }),
	}.withDefaults()
}

func testHandoffSpec() HandoffSpec {
	return HandoffSpec{
		RunID:           "golden-run",
		WorkspaceSizeMB: 64,
		Seed:            WorkspaceSeed{Mode: SeedBlank},
		Agent: AgentSpec{
			Image:         "example.test/agent@sha256:" + strings.Repeat("1", 64),
			Command:       []string{"sh", "-c", "true"},
			Env:           []string{"AGENT_MODE=fixture"},
			EgressProfile: domain.EgressProviderOnly,
			LaunchState:   LaunchStateNone,
			VendorInstructions: VendorInstructions{
				Vendor: domain.AgentVendorClaude,
			},
			InstructionPolicy: ClaudeInvocationInstructionPolicy(),
			CredentialMounts: []CredentialMount{
				{
					Volume:   "provider-cred",
					Target:   "/credentials",
					Manifest: CredentialManifestOpaque,
				},
			},
		},
		Class: LaunchWriter,
		Size:  DefaultLaunchSize(LaunchWriter),
	}
}

func testOwnershipLabel() Label {
	return Label{Key: ownershipLabelKey, Value: "00000000000000000000000000000000"}
}

func TestHandoffSpecValidate(t *testing.T) {
	t.Parallel()
	if err := testHandoffSpec().validate(); err != nil {
		t.Fatalf("valid fixture: validate() = %v, want nil", err)
	}

	cases := []struct {
		name   string
		mutate func(*HandoffSpec)
	}{
		{"empty run id", func(s *HandoffSpec) { s.RunID = "" }},
		{"uppercase run id", func(s *HandoffSpec) { s.RunID = "Golden-Run" }},
		{"run id with slash", func(s *HandoffSpec) { s.RunID = "a/b" }},
		{"run id too long", func(s *HandoffSpec) { s.RunID = strings.Repeat("a", 33) }},
		{"zero workspace size", func(s *HandoffSpec) { s.WorkspaceSizeMB = 0 }},
		{"missing launch class", func(s *HandoffSpec) { s.Class = "" }},
		{"review launch class", func(s *HandoffSpec) { s.Class = LaunchReview }},
		{"build cache on blank seed", func(s *HandoffSpec) {
			s.BuildCache = buildCacheSourceFunc(func(context.Context, string) (domain.Digest, error) { return "", nil })
		}},
		{"build cache on conformance launch", func(s *HandoffSpec) {
			s.Class = LaunchConformance
			s.Seed = WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/tmp/seed", Base: testBaseRevision()}
			s.BuildCache = buildCacheSourceFunc(func(context.Context, string) (domain.Digest, error) { return "", nil })
		}},
		{"unsized launch", func(s *HandoffSpec) { s.Size = ContainerSize{} }},
		{"launch without memory", func(s *HandoffSpec) { s.Size.MemoryMiB = 0 }},
		{"missing agent image", func(s *HandoffSpec) { s.Agent.Image = "" }},
		{"unpinned agent image", func(s *HandoffSpec) { s.Agent.Image = "example.test/agent:latest" }},
		{"short agent digest", func(s *HandoffSpec) { s.Agent.Image = "example.test/agent@sha256:abc" }},
		{"missing agent command", func(s *HandoffSpec) { s.Agent.Command = nil }},
		{"missing egress profile", func(s *HandoffSpec) { s.Agent.EgressProfile = "" }},
		{"unenforceable wider egress profile", func(s *HandoffSpec) { s.Agent.EgressProfile = domain.EgressProviderWebRead }},
		{"registry hosts under provider_only", func(s *HandoffSpec) {
			s.RegistryHosts = []string{"registry.npmjs.org"}
		}},
		{"provider_registry without registry hosts", func(s *HandoffSpec) {
			s.Agent.EgressProfile = domain.EgressProviderRegistry
		}},
		{"provider_registry with unsorted registry hosts", func(s *HandoffSpec) {
			s.Agent.EgressProfile = domain.EgressProviderRegistry
			s.RegistryHosts = []string{"registry.npmjs.org", "proxy.golang.org"}
		}},
		{"provider_registry with a reserved registry host", func(s *HandoffSpec) {
			s.Agent.EgressProfile = domain.EgressProviderRegistry
			s.RegistryHosts = []string{"registry.internal"}
		}},
		{"provider_registry with a registry authority", func(s *HandoffSpec) {
			s.Agent.EgressProfile = domain.EgressProviderRegistry
			s.RegistryHosts = []string{"registry.npmjs.org:443"}
		}},
		{"missing launch state", func(s *HandoffSpec) { s.Agent.LaunchState = "" }},
		{"unknown launch state", func(s *HandoffSpec) { s.Agent.LaunchState = "shared" }},
		{"workspace repository instructions", func(s *HandoffSpec) {
			s.Agent.InstructionPolicy.RepositorySource = "workspace"
		}},
		{"missing invocation boundary", func(s *HandoffSpec) {
			s.Agent.InstructionPolicy.Boundaries = s.Agent.InstructionPolicy.Boundaries[:2]
		}},
		{"repeated invocation boundary", func(s *HandoffSpec) {
			s.Agent.InstructionPolicy.Boundaries[2] = InvocationStartup
		}},
		{"unknown invocation boundary", func(s *HandoffSpec) {
			s.Agent.InstructionPolicy.Boundaries[2] = "fork"
		}},
		{"unsupported instruction vendor", func(s *HandoffSpec) {
			s.Agent.VendorInstructions.Vendor = domain.AgentVendorCodex
			s.Agent.VendorInstructions.Delivery = domain.VendorInstructionDeliveryAppendFile
		}},
		{"antigravity instructions on the writer path", func(s *HandoffSpec) {
			s.Agent.VendorInstructions.Vendor = domain.AgentVendorAntigravity
			s.Agent.VendorInstructions.Delivery = domain.VendorInstructionDeliveryAppendFile
		}},
		{"replace-authority instruction binding", func(s *HandoffSpec) {
			s.Agent.VendorInstructions.Delivery = "instructions_key"
		}},
		{"absent instructions with digest", func(s *HandoffSpec) {
			s.Agent.VendorInstructions.Digest = domain.Digest(
				"sha256:" + strings.Repeat("a", 64),
			)
		}},
		{"present instructions without digest", func(s *HandoffSpec) {
			s.Agent.VendorInstructions.Present = true
			s.Agent.VendorInstructions.Body = []byte("instructions")
		}},
		{"instruction digest mismatch", func(s *HandoffSpec) {
			s.Agent.VendorInstructions.Present = true
			s.Agent.VendorInstructions.Digest = domain.Digest(
				"sha256:" + strings.Repeat("a", 64),
			)
			s.Agent.VendorInstructions.Body = []byte("instructions")
		}},
		{"oversized instructions", func(s *HandoffSpec) {
			s.Agent.VendorInstructions.Present = true
			s.Agent.VendorInstructions.Digest = domain.Digest(
				"sha256:" + strings.Repeat("a", 64),
			)
			s.Agent.VendorInstructions.Body = make(
				[]byte, domain.MaxVendorInstructionBytes+1,
			)
		}},
		{"unset seed mode", func(s *HandoffSpec) { s.Seed = WorkspaceSeed{} }},
		{"unknown seed mode", func(s *HandoffSpec) { s.Seed = WorkspaceSeed{Mode: SeedMode("copy")} }},
		{"writable mount without lease", func(s *HandoffSpec) {
			s.Agent.CredentialMounts[0].Writable = true
		}},
		{"missing credential manifest", func(s *HandoffSpec) {
			s.Agent.CredentialMounts[0].Manifest = ""
		}},
		{"unknown credential manifest", func(s *HandoffSpec) {
			s.Agent.CredentialMounts[0].Manifest = "anything"
		}},
		{"writable setup token", func(s *HandoffSpec) {
			s.Agent.CredentialMounts[0].Manifest = CredentialManifestSetupToken
			s.Agent.CredentialMounts[0].Writable = true
			s.AuthStoreLease = &AuthStoreLeaseClaim{AuthIdentityID: "id", Holder: "holder"}
		}},
		{"lease with empty identity", func(s *HandoffSpec) {
			s.Agent.CredentialMounts[0].Writable = true
			s.AuthStoreLease = &AuthStoreLeaseClaim{Holder: "holder"}
		}},
		{"lease with empty holder", func(s *HandoffSpec) {
			s.Agent.CredentialMounts[0].Writable = true
			s.AuthStoreLease = &AuthStoreLeaseClaim{AuthIdentityID: "id"}
		}},
		{"lease with two writable mounts", func(s *HandoffSpec) {
			s.Agent.CredentialMounts[0].Writable = true
			s.Agent.CredentialMounts = append(s.Agent.CredentialMounts,
				CredentialMount{
					Volume: "second-cred", Target: "/second",
					Manifest: CredentialManifestOpaque, Writable: true,
				})
			s.AuthStoreLease = &AuthStoreLeaseClaim{AuthIdentityID: "id", Holder: "holder"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := testHandoffSpec()
			tc.mutate(&s)
			if err := s.validate(); !errors.Is(err, ErrInvalidHandoffSpec) {
				t.Errorf("validate() = %v, want ErrInvalidHandoffSpec", err)
			}
		})
	}
}

func testRegistryHandoffSpec() HandoffSpec {
	hs := testHandoffSpec()
	hs.Agent.EgressProfile = domain.EgressProviderRegistry
	hs.RegistryHosts = []string{"proxy.golang.org", "registry.npmjs.org"}
	return hs
}

func TestHandoffSpecValidateProviderRegistry(t *testing.T) {
	t.Parallel()
	if err := testRegistryHandoffSpec().validate(); err != nil {
		t.Fatalf("provider_registry fixture: validate() = %v, want nil", err)
	}
}

func TestLaunchStatePolicyEnum(t *testing.T) {
	t.Parallel()
	for _, policy := range AllLaunchStatePolicies {
		if !policy.valid() {
			t.Errorf("registered launch-state policy %q reports invalid", policy)
		}
	}
	if LaunchStatePolicy("").valid() {
		t.Error("zero launch-state policy reports valid")
	}
}

func TestRepositoryInstructionBasePinsEveryInvocationBoundary(t *testing.T) {
	t.Parallel()
	spec := testHandoffSpec()
	spec.Seed = WorkspaceSeed{
		Mode:      SeedBaseCheckout,
		SourceDir: "/trusted/base",
		Base:      testBaseRevision(),
	}
	for _, boundary := range AllInvocationBoundaries {
		got, err := spec.RepositoryInstructionBase(boundary)
		if err != nil {
			t.Fatalf("RepositoryInstructionBase(%s) = %v, want exact base", boundary, err)
		}
		if got != spec.Seed.Base {
			t.Errorf("RepositoryInstructionBase(%s) = %+v, want %+v",
				boundary, got, spec.Seed.Base)
		}
	}

	poisoned := spec
	poisoned.Agent.InstructionPolicy.RepositorySource = "workspace"
	for _, boundary := range AllInvocationBoundaries {
		if _, err := poisoned.RepositoryInstructionBase(boundary); err == nil {
			t.Errorf("RepositoryInstructionBase(%s) accepted writable-workspace authority", boundary)
		}
	}
	if _, err := spec.RepositoryInstructionBase("fork"); err == nil {
		t.Error("RepositoryInstructionBase accepted an undeclared child shape")
	}
}

func TestVerifyInstructionProofFailsClosed(t *testing.T) {
	t.Parallel()
	const nonce = "00000000000000000000000000000000"
	body := []byte("host instructions\n")
	sum := sha256.Sum256(body)
	present := VendorInstructions{
		Vendor:  domain.AgentVendorClaude,
		Present: true,
		Digest:  domain.Digest(fmt.Sprintf("sha256:%x", sum)),
		Body:    body,
	}
	valid := instructionProofFor(nonce, body, true)
	if err := verifyInstructionProof(valid, nonce, present); err != nil {
		t.Fatalf("verifyInstructionProof(valid) = %v, want nil", err)
	}
	if err := verifyInstructionProof(
		instructionProofFor(nonce, nil, true),
		nonce,
		VendorInstructions{Vendor: domain.AgentVendorClaude},
	); err != nil {
		t.Fatalf("verifyInstructionProof(absent) = %v, want nil", err)
	}

	cases := [][]byte{
		setProofValue(valid, "nonce", strings.Repeat("f", 32)),
		setProofValue(valid, "digest", strings.Repeat("0", 64)),
		setProofValue(valid, "contents", "dirty"),
		append(slices.Clone(valid), []byte("neighbor=settings.json\n")...),
		append(slices.Clone(valid), []byte("digest="+strings.Repeat("0", 64)+"\n")...),
		[]byte("not-key-value\n"),
	}
	for i, proof := range cases {
		if err := verifyInstructionProof(proof, nonce, present); err == nil {
			t.Errorf("verifyInstructionProof(corrupt case %d) = nil", i)
		}
	}
}

func TestInstructionSeederPublishesAWriterReadableBundle(t *testing.T) {
	t.Parallel()
	script := strings.Join(instructionSeederCommand(Config{}.withDefaults()), " ")
	root := shellQuote(instructionVolumeTarget)
	quoted := shellQuote(instructionVolumeTarget + "/" + instructionFileName)
	for _, required := range []string{"chown 0:0 " + root, "chmod 0755 " + root} {
		if !strings.Contains(script, required) {
			t.Errorf("instruction seeder never makes its root traversable: missing %q", required)
		}
	}
	if !strings.Contains(script, "chmod 0644 "+quoted) {
		t.Errorf("instruction seeder never relaxes the bundle mode: %s", script)
	}
	if strings.Index(script, "cp -a") > strings.Index(script, "chmod 0644") {
		t.Error("instruction seeder chmods before cp -a restores the 0600 mode")
	}
	observer := instructionObserverScript("nonce")
	if !strings.Contains(observer, `"$(stat -c '%a:%u:%g' `+root) ||
		!strings.Contains(observer, `" = '755:0:0'`) {
		t.Error("instruction observer does not attest the traversable root metadata")
	}
}

func TestNamesFor(t *testing.T) {
	t.Parallel()
	n := namesFor("run-1")
	want := handoffNames{
		Prompt:              "freeside-handoff-run-1-prompt",
		PromptSeeder:        "freeside-handoff-run-1-prompt-seed",
		PromptObserver:      "freeside-handoff-run-1-prompt-check",
		Inputs:              "freeside-handoff-run-1-inputs",
		InputsSeeder:        "freeside-handoff-run-1-inputs-seed",
		InputsObserver:      "freeside-handoff-run-1-inputs-check",
		Workspace:           "freeside-handoff-run-1-ws",
		BuildCache:          "freeside-handoff-run-1-gocache",
		BuildCacheSeeder:    "freeside-handoff-run-1-gocache-seed",
		LiveRead:            "freeside-handoff-run-1-live-read",
		LiveReadSeeder:      "freeside-handoff-run-1-live-read-seed",
		Instructions:        "freeside-handoff-run-1-ins",
		ConfigRoot:          "freeside-handoff-run-1-cfg",
		Continuity:          "freeside-handoff-run-1-projects",
		SessionScratch:      "freeside-handoff-run-1-session-env",
		Seeder:              "freeside-handoff-run-1-seeder",
		Observer:            "freeside-handoff-run-1-observer",
		InstructionSeeder:   "freeside-handoff-run-1-ins-seed",
		InstructionObserver: "freeside-handoff-run-1-ins-check",
		ConfigRootSeeder:    "freeside-handoff-run-1-cfg-seed",
		ConfigRootObserver:  "freeside-handoff-run-1-cfg-check",
		ContinuityObserver:  "freeside-handoff-run-1-projects-check",
		ScratchObserver:     "freeside-handoff-run-1-sess-check",
		WriterObserver:      "freeside-handoff-run-1-writer-check",
		CredObsPre:          "freeside-handoff-run-1-cred-pre",
		CredObsPost:         "freeside-handoff-run-1-cred-post",
		Agent:               "freeside-handoff-run-1-agent",
		Exporter:            "freeside-handoff-run-1-exporter",
		Network:             "freeside-handoff-run-1-egress",
	}
	if n != want {
		t.Errorf("namesFor(run-1) = %+v, want %+v", n, want)
	}
	if got := WorkspaceRef("run-1"); got != want.Workspace {
		t.Errorf("WorkspaceRef(run-1) = %q, want %q", got, want.Workspace)
	}
}

func TestPreJobResourceNamesForInvocation(t *testing.T) {
	t.Parallel()
	invocationID := domain.InvocationID("inv-implement")
	if got, want := PreJobRunIDForInvocation(invocationID), "5f800d2395e91a5e"; got != want {
		t.Fatalf("PreJobRunIDForInvocation() = %q, want %q", got, want)
	}
	if got, want := PreJobContainerNameForInvocation(invocationID),
		"freeside-ward-conf-5f800d2395e91a5e-prejob"; got != want {
		t.Fatalf("PreJobContainerNameForInvocation() = %q, want %q", got, want)
	}
}

func TestNamesForFitsRuntimeIDLimit(t *testing.T) {
	t.Parallel()
	longest := "a" + strings.Repeat("b", 31)
	if !runIDPattern.MatchString(longest) {
		t.Fatalf("fixture run ID %q is not a valid run ID", longest)
	}
	n := namesFor(longest)
	for role, name := range map[string]string{
		"workspace": n.Workspace, "build-cache": n.BuildCache,
		"build-cache-seeder": n.BuildCacheSeeder,
		"live-read":          n.LiveRead,
		"live-read-seeder":   n.LiveReadSeeder,
		"instructions":       n.Instructions,
		"config-root":        n.ConfigRoot, "continuity": n.Continuity,
		"session-scratch": n.SessionScratch,
		"seeder":          n.Seeder, "observer": n.Observer,
		"instruction-seeder":   n.InstructionSeeder,
		"instruction-observer": n.InstructionObserver,
		"config-root-seeder":   n.ConfigRootSeeder,
		"config-root-observer": n.ConfigRootObserver,
		"continuity-observer":  n.ContinuityObserver,
		"scratch-observer":     n.ScratchObserver,
		"cred-pre":             n.CredObsPre, "cred-post": n.CredObsPost,
		"writer-observer": n.WriterObserver, "agent": n.Agent,
		"exporter": n.Exporter, "network": n.Network,
	} {
		if len(name) > appleContainerIDLimit {
			t.Errorf("%s name %q is %d bytes, over the runtime's %d-byte limit", role, name, len(name), appleContainerIDLimit)
		}
	}
}

func TestExporterSpecGolden(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	spec := buildExporterSpec(cfg, hs, namesFor(hs.RunID), testOwnershipLabel())
	got, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatalf("marshal exporter spec: %v", err)
	}
	golden.Assert(t, "exporter-spec", append(got, '\n'))
}

func TestSeederSpecGolden(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	spec := buildSeederSpec(cfg, hs, namesFor(hs.RunID), testOwnershipLabel())
	got, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatalf("marshal seeder spec: %v", err)
	}
	golden.Assert(t, "seeder-spec", append(got, '\n'))
}

func TestObserverSpecGolden(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	spec := buildObserverSpec(cfg, hs, namesFor(hs.RunID), testOwnershipLabel())
	got, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatalf("marshal observer spec: %v", err)
	}
	golden.Assert(t, "observer-spec", append(got, '\n'))
}

func TestObserverSpecReadsOnly(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	spec := buildObserverSpec(cfg, hs, names, testOwnershipLabel())

	if len(spec.Mounts) != 1 {
		t.Fatalf("Mounts = %+v, want exactly the workspace", spec.Mounts)
	}
	if !spec.Mounts[0].ReadOnly {
		t.Error("observer workspace mount is read-write; it must be read-only")
	}
	if spec.Mounts[0].Source != names.Workspace {
		t.Errorf("observer mounts %q, want the workspace %q", spec.Mounts[0].Source, names.Workspace)
	}
	if spec.Name == names.Seeder {
		t.Error("observer and seeder share a name; the attestation must come from a different VM")
	}
	if !spec.NetworkDisabled || len(spec.Env) != 0 {
		t.Errorf("observer is not credential-free and network-free: env=%q networkDisabled=%v", spec.Env, spec.NetworkDisabled)
	}
	if !strings.Contains(observerScript(cfg, testOwnershipLabel().Value), testOwnershipLabel().Value) {
		t.Error("observer script does not carry this invocation's nonce")
	}
}

func TestObserverScriptCreatesProofParent(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.BaseProofPath = "/proof/nested/base.txt"
	script := observerScript(cfg, testOwnershipLabel().Value)
	if !strings.Contains(script, "mkdir -p '/proof/nested'") {
		t.Errorf("observer script does not create the proof's parent directory:\n%s", script)
	}
	if root := observerScript(testConfig(), testOwnershipLabel().Value); strings.Contains(root, "mkdir -p") {
		t.Errorf("observer script creates a directory for a root-level proof path:\n%s", root)
	}
}

func TestObserverGitScriptComparesAgainstCommit(t *testing.T) {
	t.Parallel()
	runWith := func(t *testing.T, checkout string, env []string) (string, string, string) {
		t.Helper()
		scratch := t.TempDir()
		script := "h=\"$(cat " + shellQuote(filepath.Join(checkout, ".git", "HEAD")) + ")\"; " +
			"d=yes; s=none; w=error; r=error; " +
			observerGitScript(checkout, filepath.Join(scratch, "git"), false) +
			"printf '%s\\n%s\\n%s\\n' \"$s\" \"$w\" \"$r\""
		shell := "sh"
		if dash, err := osexec.LookPath("dash"); err == nil {
			shell = dash
		}
		cmd := osexec.Command(shell, "-c", script) //nolint:gosec // fixed shell and test-owned script
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("observer git script: %v: %s", err, out)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) != 3 {
			t.Fatalf("observer git output = %q, want sha, worktree state, and replacement state", out)
		}
		return lines[0], lines[1], lines[2]
	}
	run := func(t *testing.T, checkout string) (string, string, string) {
		t.Helper()
		return runWith(t, checkout, scrubbedLiveGitEnv())
	}

	root := t.TempDir()
	checkout := initLiveSeedCheckout(t, root)
	if err := os.WriteFile(filepath.Join(checkout, ".gitignore"), []byte("ignored.txt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".gitattributes"), []byte("README.md text eol=crlf\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "README.md"), []byte("clean\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "tab\tname.txt"), []byte("literal tab path\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"foo", `"foo"`} {
		if err := os.WriteFile(filepath.Join(checkout, name), []byte("same blob\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	base := commitLiveSeedCheckout(t, checkout)
	if sha, state, replacements := run(t, checkout); sha != base.BaseSHA || state != "clean" || replacements != "absent" {
		t.Fatalf("clean checkout = (%q, %q, %q), want (%q, clean, absent)", sha, state, replacements, base.BaseSHA)
	}
	if err := os.WriteFile(filepath.Join(root, ".DS_Store"), []byte("beside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, state, _ := run(t, checkout); state != "clean" {
		t.Errorf("metadata beside checkout reported %q, want clean", state)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".DS_Store"), []byte("inside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, state, _ := run(t, checkout); state != "dirty" {
		t.Errorf("metadata inside checkout reported %q, want dirty", state)
	}
	if err := os.Remove(filepath.Join(checkout, ".DS_Store")); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(checkout, `"foo"`), []byte("dirty quoted path\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, state, _ := run(t, checkout); state != "dirty" {
		t.Errorf("quoted-path edit reported %q, want dirty", state)
	}
	if err := os.WriteFile(filepath.Join(checkout, `"foo"`), []byte("same blob\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(checkout, "README.md"), []byte("dirty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rungitLive(t, checkout, "update-index", "--assume-unchanged", "README.md")
	if _, state, _ := run(t, checkout); state != "dirty" {
		t.Errorf("assume-unchanged edit reported %q, want dirty", state)
	}
	rungitLive(t, checkout, "update-index", "--no-assume-unchanged", "README.md")
	if err := os.WriteFile(filepath.Join(checkout, "README.md"), []byte("clean\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "README.md"), []byte("clean\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, state, _ := run(t, checkout); state != "dirty" {
		t.Errorf("attribute-normalized CRLF bytes reported %q, want dirty", state)
	}
	if err := os.WriteFile(filepath.Join(checkout, "README.md"), []byte("clean\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rungitLive(t, checkout, "config", "core.filemode", "false")
	//nolint:gosec // the executable bit is the property under test
	if err := os.Chmod(filepath.Join(checkout, "README.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, state, _ := run(t, checkout); state != "dirty" {
		t.Errorf("mode-only edit under core.filemode=false reported %q, want dirty", state)
	}
	if err := os.Chmod(filepath.Join(checkout, "README.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "ignored.txt"), []byte("extra\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, state, _ := run(t, checkout); state != "dirty" {
		t.Errorf("ignored extra file reported %q, want dirty", state)
	}
	if err := os.Remove(filepath.Join(checkout, "ignored.txt")); err != nil {
		t.Fatal(err)
	}
	tree := strings.TrimSpace(rungitLive(t, checkout, "rev-parse", "HEAD^{tree}"))
	replacement := strings.TrimSpace(rungitLive(t, checkout, "commit-tree", tree, "-m", "replacement"))
	rungitLive(t, checkout, "replace", base.BaseSHA, replacement)
	if _, state, replacements := run(t, checkout); state != "error" || replacements != "present" {
		t.Errorf("replacement metadata = (%q, %q), want (error, present)", state, replacements)
	}
	rungitLive(t, checkout, "replace", "-d", base.BaseSHA)
	if err := os.WriteFile(filepath.Join(checkout, ".git", "info", "grafts"), []byte(base.BaseSHA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, state, replacements := run(t, checkout); state != "error" || replacements != "present" {
		t.Errorf("legacy graft metadata = (%q, %q), want (error, present)", state, replacements)
	}
	if err := os.Remove(filepath.Join(checkout, ".git", "info", "grafts")); err != nil {
		t.Fatal(err)
	}
	rungitLive(t, checkout, "tag", "-a", "tag-object-head", "-m", "tag object head")
	tagObject := strings.TrimSpace(rungitLive(t, checkout, "rev-parse", "refs/tags/tag-object-head"))
	if err := os.WriteFile(filepath.Join(checkout, ".git", "HEAD"), []byte(tagObject+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sha, state, replacements := run(t, checkout); sha != base.BaseSHA || state != "error" || replacements != "error" {
		t.Errorf("tag-object HEAD = (%q, %q, %q), want (%q, error, error)", sha, state, replacements, base.BaseSHA)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".git", "HEAD"), []byte(base.BaseSHA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	empty := initLiveSeedCheckout(t, t.TempDir())
	emptyBase := commitLiveSeedCheckout(t, empty)
	if sha, state, replacements := run(t, empty); sha != emptyBase.BaseSHA || state != "clean" || replacements != "absent" {
		t.Errorf("empty commit = (%q, %q, %q), want (%q, clean, absent)", sha, state, replacements, emptyBase.BaseSHA)
	}

	stubBin := t.TempDir()
	execfixture.Write(t, filepath.Join(stubBin, "git"), []byte("#!/bin/sh\nexit 127\n"), 0o755)
	env := scrubbedLiveGitEnv()
	for i, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			env[i] = "PATH=" + stubBin + string(os.PathListSeparator) + strings.TrimPrefix(entry, "PATH=")
		}
	}
	if sha, state, replacements := runWith(t, empty, env); sha != "none" || state != "error" || replacements != "error" {
		t.Errorf("git-less guest = (%q, %q, %q), want (none, error, error)", sha, state, replacements)
	}
}

func TestSeederSpecShape(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	spec := buildSeederSpec(cfg, hs, names, testOwnershipLabel())

	if spec.Image != cfg.ExporterImage {
		t.Errorf("Image = %q, want the pinned exporter image %q", spec.Image, cfg.ExporterImage)
	}
	if !spec.NetworkDisabled {
		t.Error("seeder is not network-disabled")
	}
	if len(spec.Env) != 0 {
		t.Errorf("Env = %q, want none", spec.Env)
	}
	if len(spec.Mounts) != 1 {
		t.Fatalf("Mounts = %+v, want exactly the workspace", spec.Mounts)
	}
	m := spec.Mounts[0]
	if m.Type != MountVolume || m.Source != names.Workspace || m.Target != cfg.WorkspaceTarget {
		t.Errorf("mount = %+v, want the workspace volume at %q", m, cfg.WorkspaceTarget)
	}
	if m.ReadOnly {
		t.Error("seeder workspace mount is read-only; it must be read-write to place the checkout")
	}
	script := seederScript(cfg)
	for _, inside := range []string{cfg.WorkspaceTarget + "/.git", cfg.WorkspaceTarget + "/seed"} {
		if strings.Contains(script, inside) {
			t.Errorf("seeder script references %q inside the workspace mount", inside)
		}
	}
	for _, want := range []string{cfg.SeedStageDir, cfg.SeedReadyDir, cfg.WorkspaceTarget} {
		if !strings.Contains(script, want) {
			t.Errorf("seeder script does not reference %q", want)
		}
	}
	if got := seederGuestBudget(cfg.SeedTimeout); got <= 2*cfg.SeedTimeout {
		t.Errorf("seeder guest budget %s does not exceed the two host copy budgets (%s)", got, 2*cfg.SeedTimeout)
	}
}

func TestSeederScriptBudgetSurvivesSubsecondTimeouts(t *testing.T) {
	t.Parallel()
	for _, seedTimeout := range []time.Duration{
		100 * time.Millisecond, 600 * time.Millisecond, 1500 * time.Millisecond,
		time.Second, 5 * time.Minute,
	} {
		cfg := testConfig()
		cfg.SeedTimeout = seedTimeout
		ticks := seederScriptTicks(cfg)
		copies := 2 * seedTimeout
		if got := time.Duration(ticks) * time.Second; got < copies {
			t.Errorf("SeedTimeout %s: guest budget %s is under the two host copy budgets (%s)",
				seedTimeout, got, copies)
		}
	}
}

func TestBuildAgentSpec(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	spec := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", false)

	if spec.Name != names.Agent {
		t.Errorf("Name = %q, want %q", spec.Name, names.Agent)
	}
	if len(spec.Mounts) != 4 {
		t.Fatalf("len(Mounts) = %d, want 4", len(spec.Mounts))
	}
	ws := spec.Mounts[0]
	if ws.Source != names.Workspace || ws.Target != cfg.WorkspaceTarget || ws.ReadOnly {
		t.Errorf("workspace mount = %+v, want %q rw at %q", ws, names.Workspace, cfg.WorkspaceTarget)
	}
	cred := spec.Mounts[1]
	if cred.Source != "provider-cred" || cred.Target != "/credentials" || !cred.ReadOnly {
		t.Errorf("credential mount = %+v, want provider-cred ro at /credentials", cred)
	}
	instructions := spec.Mounts[2]
	if instructions.Source != names.Instructions ||
		instructions.Target != claudeInstructionMountTarget ||
		!instructions.ReadOnly {
		t.Errorf("instruction mount = %+v, want %q ro at %q",
			instructions, names.Instructions, claudeInstructionMountTarget)
	}
	liveRead := spec.Mounts[3]
	if liveRead.Source != names.LiveRead ||
		liveRead.Target != LiveReadMountTarget ||
		!liveRead.ReadOnly {
		t.Errorf("live-read mount = %+v, want %q ro at %q",
			liveRead, names.LiveRead, LiveReadMountTarget)
	}
	if err := validateAgentSpec(cfg, spec, names, "", false, hs.Agent.LaunchState, false, false, false); err != nil {
		t.Errorf("validateAgentSpec(generated) = %v, want nil", err)
	}
}

func testLeasedHandoffSpec() HandoffSpec {
	hs := testHandoffSpec()
	hs.Agent.CredentialMounts[0].Writable = true
	hs.AuthStoreLease = &AuthStoreLeaseClaim{
		AuthIdentityID: "identity-fixture",
		Holder:         "holder-fixture",
	}
	return hs
}

func TestBuildAgentSpecLeasedWritableMount(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testLeasedHandoffSpec()
	hs.Agent.CredentialMounts = append(hs.Agent.CredentialMounts,
		CredentialMount{
			Volume: "other-cred", Target: "/other-credentials",
			Manifest: CredentialManifestOpaque,
		})
	if err := hs.validate(); err != nil {
		t.Fatalf("leased fixture: validate() = %v, want nil", err)
	}
	names := namesFor(hs.RunID)
	spec := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", false)

	if len(spec.Mounts) != 5 {
		t.Fatalf("len(Mounts) = %d, want 5", len(spec.Mounts))
	}
	if leased := spec.Mounts[1]; leased.ReadOnly {
		t.Errorf("leased credential mount = %+v, want read-write", leased)
	}
	if other := spec.Mounts[2]; !other.ReadOnly {
		t.Errorf("non-leased credential mount = %+v, want read-only", other)
	}
	if instructions := spec.Mounts[3]; !instructions.ReadOnly {
		t.Errorf("instruction mount = %+v, want read-only", instructions)
	}
	if liveRead := spec.Mounts[4]; liveRead.Source != names.LiveRead ||
		liveRead.Target != LiveReadMountTarget || !liveRead.ReadOnly {
		t.Errorf("live-read mount = %+v, want %q ro at %q", liveRead, names.LiveRead, LiveReadMountTarget)
	}
	if got, want := hs.writableCredentialTarget(), "/credentials"; got != want {
		t.Errorf("writableCredentialTarget() = %q, want %q", got, want)
	}
	if err := validateAgentSpec(
		cfg, spec, names, hs.writableCredentialTarget(), true, hs.Agent.LaunchState, false, false, false,
	); err != nil {
		t.Errorf("validateAgentSpec(generated leased) = %v, want nil", err)
	}
}

func TestCredObserverSpecGolden(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testLeasedHandoffSpec()
	names := namesFor(hs.RunID)
	spec := buildCredentialObserverSpec(cfg, hs, names.CredObsPre, testOwnershipLabel())
	got, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatalf("marshal credential observer spec: %v", err)
	}
	golden.Assert(t, "cred-observer-spec", append(got, '\n'))
}

func TestCredObserverSpecReadsOnly(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testLeasedHandoffSpec()
	names := namesFor(hs.RunID)
	spec := buildCredentialObserverSpec(cfg, hs, names.CredObsPost, testOwnershipLabel())

	if len(spec.Mounts) != 1 {
		t.Fatalf("Mounts = %+v, want exactly the leased volume", spec.Mounts)
	}
	m := spec.Mounts[0]
	if !m.ReadOnly {
		t.Error("credential observer mount is read-write; it must be read-only")
	}
	if m.Source != "provider-cred" || m.Target != "/credentials" {
		t.Errorf("credential observer mounts %q at %q, want the leased volume at its target", m.Source, m.Target)
	}
	if !spec.NetworkDisabled || len(spec.Env) != 0 {
		t.Errorf("credential observer is not credential-free and network-free: env=%q networkDisabled=%v",
			spec.Env, spec.NetworkDisabled)
	}
}

func TestCredObserverScriptAttestsSymlinks(t *testing.T) {
	t.Parallel()
	shell := "sh"
	if dash, err := osexec.LookPath("dash"); err == nil {
		shell = dash
	}
	cfg := testConfig()
	digest := func(t *testing.T, store string) string {
		t.Helper()
		cfg.CredProofPath = filepath.Join(t.TempDir(), "proof.txt")
		script := credObserverScript(
			cfg,
			testOwnershipLabel().Value,
			store,
			CredentialManifestOpaque,
		)
		cmd := osexec.Command(shell, "-c", script) //nolint:gosec // fixed shell and test-owned script
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("credential observer script: %v: %s", err, out)
		}
		proof, err := os.ReadFile(cfg.CredProofPath)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(proof)), "\n") {
			if v, ok := strings.CutPrefix(line, credProofTreeKey+"="); ok {
				return v
			}
		}
		t.Fatalf("proof %q carries no %s", proof, credProofTreeKey)
		return ""
	}

	store := t.TempDir()
	if err := os.WriteFile(filepath.Join(store, "token.txt"), []byte("credential-fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := digest(t, store)
	if again := digest(t, store); again != base {
		t.Fatalf("unchanged store digested %q then %q", base, again)
	}

	link := filepath.Join(store, "current")
	if err := os.Symlink("token.txt", link); err != nil {
		t.Fatal(err)
	}
	created := digest(t, store)
	if created == base {
		t.Error("symlink creation left the digest unchanged")
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("rotated.txt", link); err != nil {
		t.Fatal(err)
	}
	retargeted := digest(t, store)
	if retargeted == created {
		t.Error("symlink retarget left the digest unchanged")
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if removed := digest(t, store); removed != base {
		t.Errorf("symlink removal digested %q, want the pre-link digest %q", removed, base)
	}

	fifo := filepath.Join(store, "agent.sock.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	withFifo := digest(t, store)
	if withFifo == base {
		t.Error("FIFO creation left the digest unchanged")
	}
	if err := os.Remove(fifo); err != nil {
		t.Fatal(err)
	}
	if removed := digest(t, store); removed != base {
		t.Errorf("FIFO removal digested %q, want the pre-node digest %q", removed, base)
	}

	if err := os.Chmod(filepath.Join(store, "token.txt"), 0o640); err != nil { //nolint:gosec // fixture mode change is what the pass must detect
		t.Fatal(err)
	}
	remoded := digest(t, store)
	if remoded == base {
		t.Error("a mode change left the digest unchanged")
	}
	if err := os.Chmod(filepath.Join(store, "token.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if restored := digest(t, store); restored != base {
		t.Errorf("mode restoration digested %q, want the original %q", restored, base)
	}

	hard := filepath.Join(store, "token-link.txt")
	if err := os.Link(filepath.Join(store, "token.txt"), hard); err != nil {
		t.Fatal(err)
	}
	linked := digest(t, store)
	if linked == base {
		t.Error("hard-link creation left the digest unchanged")
	}
	if err := os.Remove(hard); err != nil {
		t.Fatal(err)
	}
	if unlinked := digest(t, store); unlinked != base {
		t.Errorf("hard-link removal digested %q, want the original %q", unlinked, base)
	}

	pair := func(src, dst string) {
		t.Helper()
		if err := os.Link(filepath.Join(store, src), filepath.Join(store, dst)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(store, "a"), []byte("same-bytes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "c"), []byte("same-bytes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pair("a", "b")
	pair("c", "d")
	paired := digest(t, store)
	for _, name := range []string{"b", "d"} {
		if err := os.Remove(filepath.Join(store, name)); err != nil {
			t.Fatal(err)
		}
	}
	pair("a", "d")
	pair("c", "b")
	if relinked := digest(t, store); relinked == paired {
		t.Error("a count-preserving relinking left the digest unchanged")
	}
}

func TestAgentSpecLeasedGolden(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testLeasedHandoffSpec()
	spec := buildAgentSpec(cfg, hs, namesFor(hs.RunID), testOwnershipLabel(), "http://127.0.0.1:12345", false)
	got, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatalf("marshal leased agent spec: %v", err)
	}
	golden.Assert(t, "agent-spec-leased", append(got, '\n'))
}

func specClaimsShell() string {
	if dash, err := osexec.LookPath("dash"); err == nil {
		return dash
	}
	return "sh"
}

func specClaimsParseProof(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	fields := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("proof line %q is not key=value", line)
		}
		fields[key] = value
	}
	return fields
}

func specClaimsRunObserver(t *testing.T, workspace string) ([]byte, map[string]string) {
	t.Helper()
	cfg := testConfig()
	cfg.WorkspaceTarget = workspace
	cfg.BaseProofPath = filepath.Join(t.TempDir(), "base-proof.txt")
	cmd := osexec.Command(specClaimsShell(), "-c", observerScript(cfg, testOwnershipLabel().Value)) //nolint:gosec // fixed shell and test-owned script
	cmd.Env = scrubbedLiveGitEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("observer script: %v: %s", err, out)
	}
	raw, err := os.ReadFile(cfg.BaseProofPath)
	if err != nil {
		t.Fatalf("observer wrote no proof: %v", err)
	}
	return raw, specClaimsParseProof(t, raw)
}

func specClaimsStagedCheckout(t *testing.T) (snapshot, digest string, base domain.BaseRevision) {
	t.Helper()
	root := t.TempDir()
	dir := initLiveSeedCheckout(t, root)
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("tracked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tools"), 0o700); err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, filepath.Join(dir, "tools", "run.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o700)
	base = commitLiveSeedCheckout(t, dir)
	cfg := testConfig()
	cfg.SeedRoot = root
	snapshot = t.TempDir()
	digest, err := stageSeedSource(cfg, dir, base.Repo, base.RepositoryID, snapshot)
	if err != nil {
		t.Fatalf("stageSeedSource = %v", err)
	}
	return snapshot, digest, base
}

func TestObserverTreeDigestMatchesTheHostDigestBecauseTheGateComparesThem(t *testing.T) {
	t.Parallel()
	snapshot, digest, base := specClaimsStagedCheckout(t)
	raw, _ := specClaimsRunObserver(t, snapshot)
	sha, err := verifyBaseProof(raw, testOwnershipLabel().Value, digest, nil)
	if err != nil {
		t.Fatalf("verifyBaseProof(observer proof of the staged tree) = %v, want the base\n%s", err, raw)
	}
	if sha != base.BaseSHA {
		t.Errorf("observed base = %q, want %q", sha, base.BaseSHA)
	}
}

func TestObserverReportsASymlinkPlacedAfterTheHostWalkBecauseTheDigestSkipsIt(t *testing.T) {
	t.Parallel()
	snapshot, _, _ := specClaimsStagedCheckout(t)
	if err := os.Symlink("/etc/hosts", filepath.Join(snapshot, "late-link")); err != nil {
		t.Fatal(err)
	}
	_, proof := specClaimsRunObserver(t, snapshot)
	if proof[baseProofIrregularKey] != "present" {
		t.Errorf("%s = %q with a symlink in the workspace, want present", baseProofIrregularKey, proof[baseProofIrregularKey])
	}
}

func TestObserverTreatsOnlyAFullLowercaseHeadAsDetachedBecauseTheShapeIsTheDetachmentTest(t *testing.T) {
	t.Parallel()
	for name, head := range map[string]string{
		"symbolic ref":   "ref: refs/heads/main\n",
		"uppercase hash": strings.ToUpper(strings.Repeat("ab", 20)) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			snapshot, _, _ := specClaimsStagedCheckout(t)
			if err := os.WriteFile(filepath.Join(snapshot, ".git", "HEAD"), []byte(head), 0o600); err != nil {
				t.Fatal(err)
			}
			_, proof := specClaimsRunObserver(t, snapshot)
			if proof[baseProofDetachedKey] != "no" {
				t.Errorf("%s = %q for HEAD %q, want no", baseProofDetachedKey, proof[baseProofDetachedKey], head)
			}
		})
	}
}

func TestObserverReportsAnUnmaterializedCheckoutDirtyBecauseEveryTrackedPathIsMissing(t *testing.T) {
	t.Parallel()
	snapshot, _, _ := specClaimsStagedCheckout(t)
	for _, tracked := range []string{"README.md", filepath.Join("tools", "run.sh")} {
		if err := os.Remove(filepath.Join(snapshot, tracked)); err != nil {
			t.Fatal(err)
		}
	}
	_, proof := specClaimsRunObserver(t, snapshot)
	if proof[baseProofWorktreeKey] != "dirty" {
		t.Errorf("%s = %q with the tracked files missing, want dirty", baseProofWorktreeKey, proof[baseProofWorktreeKey])
	}
}

func TestObserverWritesAProofForAWorkspaceWithoutACheckoutBecauseEveryBranchReachesTheWrite(t *testing.T) {
	t.Parallel()
	_, proof := specClaimsRunObserver(t, t.TempDir())
	want := map[string]string{
		baseProofGitDirKey:   "absent",
		baseProofDetachedKey: "no",
		baseProofSHAKey:      "none",
		baseProofTreeKey:     "none",
	}
	for key, value := range want {
		if proof[key] != value {
			t.Errorf("%s = %q for an empty workspace, want %q", key, proof[key], value)
		}
	}
}

func specClaimsSeederConfig(t *testing.T) Config {
	t.Helper()
	cfg := testConfig()
	cfg.SeedReadyDir = t.TempDir()
	cfg.SeedStageDir = t.TempDir()
	cfg.WorkspaceTarget = t.TempDir()
	cfg.SeedTimeout = 100 * time.Millisecond
	return cfg
}

func specClaimsRunSeeder(t *testing.T, cfg Config) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := osexec.CommandContext(ctx, specClaimsShell(), "-c", seederScript(cfg)) //nolint:gosec // fixed shell and test-owned script
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("seeder script did not exit within the test bound: %s", out)
	}
	var exitErr *osexec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	if err != nil {
		t.Fatalf("seeder script: %v: %s", err, out)
	}
	return 0
}

func specClaimsMarkReady(t *testing.T, cfg Config) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(cfg.SeedReadyDir, seedReadyFile), []byte("ready\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSeederGivesUpWithoutTheSentinelSoItCannotHoldTheWorkspaceForever(t *testing.T) {
	t.Parallel()
	cfg := specClaimsSeederConfig(t)
	if code := specClaimsRunSeeder(t, cfg); code != 91 {
		t.Errorf("seeder exit = %d without the sentinel, want 91", code)
	}
}

func TestSeederRefusesAStageWithoutAGitDirectoryBecauseOnlyACheckoutMayLand(t *testing.T) {
	t.Parallel()
	cfg := specClaimsSeederConfig(t)
	if err := os.WriteFile(filepath.Join(cfg.SeedStageDir, "partial.txt"), []byte("half\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	specClaimsMarkReady(t, cfg)
	if code := specClaimsRunSeeder(t, cfg); code != 92 {
		t.Errorf("seeder exit = %d for a stage without .git, want 92", code)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceTarget, "partial.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a stage without .git reached the workspace: %v", err)
	}
}

func TestSeederClearsLostFoundBeforeCopyingSoTheWorkspaceHoldsOnlyTheSource(t *testing.T) {
	t.Parallel()
	cfg := specClaimsSeederConfig(t)
	lostFound := filepath.Join(cfg.WorkspaceTarget, lostFoundDir)
	if err := os.MkdirAll(lostFound, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lostFound, "#12"), []byte("orphan\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfg.SeedStageDir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.SeedStageDir, "README.md"), []byte("source\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	specClaimsMarkReady(t, cfg)
	if code := specClaimsRunSeeder(t, cfg); code != 0 {
		t.Fatalf("seeder exit = %d, want 0", code)
	}
	if _, err := os.Lstat(lostFound); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the volume's lost+found survived seeding: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(cfg.WorkspaceTarget, "README.md")); err != nil || string(got) != "source\n" {
		t.Errorf("staged file = %q, %v; want the source bytes", got, err)
	}
}

func specClaimsSetupTokenProof(t *testing.T, store, statOutput string) error {
	t.Helper()
	stub := t.TempDir()
	execfixture.Write(t, filepath.Join(stub, "stat"), []byte("#!/bin/sh\nprintf '%s\\n' "+shellQuote(statOutput)+"\n"), 0o755)
	cfg := testConfig()
	cfg.CredProofPath = filepath.Join(t.TempDir(), "cred-proof.txt")
	nonce := testOwnershipLabel().Value
	cmd := osexec.Command(specClaimsShell(), "-c", credObserverScript(cfg, nonce, store, CredentialManifestSetupToken)) //nolint:gosec // fixed shell and test-owned script
	cmd.Env = append(os.Environ(), "PATH="+stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("credential observer script: %v: %s", err, out)
	}
	raw, err := os.ReadFile(cfg.CredProofPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = verifyCredProof(raw, nonce, CredentialManifestSetupToken)
	return err
}

func TestSetupTokenManifestAdmitsOnlyOneNonemptyRootOwnedReadOnlyTokenFile(t *testing.T) {
	t.Parallel()
	const rootReadOnly = "400:0:0"
	writeStore := func(t *testing.T, token []byte) string {
		t.Helper()
		store := t.TempDir()
		if err := os.WriteFile(filepath.Join(store, "token"), token, 0o400); err != nil {
			t.Fatal(err)
		}
		return store
	}
	if err := specClaimsSetupTokenProof(t, writeStore(t, []byte("token-fixture")), rootReadOnly); err != nil {
		t.Fatalf("a lone nonempty root-owned 0400 token = %v, want admitted", err)
	}

	extra := writeStore(t, []byte("token-fixture"))
	if err := os.WriteFile(filepath.Join(extra, "settings.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("token-fixture"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(linked, "token")); err != nil {
		t.Fatal(err)
	}
	refused := []struct {
		name  string
		store string
		stat  string
	}{
		{"a second entry beside the token", extra, rootReadOnly},
		{"an empty token", writeStore(t, nil), rootReadOnly},
		{"a symlinked token", linked, rootReadOnly},
		{"a token readable by its group", writeStore(t, []byte("token-fixture")), "440:0:0"},
		{"a token owned by another user", writeStore(t, []byte("token-fixture")), "400:1001:0"},
	}
	for _, tc := range refused {
		if err := specClaimsSetupTokenProof(t, tc.store, tc.stat); err == nil {
			t.Errorf("%s: setup-token manifest admitted it", tc.name)
		}
	}
}

func TestRepositoryInstructionBaseRefusesABlankSeedBecauseItHasNoRepositoryAuthority(t *testing.T) {
	t.Parallel()
	hs := testHandoffSpec()
	if _, err := hs.RepositoryInstructionBase(InvocationStartup); !errors.Is(err, ErrInvalidHandoffSpec) {
		t.Errorf("RepositoryInstructionBase(blank seed) = %v, want ErrInvalidHandoffSpec", err)
	}
}

func TestVendorInstructionsFromStageInputsRefusesASnapshotWithoutTheRole(t *testing.T) {
	t.Parallel()
	if _, err := VendorInstructionsFromStageInputs(exec.StageInputs{}); !errors.Is(err, ErrInvalidHandoffSpec) {
		t.Errorf("VendorInstructionsFromStageInputs(no role) = %v, want ErrInvalidHandoffSpec", err)
	}
}

func TestLeasedCredentialAccessorsNameTheReadOnlyIdentityMountUnderAReadHold(t *testing.T) {
	t.Parallel()
	hs := testHandoffSpec()
	hs.AuthStoreLease = &AuthStoreLeaseClaim{AuthIdentityID: "identity-fixture", Holder: "holder-fixture"}
	if err := hs.validate(); err != nil {
		t.Fatalf("read-held fixture: validate() = %v, want nil", err)
	}
	if got := hs.writableCredentialTarget(); got != "" {
		t.Errorf("writableCredentialTarget() = %q under a read hold, want empty", got)
	}
	if got, want := hs.leasedCredentialTarget(), hs.Agent.CredentialMounts[0].Target; got != want {
		t.Errorf("leasedCredentialTarget() = %q, want the read-only identity mount %q", got, want)
	}
	if hs.leasedCredentialWritable() {
		t.Error("leasedCredentialWritable() = true for a read-only identity mount")
	}
}

func TestHandoffDetachesInstructionBodyFromTheCallerBeforeAnyRuntimeObject(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := testHandoffSpec()
	admitted := []byte("# Host working principles\nOnly the admitted bytes.\n")
	callerBody := bytes.Clone(admitted)
	sum := sha256.Sum256(admitted)
	hs.Agent.VendorInstructions = VendorInstructions{
		Vendor:  domain.AgentVendorClaude,
		Present: true,
		Digest:  domain.Digest(fmt.Sprintf("sha256:%x", sum)),
		Body:    callerBody,
	}
	fx.rt.onCreateVolume = func(string) error {
		callerBody[0] = 'X'
		return nil
	}
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	if got := fx.rt.instructionState[namesFor(hs.RunID).Instructions]; !bytes.Equal(got, admitted) {
		t.Errorf("materialized instruction bytes = %q, want the admitted bytes despite the caller's later write", got)
	}
}

func TestHandoffSpecRefusesAnUppercaseImageDigestBecauseThePinIsLowercaseHex(t *testing.T) {
	t.Parallel()
	hs := testHandoffSpec()
	hs.Agent.Image = "example.test/agent@sha256:" + strings.Repeat("A", 64)
	if err := hs.validate(); !errors.Is(err, ErrInvalidHandoffSpec) {
		t.Errorf("validate(uppercase digest) = %v, want ErrInvalidHandoffSpec", err)
	}
}

func TestSplitImageRefKeepsARegistryPortBecauseOnlyTheFinalSegmentCarriesATag(t *testing.T) {
	t.Parallel()
	const digest = "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	name, got, ok := splitImageRef("registry.example:5000/team/agent:3.22@" + digest)
	if !ok || name != "registry.example:5000/team/agent" || got != digest {
		t.Errorf("splitImageRef(port and tag) = (%q, %q, %v), want the port kept and the tag stripped", name, got, ok)
	}
	if sameImage("registry.example:5000/team/agent@"+digest, "registry.example:6000/team/agent@"+digest) {
		t.Error("references on different registry ports compared equal")
	}
}
