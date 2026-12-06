package store

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func recordProjectAdmission(
	t *testing.T, s *Store, template domain.ExecutionAdmission,
	runID domain.RunID, projectID domain.ProjectID, base domain.BaseRevision,
) (domain.ExecutionAdmission, error) {
	t.Helper()
	ctx := context.Background()
	stageID := domain.StageID("stage-" + string(runID))
	attemptID := domain.AttemptID("attempt-" + string(runID))
	invocationID := domain.InvocationID("inv-" + string(runID))
	identityID := domain.AuthIdentityID("auth-" + string(runID))
	run := domain.Run{
		ID: runID, ProjectID: projectID, SpecDigest: template.SpecDigest, PolicyDigest: template.PolicyDigest,
		Stages: []domain.Stage{{
			ID: stageID, RunID: runID, Name: "implementation",
			Attempts: []domain.Attempt{{ID: attemptID, StageID: stageID, Number: 1, InvocationID: invocationID}},
		}},
	}
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: invocationID, RunID: runID, StageID: stageID, AttemptID: attemptID,
		Backend: template.Backend, Capabilities: template.Capabilities,
		OperatingMode: template.OperatingMode, CredentialMode: template.CredentialMode,
		EgressProfile: template.EgressProfile, ImageRef: template.ImageRef,
		SpecDigest: template.SpecDigest, PolicyDigest: template.PolicyDigest,
		InputDigest: template.InputDigest, Base: base, Workspace: template.Workspace,
		AuthIdentityID: &identityID, AdmittedAt: template.AdmittedAt,
	})
	if err != nil {
		t.Fatalf("NewExecutionAdmission: %v", err)
	}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: identityID, Provider: "claude", AuthStoreMutationLease: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
		}, template.AdmittedAt)
	}); err != nil {
		t.Fatalf("put run %q: %v", runID, err)
	}
	return admission, s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionAdmission(ctx, admission)
	})
}

func readProject(t *testing.T, s *Store, id domain.ProjectID) (domain.Project, error) {
	t.Helper()
	var project domain.Project
	err := s.Read(context.Background(), func(tx *ReadTx) error {
		var err error
		project, err = tx.GetProject(context.Background(), id)
		return err
	})
	return project, err
}

func countAdmissions(t *testing.T, s *Store, invocationID domain.InvocationID) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM execution_admissions WHERE invocation_id = ?`,
		invocationID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestExecutionAdmissionRegistersProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission := seedAdmission(t, nil)

	want := domain.Project{ID: "proj-1", Repo: admission.Base.Repo, RepositoryID: admission.Base.RepositoryID}
	got, err := readProject(t, s, "proj-1")
	if err != nil {
		t.Fatalf("project after admission: %v", err)
	}
	if got != want {
		t.Fatalf("project = %+v, want %+v", got, want)
	}

	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionAdmission(ctx, admission)
	}); err != nil {
		t.Fatalf("replay admission: %v", err)
	}

	if _, err := recordProjectAdmission(t, s, admission, "run-2", "proj-2", admission.Base); err != nil {
		t.Fatalf("second project on the same repository: %v", err)
	}
	second, err := readProject(t, s, "proj-2")
	if err != nil {
		t.Fatalf("second project: %v", err)
	}
	if second.Repo != admission.Base.Repo || second.RepositoryID != admission.Base.RepositoryID {
		t.Fatalf("second project = %+v, want %s (%d)", second, admission.Base.Repo, admission.Base.RepositoryID)
	}
}

func TestExecutionAdmissionReplayHealsMissingProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission := seedAdmission(t, nil)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM projects`); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionAdmission(ctx, admission)
	}); err != nil {
		t.Fatalf("replay admission: %v", err)
	}
	if _, err := readProject(t, s, "proj-1"); err != nil {
		t.Fatalf("project after replay: %v", err)
	}
}

func TestExecutionAdmissionRefusesProjectRebinding(t *testing.T) {
	t.Parallel()
	for name, repo := range map[string]string{
		"other repository":            "owner/other",
		"same name, other repository": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admission := seedAdmission(t, nil)
			other := admission.Base
			other.RepositoryID = 515151
			if repo != "" {
				other.Repo = repo
			}

			rebinding, err := recordProjectAdmission(t, s, admission, "run-2", "proj-1", other)
			if !errors.Is(err, ErrImmutableConflict) {
				t.Fatalf("rebinding admission err = %v, want ErrImmutableConflict", err)
			}
			if n := countAdmissions(t, s, rebinding.InvocationID); n != 0 {
				t.Fatalf("rebinding admission rows = %d, want 0", n)
			}
			want := domain.Project{ID: "proj-1", Repo: admission.Base.Repo, RepositoryID: admission.Base.RepositoryID}
			if got, err := readProject(t, s, "proj-1"); err != nil || got != want {
				t.Fatalf("project after refused rebinding = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

func TestExecutionAdmissionFollowsRepositoryRename(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission := seedAdmission(t, nil)
	renamed := admission.Base
	renamed.Repo = "owner/renamed"

	if _, err := recordProjectAdmission(t, s, admission, "run-2", "proj-1", renamed); err != nil {
		t.Fatalf("admission under the renamed repository: %v", err)
	}
	want := domain.Project{ID: "proj-1", Repo: renamed.Repo, RepositoryID: renamed.RepositoryID}
	if got, err := readProject(t, s, "proj-1"); err != nil || got != want {
		t.Fatalf("project after rename = %+v, %v; want %+v", got, err, want)
	}

	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionAdmission(ctx, admission)
	}); err != nil {
		t.Fatalf("replay of the old-name admission: %v", err)
	}
	if got, err := readProject(t, s, "proj-1"); err != nil || got != want {
		t.Fatalf("project after old-name replay = %+v, %v; want %+v", got, err, want)
	}
}

func TestClosableSourceReportsMissingProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTemplateStore(t, Options{})
	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.closableSource(ctx, domain.WorkUnitDeclaration{ProjectID: "proj-missing", RunID: "run-1"})
		return err
	})
	if !errors.Is(err, ErrProjectAuthorityMissing) {
		t.Fatalf("closable source err = %v, want ErrProjectAuthorityMissing", err)
	}
	if errors.Is(err, ErrNotFound) {
		t.Fatalf("closable source err = %v wraps ErrNotFound", err)
	}
}
