package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// checkSubmissionRoot is a root holding valid settings and submit inputs
// under <root>/inputs, as exit-root.sh renders a rehearsal's.
type checkSubmissionRoot struct {
	root, task, policy, publication, workUnit string
}

func newCheckSubmissionRoot(t *testing.T) checkSubmissionRoot {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := checkSubmissionRoot{root: filepath.Join(base, "root")}
	inputs := filepath.Join(r.root, "inputs")
	for _, dir := range []string{filepath.Join(r.root, "daemon"), inputs} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	settings := deputySettingsFixture(t)
	settings["repository"].(map[string]any)["allowed_paths"] = []string{"daemon/**"}
	body, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.root, "daemon", "settings.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	r.task, r.policy, r.publication = writeSubmissionInputs(t, inputs)
	r.workUnit = filepath.Join(inputs, "work-unit.json")
	if err := os.WriteFile(r.workUnit, []byte(smallestWorkUnit), 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r checkSubmissionRoot) files(t *testing.T) []string {
	t.Helper()
	var files []string
	if err := filepath.WalkDir(r.root, func(path string, _ fs.DirEntry, err error) error {
		files = append(files, path)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func (r checkSubmissionRoot) run(t *testing.T) (string, string, error) {
	t.Helper()
	before := r.files(t)
	var stdout, stderr bytes.Buffer
	err := runCheckSubmissionCommand(t.Context(), []string{
		"-root", r.root, "-task", r.task, "-policy", r.policy,
		"-publication", r.publication, "-work-unit", r.workUnit,
	}, &stdout, &stderr)
	if after := r.files(t); !slices.Equal(after, before) {
		t.Fatalf("the check changed the root's files: %v, then %v", before, after)
	}
	return stdout.String(), stderr.String(), err
}

func TestCheckSubmissionPassesValidInputs(t *testing.T) {
	t.Parallel()
	stdout, stderr, err := newCheckSubmissionRoot(t).run(t)
	if err != nil || !strings.HasPrefix(stdout, "inputs submission: the inputs pass submit's checks") {
		t.Fatalf("err %v\nstdout %s\nstderr %s", err, stdout, stderr)
	}
}

// TestCheckSubmissionRefusesThePolicyThatReachedTheCheckpoint pins #4004:
// #3208's template left both keys out of its policy, and the rehearsal
// accepted it until stock submit refused it after the operator's checkpoint.
func TestCheckSubmissionRefusesThePolicyThatReachedTheCheckpoint(t *testing.T) {
	t.Parallel()
	r := newCheckSubmissionRoot(t)
	body, err := os.ReadFile(r.policy)
	if err != nil {
		t.Fatal(err)
	}
	var keys []map[string]any
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatal(err)
	}
	keys = slices.DeleteFunc(keys, func(key map[string]any) bool {
		return key["key"] == "specification.max_iterations" || key["key"] == "budgets.stage_active_time"
	})
	if body, err = json.Marshal(keys); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.policy, body, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := r.run(t)
	if !errors.Is(err, errCheckSubmissionFailed) || stdout != "" ||
		!strings.Contains(stderr, "inputs submission: validate specification policy: "+
			"specification policy key is missing: specification.max_iterations") {
		t.Fatalf("err %v\nstdout %s\nstderr %s", err, stdout, stderr)
	}
}
