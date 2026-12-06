package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func executionRulesTwoRuns(t *testing.T) (*Store, domain.ExecutionAdmission, domain.ExecutionAdmission) {
	t.Helper()
	s, admission := seedAdmission(t, nil)
	other, err := recordProjectAdmission(t, s, admission, "run-2", "proj-2", admission.Base)
	if err != nil {
		t.Fatalf("record the second run's admission: %v", err)
	}
	return s, admission, other
}

func executionRulesExport(t *testing.T, admission domain.ExecutionAdmission, evidence *domain.Digest) domain.ExecutionExport {
	t.Helper()
	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: admission.InvocationID, AdmissionID: admission.ID,
		ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", EvidenceManifestDigest: evidence,
		RecordedAt: admission.AdmittedAt.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExecutionExport: %v", err)
	}
	return export
}

func executionRulesMilestones(t *testing.T, s *Store, runID domain.RunID) []domain.RunMilestone {
	t.Helper()
	var milestones []domain.RunMilestone
	if err := s.Read(context.Background(), func(tx *ReadTx) error {
		var err error
		milestones, err = tx.ListRunMilestones(context.Background(), runID)
		return err
	}); err != nil {
		t.Fatalf("list milestones of %s: %v", runID, err)
	}
	return milestones
}

func TestExecutionMilestonesCarryTheFactsInstantAndNeverBackfillOnReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission, other := executionRulesTwoRuns(t)
	export := executionRulesExport(t, admission, nil)
	outcome := domain.ExecutionOutcome{
		InvocationID: other.InvocationID, AdmissionID: other.ID,
		Status: domain.ExecutionOutcomeLost, RecordedAt: other.AdmittedAt.Add(2 * time.Hour),
	}
	write := func() error {
		return s.Write(ctx, func(tx *WriteTx) error {
			if err := tx.RecordExecutionAdmission(ctx, admission); err != nil {
				return err
			}
			if err := tx.RecordExecutionExport(ctx, export); err != nil {
				return err
			}
			return tx.RecordExecutionOutcome(ctx, outcome)
		})
	}
	if err := write(); err != nil {
		t.Fatalf("record export and outcome: %v", err)
	}
	instants := map[domain.RunMilestoneKind]time.Time{}
	for _, m := range append(executionRulesMilestones(t, s, "run-1"), executionRulesMilestones(t, s, "run-2")...) {
		instants[m.Kind] = m.RecordedAt
	}
	if got := instants[domain.MilestoneExecutionExportRecorded]; !got.Equal(export.RecordedAt) {
		t.Errorf("export milestone instant = %v, want the export's own %v", got, export.RecordedAt)
	}
	if got := instants[domain.MilestoneExecutionOutcomeRecorded]; !got.Equal(outcome.RecordedAt) {
		t.Errorf("outcome milestone instant = %v, want the outcome's own %v", got, outcome.RecordedAt)
	}

	if _, err := s.db.ExecContext(ctx, `DELETE FROM run_milestones`); err != nil {
		t.Fatalf("drop milestones as a pre-0024 database lacks them: %v", err)
	}
	if err := write(); err != nil {
		t.Fatalf("replay: %v", err)
	}
	for _, run := range []domain.RunID{"run-1", "run-2"} {
		if got := executionRulesMilestones(t, s, run); len(got) != 0 {
			t.Errorf("milestones of %s after replay = %v, want none backfilled", run, got)
		}
	}
}

func TestExecutionTerminalRowsCheckTheirAdmissionColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		retarget string
		read     func(*ReadTx) error
	}{
		{"import start", `UPDATE current_import_starts SET admission_id = ? WHERE invocation_id = 'inv-1'`, func(tx *ReadTx) error {
			_, err := tx.GetCurrentImportStart(ctx, "inv-1")
			return err
		}},
		{"export rejection", `UPDATE export_rejections SET admission_id = ? WHERE invocation_id = 'inv-1'`, func(tx *ReadTx) error {
			_, err := tx.GetExportRejection(ctx, "inv-1")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, admission, other := executionRulesTwoRuns(t)
			rejection, err := domain.NewExportRejection(domain.ExportRejectionInput{
				InvocationID: admission.InvocationID, AdmissionID: admission.ID,
				Findings:      []domain.ExportRejectionFinding{{Kind: "allowlist_violation", Path: "dist/bundle.js"}},
				TotalFindings: 1, RecordedAt: admission.AdmittedAt.Add(time.Hour),
			})
			if err != nil {
				t.Fatalf("NewExportRejection: %v", err)
			}
			if err := s.Write(ctx, func(tx *WriteTx) error {
				if err := tx.RecordCurrentImportStart(ctx, domain.CurrentImportStart{
					InvocationID: admission.InvocationID, AdmissionID: admission.ID,
				}); err != nil {
					return err
				}
				return tx.RecordExportRejection(ctx, rejection)
			}); err != nil {
				t.Fatalf("record: %v", err)
			}
			if _, err := s.db.ExecContext(ctx, tc.retarget, other.ID); err != nil {
				t.Fatalf("retarget the admission column: %v", err)
			}
			if err := s.Read(ctx, tc.read); !errors.Is(err, errRowInconsistent) {
				t.Fatalf("read of a retargeted admission column = %v, want %v", err, errRowInconsistent)
			}
		})
	}
}

