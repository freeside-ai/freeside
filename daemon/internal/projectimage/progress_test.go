package projectimage

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildLogs(t *testing.T, logDir string) map[string]os.FileInfo {
	t.Helper()
	found := map[string]os.FileInfo{}
	err := filepath.Walk(logDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(logDir, path)
		if err != nil {
			return err
		}
		found[relative] = info
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestBuildKeepsEachCommandsWholeOutputInPrivateFiles(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	backend.failRecipe = "npm"
	backend.recipeOutput = []byte("--- FAIL: TestEarly (0.00s)\nFAIL\tgithub.com/example/early\t0.1s\n" +
		strings.Repeat("ok  \tgithub.com/example/fine\t0.1s\n", 100_000))
	logDir := filepath.Join(t.TempDir(), "project-image-logs")
	var log bytes.Buffer
	builder := newBuilder(&fakeSource{}, backend, t.TempDir())
	builder.log, builder.logDir = &log, logDir

	_, err := builder.Build(t.Context(), validRequest())
	if !errors.Is(err, ErrProofFailed) {
		t.Fatalf("Build = %v, want ErrProofFailed", err)
	}
	imageDir := filepath.Join(logDir, "freeside-project-freeasinbird-gh-imgup")
	builds, readErr := os.ReadDir(imageDir)
	if readErr != nil || len(builds) != 1 {
		t.Fatalf("build directories = %v, %v; want one", builds, readErr)
	}
	buildDir := filepath.Join(imageDir, builds[0].Name())
	recipeLog := filepath.Join(buildDir, "07-positive-recipe-command-0.log")
	for _, want := range []string{
		"failing Go tests:\n--- FAIL: TestEarly (0.00s)\nFAIL\tgithub.com/example/early\t0.1s\noutput tail:\n",
		"\nfull output: " + recipeLog + "): ",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Build error = %.600q..., want it to contain %q", err, want)
		}
	}
	if got, readErr := os.ReadFile(recipeLog); readErr != nil || !bytes.Equal(got, backend.recipeOutput) { //nolint:gosec // G304: a file the test's own build wrote under its temp directory
		t.Fatalf("recipe log holds %d bytes (%v), want the whole %d-byte output", len(got), readErr, len(backend.recipeOutput))
	}
	if got, _ := os.ReadFile(filepath.Join(buildDir, "02-container-build.log")); string(got) != "STEP 1/9: FROM base\n" { //nolint:gosec // G304: a file the test's own build wrote under its temp directory
		t.Fatalf("container build log = %q", got)
	}
	for path, info := range buildLogs(t, logDir) {
		want := os.FileMode(0o600)
		if info.IsDir() {
			want = os.ModeDir | 0o700
		}
		if info.Mode() != want {
			t.Errorf("%s mode = %v, want %v", path, info.Mode(), want)
		}
	}
	for _, want := range []string{
		"project-image: logs for this build: " + buildDir + "\n",
		"project-image: source materialization started: freeasinbird/gh-imgup at " + testCommit + "\n",
		"project-image: container build started: freeside-project-freeasinbird-gh-imgup:",
		"project-image: positive recipe command 0 started: [\"npm\" \"run\" \"lint\"]; output in " + recipeLog + "\n",
	} {
		if !strings.Contains(log.String(), want) {
			t.Fatalf("log = %s\nwant line %q", log.String(), want)
		}
	}

	var record timingRecord
	body, readErr := os.ReadFile(filepath.Join(buildDir, timingFileName)) //nolint:gosec // G304: the record the test's own build wrote
	if readErr != nil {
		t.Fatal(readErr)
	}
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, step := range record.Steps {
		names = append(names, step.Name+"="+step.Outcome)
	}
	want := "source materialization=passed container build=passed provenance=passed allowlist=passed " +
		"offline preflight=passed positive hydration 0=passed positive recipe command 0=failed"
	if strings.Join(names, " ") != want {
		t.Fatalf("timing record steps = %q, want %q", names, want)
	}
}

func TestBuildFailsBeforeAnyStepWhenItCannotCreateItsLogDirectory(t *testing.T) {
	t.Parallel()
	notADirectory := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADirectory, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	source, backend := &fakeSource{}, newFakeBackend()
	builder := newBuilder(source, backend, t.TempDir())
	builder.logDir = filepath.Join(notADirectory, "logs")

	if _, err := builder.Build(t.Context(), validRequest()); err == nil ||
		!strings.Contains(err.Error(), "create project-image log directory") {
		t.Fatalf("Build = %v, want a log directory failure", err)
	}
	if source.fetches+source.copies != 0 || len(backend.builds) != 0 {
		t.Fatalf("source calls %d, builds %d; want none", source.fetches+source.copies, len(backend.builds))
	}
}
