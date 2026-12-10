package ward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestPromptScriptsHandleFreshVolumeAndRejectUnexpectedContents(t *testing.T) {
	t.Parallel()
	toolDir := t.TempDir()
	checksum := "sha256sum"
	if runtime.GOOS == "darwin" {
		checksum = "shasum"
	}
	for _, tool := range []string{"sh", "find", "stat", "sync", checksum} {
		path, err := osexec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(toolDir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	for _, shape := range []string{"empty_lost_found", "populated_lost_found", "linked_lost_found", "wrong_mode", "extra_entry"} {
		t.Run(shape, func(t *testing.T) {
			root, input, ready := t.TempDir(), t.TempDir(), t.TempDir()
			lost := filepath.Join(root, "lost+found")
			if shape == "linked_lost_found" {
				if err := os.Symlink(t.TempDir(), lost); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(lost, 0o700); err != nil {
				t.Fatal(err)
			}
			if shape != "linked_lost_found" {
				if err := os.Chown(lost, os.Getuid(), os.Getgid()); err != nil {
					t.Fatal(err)
				}
			}
			if shape == "populated_lost_found" {
				if err := os.WriteFile(filepath.Join(lost, "retained"), []byte("preserve"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if shape == "wrong_mode" {
				if err := os.Chmod(lost, 0o755); err != nil { //nolint:gosec // deliberately unsafe mode in a rejection fixture
					t.Fatal(err)
				}
			}
			if shape == "extra_entry" {
				if err := os.WriteFile(filepath.Join(root, "extra"), []byte("preserve"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			body := []byte("complete ' UTF-8 α\n")
			for name, data := range map[string][]byte{filepath.Join(input, "prompt.txt"): body, filepath.Join(ready, seedReadyFile): []byte("ready")} {
				if err := os.WriteFile(name, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			proof := filepath.Join(t.TempDir(), "proof")
			adapt := func(script string) string {
				script = strings.NewReplacer(promptVolumeTarget, root, promptStageDir, input, promptReadyDir, ready,
					stateProofPath, proof, "chown 0:0 ", fmt.Sprintf("chown %d:%d ", os.Getuid(), os.Getgid())).Replace(script)
				for _, mode := range []string{"700", "755", "400"} {
					script = strings.ReplaceAll(script, "'"+mode+":0:0'", fmt.Sprintf("'%s:%d:%d'", mode, os.Getuid(), os.Getgid()))
				}
				if runtime.GOOS == "darwin" {
					script = strings.ReplaceAll(script, "stat -c '%a:%u:%g'", "stat -f '%Lp:%u:%g'")
					script = strings.ReplaceAll(script, "sha256sum ", "shasum -a 256 ")
				}
				return script
			}
			hs := HandoffSpec{RunID: "script-probe"}
			owner := Label{Key: ownershipLabelKey, Value: "script-nonce"}
			seed := buildPromptSeederSpec(testConfig(), hs, namesFor(hs.RunID), owner).Command[2]
			out, seedErr := osexec.CommandContext(t.Context(), "sh", "-c", adapt(seed)).CombinedOutput() //nolint:gosec // generated script, test-owned paths
			if shape != "empty_lost_found" && shape != "extra_entry" {
				if seedErr == nil {
					t.Fatal("unsafe lost+found accepted")
				}
				if _, err := os.Lstat(lost); err != nil {
					t.Fatal("rejected entry was removed:", err)
				}
				return
			}
			if seedErr != nil {
				t.Fatalf("seed: %v: %s", seedErr, out)
			}
			observer := buildPromptObserverSpec(testConfig(), hs, namesFor(hs.RunID), owner).Command[2]
			observeCmd := osexec.CommandContext(t.Context(), "sh", "-c", adapt(observer)) //nolint:gosec // generated script, test-owned paths
			observeCmd.Env = append(os.Environ(), "PATH="+toolDir)
			out, observeErr := observeCmd.CombinedOutput()
			if shape == "extra_entry" {
				if observeErr == nil {
					t.Fatal("extra volume entry accepted")
				}
				return
			}
			if observeErr != nil {
				t.Fatalf("observe: %v: %s", observeErr, out)
			}
			observed, err := os.ReadFile(proof) //nolint:gosec // proof output in a test-owned directory
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyPromptProof(observed, owner.Value, NewPromptFile(body).Digest); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPromptFileHandoffBindsObservedBytesBeforeWriter(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := newFakeJournal()
	fx.cfg.Journal = j
	hs := fx.seed(t)
	hs.Agent.LaunchState = LaunchStateClaudeClean
	hs.Agent.PromptFile = NewPromptFile(bytes.Repeat([]byte("'α\n"), 20000))
	names := namesFor(hs.RunID)
	var started bool
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name != names.Agent {
			return nil
		}
		started = true
		rec := j.snapshot(hs.RunID)
		if rec.State == nil || rec.State.PromptFingerprint == "" ||
			rec.State.PromptDigest != strings.TrimPrefix(string(hs.Agent.PromptFile.Digest), "sha256:") {
			t.Fatal("writer created without immutable observed prompt binding")
		}
		if !bytes.Equal(fx.rt.promptState[names.Prompt], hs.Agent.PromptFile.Body) {
			t.Fatal("seeder did not deliver exact prompt bytes")
		}
		found := false
		for _, m := range spec.Mounts {
			if m.Target == PromptFileTarget {
				found = m.ReadOnly && m.Source == names.Prompt && m.Type == MountVolume
			}
		}
		if !found {
			t.Fatal("writer omitted protected prompt mount")
		}
		return nil
	}
	result, err := fx.backend(t).Handoff(t.Context(), hs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(result.ExportDir) })
	if !started {
		t.Fatal("writer never created")
	}
	fx.assertReaped(t)
}

func TestPromptPreparationFailuresNeverCreateWriter(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"changed_copy", "missing_copy", "wrong_proof", "observer_mount", "interrupted_copy"} {
		t.Run(failure, func(t *testing.T) {
			fx := newHandoffFixture(t)
			hs := fx.seed(t)
			hs.Agent.LaunchState = LaunchStateClaudeClean
			hs.Agent.PromptFile = NewPromptFile([]byte("approved prompt"))
			names := namesFor(hs.RunID)
			fx.rt.onCopyIntoContainer = func(id, host, target string) error {
				if id != names.PromptSeeder || target != promptStageDir {
					return nil
				}
				switch failure {
				case "changed_copy":
					return os.WriteFile(filepath.Join(host, "prompt.txt"), []byte("substituted"), 0o600)
				case "missing_copy":
					return os.Remove(filepath.Join(host, "prompt.txt"))
				case "interrupted_copy":
					return context.Canceled
				}
				return nil
			}
			fx.rt.observerProof = func(id string, proof []byte) []byte {
				if failure == "wrong_proof" && id == names.PromptObserver {
					return []byte("foreign proof\n")
				}
				return proof
			}
			fx.rt.onCreateContainer = func(spec ContainerSpec) error {
				if spec.Name == names.Agent {
					t.Fatal("writer reached after failed prompt preparation")
				}
				if failure == "observer_mount" && spec.Name == names.PromptObserver {
					return errors.New("observer cannot mount prompt")
				}
				return nil
			}
			if result, err := fx.backend(t).Handoff(t.Context(), hs); err == nil || result != nil {
				t.Fatalf("unverified prompt accepted: %v", err)
			}
			fx.assertReaped(t)
		})
	}
}

func TestPromptFileValidationAndLegacyEncoding(t *testing.T) {
	t.Parallel()
	hs := testHandoffSpec()
	body, err := json.Marshal(hs)
	if err != nil || bytes.Contains(body, []byte("PromptFile")) {
		t.Fatal("legacy handoff encoding acquired a prompt field")
	}
	for _, data := range [][]byte{nil, {0xff}, bytes.Repeat([]byte("x"), MaxPromptFileBytes+1)} {
		if NewPromptFile(data).Validate() == nil {
			t.Fatal("invalid prompt accepted")
		}
	}
	prompt := NewPromptFile([]byte("prompt"))
	copy := prompt.Clone()
	copy.Body[0] = 'X'
	if copy.Validate() == nil || prompt.Validate() != nil {
		t.Fatal("prompt cloning or digest validation failed")
	}
	hs.Agent.PromptFile = prompt
	if hs.validate() == nil {
		t.Fatal("state-free launch accepted prompt without journal topology")
	}
}

func TestPromptMountCannotBeRedirectedOrMadeWritable(t *testing.T) {
	t.Parallel()
	hs := testHandoffSpec()
	hs.Agent.LaunchState = LaunchStateClaudeClean
	hs.Agent.PromptFile = NewPromptFile([]byte("prompt"))
	names := namesFor(hs.RunID)
	for _, mutation := range []string{"writable", "wrong_volume", "wrong_target", "duplicate", "missing"} {
		t.Run(mutation, func(t *testing.T) {
			spec := buildAgentSpec(testConfig(), hs, names, Label{}, "http://proxy:8080", false)
			for index := range spec.Mounts {
				if spec.Mounts[index].Target != PromptFileTarget {
					continue
				}
				switch mutation {
				case "writable":
					spec.Mounts[index].ReadOnly = false
				case "wrong_volume":
					spec.Mounts[index].Source = names.Instructions
				case "wrong_target":
					spec.Mounts[index].Target += "/nested"
				case "duplicate":
					spec.Mounts = append(spec.Mounts, spec.Mounts[index])
				case "missing":
					spec.Mounts = append(spec.Mounts[:index], spec.Mounts[index+1:]...)
				}
				break
			}
			if validateAgentSpec(testConfig(), spec, names, "", false, hs.Agent.LaunchState, true, false, false) == nil {
				t.Fatal("invalid prompt mount accepted")
			}
		})
	}
}

func TestPromptRecoveryRejectsMissingOrRetargetedProof(t *testing.T) {
	t.Parallel()
	for _, corruption := range []string{"missing", "wrong_digest", "half_pair", "argument_with_proof"} {
		t.Run(corruption, func(t *testing.T) {
			fx := newHandoffFixture(t)
			j := newFakeJournal()
			fx.cfg.Journal = j
			hs := fx.seed(t)
			hs.Agent.LaunchState = LaunchStateClaudeClean
			hs.Agent.PromptFile = NewPromptFile([]byte("retained input"))
			result, err := fx.backend(t).Handoff(t.Context(), hs)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(result.ExportDir) })
			rec := j.records[hs.RunID]
			rec.Outcome = nil
			switch corruption {
			case "missing":
				rec.State.PromptFingerprint, rec.State.PromptDigest = "", ""
			case "wrong_digest":
				rec.State.PromptDigest = strings.Repeat("a", 64)
			case "half_pair":
				rec.State.PromptFingerprint = ""
			case "argument_with_proof":
				hs.Agent.PromptFile = nil
				rec.SpecDigest, err = specDigest(hs)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fx.backend(t).Recover(t.Context(), hs.RunID, hs); !errors.Is(err, ErrInvalidJournalRecord) {
				t.Fatalf("unauthenticated prompt recovery accepted: %v", err)
			}
			if j.records[hs.RunID].Outcome != nil {
				t.Fatal("rejected recovery changed journal outcome")
			}
		})
	}
}

func TestPromptRecoveryReapsInterruptedPreparation(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := fx.seed(t)
	hs.Agent.LaunchState = LaunchStateClaudeClean
	hs.Agent.PromptFile = NewPromptFile([]byte("retained input"))
	fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))
	fx.worldVolume(t, names.Prompt, fx.runLabels(hs.RunID))
	seeder := buildPromptSeederSpec(fx.cfg, hs, names, Label{Key: ownershipLabelKey, Value: testRecoveryToken})
	fx.worldContainer(t, seeder, true)
	result, err := fx.recover(t, hs.RunID, hs)
	if err != nil || result == nil || result.Outcome != RecoveryLoss {
		t.Fatalf("interrupted prompt preparation did not settle as loss: %v", err)
	}
	fx.assertReaped(t)
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestPromptObserverEmitsNoProofForAFileThatIsNotARootOwnedReadOnlyRegularFile(t *testing.T) {
	t.Parallel()
	body := []byte("observed prompt\n")
	owner := Label{Key: ownershipLabelKey, Value: "observer-nonce"}
	hs := HandoffSpec{RunID: "observer-probe"}
	observer := buildPromptObserverSpec(testConfig(), hs, namesFor(hs.RunID), owner).Command[2]
	for _, shape := range []string{"accepted", "file_mode", "file_symlink", "root_mode"} {
		t.Run(shape, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			file := filepath.Join(root, "prompt.txt")
			if shape == "file_symlink" {
				target := filepath.Join(t.TempDir(), "target")
				if err := os.WriteFile(target, body, 0o400); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, file); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(file, body, 0o400); err != nil {
				t.Fatal(err)
			}
			fileMode, rootMode := os.FileMode(0o400), os.FileMode(0o755)
			if shape == "file_mode" {
				fileMode = 0o440
			}
			if shape == "root_mode" {
				rootMode = 0o750
			}
			if shape != "file_symlink" {
				if err := os.Chmod(file, fileMode); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(root, rootMode); err != nil {
				t.Fatal(err)
			}
			proof := filepath.Join(t.TempDir(), "proof")
			script := strings.NewReplacer(promptVolumeTarget, root, stateProofPath, proof).Replace(observer)
			for _, mode := range []string{"755", "400"} {
				script = strings.ReplaceAll(script, "'"+mode+":0:0'", fmt.Sprintf("'%s:%d:%d'", mode, os.Getuid(), os.Getgid()))
			}
			if runtime.GOOS == "darwin" {
				script = strings.ReplaceAll(script, "stat -c '%a:%u:%g'", "stat -f '%Lp:%u:%g'")
				script = strings.ReplaceAll(script, "sha256sum ", "shasum -a 256 ")
			}
			out, err := osexec.CommandContext(t.Context(), "sh", "-c", script).CombinedOutput() //nolint:gosec // generated script, test-owned paths
			_, proofErr := os.Stat(proof)
			if shape == "accepted" {
				if err != nil || proofErr != nil {
					t.Fatalf("observer refused a valid prompt: %v %v: %s", err, proofErr, out)
				}
				return
			}
			if err == nil || proofErr == nil {
				t.Fatalf("observer accepted %s: exit %v, proof %v", shape, err, proofErr)
			}
		})
	}
}

func stagedVolumeClaimsPromptHandoff(t *testing.T) (*handoffFixture, HandoffSpec, handoffNames) {
	t.Helper()
	fx := newHandoffFixture(t)
	hs := fx.seed(t)
	hs.Agent.LaunchState = LaunchStateClaudeClean
	hs.Agent.PromptFile = NewPromptFile([]byte("approved prompt"))
	return fx, hs, namesFor(hs.RunID)
}

func TestStagedVolumeSeederAndObserverEachPassTheSeedRoleAllowlistBeforeTheWriter(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"seeder", "observer"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			fx, hs, names := stagedVolumeClaimsPromptHandoff(t)
			target := names.PromptSeeder
			if role == "observer" {
				target = names.PromptObserver
			}
			fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
				if id == target {
					rep.SSH = true
				}
				return rep, nil
			}
			fx.rt.onCreateContainer = func(spec ContainerSpec) error {
				if spec.Name == names.Agent {
					return errors.New("writer created after a staged role failed its allowlist")
				}
				return nil
			}
			result, err := fx.backend(t).Handoff(t.Context(), hs)
			if result != nil {
				t.Cleanup(func() { _ = os.RemoveAll(result.ExportDir) })
			}
			wantCheckFailure(t, err, CheckControlPlaneIsolation)
			if fx.rt.callIndex("create-container "+names.Agent) >= 0 {
				t.Fatal("writer created after a staged role failed its allowlist")
			}
			fx.assertReaped(t)
		})
	}
}

func TestStagedVolumeSeedsNetworklessAndProvesThroughAReadOnlyObserverBeforeTheWriter(t *testing.T) {
	t.Parallel()
	fx, hs, names := stagedVolumeClaimsPromptHandoff(t)
	var created []ContainerSpec
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		created = append(created, spec)
		return nil
	}
	result, err := fx.backend(t).Handoff(t.Context(), hs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(result.ExportDir) })
	order := map[string]int{}
	byName := map[string]ContainerSpec{}
	for i, spec := range created {
		order[spec.Name] = i
		byName[spec.Name] = spec
	}
	seeder, observer := byName[names.PromptSeeder], byName[names.PromptObserver]
	if !seeder.NetworkDisabled || seeder.Network != "" {
		t.Fatalf("prompt seeder network = %q disabled=%t, want network-disabled", seeder.Network, seeder.NetworkDisabled)
	}
	if len(observer.Mounts) != 1 || observer.Mounts[0].Source != names.Prompt || !observer.Mounts[0].ReadOnly {
		t.Fatalf("prompt observer mounts = %+v, want the prompt volume read-only alone", observer.Mounts)
	}
	agent, ok := order[names.Agent]
	if !ok || order[names.PromptSeeder] >= order[names.PromptObserver] || order[names.PromptObserver] >= agent {
		t.Fatalf("creation order = %v, want seeder, then observer, then writer", order)
	}
	if !bytes.Equal(fx.rt.promptState[names.Prompt], hs.Agent.PromptFile.Body) {
		t.Fatal("staged prompt bytes never reached the volume")
	}
}

func TestComposeClaudeInstructionsChargesEveryScopeAgainstOneBudgetBeforeTheBundleCheck(t *testing.T) {
	t.Parallel()
	snapshot := t.TempDir()
	part := strings.Repeat("x", int(domain.MaxVendorInstructionBytes/2)+1)
	writeInstructionFixture(t, snapshot, "CLAUDE.md", part)
	writeInstructionFixture(t, snapshot, "service/CLAUDE.md", part)
	_, _, err := composeClaudeInstructions(HandoffSpec{}, &runState{seedSnapshotDir: snapshot})
	if err == nil || !strings.Contains(err.Error(), errInstructionBudget.Error()) {
		t.Fatalf("composeClaudeInstructions = %v, want the read budget to refuse the second scope", err)
	}
}
