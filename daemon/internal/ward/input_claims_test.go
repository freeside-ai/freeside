package ward

import (
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func TestInputDirectoriesNamesEachDirectoryOnceInFirstUseOrder(t *testing.T) {
	t.Parallel()
	files, _ := testInputs("b/x", "1", "a/y/z", "2", "b/w", "3", "a/y/v", "4")
	if got, want := inputDirectories(files), []string{"b", "a", "a/y"}; !slices.Equal(got, want) {
		t.Fatalf("inputDirectories = %q, want %q", got, want)
	}
}

func TestValidateInputFilesHoldsEveryEntryToTheFileLimitBecauseWardHasNoMediaType(t *testing.T) {
	t.Parallel()
	files, _ := testInputs("task/shot.png", "pixels")
	files[0].SizeBytes = domain.MaxTaskAttachmentImageBytes + 1
	if err := validateInputFiles(files); err != nil {
		t.Fatalf("an image-named entry over the image limit but under the file limit was refused: %v", err)
	}
	files[0].SizeBytes = domain.MaxTaskAttachmentFileBytes + 1
	if err := validateInputFiles(files); !errors.Is(err, ErrInvalidHandoffSpec) {
		t.Fatalf("an entry over the file limit was accepted: %v", err)
	}
}

func TestInputBlobMismatchStopsStagingBeforeAnySeederRuns(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	files, blobs := testInputs("task/shot.png", "pixels")
	blobs[files[0].Digest] = []byte("pixelz")
	fx.cfg.InputBlobs = blobs
	hs := fx.seed(t)
	hs.Agent.LaunchState = LaunchStateClaudeClean
	hs.Agent.PromptFile = NewPromptFile([]byte("prompt"))
	hs.Agent.Inputs = files
	if _, err := fx.backend(t).Handoff(t.Context(), hs); !errors.Is(err, ErrInputBlobMismatch) {
		t.Fatalf("Handoff = %v, want ErrInputBlobMismatch", err)
	}
	if i := fx.rt.callIndex("create-container " + namesFor(hs.RunID).InputsSeeder); i != -1 {
		t.Fatalf("input seeder created at call %d after a blob mismatch", i)
	}
	fx.assertReaped(t)
}

func TestInputVolumeIsMountedOnlyByItsSeederObserverAndWriterSoItIsNeverExported(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	files, blobs := testInputs("task/shot.png", "pixels")
	fx.cfg.InputBlobs = blobs
	hs := fx.seed(t)
	hs.Agent.LaunchState = LaunchStateClaudeClean
	hs.Agent.PromptFile = NewPromptFile([]byte("prompt"))
	hs.Agent.Inputs = files
	names := namesFor(hs.RunID)
	var mounters []string
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		for _, m := range spec.Mounts {
			if m.Source == names.Inputs {
				mounters = append(mounters, spec.Name)
			}
		}
		return nil
	}
	result, err := fx.backend(t).Handoff(t.Context(), hs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(result.ExportDir) })
	if want := []string{names.InputsSeeder, names.InputsObserver, names.Agent}; !slices.Equal(mounters, want) {
		t.Fatalf("containers mounting the input volume = %q, want %q", mounters, want)
	}
}

func TestInputObserverPrintsNoLineForAFileWhoseHashFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "input")
	if err := os.WriteFile(file, []byte("bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o444); err != nil { //nolint:gosec // the mode the seeder leaves
		t.Fatal(err)
	}
	script := strings.NewReplacer(`:0:0")`, ":"+strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid())+`")`,
		`:0:0"|`, ":"+strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid())+`"|`).Replace(inputObserverEntryScript)
	if runtime.GOOS == "darwin" {
		script = strings.NewReplacer(`stat -c "%F:%a:%u:%g"`, `stat -f "%HT:%Lp:%u:%g"`,
			`"directory:`, `"Directory:`, `"regular file:`, `"Regular File:`).Replace(script)
	}
	run := func(exit string) string {
		t.Helper()
		stubs := t.TempDir()
		execfixture.Write(t, filepath.Join(stubs, "sha256sum"),
			[]byte("#!/bin/sh\nprintf 'deadbeef  -\\n'\nexit "+exit+"\n"), 0o700)
		cmd := osexec.CommandContext(t.Context(), "sh", "-c", script, "sh", file) //nolint:gosec // generated script, test-owned paths
		cmd.Env = append(os.Environ(), "PATH="+stubs+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.Output()
		var exitErr *osexec.ExitError
		if err != nil && !errors.As(err, &exitErr) {
			t.Fatalf("observer entry script: %v", err)
		}
		return string(out)
	}
	if got, want := run("0"), "f deadbeef "+file+"\n"; got != want {
		t.Fatalf("hashed file printed %q, want %q", got, want)
	}
	if got := run("1"); got != "" {
		t.Fatalf("a failed hash printed %q, want nothing", got)
	}
}
