package ward

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

type scannerFunc func(ctx context.Context, dir string) error

func (f scannerFunc) Scan(ctx context.Context, dir string) error { return f(ctx, dir) }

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
		"workspace": n.Workspace, "instructions": n.Instructions,
		"config-root": n.ConfigRoot, "continuity": n.Continuity,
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
	spec := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345")

	if spec.Name != names.Agent {
		t.Errorf("Name = %q, want %q", spec.Name, names.Agent)
	}
	if len(spec.Mounts) != 3 {
		t.Fatalf("len(Mounts) = %d, want 3", len(spec.Mounts))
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
	if err := validateAgentSpec(cfg, spec, names, "", false, hs.Agent.LaunchState, false, false); err != nil {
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
	spec := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345")

	if len(spec.Mounts) != 4 {
		t.Fatalf("len(Mounts) = %d, want 4", len(spec.Mounts))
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
	if got, want := hs.writableCredentialTarget(), "/credentials"; got != want {
		t.Errorf("writableCredentialTarget() = %q, want %q", got, want)
	}
	if err := validateAgentSpec(
		cfg, spec, names, hs.writableCredentialTarget(), true, hs.Agent.LaunchState, false, false,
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
	spec := buildAgentSpec(cfg, hs, namesFor(hs.RunID), testOwnershipLabel(), "http://127.0.0.1:12345")
	got, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatalf("marshal leased agent spec: %v", err)
	}
	golden.Assert(t, "agent-spec-leased", append(got, '\n'))
}

func TestRequiredObserverToolsCoversEveryExporterObserverScript(t *testing.T) {
	t.Parallel()
	registry := RequiredObserverTools()
	if sorted := slices.Sorted(slices.Values(registry)); len(slices.Compact(sorted)) != len(registry) {
		t.Errorf("RequiredObserverTools() = %v, want no repeated tool", registry)
	}
	unregistered, unused, err := observerToolGaps(exporterObserverCommands(t), registry)
	if err != nil {
		t.Fatal(err)
	}
	if len(unregistered) != 0 {
		t.Errorf("observer scripts run tools RequiredObserverTools() omits: %v", unregistered)
	}
	if len(unused) != 0 {
		t.Errorf("RequiredObserverTools() lists tools no observer script runs: %v", unused)
	}
}

func TestObserverToolGapsReportsAnUnregisteredToolWhereverTheScriptRunsIt(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, script, want string }{
		{"pipeline", "find . -print | frob", "frob"},
		{"command substitution", `n="$(find . -print | frob)"`, "frob"},
		{"find -exec", `find . -exec frob {} \;`, "frob"},
		{"xargs", "xargs -0 -n 100 frob < list", "frob"},
		{"env", "env -i A=1 frob", "frob"},
		{"nested sh -c", `sh -c 'a=1; frob "$a"'`, "frob"},
		{"every layer at once", `find . -exec sh -c 'printf "%s" "$(env B=2 xargs -r frob)"' sh {} +`, "frob"},
		{"compound commands", "if ! true; then { (umask 077; frob) > out; }; fi", "frob"},
		{"case arm", `case "$x" in a|'b c') frob;; *) ;; esac`, "frob"},
		{"loop body", "for p do frob \"$p\"; done", "frob"},
		{"builtin name run by find -exec", `find . -exec test -f {} \;`, "test"},
		{"builtin name run by xargs", "xargs printf x", "printf"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			unregistered, _, err := observerToolGaps(
				map[string][]string{c.name: {"sh", "-c", c.script}}, RequiredObserverTools(),
			)
			if err != nil {
				t.Fatal(err)
			}
			if got := unregistered[c.name]; !slices.Equal(got, []string{c.want}) {
				t.Errorf("unregistered tools = %v, want [%s]", got, c.want)
			}
		})
	}
}

func TestObserverCommandToolsSkipsBuiltinsAssignmentsRedirectionTargetsAndPatterns(t *testing.T) {
	t.Parallel()
	script := "LC_ALL=C; export LC_ALL; cat=1; printf x > wc 2>/dev/null; [ -f tr ]; " +
		"for head in a b; do :; done; case x in sort) ;; esac; y=$((1+2)); z=${q%% *}; " +
		"GIT_DIR=/g git status"
	got, err := observerCommandTools([]string{"sh", "-c", script})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"git", "sh"}; !slices.Equal(got, want) {
		t.Errorf("observerCommandTools() = %v, want %v", got, want)
	}
}

