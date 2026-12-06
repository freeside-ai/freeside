package ward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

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

func TestCredentialManifestPoliciesAreRegisteredAndTheZeroValueIsNot(t *testing.T) {
	t.Parallel()
	for _, policy := range AllCredentialManifestPolicies {
		if !policy.valid() {
			t.Errorf("registered credential manifest policy %q reports invalid", policy)
		}
	}
	if CredentialManifestPolicy("").valid() {
		t.Error("the zero credential manifest policy reports valid")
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

func TestHandoffSpecRefusesAnUppercaseImageDigestBecauseThePinIsLowercaseHex(t *testing.T) {
	t.Parallel()
	hs := testHandoffSpec()
	hs.Agent.Image = "example.test/agent@sha256:" + strings.Repeat("A", 64)
	if err := hs.validate(); !errors.Is(err, ErrInvalidHandoffSpec) {
		t.Errorf("validate(uppercase digest) = %v, want ErrInvalidHandoffSpec", err)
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