func TestExecutionOutcomeMustNameItsOwnAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission, other := executionRulesTwoRuns(t)
	err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
			InvocationID: admission.InvocationID, AdmissionID: other.ID,
			Status: domain.ExecutionOutcomeLost, RecordedAt: admission.AdmittedAt.Add(time.Hour),
		})
	})
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("outcome naming another admission = %v, want %v", err, domain.ErrParentKeyMismatch)
	}
}

func TestExportEvidenceColumnNamesTheBodysManifest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission := seedAdmission(t, nil)
	evidence := domain.Digest("sha256:evidence")
	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionExport(ctx, executionRulesExport(t, admission, &evidence))
	}); err != nil {
		t.Fatalf("record export: %v", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE execution_exports SET evidence_manifest_digest = 'sha256:other' WHERE invocation_id = 'inv-1'`); err != nil {
		t.Fatalf("retarget the evidence column: %v", err)
	}
	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetExecutionExport(ctx, "inv-1")
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("read of a retargeted evidence column = %v, want %v", err, errRowInconsistent)
	}
}

func TestAdmissionColumnsEachAgreeWithTheBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, stmt := range map[string]string{
		"admission id":                 `UPDATE execution_admissions SET id = 'sha256:other' WHERE invocation_id = 'inv-1'`,
		"admitted at":                  `UPDATE execution_admissions SET admitted_at = '2030-01-01T00:00:00Z' WHERE invocation_id = 'inv-1'`,
		"agent column on a legacy row": `UPDATE execution_admissions SET agent_digest = 'sha256:forged' WHERE invocation_id = 'inv-1'`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := seedAdmission(t, nil)
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			err := s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetExecutionAdmissionRecord(ctx, "inv-1")
				return err
			})
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("read of a tampered column = %v, want %v", err, errRowInconsistent)
			}
		})
	}
}

func TestAgentBoundAdmissionEnrollmentBelongsToItsIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openAgentAdmissionStore(t)
	generation := seedAgentClosure(t, s)
	bound := agentBoundAdmission(t, generation)
	otherIdentity := domain.AuthIdentityID("auth-2")
	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: otherIdentity, Provider: "claude", AuthStoreMutationLease: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
		}, bound.AdmittedAt)
	}); err != nil {
		t.Fatalf("record the other identity: %v", err)
	}
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: bound.InvocationID, RunID: bound.RunID,
		StageID: bound.StageID, AttemptID: bound.AttemptID,
		Backend: bound.Backend, Capabilities: bound.Capabilities,
		OperatingMode: bound.OperatingMode, CredentialMode: bound.CredentialMode,
		EgressProfile: bound.EgressProfile, ImageRef: bound.ImageRef,
		SpecDigest: bound.SpecDigest, PolicyDigest: bound.PolicyDigest,
		InputDigest: bound.InputDigest, StageInputs: bound.StageInputs,
		Base: bound.Base, Workspace: bound.Workspace,
		AuthIdentityID: &otherIdentity, AgentBinding: bound.AgentBinding,
		AdmittedAt: bound.AdmittedAt,
	})
	if err != nil {
		t.Fatalf("NewExecutionAdmission: %v", err)
	}
	err = s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionAdmission(ctx, admission)
	})
	if !errors.Is(err, domain.ErrAdmissionDerivationMismatch) {
		t.Fatalf("admission whose enrollment belongs to another identity = %v, want %v",
			err, domain.ErrAdmissionDerivationMismatch)
	}
}
