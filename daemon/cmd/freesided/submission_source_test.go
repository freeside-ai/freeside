package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/engine"
)

const (
	sourceTestIssue           = "https://github.com/example/project/issues/82"
	declaredSourcePublication = `{"recipe":"freeside.client-publication/v2","source_issue":"` + sourceTestIssue +
		`","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`
	undeclaredSourcePublication = `{"recipe":"freeside.client-publication/v2","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`
	literalSourcePublication    = `{"title":"Test the task","body":"## Why\n\nReviewer context.\n","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`
)

type submissionSourceCase struct {
	name, task, publication string
	wantIssue, wantOmitted  string
}

func (tc submissionSourceCase) refused() bool { return tc.wantIssue == "" && tc.wantOmitted == "" }

func submissionSourceCases() []submissionSourceCase {
	return []submissionSourceCase{
		{"declared source", sourceTestIssue + "\n", declaredSourcePublication, sourceTestIssue, ""},
		{"prose task with literal text", "# Task\n\nImplement the thing.\n", literalSourcePublication, "", sourceOmittedNotAnIssue},
		{"prose task with client record", "# Task\n\nImplement the thing.\n", undeclaredSourcePublication, "", sourceOmittedNotAnIssue},
		{"issue task with literal text", sourceTestIssue + "\n", literalSourcePublication, "", ""},
		{"issue task with undeclared source", sourceTestIssue, undeclaredSourcePublication, "", ""},
		{"prose-wrapped issue with declared source", "Please handle " + sourceTestIssue + "\n", declaredSourcePublication, "", ""},
		{"issue task declaring another issue", "https://github.com/example/project/issues/83\n", declaredSourcePublication, "", ""},
	}
}

func writeSubmissionSource(t *testing.T, root string, tc submissionSourceCase) (taskPath, policyPath, publicationPath string) {
	t.Helper()
	taskPath, policyPath, publicationPath = writeSubmissionInputs(t, root)
	for path, body := range map[string]string{taskPath: tc.task, publicationPath: tc.publication} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return taskPath, policyPath, publicationPath
}

func TestSubmitCommandRefusesMixedPublicationForms(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	task, policy, publication := writeSubmissionSource(t, root, submissionSourceCase{
		task:        "# Task\n\nImplement the thing.\n",
		publication: `{"recipe":"freeside.client-publication/v2",` + strings.TrimPrefix(literalSourcePublication, "{"),
	})
	cfg := submitCommandConfig{
		DBPath: filepath.Join(root, "state.db"), SubmissionID: "mixed", ProjectID: "proj-mixed",
		TaskPath: task, PolicyPath: policy, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publication,
	}
	const want = `submit: decode publication metadata: publication mixes the recipe form and the literal form: ` +
		`"recipe" belongs to the recipe form and "title" and "body" belong to the literal form; ` +
		`keep "recipe" (with "source_issue" when the task is one GitHub issue URL) and remove "title" and "body", ` +
		`or, when the task is not one GitHub issue URL, remove "recipe" and any "source_issue" and set both "title" and "body"`
	if _, err := runSubmitCommand(t.Context(), cfg); err == nil || err.Error() != want {
		t.Fatalf("submit = %v, want %q", err, want)
	}
	for _, path := range []string{cfg.DBPath, cfg.DBPath + ".blobs", cfg.DBPath + ".submissions"} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("refused submission left %s: %v", path, err)
		}
	}
}

func mustDecodePublication(t *testing.T, body string) engine.ProductionPublication {
	t.Helper()
	var publication engine.ProductionPublication
	if err := json.Unmarshal([]byte(body), &publication); err != nil {
		t.Fatal(err)
	}
	return publication
}
