package ward

import (
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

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
