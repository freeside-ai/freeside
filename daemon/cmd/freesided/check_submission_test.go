package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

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
	err := runCheckSubmissionCommand([]string{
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

func (r checkSubmissionRoot) requireRefusal(t *testing.T, want string) {
	t.Helper()
	stdout, stderr, err := r.run(t)
	if !errors.Is(err, errCheckSubmissionFailed) || stdout != "" ||
		!strings.HasPrefix(stderr, "inputs submission: "+want) ||
		!strings.HasSuffix(stderr, "; fix: correct the task, policy, publication, or work-unit file before submission\n") {
		t.Fatalf("err %v, want a refusal starting %q\nstdout %s\nstderr %s", err, want, stdout, stderr)
	}
}

func (r checkSubmissionRoot) editPolicy(t *testing.T, edit func([]domain.PolicyKey) []domain.PolicyKey) {
	t.Helper()
	body, err := os.ReadFile(r.policy)
	if err != nil {
		t.Fatal(err)
	}
	var keys []domain.PolicyKey
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatal(err)
	}
	if body, err = json.Marshal(edit(keys)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.policy, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckSubmissionAppliesSubmitsPolicyChecks(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		set    map[string]string
		remove []string
		want   string
	}{
		"missing specification key": {
			remove: []string{"specification.max_iterations", "budgets.stage_active_time"},
			want:   "validate specification policy: specification policy key is missing: specification.max_iterations",
		},
		"malformed specification key": {
			set: map[string]string{"specification.max_iterations": "many"}, want: "validate specification policy: ",
		},
		"malformed launch size": {set: map[string]string{"execution.writer_cpus": "lots"}, want: runnerio.ErrLaunchSizePolicy.Error()},
		"unknown egress profile": {
			set: map[string]string{domain.EgressProfilePolicyKey: "provider_unknown"}, want: `policy execution.egress_profile "provider_unknown": invalid egress profile`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCheckSubmissionRoot(t)
			r.editPolicy(t, func(keys []domain.PolicyKey) []domain.PolicyKey {
				provenance := keys[0].Provenance
				keys = slices.DeleteFunc(keys, func(key domain.PolicyKey) bool {
					_, replaced := tc.set[key.Key]
					return replaced || slices.Contains(tc.remove, key.Key)
				})
				for key, value := range tc.set {
					keys = append(keys, domain.PolicyKey{Key: key, Value: value, Provenance: provenance})
				}
				return keys
			})
			r.requireRefusal(t, tc.want)
		})
	}
}

func TestCheckSubmissionAppliesSubmitsSourceRule(t *testing.T) {
	t.Parallel()
	for _, tc := range submissionSourceCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCheckSubmissionRoot(t)
			for path, body := range map[string]string{r.task: tc.task, r.publication: tc.publication} {
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.refused() {
				_, submitErr := submittedSourceReference([]byte(tc.task), mustDecodePublication(t, tc.publication))
				if submitErr == nil {
					t.Fatal("submit accepts the refused case")
				}
				r.requireRefusal(t, submitErr.Error())
				return
			}
			if _, stderr, err := r.run(t); err != nil {
				t.Fatalf("err %v\nstderr %s", err, stderr)
			}
		})
	}
}

func TestCheckSubmissionRequiresTheWorkUnit(t *testing.T) {
	t.Parallel()
	r := newCheckSubmissionRoot(t)
	r.workUnit = ""
	r.requireRefusal(t, errWorkUnitRequired.Error())
}

func TestCheckSubmissionSeparatesUsageErrorsFromRefusals(t *testing.T) {
	t.Parallel()
	r := newCheckSubmissionRoot(t)
	inputs := []string{"-task", r.task, "-policy", r.policy, "-publication", r.publication}
	missingRoot := filepath.Join(filepath.Dir(r.root), "missing")
	unreadableSettings := filepath.Join(filepath.Dir(r.root), "no-settings")
	if err := os.MkdirAll(filepath.Join(unreadableSettings, "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		args  []string
		usage bool
	}{
		"unknown flag":       {[]string{"-bogus"}, true},
		"positional":         {append([]string{"-root", r.root, "extra"}, inputs...), true},
		"relative root":      {append([]string{"-root", "root"}, inputs...), true},
		"missing input":      {[]string{"-root", r.root, "-task", r.task}, true},
		"unresolvable root":  {append([]string{"-root", missingRoot}, inputs...), true},
		"settings not found": {append([]string{"-root", unreadableSettings}, inputs...), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := runCheckSubmissionCommand(tc.args, io.Discard, io.Discard)
			if err == nil || errors.Is(err, errCheckSubmissionUsage) != tc.usage {
				t.Fatalf("err %v, want usage %t", err, tc.usage)
			}
		})
	}
}
