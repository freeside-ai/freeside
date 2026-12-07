package main

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestTaskLineFlag(t *testing.T) {
	t.Parallel()
	var lines taskLineFlag
	for _, value := range []string{
		"implementer=codex-a/codex_cli/gpt-5.1-codex/high", "reviewer=claude-b/claude_code/claude-opus-4-5/medium",
	} {
		if err := lines.Set(value); err != nil {
			t.Fatalf("Set(%q): %v", value, err)
		}
	}
	want := taskLineFlag{
		{Role: domain.RoleImplementer, Selection: &domain.TaskLineSelection{
			EnrollmentID: "codex-a/codex_cli", ModelID: "gpt-5.1-codex", Effort: "high",
		}},
		{Role: domain.RoleReviewer, Selection: &domain.TaskLineSelection{
			EnrollmentID: "claude-b/claude_code", ModelID: "claude-opus-4-5", Effort: "medium",
		}},
	}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("lines = %+v, want %+v", lines, want)
	}
	for _, value := range []string{
		"", "implementer", "=e/m/high", "implementer=", "implementer=codex", "implementer=e/m", "implementer=e//high",
		"implementer=e/m/", "implementer=/m/high", "implementer=e/c/m/",
	} {
		if err := new(taskLineFlag).Set(value); err == nil {
			t.Fatalf("Set(%q) accepted a value that is not role=enrollment/model/effort", value)
		}
	}
}

func TestSubmitCommandTaskLinesHoldAtAdmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	cfg := submitCommandConfig{
		SubmissionID: "lines-admission",
		DBPath:       filepath.Join(root, "freeside.db"),
		TaskPath:     taskPath, PolicyPath: policyPath, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
		ProjectID: "proj-submit",
		TaskLines: []domain.TaskLineChoice{
			{Role: domain.RoleSpecifier, Agent: "claude-b"}, {Role: domain.RoleReviewer, Agent: "codex"},
		},
	}
	seedTemplateStore(t, cfg.DBPath)
	result, err := runSubmitCommand(ctx, cfg)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	st := storetest.Open(t, cfg.DBPath, store.Options{})
	defer func() { _ = st.Close() }()
	check := func(runID domain.RunID) {
		t.Helper()
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			for _, want := range cfg.TaskLines {
				line, found, err := engine.RunTaskLine(ctx, tx, agenttree.Tree{}, runID, want.Role)
				if err != nil || !found || line.Agent != want.Agent || line.Source != domain.TaskLineSourceCLISubmit {
					t.Fatalf("%s line at admission = %+v, %t, %v; want agent %q", want.Role, line, found, err, want.Agent)
				}
			}
			if _, found, err := engine.RunTaskLine(ctx, tx, agenttree.Tree{}, runID, domain.RoleImplementer); err != nil || found {
				t.Fatalf("implementer line at admission = %t, %v; want none", found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetRun(ctx, result.ImplementationRunID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("implementation run at submission = %v, want it not yet stored", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(result.SpecificationRunID)

	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		specification, err := tx.GetRun(ctx, result.SpecificationRunID)
		if err != nil {
			return err
		}
		return tx.PutRun(ctx, domain.Run{
			ID: result.ImplementationRunID, ProjectID: specification.ProjectID, TaskID: specification.TaskID,
			SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{},
		})
	}); err != nil {
		t.Fatalf("store the implementation run: %v", err)
	}
	check(result.ImplementationRunID)
}
