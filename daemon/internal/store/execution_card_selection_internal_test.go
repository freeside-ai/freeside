package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func executionCardRunTask(t *testing.T, s *Store) domain.TaskID {
	t.Helper()
	ctx := context.Background()
	var task domain.TaskID
	if err := s.Read(ctx, func(tx *ReadTx) error {
		run, err := tx.GetRun(ctx, "run-1")
		task = run.TaskID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return task
}

func executionCardRecord(t *testing.T, s *Store, task domain.TaskID, item domain.ItemID, command string) domain.AlternateAgentRetry {
	t.Helper()
	ctx := context.Background()
	record, err := domain.NewAlternateAgentRetry(domain.AlternateAgentRetry{
		TaskID: task, Role: domain.RoleImplementer, FailedInvocationID: "inv-0", ItemID: item,
		CommandID: command, Selection: moveSelection("codex"), Pool: "pool-b",
		Qualification: domain.AlternateAgentDifferentPool, RecordedAt: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *WriteTx) error { return tx.RecordAlternateAgentRetry(ctx, record) }); err != nil {
		t.Fatalf("record card: %v", err)
	}
	return record
}

func executionCardBinding(t *testing.T, generation domain.EnrollmentGeneration, record domain.Digest) domain.AdmissionAgentBinding {
	t.Helper()
	binding := *agentBoundAdmission(t, generation).AgentBinding
	binding.SelectionSource, binding.SelectionRecordID = domain.AgentSelectionSourceCard, record
	return binding
}

func executionCardAdmission(t *testing.T, generation domain.EnrollmentGeneration, record domain.Digest) domain.ExecutionAdmission {
	t.Helper()
	admission := agentBoundAdmission(t, generation)
	binding := executionCardBinding(t, generation, record)
	cited, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: admission.InvocationID, RunID: admission.RunID,
		StageID: admission.StageID, AttemptID: admission.AttemptID,
		Backend: admission.Backend, Capabilities: admission.Capabilities,
		OperatingMode: admission.OperatingMode, CredentialMode: admission.CredentialMode,
		EgressProfile: admission.EgressProfile, ImageRef: admission.ImageRef,
		SpecDigest: admission.SpecDigest, PolicyDigest: admission.PolicyDigest,
		InputDigest: admission.InputDigest, StageInputs: admission.StageInputs,
		Base: admission.Base, Workspace: admission.Workspace,
		AuthIdentityID: admission.AuthIdentityID, AgentBinding: &binding,
		AdmittedAt: admission.AdmittedAt,
	})
	if err != nil {
		t.Fatalf("NewExecutionAdmission: %v", err)
	}
	return cited
}

func TestCardSelectionResolvesOnlyARecordedCardRetryOfTheRunsTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openAgentAdmissionStore(t)
	generation := seedAgentClosure(t, s)
	task := executionCardRunTask(t, s)
	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.PutRun(ctx, domain.Run{
			ID: "run-2", ProjectID: "proj-1", SpecDigest: agentSpecDigest, PolicyDigest: agentPolicyDigest,
		})
	}); err != nil {
		t.Fatal(err)
	}
	var otherTask domain.TaskID
	if err := s.Read(ctx, func(tx *ReadTx) error {
		run, err := tx.GetRun(ctx, "run-2")
		otherTask = run.TaskID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	card := executionCardRecord(t, s, task, "item-card", "cmd-card")
	otherTasksCard := executionCardRecord(t, s, otherTask, "item-other", "cmd-other")
	parkedMove := executionCardRecord(t, s, task, "", "cmd-move")
	for name, tc := range map[string]struct {
		record domain.Digest
		want   error
	}{
		"a card retry of the run's task":   {card.ID, nil},
		"an id no record was stored under": {"sha256:" + "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", domain.ErrAdmissionDerivationMismatch},
		"a card retry of another task":     {otherTasksCard.ID, domain.ErrAdmissionDerivationMismatch},
		"a parked move of the run's task":  {parkedMove.ID, domain.ErrAdmissionDerivationMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got domain.AlternateAgentRetry
			err := s.Read(ctx, func(tx *ReadTx) error {
				var err error
				got, err = tx.gateCardSelection(ctx, "inv-1", "run-1", executionCardBinding(t, generation, tc.record))
				return err
			})
			if tc.want == nil {
				if err != nil || got.ID != tc.record {
					t.Fatalf("gate = %s, %v; want %s", got.ID, err, tc.record)
				}
				return
			}
			if !errors.Is(err, tc.want) || errors.Is(err, ErrNotFound) {
				t.Fatalf("gate = %v, want %v and not %v", err, tc.want, ErrNotFound)
			}
		})
	}
}

func TestCardAdmissionRequiresAnAttemptThatCitesTheCard(t *testing.T) {
	t.Parallel()
	for _, withAttempt := range []bool{false, true} {
		name := "no production attempt"
		if withAttempt {
			name = "an initial attempt citing no card"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s := openAgentAdmissionStore(t)
			generation := seedAgentClosure(t, s)
			card := executionCardRecord(t, s, executionCardRunTask(t, s), "item-card", "cmd-card")
			if withAttempt {
				executionCardInitialAttempt(t, s)
			}
			err := s.Write(ctx, func(tx *WriteTx) error {
				return tx.RecordExecutionAdmission(ctx, executionCardAdmission(t, generation, card.ID))
			})
			if !errors.Is(err, domain.ErrAdmissionDerivationMismatch) {
				t.Fatalf("record = %v, want %v", err, domain.ErrAdmissionDerivationMismatch)
			}
		})
	}
}

func executionCardInitialAttempt(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	attempt := testInitialProductionAttempt()
	source, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "source", Type: domain.ArtifactKindSpecification, Digest: attempt.SourceDigest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerAgent, ProducerInvocationID: "source-input",
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: runMeta(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := json.Marshal(map[string]any{
		"specification_run_id": attempt.SpecificationRunID, "implementation_run_id": attempt.ImplementationRunID,
		"campaign_id": attempt.CampaignID, "attempt_number": 1,
		"publication_digest": attempt.PublicationDigest, "input_artifact_ids": []domain.ArtifactID{source.ID},
		"invocation_id": domain.SpecificationInvocationID(attempt.SpecificationRunID, 1), "iteration": 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutArtifact(ctx, source); err != nil {
			return err
		}
		if _, _, err := tx.RecordDispatchedOutbox(ctx,
			string(domain.SpecificationInvocationID(attempt.SpecificationRunID, 1)),
			string(domain.SpecificationInvocationRequestedKind), marker); err != nil {
			return err
		}
		if err := tx.PutProductionAttempt(ctx, attempt); err != nil {
			return err
		}
		_, err := tx.GetProductionAttemptByRun(ctx, attempt.ImplementationRunID)
		return err
	}); err != nil {
		t.Fatalf("seed initial attempt: %v", err)
	}
}