func TestObserverCommandToolsRefusesACommandItCannotFollow(t *testing.T) {
	t.Parallel()
	for _, script := range []string{
		"eval frob", "exec frob", "command frob", ". ./frob", "x=`frob`", `"$tool" -v`,
		"sh frob.sh", "xargs -0", "find . -exec frob", "cat <<EOF", "printf 'x", "(true",
		"true)", "case x in a) true;;", "env -z frob", "xargs --frob frob",
		"timeout 5 frob", "nice frob", "trap 'frob' EXIT", "x=$(( $(frob) + 1 ))",
	} {
		if tools, err := observerCommandTools([]string{"sh", "-c", script}); err == nil {
			t.Errorf("observerCommandTools(%q) = %v, want an error", script, tools)
		}
	}
}

func exporterObserverCommands(t *testing.T) map[string][]string {
	t.Helper()
	cfg := testConfig()
	cfg.BaseProofPath = "/proof/base.txt"
	cfg.CredProofPath = "/proof/cred.txt"
	hs := testHandoffSpec()
	hs.Agent.OutcomeMarkerPath = "/workspace/.freeside-evidence/.control/writer-outcome"
	hs.Agent.FailureTranscript = &export.EvidenceSource{
		Label: "agent-transcript", MediaType: "application/jsonl",
		Path: ".freeside-evidence/agent-transcript.jsonl", HeadBinding: export.EvidenceHeadIndependent,
		SensitivityClass: export.EvidenceSensitivitySensitive, ProducerInvocationID: "inv-failed",
	}
	names := namesFor(hs.RunID)
	label := testOwnershipLabel()
	review := CodexReviewConfig{WorkspaceTarget: "/workspace/project", ObserverImage: cfg.ExporterImage}
	removed, err := normalizeAntigravityRemovalSet(slices.Clone(antigravityConfigRoots))
	if err != nil {
		t.Fatal(err)
	}
	reviewSpec := func(spec ContainerSpec, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return spec.Command
	}
	stateSpec := func(kind stateManifestKind) []string {
		return buildStateObserverSpec(
			cfg, hs.RunID, hs.Size, names.ConfigRootObserver, names.ConfigRoot, kind, label,
		).Command
	}
	return map[string][]string{
		"base":                   buildObserverSpec(cfg, hs, names, label).Command,
		"base with removal args": {"sh", "-c", observerScriptWith(cfg, label.Value, true)},
		"instruction":            buildInstructionObserverSpec(cfg, hs, names, label).Command,
		"credential opaque": credObserverCommand(
			cfg, label.Value, "/credentials", CredentialManifestOpaque,
		),
		"credential setup token": credObserverCommand(
			cfg, label.Value, "/credentials", CredentialManifestSetupToken,
		),
		"credential integrity":  credIntegrityObserverCommand(cfg, label.Value, "/credentials"),
		"credential token read": credTokenReadObserverCommand(cfg, label.Value, "/credentials"),
		"writer outcome":        buildWriterOutcomeObserverSpec(cfg, hs, names, label).Command,
		"prompt":                buildPromptObserverSpec(cfg, hs, names, label).Command,
		"input":                 buildInputObserverSpec(handoffInputRoles(cfg, hs, names), label).Command,
		"state config root":     stateSpec(stateManifestConfigRoot),
		"state empty":           stateSpec(stateManifestEmpty),
		"codex review shadow": reviewSpec(
			BuildCodexReviewShadowObserverSpec(review, hs.RunID, "review-shadow", label),
		),
		"codex review snapshot": reviewSpec(
			BuildCodexReviewSnapshotObserverSpec(review, hs.RunID, "review-snapshot", label),
		),
		"instruction-only review snapshot": reviewSpec(buildReviewSnapshotObserverSpec(
			antigravityReviewProvider{}, review, hs.RunID, "review-snapshot", label,
		)),
		"codex review workspace": reviewSpec(
			BuildCodexReviewWorkspaceObserverSpec(review, hs.RunID, "review-workspace", label),
		),
		"antigravity review workspace": reviewSpec(buildReviewWorkspaceObserverSpec(
			antigravityReviewProvider{}, review, hs.RunID, "review-workspace", label, removed,
		)),
	}
}

func observerToolGaps(
	commands map[string][]string, registry []string,
) (map[string][]string, []string, error) {
	used := map[string]bool{}
	unregistered := map[string][]string{}
	for name, command := range commands {
		tools, err := observerCommandTools(command)
		if err != nil {
			return nil, nil, fmt.Errorf("%s observer: %w", name, err)
		}
		for _, tool := range tools {
			used[tool] = true
			if !slices.Contains(registry, tool) {
				unregistered[name] = append(unregistered[name], tool)
			}
		}
	}
	var unused []string
	for _, tool := range registry {
		if !used[tool] {
			unused = append(unused, tool)
		}
	}
	return unregistered, unused, nil
}

