package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	intakeIntRepo   = "owner/repo"
	intakeIntRepoID = int64(84958515)
	intakeIntIssue  = 7
	intakeIntLabel  = "freeside"
)

var intakeIntTS = time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)

func seedBoundIntakeOccurrence(t *testing.T, ctx context.Context, tx *WriteTx) domain.IntakeOccurrence {
	t.Helper()
	return seedBoundIntakeOccurrenceOfTask(t, ctx, tx, "")
}

func seedBoundIntakeOccurrenceOfTask(t *testing.T, ctx context.Context, tx *WriteTx, taskID domain.TaskID) domain.IntakeOccurrence {
	t.Helper()
	policy, err := domain.NewResolvedPolicy("intake-internal-run", []domain.PolicyKey{{
		Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
	}})
	if err != nil {
		t.Fatalf("resolved policy: %v", err)
	}
	handle := domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(policy.RunID))
	proposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handle, Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 10, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatalf("proposal: %v", err)
	}
	if err := tx.PutRun(ctx, domain.Run{
		ID: policy.RunID, TaskID: taskID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
	}); err != nil {
		t.Fatalf("put run: %v", err)
	}
	if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
		t.Fatalf("put resolved policy: %v", err)
	}
	project, err := domain.NewProject("project-1", intakeIntRepo, intakeIntRepoID)
	if err != nil {
		t.Fatalf("build project: %v", err)
	}
	if err := tx.RegisterProject(ctx, project); err != nil {
		t.Fatalf("register project: %v", err)
	}
	policyArtifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "policy-art-1", Type: domain.ArtifactKindPolicy, Digest: policy.Digest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerDaemon, ProducerInvocationID: "inv-policy",
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: runMeta(),
	}, nil)
	if err != nil {
		t.Fatalf("policy artifact: %v", err)
	}
	if err := tx.PutArtifact(ctx, policyArtifact); err != nil {
		t.Fatalf("put policy artifact: %v", err)
	}

	occurrence, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeIntRepo, intakeIntRepoID, intakeIntIssue, intakeIntLabel, intakeIntTS)
	if err != nil {
		t.Fatalf("allocate occurrence: %v", err)
	}
	if _, err := tx.MintIntakeDeclaration(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1, policy.RunID); err != nil {
		t.Fatalf("mint intake declaration: %v", err)
	}
	instance, _, err := tx.AllocateProposalInstance(ctx, occurrence.ProposalAdmissionKey(), "batch-1", proposal, intakeIntTS)
	if err != nil {
		t.Fatalf("allocate instance: %v", err)
	}
	artifact, err := instance.EvidenceArtifact()
	if err != nil {
		t.Fatalf("evidence artifact: %v", err)
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ItemID(instance.ID), ProjectID: "project-1",
		Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: "batch-1"},
		Type:    domain.AttentionTaskProposal, Priority: domain.PriorityNormal,
		Reason:            "start the accepted work",
		RequestedDecision: []domain.Action{domain.ActionStart, domain.ActionStartWithChanges, domain.ActionDecline, domain.ActionSnooze},
		EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
		InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
	}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
	if err != nil {
		t.Fatalf("attention item: %v", err)
	}
	if err := tx.PutAttentionItem(ctx, item); err != nil {
		t.Fatalf("put item: %v", err)
	}
	if err := tx.BindProposalItem(ctx, domain.ItemID(instance.ID), instance.ID, proposal.Digest, nil); err != nil {
		t.Fatalf("bind proposal item: %v", err)
	}
	bound, err := tx.BindIntakeAdmission(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1, instance.ID, "policy-art-1")
	if err != nil {
		t.Fatalf("bind admission: %v", err)
	}
	return bound
}

