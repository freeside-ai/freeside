package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func checkWorkUnitRefusal(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, errWorkUnitRequired) {
		t.Fatalf("error = %v, want the work-unit declaration refusal", err)
	}
	for _, want := range []string{"--work-unit", smallestWorkUnit} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not name %s", err, want)
		}
	}
}

func TestSubmitCommandRequiresWorkUnit(t *testing.T) {
	t.Parallel()
	for name, submissionID := range map[string]string{"generated identity": "", "prepared identity": "undeclared"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			task, policy, publication := writeSubmissionInputs(t, root)
			cfg := submitCommandConfig{
				DBPath: filepath.Join(root, "state.db"), SubmissionID: submissionID, ProjectID: "proj-undeclared",
				TaskPath: task, PolicyPath: policy, PublicationPath: publication,
			}
			_, err := runSubmitCommand(t.Context(), cfg)
			checkWorkUnitRefusal(t, err)
			for _, path := range []string{cfg.DBPath, cfg.DBPath + ".blobs", cfg.DBPath + ".submissions"} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("refused submission left %s: %v", path, err)
				}
			}
			cfg.WorkUnitPath = declaredWorkUnit(t)
			seedTemplateStore(t, cfg.DBPath)
			declared, err := runSubmitCommand(t.Context(), cfg)
			if err != nil || declared.WorkUnitID != domain.WorkUnitIDForRun(declared.RunID) {
				t.Fatalf("declared submit = %+v, %v; want the run's work unit", declared, err)
			}
		})
	}
}