func observerCommandTools(command []string) ([]string, error) {
	argv := make([]shellWord, len(command))
	for i, arg := range command {
		argv[i] = shellWord{text: arg, literal: len(arg), quoted: true}
	}
	tools := map[string]bool{}
	if err := recordExecutedCommand(argv, tools); err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(tools)), nil
}

var observerShellBuiltins = []string{
	":", "[", "break", "cd", "continue", "echo", "exit", "export", "false", "printf", "pwd",
	"read", "return", "set", "shift", "test", "true", "umask", "unset", "wait",
}

var unfollowedCommandRunners = []string{
	"eval", "exec", "command", ".", "source", "trap", "timeout", "nice", "nohup", "time",
	"stdbuf", "busybox", "chroot", "su", "setsid", "ionice", "taskset",
}

func recordShellCommand(argv []shellWord, tools map[string]bool) error {
	if !argv[0].dynamic && slices.Contains(observerShellBuiltins, argv[0].text) {
		return nil
	}
	return recordExecutedCommand(argv, tools)
}

func recordExecutedCommand(argv []shellWord, tools map[string]bool) error {
	name := argv[0]
	if name.dynamic {
		return fmt.Errorf("command name %q is not literal", name.text)
	}
	if slices.Contains(unfollowedCommandRunners, name.text) {
		return fmt.Errorf("%q runs a command the scan cannot follow", name.text)
	}
	tools[name.text] = true
	args := argv[1:]
	switch name.text {
	case "sh":
		if len(args) < 2 || args[0].text != "-c" || args[1].dynamic {
			return fmt.Errorf("sh runs no literal -c script: %v", args)
		}
		return scanShellScript(args[1].text, tools)
	case "env":
		for len(args) > 0 && (strings.HasPrefix(args[0].text, "-") || args[0].assignment()) {
			switch {
			case args[0].text == "-u" && len(args) > 1:
				args = args[2:]
			case args[0].assignment() || slices.Contains([]string{"-", "-i", "-0"}, args[0].text):
				args = args[1:]
			default:
				return fmt.Errorf("env option %q is unknown", args[0].text)
			}
		}
		if len(args) == 0 {
			return nil
		}
		return recordExecutedCommand(args, tools)
	case "xargs":
		for len(args) > 0 && strings.HasPrefix(args[0].text, "-") {
			option := args[0].text
			switch {
			case slices.Contains([]string{"-0", "-r", "-t", "-p", "-x", "-o"}, option):
				args = args[1:]
			case slices.Contains([]string{"-n", "-s", "-L", "-P", "-I", "-E", "-a", "-d"}, option) && len(args) > 1:
				args = args[2:]
			case len(option) > 2 && strings.ContainsAny(option[1:2], "nsLPIEad"):
				args = args[1:]
			default:
				return fmt.Errorf("xargs option %q is unknown", option)
			}
		}
		if len(args) == 0 {
			return errors.New("xargs runs no named command")
		}
		return recordExecutedCommand(args, tools)
	case "find":
		for i := 0; i < len(args); i++ {
			if !slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir"}, args[i].text) {
				continue
			}
			end := slices.IndexFunc(args[i+1:], func(w shellWord) bool {
				return !w.dynamic && (w.text == ";" || w.text == "+")
			})
			if end <= 0 {
				return fmt.Errorf("find %s has no command or terminator", args[i].text)
			}
			if err := recordExecutedCommand(args[i+1:i+1+end], tools); err != nil {
				return err
			}
			i += end + 1
		}
	}
	return nil
}

type shellWord struct {
	text    string
	literal int
	quoted  bool
	dynamic bool
}

func (w shellWord) assignment() bool {
	eq := strings.IndexByte(w.text, '=')
	if eq <= 0 || eq >= w.literal {
		return false
	}
	const nameStart = "_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	name := w.text[:eq]
	return strings.IndexByte(nameStart, name[0]) >= 0 && strings.Trim(name, nameStart+"0123456789") == ""
}

func (w shellWord) keyword(words ...string) bool {
	return !w.quoted && !w.dynamic && slices.Contains(words, w.text)
}

type shellToken struct {
	op   string
	word shellWord
	eof  bool
}

