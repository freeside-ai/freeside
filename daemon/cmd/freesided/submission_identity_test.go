package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSubmissionIdentityNewWorkAndSavedManualRetry(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	task, policy, publication := writeSubmissionInputs(t, root)
	cfg := submitCommandConfig{
		DBPath: filepath.Join(root, "state.db"), TaskPath: task, PolicyPath: policy,
		WorkUnitPath: declaredWorkUnit(t), PublicationPath: publication, ProjectID: "project-submit",
	}
	seedTemplateStore(t, cfg.DBPath)
	first, err := runSubmitCommand(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	other := cfg
	other.DBPath = filepath.Join(root, "other.db")
	seedTemplateStore(t, other.DBPath)
	second, err := runSubmitCommand(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	if first.SubmissionID == second.SubmissionID || first.RunID == second.RunID ||
		first.SpecificationRunID == second.SpecificationRunID || first.CampaignID == second.CampaignID {
		t.Fatal("new work reused identity")
	}
	if err := os.Remove(task); err != nil {
		t.Fatal(err)
	}
	replayed, err := runSubmitCommand(t.Context(), submitCommandConfig{DBPath: cfg.DBPath, RetrySubmissionID: first.SubmissionID})
	if err != nil {
		t.Fatal(err)
	}
	if replayed != first {
		t.Fatal("saved manual retry changed original result")
	}
	if _, err := runSubmitCommand(t.Context(), submitCommandConfig{
		DBPath: cfg.DBPath, RetrySubmissionID: first.SubmissionID, RequireComposition: true,
	}); err == nil {
		t.Fatal("retry ignored a new composition requirement")
	}
}

func TestSubmissionIdentityJournalFailureDoesNotOpenDatabase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	task, policy, publication := writeSubmissionInputs(t, root)
	cfg := submitCommandConfig{
		DBPath: filepath.Join(root, "state.db"), TaskPath: task, PolicyPath: policy,
		WorkUnitPath: declaredWorkUnit(t), PublicationPath: publication, ProjectID: "project-submit", SubmissionID: "save-failed",
	}
	if err := os.WriteFile(cfg.DBPath+".submissions", []byte("blocked directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runSubmitCommand(t.Context(), cfg); err == nil {
		t.Fatal("submission continued without its recovery journal")
	}
	if _, err := os.Stat(cfg.DBPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal failure opened the database: %v", err)
	}
}
