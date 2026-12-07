package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAbandonKeepsReleaseWhenRetirementFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	recipe := domain.Digest("sha256:abandon-recipe")
	approved := map[domain.Digest]bool{recipe: true}
	seedTemplateStore(t, dbPath)
	st, _, err := openStoreWithTopicKey(ctx, dbPath, store.Options{ApprovedRecipes: approved})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	at := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "abandon-evidence", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:abandon-evidence",
		Provenance: domain.Provenance{ProducerClass: domain.ProducerVerifier, ProducerInvocationID: "abandon-invocation", HeadBinding: domain.HeadBound, SourceHeadSHA: "cafebabe", VerificationRecipeDigest: &recipe, SensitivityClass: domain.SensitivityNormal},
		Metadata:   domain.EvidenceMetadata{MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 1, CreatedAt: at, Source: domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable},
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	runID := domain.RunID("abandon-failure-run")
	var taskID domain.TaskID
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{ID: runID, ProjectID: "abandon-project", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}); err != nil {
			return err
		}
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		taskID = run.TaskID
		if err := tx.RecordTaskStart(ctx, runID, at); err != nil {
			return err
		}
		for _, id := range []domain.ItemID{"execution-failure-a", "execution-failure-z"} {
			input := domain.AttentionItemInput{
				ID: id, ProjectID: run.ProjectID, Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
				Type: domain.AttentionExecutionFailure, Priority: domain.PriorityHigh, Reason: "Recovery needed.",
				RequestedDecision: []domain.Action{domain.ActionStop}, ItemVersion: 1, Status: domain.StatusOpen, InterruptionClass: domain.InterruptionExceptional,
			}
			if id == "execution-failure-z" {
				input.EvidenceSnapshot = []domain.Artifact{artifact}
			}
			item, err := domain.NewAttentionItem(input, approved)
			if err != nil {
				return err
			}
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	result, err := runAbandonCommand(ctx, abandonCommandConfig{DBPath: dbPath, TaskID: taskID})
	if err == nil || !result.Released || !result.WorkflowClosed || result.CleanupComplete ||
		!strings.Contains(err.Error(), "-episode 1") || !strings.Contains(err.Error(), "execution-failure-z") {
		t.Fatalf("retirement error = %v", err)
	}
	st, err = store.OpenExisting(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		if err := tx.RequireRunWorkflowOpen(ctx, runID); !errors.Is(err, store.ErrTaskWorkflowClosed) {
			t.Fatalf("cleanup failure reopened workflow: %v", err)
		}
		task, err := tx.GetTask(ctx, taskID)
		if err != nil {
			return err
		}
		if state := task.DisplayLifecycle(nil); state == nil || *state != domain.TaskAbandoned || domain.TaskWIP(task) {
			t.Fatalf("release rolled back: %+v", task)
		}
		for _, id := range []domain.ItemID{"execution-failure-a", "execution-failure-z"} {
			item, err := tx.GetAttentionItemRecord(ctx, id)
			if err != nil {
				return err
			}
			if item.Status != domain.StatusOpen || item.ItemVersion != 1 {
				t.Fatalf("partial retirement persisted: %+v", item)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