type shellScanner struct {
	src   string
	pos   int
	tools map[string]bool
}

func scanShellScript(src string, tools map[string]bool) error {
	s := &shellScanner{src: src, tools: tools}
	return s.list(false)
}

var (
	shellRedirections = []string{">>", ">&", "<&", ">|", "<>", "<", ">"}
	shellOperators    = []string{
		">>", ">&", "<&", ">|", "<>", "&&", "||", ";;", "\n", ";", "&", "|", "(", ")", "<", ">",
	}
)

func (s *shellScanner) list(inSubstitution bool) error {
	var argv []shellWord
	closed, patterns := false, false
	cases, subshells := 0, 0
	finish := func() error {
		defer func() { argv = nil }()
		if len(argv) == 0 {
			return nil
		}
		return recordShellCommand(argv, s.tools)
	}
	for {
		tok, err := s.next()
		if err != nil {
			return err
		}
		if patterns {
			switch {
			case tok.eof:
				return errors.New("case has no esac")
			case tok.op == ")":
				patterns = false
			case tok.word.keyword("esac"):
				cases--
				patterns, closed = false, true
			}
			continue
		}
		switch {
		case tok.eof:
			if inSubstitution || cases > 0 || subshells > 0 {
				return errors.New("script ends inside a construct")
			}
			return finish()
		case slices.Contains(shellRedirections, tok.op):
			target, err := s.next()
			if err != nil {
				return err
			}
			if target.eof || target.op != "" {
				return fmt.Errorf("redirection %q has no target", tok.op)
			}
		case tok.op == ")":
			if err := finish(); err != nil {
				return err
			}
			switch {
			case cases > 0:
				return errors.New("unexpected ) inside case")
			case subshells > 0:
				subshells--
				closed = true
			case inSubstitution:
				return nil
			default:
				return errors.New("unexpected )")
			}
		case tok.op == "(":
			if len(argv) > 0 || closed {
				return errors.New("unexpected (")
			}
			subshells++
		case tok.op != "":
			if err := finish(); err != nil {
				return err
			}
			closed = false
			if tok.op == ";;" {
				if cases == 0 {
					return errors.New(";; outside case")
				}
				patterns = true
			}
		case closed:
			return fmt.Errorf("word %q follows a closed compound command", tok.word.text)
		case len(argv) > 0:
			argv = append(argv, tok.word)
		case tok.word.keyword("if", "then", "else", "elif", "do", "while", "until", "{", "!"):
		case tok.word.keyword("fi", "done", "}"):
			closed = true
		case tok.word.keyword("esac"):
			cases--
			closed = true
		case tok.word.keyword("for"):
			if err := s.forHeader(); err != nil {
				return err
			}
		case tok.word.keyword("case"):
			if err := s.caseHeader(); err != nil {
				return err
			}
			cases++
			patterns = true
		case tok.word.assignment():
		default:
			argv = append(argv, tok.word)
		}
	}
}

func (s *shellScanner) forHeader() error {
	name, err := s.next()
	if err != nil {
		return err
	}
	if name.eof || name.op != "" {
		return errors.New("for has no name")
	}
	tok, err := s.next()
	if err != nil {
		return err
	}
	if tok.word.keyword("do") || tok.op == ";" || tok.op == "\n" {
		return nil
	}
	if !tok.word.keyword("in") {
		return errors.New("for has neither in nor do")
	}
	for {
		tok, err := s.next()
		if err != nil {
			return err
		}
		if tok.op == ";" || tok.op == "\n" {
			return nil
		}
		if tok.eof || tok.op != "" {
			return errors.New("for list does not end")
		}
	}
}

func (s *shellScanner) caseHeader() error {
	subject, err := s.next()
	if err != nil {
		return err
	}
	in, err := s.next()
	if err != nil {
		return err
	}
	if subject.eof || subject.op != "" || !in.word.keyword("in") {
		return errors.New("case has no subject and in")
	}
	return nil
}

func (s *shellScanner) next() (shellToken, error) {
	for s.pos < len(s.src) && (s.src[s.pos] == ' ' || s.src[s.pos] == '\t') {
		s.pos++
	}
	if s.pos < len(s.src) && s.src[s.pos] == '#' {
		for s.pos < len(s.src) && s.src[s.pos] != '\n' {
			s.pos++
		}
	}
	if s.pos == len(s.src) {
		return shellToken{eof: true}, nil
	}
	if strings.HasPrefix(s.src[s.pos:], "<<") {
		return shellToken{}, errors.New("here-documents are not supported")
	}
	for _, op := range shellOperators {
		if strings.HasPrefix(s.src[s.pos:], op) {
			s.pos += len(op)
			return shellToken{op: op}, nil
		}
	}
	word, err := s.word()
	if err != nil {
		return shellToken{}, err
	}
	if !word.quoted && !word.dynamic && strings.Trim(word.text, "0123456789") == "" &&
		s.pos < len(s.src) && strings.IndexByte("<>", s.src[s.pos]) >= 0 {
		return s.next()
	}
	return shellToken{word: word}, nil
}

