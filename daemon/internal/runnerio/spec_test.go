package runnerio

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

const testBaseSHA = "0123456789abcdef0123456789abcdef01234567"

func testBaseRevision() domain.BaseRevision {
	return domain.BaseRevision{
		Repo:         "example/repo",
		RepositoryID: 42,
		BaseRef:      "main",
		BaseSHA:      testBaseSHA,
	}
}

type buildCacheSourceFunc func(ctx context.Context, dir string) (domain.Digest, error)

func (f buildCacheSourceFunc) Unpack(ctx context.Context, dir string) (domain.Digest, error) {
	return f(ctx, dir)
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

func testRegistryHandoffSpec() HandoffSpec {
	hs := testHandoffSpec()
	hs.Agent.EgressProfile = domain.EgressProviderRegistry
	hs.RegistryHosts = []string{"proxy.golang.org", "registry.npmjs.org"}
	return hs
}

func TestHandoffSpecValidate(t *testing.T) {
	t.Parallel()
	if err := testHandoffSpec().Validate(); err != nil {
		t.Fatalf("valid fixture: Validate() = %v, want nil", err)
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
			if err := s.Validate(); !errors.Is(err, ErrInvalidHandoffSpec) {
				t.Errorf("Validate() = %v, want ErrInvalidHandoffSpec", err)
			}
		})
	}
}

func TestHandoffSpecValidateProviderRegistry(t *testing.T) {
	t.Parallel()
	if err := testRegistryHandoffSpec().Validate(); err != nil {
		t.Fatalf("provider_registry fixture: Validate() = %v, want nil", err)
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

func TestHandoffSpecRefusesAnUppercaseImageDigestBecauseThePinIsLowercaseHex(t *testing.T) {
	t.Parallel()
	hs := testHandoffSpec()
	hs.Agent.Image = "example.test/agent@sha256:" + strings.Repeat("A", 64)
	if err := hs.Validate(); !errors.Is(err, ErrInvalidHandoffSpec) {
		t.Errorf("Validate(uppercase digest) = %v, want ErrInvalidHandoffSpec", err)
	}
}

func TestWorkspaceSeedValidate(t *testing.T) {
	t.Parallel()
	valid := WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: testBaseRevision()}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid base_checkout seed: Validate() = %v, want nil", err)
	}
	if err := (WorkspaceSeed{Mode: SeedBlank}).Validate(); err != nil {
		t.Fatalf("valid blank seed: Validate() = %v, want nil", err)
	}

	cases := []struct {
		name string
		seed WorkspaceSeed
	}{
		{"zero value", WorkspaceSeed{}},
		{"unknown mode", WorkspaceSeed{Mode: SeedMode("base-checkout")}},
		{"blank with source", WorkspaceSeed{Mode: SeedBlank, SourceDir: "/seeds/checkout"}},
		{"blank with base", WorkspaceSeed{Mode: SeedBlank, Base: testBaseRevision()}},
		{"missing source", WorkspaceSeed{Mode: SeedBaseCheckout, Base: testBaseRevision()}},
		{"relative source", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "seeds/checkout", Base: testBaseRevision()}},
		{"root source", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/", Base: testBaseRevision()}},
		{"uncleaned source", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/../seeds/checkout", Base: testBaseRevision()}},
		{"traversal source", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/../../etc", Base: testBaseRevision()}},
		{"source with container delimiter", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/other:/etc", Base: testBaseRevision()}},
		{"source with control character", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/check\nout", Base: testBaseRevision()}},
		{"missing base", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout"}},
		{"base without repo", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{RepositoryID: 42, BaseRef: "main", BaseSHA: testBaseSHA}}},
		{"base without repository id", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{Repo: "example/repo", BaseRef: "main", BaseSHA: testBaseSHA}}},
		{"base without ref", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{Repo: "example/repo", RepositoryID: 42, BaseSHA: testBaseSHA}}},
		{"abbreviated base sha", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{Repo: "example/repo", RepositoryID: 42, BaseRef: "main", BaseSHA: testBaseSHA[:12]}}},
		{"uppercase base sha", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{Repo: "example/repo", RepositoryID: 42, BaseRef: "main", BaseSHA: strings.ToUpper(testBaseSHA)}}},
		{"ref-shaped base sha", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{Repo: "example/repo", RepositoryID: 42, BaseRef: "main", BaseSHA: "refs/heads/main"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.seed.Validate(); !errors.Is(err, ErrInvalidHandoffSpec) {
				t.Errorf("Validate() = %v, want ErrInvalidHandoffSpec", err)
			}
		})
	}
}

func TestAllSeedModesValid(t *testing.T) {
	t.Parallel()
	if SeedMode("").valid() {
		t.Error("the zero SeedMode is valid; it must not be")
	}
	for _, m := range AllSeedModes {
		if !m.valid() {
			t.Errorf("AllSeedModes carries %q, which valid() rejects", m)
		}
	}
	seen := map[SeedMode]bool{}
	for _, m := range AllSeedModes {
		if seen[m] {
			t.Errorf("AllSeedModes repeats %q", m)
		}
		seen[m] = true
	}
}
