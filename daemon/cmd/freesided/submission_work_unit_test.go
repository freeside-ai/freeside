package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var undeclaredSubmission = submissionSourceCase{
	name: "undeclared", task: "# Task\n\nImplement the thing.\n", publication: literalSourcePublication,
	wantOmitted: sourceOmittedNotAnIssue,
}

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

func undeclaredPreflight(t *testing.T, submissionID string) ([]string, *fakePreflightEnvironment, preflightConfig) {
	t.Helper()
	args, env := preflightFixture(t)
	args = append(args, "-work-unit", "", "-submission-id", submissionID)
	cfg, err := parsePreflightConfig(args, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		cfg.TaskPath: undeclaredSubmission.task, cfg.PublicationPath: undeclaredSubmission.publication,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return args, env, cfg
}

func checkWorkUnitPreflightRefusal(t *testing.T, manifest compositionManifest, err error) compositionCheck {
	t.Helper()
	check := sourceIdentityCheck(t, manifest)
	if !errors.Is(err, errCompositionPreflight) || manifest.Status != compositionFailed || check.Status != compositionFailed {
		t.Fatalf("preflight = %v, status %s, identity check %s; want a failed manifest", err, manifest.Status, check.Status)
	}
	if check.Evidence != errWorkUnitRequired.Error() || !strings.Contains(check.Remediation, "work-unit declaration") {
		t.Fatalf("identity check = %+v, want submit's refusal and the declaration named", check)
	}
	return check
}

func TestPreflightRequiresWorkUnit(t *testing.T) {
	t.Parallel()
	args, env, _ := undeclaredPreflight(t, "undeclared")
	manifest, err := runSourcePreflight(t, args, env)
	checkWorkUnitPreflightRefusal(t, manifest, err)

	declared := append(append([]string{}, args...), "-work-unit", declaredWorkUnit(t))
	manifest, err = runSourcePreflight(t, declared, env)
	if check := sourceIdentityCheck(t, manifest); err != nil || check.Status != compositionPassed {
		t.Fatalf("declared preflight = %v, identity check %s (%s), want passed", err, check.Status, check.Evidence)
	}
}

func TestPreflightResumesRetainedUndeclaredSubmission(t *testing.T) {
	t.Parallel()
	saved, _ := retainHistoricalSource(t, undeclaredSubmission)
	args, env, cfg := undeclaredPreflight(t, saved.SubmissionID)
	env.rig.Resources.DatabasePath = saved.DBPath
	manifest, err := runSourcePreflight(t, args, env)
	if check := sourceIdentityCheck(t, manifest); err != nil || check.Status != compositionPassed {
		t.Fatalf("resumed preflight = %v, identity check %s (%s), want passed", err, check.Status, check.Evidence)
	}

	journal, err := os.ReadFile(submissionJournalPath(saved.DBPath, saved.SubmissionID))
	if err != nil {
		t.Fatal(err)
	}
	copiedJournal := submissionJournalPath(saved.DBPath, "copied")
	if err := os.WriteFile(copiedJournal, journal, 0o600); err != nil { //nolint:gosec // test-owned path under TempDir
		t.Fatal(err)
	}
	copied := append(append([]string{}, args[:len(args)-1]...), "copied")
	manifest, err = runSourcePreflight(t, copied, env)
	checkWorkUnitPreflightRefusal(t, manifest, err)

	if err := os.WriteFile(cfg.TaskPath, []byte("# Task\n\nImplement another thing.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err = runSourcePreflight(t, args, env)
	checkWorkUnitPreflightRefusal(t, manifest, err)

	if err := os.WriteFile(cfg.TaskPath, []byte(undeclaredSubmission.task), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cfg.RigTokenFile); err != nil {
		t.Fatal(err)
	}
	manifest, err = runSourcePreflight(t, args, env)
	if check := checkWorkUnitPreflightRefusal(t, manifest, err); !strings.Contains(check.Remediation, "once the rig is available") {
		t.Fatalf("preflight without a rig: remediation %q does not name the rig", check.Remediation)
	}
}

func TestPreflightRefusesDeclaredJournalWithoutWorkUnit(t *testing.T) {
	t.Parallel()
	args, env, cfg := undeclaredPreflight(t, "declared")
	dbPath := filepath.Join(t.TempDir(), "state.db")
	prepared, err := prepareSubmission(submitCommandConfig{
		DBPath: dbPath, SubmissionID: "declared", ProjectID: cfg.ProjectID,
		TaskPath: cfg.TaskPath, PolicyPath: cfg.PolicyPath, PublicationPath: cfg.PublicationPath,
		WorkUnitPath: declaredWorkUnit(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retainSubmission(prepared); err != nil {
		t.Fatal(err)
	}
	env.rig.Resources.DatabasePath = dbPath
	manifest, err := runSourcePreflight(t, args, env)
	checkWorkUnitPreflightRefusal(t, manifest, err)
}