func (s *shellScanner) word() (shellWord, error) {
	var b strings.Builder
	w := shellWord{literal: -1}
	special := func() {
		if w.literal < 0 {
			w.literal = b.Len()
		}
	}
	for s.pos < len(s.src) && strings.IndexByte(" \t\n;&|()<>", s.src[s.pos]) < 0 {
		switch c := s.src[s.pos]; c {
		case '\'':
			special()
			end := strings.IndexByte(s.src[s.pos+1:], '\'')
			if end < 0 {
				return w, errors.New("unterminated single quote")
			}
			b.WriteString(s.src[s.pos+1 : s.pos+1+end])
			s.pos += end + 2
			w.quoted = true
		case '"':
			special()
			s.pos++
			w.quoted = true
			for {
				if s.pos >= len(s.src) {
					return w, errors.New("unterminated double quote")
				}
				c := s.src[s.pos]
				if c == '"' {
					s.pos++
					break
				}
				switch {
				case c == '\\' && s.pos+1 < len(s.src) && strings.IndexByte("$`\"\\\n", s.src[s.pos+1]) >= 0:
					b.WriteByte(s.src[s.pos+1])
					s.pos += 2
				case c == '$':
					if err := s.expansion(&b, &w); err != nil {
						return w, err
					}
				case c == '`':
					return w, errors.New("backquote substitution is not supported")
				default:
					b.WriteByte(c)
					s.pos++
				}
			}
		case '\\':
			special()
			if s.pos+1 >= len(s.src) {
				return w, errors.New("trailing backslash")
			}
			if s.src[s.pos+1] != '\n' {
				b.WriteByte(s.src[s.pos+1])
			}
			s.pos += 2
			w.quoted = true
		case '$':
			special()
			if err := s.expansion(&b, &w); err != nil {
				return w, err
			}
		case '`':
			return w, errors.New("backquote substitution is not supported")
		default:
			b.WriteByte(c)
			s.pos++
		}
	}
	w.text = b.String()
	if w.literal < 0 {
		w.literal = len(w.text)
	}
	return w, nil
}

func (s *shellScanner) expansion(b *strings.Builder, w *shellWord) error {
	rest := s.src[s.pos:]
	b.WriteByte('$')
	switch {
	case strings.HasPrefix(rest, "$(("):
		w.dynamic = true
		depth := 0
		for i, c := range rest[1:] {
			switch c {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 {
				if body := rest[3 : i+1]; strings.Contains(body, "$(") || strings.Contains(body, "`") {
					return errors.New("substitution inside arithmetic expansion is not supported")
				}
				s.pos += i + 2
				return nil
			}
		}
		return errors.New("unterminated arithmetic expansion")
	case strings.HasPrefix(rest, "$("):
		w.dynamic = true
		s.pos += 2
		return s.list(true)
	case strings.HasPrefix(rest, "${"):
		w.dynamic = true
		for i := 2; i < len(rest); i++ {
			switch rest[i] {
			case '}':
				s.pos += i + 1
				return nil
			case '\'', '"':
				end := strings.IndexByte(rest[i+1:], rest[i])
				if end < 0 {
					return errors.New("unterminated quote in parameter expansion")
				}
				i += end + 1
			case '$', '`':
				if strings.HasPrefix(rest[i:], "$(") || rest[i] == '`' {
					return errors.New("substitution inside parameter expansion is not supported")
				}
			}
		}
		return errors.New("unterminated parameter expansion")
	case len(rest) > 1 && strings.IndexByte("@*#?$!-0123456789", rest[1]) >= 0:
		w.dynamic = true
		s.pos += 2
	default:
		n := 1
		for n < len(rest) && (rest[n] == '_' || 'a' <= rest[n] && rest[n] <= 'z' ||
			'A' <= rest[n] && rest[n] <= 'Z' || n > 1 && '0' <= rest[n] && rest[n] <= '9') {
			n++
		}
		w.dynamic = w.dynamic || n > 1
		s.pos += n
	}
	return nil
}