func TestIntakeLatchRejectsTamperedNonPresentOpenItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		occurrence := seedBoundIntakeOccurrence(t, ctx, tx)
		occurrence.State = domain.IntakeOccurrenceAbsent
		if err := tx.putIntakeOccurrence(ctx, occurrence); err != nil {
			return err
		}
		if _, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeIntRepo, intakeIntRepoID, intakeIntIssue, intakeIntLabel, intakeIntTS); !errors.Is(err, ErrIntakeAdmissionInconsistent) {
			return fmt.Errorf("tampered latch not rejected, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateRejectsTamperedSubject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		occurrence := seedBoundIntakeOccurrence(t, ctx, tx)
		occurrence.Admission.Subject.ProjectID = "project-foreign"
		if err := tx.putIntakeOccurrence(ctx, occurrence); err != nil {
			return err
		}
		if _, err := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); !errors.Is(err, ErrIntakeAdmissionInconsistent) {
			return fmt.Errorf("tampered subject not rejected, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateRejectsFalseSupersession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		occurrence := seedBoundIntakeOccurrence(t, ctx, tx)
		occurrence.State = domain.IntakeOccurrenceAbsent
		occurrence.Supersession = &domain.IntakeSupersession{
			Reason: domain.IntakeSupersededLabelRemoved, RecordedAt: intakeIntTS,
		}
		if err := tx.putIntakeOccurrence(ctx, occurrence); err != nil {
			return err
		}
		if _, err := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); !errors.Is(err, ErrIntakeAdmissionInconsistent) {
			return fmt.Errorf("false supersession not rejected, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeProposalItemAuthenticatesAdmittedDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		occurrence := seedBoundIntakeOccurrence(t, ctx, tx)
		instanceID := occurrence.Admission.ProposalInstanceID
		admitted := occurrence.Admission.ProposalDigest
		if _, err := tx.authenticatedProposalItem(ctx, instanceID, admitted); err != nil {
			return fmt.Errorf("admitted digest rejected: %w", err)
		}
		wrong := domain.Digest(contentaddr.Sum([]byte("never-admitted")))
		if _, err := tx.authenticatedProposalItem(ctx, instanceID, wrong); !errors.Is(err, ErrIntakeAdmissionInconsistent) {
			return fmt.Errorf("non-admitted digest not rejected, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateToleratesUnavailablePolicyArtifact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		seedBoundIntakeOccurrence(t, ctx, tx)
		if _, err := tx.tx.ExecContext(ctx, `DELETE FROM artifacts WHERE id = ?`, "policy-art-1"); err != nil {
			return err
		}
		got, err := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1)
		if err != nil {
			return fmt.Errorf("occurrence unreadable after its policy artifact was removed: %w", err)
		}
		if got.Admission == nil {
			return errors.New("reconstructed occurrence lost its admission")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateRejectsTamperedPolicyArtifactID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		occurrence := seedBoundIntakeOccurrence(t, ctx, tx)
		occurrence.Admission.Subject.PolicyArtifactID = "art-foreign"
		body, err := encode(occurrence)
		if err != nil {
			return err
		}
		if _, err := tx.tx.ExecContext(ctx,
			`UPDATE intake_occurrences SET body = ? WHERE repository_id = ? AND issue_number = ? AND label = ? AND ordinal = ?`,
			body, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); err != nil {
			return err
		}
		if _, err := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); !errors.Is(err, errRowInconsistent) {
			return fmt.Errorf("body-only tampered policy artifact id not rejected, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateRejectsTamperedItemType(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		occurrence := seedBoundIntakeOccurrence(t, ctx, tx)
		itemID := domain.ItemID(occurrence.Admission.ProposalInstanceID)
		item, err := tx.GetAttentionItem(ctx, itemID)
		if err != nil {
			return err
		}
		item.Subject = domain.Subject{Type: domain.SubjectRun, ID: item.Subject.ID}
		body, err := encode(item)
		if err != nil {
			return err
		}
		if _, err := tx.tx.ExecContext(ctx, `UPDATE attention_items SET body = ? WHERE id = ?`, body, itemID); err != nil {
			return err
		}
		seedDecisionSurface(t, ctx, tx.tx, item)
		if _, err := tx.SupersedeIntakeProposal(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1,
			domain.IntakeSupersededLabelRemoved, domain.IntakeOccurrenceAbsent, intakeIntTS); !errors.Is(err, ErrIntakeAdmissionInconsistent) {
			return fmt.Errorf("tampered item type not rejected, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateRejectsFabricatedRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		occurrence := seedBoundIntakeOccurrence(t, ctx, tx)
		occurrence.Refusal = &domain.IntakeStartRefusal{
			Reason: domain.IntakeRefusalWIPCapExhausted, RecordedAt: intakeIntTS,
		}
		body, err := encode(occurrence)
		if err != nil {
			return err
		}
		if _, err := tx.tx.ExecContext(ctx,
			`UPDATE intake_occurrences SET body = ? WHERE repository_id = ? AND issue_number = ? AND label = ? AND ordinal = ?`,
			body, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); err != nil {
			return err
		}
		if _, err := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); !errors.Is(err, errRowInconsistent) {
			return fmt.Errorf("fabricated refusal not rejected, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateRejectsSupersessionOfDecidedProposal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		occurrence := seedBoundIntakeOccurrence(t, ctx, tx)
		instanceID := occurrence.Admission.ProposalInstanceID
		itemID := domain.ItemID(instanceID)
		if _, err := tx.supersedeOpenProposalItem(ctx, instanceID, occurrence.Admission.ProposalDigest,
			domain.IntakeSupersededIssueClosed, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)); err != nil {
			return err
		}
		if _, err := tx.tx.ExecContext(ctx,
			`INSERT INTO commands (command_id, item_id, item_version, pr_head_sha, device_id, action, entity_version, as_of_revision, body)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			"cmd-swc", string(itemID), 1, "sha", "dev", "start_with_changes", 1, 1, "{}"); err != nil {
			return err
		}
		if _, err := tx.tx.ExecContext(ctx,
			`INSERT INTO effect_proposal_decisions (instance_id, command_id, action, selected_digest, decided_at)
			 VALUES (?, ?, 'start_with_changes', ?, ?)`,
			string(instanceID), "cmd-swc", string(occurrence.Admission.ProposalDigest), "2026-08-11T12:00:00Z"); err != nil {
			return err
		}
		occurrence.State = domain.IntakeOccurrenceAbsent
		occurrence.Supersession = &domain.IntakeSupersession{
			Reason: domain.IntakeSupersededLabelRemoved, RecordedAt: intakeIntTS,
		}
		if err := tx.putIntakeOccurrence(ctx, occurrence); err != nil {
			return err
		}
		if _, err := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); !errors.Is(err, ErrIntakeAdmissionInconsistent) {
			return fmt.Errorf("supersession of a decided proposal not rejected, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateRejectsImpossibleSupersessionReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		seedBoundIntakeOccurrence(t, ctx, tx)
		occ, err := tx.SupersedeIntakeProposal(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1,
			domain.IntakeSupersededLabelRemoved, domain.IntakeOccurrenceAbsent, intakeIntTS)
		if err != nil {
			return err
		}
		occ.Supersession.Reason = domain.IntakeSupersededIssueClosed
		if err := tx.putIntakeOccurrence(ctx, occ); err != nil {
			return err
		}
		if _, err := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); !errors.Is(err, ErrIntakeAdmissionInconsistent) {
			return fmt.Errorf("impossible issue_closed+absent supersession not rejected, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateRejectsTamperedSupersessionReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		seedBoundIntakeOccurrence(t, ctx, tx)
		occ, err := tx.SupersedeIntakeProposal(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1,
			domain.IntakeSupersededIssueClosed, domain.IntakeOccurrenceClosed, intakeIntTS)
		if err != nil {
			return err
		}
		occ.Supersession.Reason = domain.IntakeSupersededLabelRemoved
		body, err := encode(occ)
		if err != nil {
			return err
		}
		if _, err := tx.tx.ExecContext(ctx,
			`UPDATE intake_occurrences SET body = ? WHERE repository_id = ? AND issue_number = ? AND label = ? AND ordinal = ?`,
			body, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); err != nil {
			return err
		}
		if _, err := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); !errors.Is(err, errRowInconsistent) {
			return fmt.Errorf("body-only tampered supersession reason not rejected, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateRejectsCrossRepositoryProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		policy, err := domain.NewResolvedPolicy("intake-cross-run", []domain.PolicyKey{{
			Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
				Source: domain.ProvenanceOverride,
				Digest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			},
		}})
		if err != nil {
			return err
		}
		handle := domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(policy.RunID))
		proposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
			SubjectHandle: handle, Intent: domain.TaskProposalIntentImplement,
			ExpectedCostUnits: 10, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
		}, policy)
		if err != nil {
			return err
		}
		if err := tx.PutRun(ctx, domain.Run{
			ID: policy.RunID, ProjectID: "project-cross", SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		foreign, err := domain.NewProject("project-cross", "other/repo", intakeIntRepoID+1)
		if err != nil {
			return err
		}
		if err := tx.RegisterProject(ctx, foreign); err != nil {
			return err
		}

		occurrence, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeIntRepo, intakeIntRepoID, intakeIntIssue, intakeIntLabel, intakeIntTS)
		if err != nil {
			return err
		}
		issue := occurrence.IssueNumber
		declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged,
			BoundIssue:          &issue,
			DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
		}, policy.RunID, "project-cross", occurrence.RecordedAt)
		if err != nil {
			return err
		}
		if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
			return err
		}
		instance, _, err := tx.AllocateProposalInstance(ctx, occurrence.ProposalAdmissionKey(), "batch-1", proposal, intakeIntTS)
		if err != nil {
			return err
		}
		occurrence.Admission = &domain.IntakeAdmission{
			AdmissionKey:       occurrence.ProposalAdmissionKey(),
			ProposalInstanceID: instance.ID,
			ProposalDigest:     proposal.Digest,
			Subject: domain.IntakeSubjectBinding{
				ProjectID:            "project-cross",
				WorkUnitID:           declaration.ID,
				SpecificationRunID:   policy.RunID,
				PolicyArtifactID:     "policy-art-1",
				PolicyArtifactDigest: policy.Digest,
				ResolvedPolicyDigest: policy.Digest,
				Source: domain.SpecificationSource{
					Kind: domain.SpecificationSourceIssueSubject,
					IssueSubject: &domain.IssueSubjectRef{
						Repo: occurrence.Repo, RepositoryID: occurrence.RepositoryID, IssueNumber: occurrence.IssueNumber,
					},
				},
			},
		}
		if err := tx.putIntakeOccurrence(ctx, occurrence); err != nil {
			return err
		}
		_, readErr := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1)
		if !errors.Is(readErr, ErrIntakeProjectRepositoryMismatch) {
			return fmt.Errorf("cross-repository binding not rejected for mismatch, got %w", readErr)
		}
		if !errors.Is(readErr, ErrIntakeAdmissionInconsistent) {
			return fmt.Errorf("cross-repository read rejection is not the held-binding class, got %w", readErr)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeReGateClassifiesCorruptProjectRowAsHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		seedBoundIntakeOccurrence(t, ctx, tx)
		if _, err := tx.tx.ExecContext(ctx,
			`UPDATE projects SET repository_id = repository_id + 1 WHERE project_id = ?`,
			"project-1"); err != nil {
			return err
		}
		if _, err := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1); !errors.Is(err, ErrIntakeAdmissionInconsistent) {
			return fmt.Errorf("corrupt project row not classified as a durable hold, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
