package signet_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var testLineNames = []string{
	"codex-primary", "claude-primary", "claude-implementer", "claude-reviewer", "claude-specifier",
	"codex-implementer", "codex-reviewer", "claude-max-b", "codex-pro", "claude", "claude-b", "codex", "other",
}

func lineSelectionOf(name string) domain.TaskLineSelection {
	return domain.TaskLineSelection{
		EnrollmentID: domain.ClientEnrollmentID("line-" + name + "/codex_cli"), ModelID: "model-" + name, Effort: "high",
	}
}

func seedLineEnrollments(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for _, name := range testLineNames {
			identity := domain.AuthIdentity{
				ID: domain.AuthIdentityID("line-" + name), Provider: "openai", AccountBinding: "acct-line-" + name,
				AuthStoreMutationLease: true, Enabled: true,
			}
			if err := tx.RecordAuthIdentity(ctx, identity, operatorAt); err != nil {
				return err
			}
			if err := tx.RecordClientEnrollment(ctx, domain.ClientEnrollment{
				ID: lineSelectionOf(name).EnrollmentID, AuthIdentityID: identity.ID,
				HarnessClient: domain.HarnessClientCodexCLI, Route: "openai_chatgpt_codex",
				AuthMethod: domain.AuthMethodOAuth, CredentialMode: domain.CredentialSubscriptionContained,
				RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
				AccountBinding: identity.AccountBinding,
			}, operatorAt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func selectionChoice(role domain.RoleName, name string) domain.TaskLineChoice {
	selection := lineSelectionOf(name)
	return domain.TaskLineChoice{Role: role, Selection: &selection}
}

func TestTaskTimelineSpecificationOnly(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	ctx := t.Context()
	var task domain.Task
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		task, err = tx.GetOrCreateTask(ctx, "proj-1", domain.SpecificationSource{
			Kind:         domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: 42},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	timeline, err := f.service.GetTaskTimeline(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	response := bearerRequest(t, handler, http.MethodGet, "/tasks/"+string(task.ID)+"/timeline", "Bearer test-device-1", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("HTTP timeline = %d: %s", response.Code, response.Body.String())
	}
	var decoded signet.ClientTaskTimeline
	if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil || decoded.TaskID != task.ID || decoded.AsOfRevision != timeline.AsOfRevision {
		t.Fatalf("HTTP timeline = %+v: %v", decoded, err)
	}
}

func TestTaskTimelineUnknownAndEmptyTask(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	if _, err := f.service.GetTaskTimeline(t.Context(), "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing task error = %v", err)
	}
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	response := bearerRequest(t, handler, http.MethodGet, "/tasks/missing/timeline", "Bearer test-device-1", nil)
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown task status = %d, body = %s", response.Code, response.Body.String())
	}
	var task domain.Task
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		var err error
		task, err = tx.GetOrCreateTask(t.Context(), "proj-1", domain.SpecificationSource{
			Kind:         domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: 77},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got, err := f.service.GetTaskTimeline(t.Context(), task.ID)
	if err != nil || got.Sections == nil || len(got.Sections) != 0 || len(got.Events) != 1 {
		t.Fatalf("empty task = %+v, %v", got, err)
	}
}

func TestTaskTimelineRejectsMissingHistoryRelation(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	ctx := t.Context()
	campaign, specification, _ := seedSpecificationCampaign(t, ctx, f, "task-missing-history")
	var taskID domain.TaskID
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(ctx, specification)
		taskID = run.TaskID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.GetTaskTimeline(ctx, taskID); err != nil {
		t.Fatalf("valid specification history: %v", err)
	}
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `DELETE FROM production_attempts WHERE campaign_id = ?`, campaign); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetTaskSnapshot(ctx, taskID)
		return err
	}); err != nil {
		t.Fatalf("task must remain readable: %v", err)
	}
	if _, err := f.service.GetTaskTimeline(ctx, taskID); !errors.Is(err, signet.ErrRunObservationIntegrity) || !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing history relation error = %v", err)
	}
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	response := bearerRequest(t, handler, http.MethodGet, "/tasks/"+string(taskID)+"/timeline", "Bearer test-device-1", nil)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("missing history relation status = %d, body = %s", response.Code, response.Body.String())
	}
}

func seedSpecificationCampaign(
	t *testing.T, ctx context.Context, f fixture, implRunID domain.RunID,
) (domain.CampaignID, domain.RunID, domain.Run) {
	t.Helper()
	campaignID, err := engine.ProductionCampaignIDForImplementation(implRunID)
	if err != nil {
		t.Fatal(err)
	}
	specificationRunID, err := engine.SpecificationRunIDForImplementation(implRunID)
	if err != nil {
		t.Fatal(err)
	}
	stageID := domain.StageID("stage-" + string(implRunID))
	run := domain.Run{
		ID: implRunID, ProjectID: "proj-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		CampaignID: campaignID, AttemptNumber: 1,
		Stages: []domain.Stage{{
			ID: stageID, RunID: implRunID, Name: "implementation",
			Attempts: []domain.Attempt{{
				ID: domain.AttemptID("attempt-" + string(implRunID)), StageID: stageID, Number: 1,
				InvocationID: domain.InvocationID("inv-" + string(implRunID)),
			}},
		}},
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		specificationInvocationID := domain.InvocationID("inv-specify-" + string(specificationRunID) + "-1")
		source, err := domain.NewArtifact(domain.ArtifactInput{ID: domain.ArtifactID("artifact-source-" + string(implRunID)), Type: domain.ArtifactKindSpecification, Digest: "sha256:source", Provenance: domain.Provenance{ProducerClass: domain.ProducerAgent, ProducerInvocationID: "inv-specify", HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal}, Metadata: domain.EvidenceMetadata{MediaType: domain.EvidenceMediaTextMarkdown, SizeBytes: 1, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Source: domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable}}, map[domain.Digest]bool{})
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, source); err != nil {
			return err
		}
		if err := tx.PutProductionAttempt(ctx, domain.ProductionAttempt{
			CampaignID: campaignID, AttemptNumber: 1, Kind: domain.ProductionAttemptInitial,
			SourceDigest: "sha256:source", PublicationDigest: "sha256:publication",
			SpecificationRunID: specificationRunID, ImplementationRunID: run.ID,
		}); err != nil {
			return err
		}
		policy, err := domain.NewResolvedPolicy(specificationRunID, []domain.PolicyKey{{
			Key: "gates.spec_approval", Value: "true",
			Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: "sha256:policy-source"},
		}})
		if err != nil {
			return err
		}
		request, err := json.Marshal(map[string]any{
			"version": "freeside.specification-request/v1", "specification_run_id": specificationRunID,
			"implementation_run_id": run.ID, "project_id": run.ProjectID,
			"invocation_id": specificationInvocationID, "iteration": 1,
			"campaign_id": campaignID, "attempt_number": 1,
			"publication_digest": "sha256:publication", "input_artifact_ids": []domain.ArtifactID{source.ID},
		})
		if err != nil {
			return err
		}
		if _, _, err := tx.EnqueueOutbox(ctx, string(specificationInvocationID),
			string(domain.SpecificationInvocationRequestedKind), request); err != nil {
			return err
		}
		specificationRun := domain.Run{
			ID: specificationRunID, ProjectID: run.ProjectID,
			SpecDigest: source.Digest, PolicyDigest: policy.Digest,
			CampaignID: campaignID, AttemptNumber: 1,
			Stages: []domain.Stage{{
				ID: domain.StageID("specify-" + string(specificationRunID)), RunID: specificationRunID,
				Name: "specification", Attempts: []domain.Attempt{{
					ID:      domain.AttemptID("attempt-" + string(specificationInvocationID)),
					StageID: domain.StageID("specify-" + string(specificationRunID)),
					Number:  1, InvocationID: specificationInvocationID,
				}},
			}},
		}
		if err := tx.PutRun(ctx, specificationRun); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(ctx, string(specificationInvocationID)); err != nil {
			return err
		}
		if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: specificationRunID, Kind: domain.MilestoneRunSubmitted,
			InvocationID: &specificationInvocationID,
			RecordedAt:   time.Date(2026, 8, 12, 10, 0, 0, 0, time.UTC),
		}); err != nil {
			return err
		}
		specification, err := domain.NewArtifact(domain.ArtifactInput{
			ID: domain.ArtifactID("spec-" + string(implRunID) + "-1"), Type: domain.ArtifactKindSpecification, Digest: run.SpecDigest,
			Provenance: domain.Provenance{
				ProducerClass:        domain.ProducerAgent,
				ProducerInvocationID: specificationInvocationID, HeadBinding: domain.HeadIndependent,
				SensitivityClass: domain.SensitivityNormal,
			},
			Metadata: domain.EvidenceMetadata{
				MediaType: domain.EvidenceMediaTextMarkdown, SizeBytes: 1,
				CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
				Source:    domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
			},
		}, map[domain.Digest]bool{})
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, specification); err != nil {
			return err
		}
		approvalID := domain.ItemID("spec-approval-" + string(implRunID) + "-1")
		terminal, err := json.Marshal(struct {
			InvocationID        domain.InvocationID `json:"invocation_id"`
			Iteration           int                 `json:"iteration"`
			Status              string              `json:"status"`
			ResearchArtifactIDs []domain.ArtifactID `json:"research_artifact_ids"`
			SpecArtifactID      *domain.ArtifactID  `json:"spec_artifact_id,omitempty"`
			ApprovalItemID      *domain.ItemID      `json:"approval_item_id,omitempty"`
		}{
			InvocationID: specificationInvocationID, Iteration: 1, Status: "completed",
			ResearchArtifactIDs: []domain.ArtifactID{}, SpecArtifactID: &specification.ID,
			ApprovalItemID: &approvalID,
		})
		if err != nil {
			return err
		}
		if _, _, err := tx.RecordInbox(ctx, string(specificationInvocationID),
			"specification_stage_terminal", terminal); err != nil {
			return err
		}
		createdAt := time.Date(2026, 8, 12, 11, 0, 0, 0, time.UTC)
		approval, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: approvalID, ProjectID: run.ProjectID,
			Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(specificationRunID), RunID: &specificationRunID},
			Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal, Reason: "Approve specification.",
			RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionRequestChanges, domain.ActionDiscuss, domain.ActionStop},
			AgentClaims: []domain.AgentClaim{{
				Label: "Specification", Artifact: specification.ID,
				Digest: specification.Digest, Provenance: specification.Provenance,
				Metadata: domain.EvidenceMetadata{
					MediaType: domain.EvidenceMediaTextMarkdown, SizeBytes: 1,
					CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
					Source:    domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
				},
			}},
			ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate,
			Status: domain.StatusOpen, CreatedAt: &createdAt,
		}, map[domain.Digest]bool{})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, approval); err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "approve-" + string(implRunID), DeviceID: "device-1", ItemID: approval.ID,
			ItemVersion: approval.ItemVersion, ArtifactDigests: approval.ArtifactDigests,
			Action: domain.ActionApprove,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		approval.Status = domain.StatusResolved
		approval.ItemVersion++
		approval, err = approval.WithDecidedAt(createdAt)
		if err != nil {
			return err
		}
		approval = domaintest.MustConclude(approval)
		return tx.PutAttentionItem(ctx, approval)
	}); err != nil {
		t.Fatalf("seed specification campaign %q: %v", implRunID, err)
	}
	return campaignID, specificationRunID, run
}

func TestTaskTimelineRejectsNonUTCTaskCreation(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	var task domain.Task
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		var err error
		task, err = tx.GetOrCreateTask(t.Context(), "proj-1", domain.SpecificationSource{
			Kind:         domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: 79},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.GetTaskTimeline(t.Context(), task.ID); err != nil {
		t.Fatalf("valid task timeline: %v", err)
	}
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(t.Context(), `UPDATE tasks SET body = json_set(body, '$.created_at', ?) WHERE id = ?`,
		"2026-09-12T08:00:00-04:00", task.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetTaskSnapshot(t.Context(), task.ID)
		return err
	}); err != nil {
		t.Fatalf("fixture must pass the existing task reconstruction gate: %v", err)
	}
	if _, err := f.service.GetTaskTimeline(t.Context(), task.ID); !errors.Is(err, domain.ErrTimestampNotUTC) ||
		!errors.Is(err, signet.ErrRunObservationIntegrity) {
		t.Fatalf("non-UTC task creation error = %v", err)
	}
}

func TestTaskTimelineAuthenticatesOpenedPRWithoutCompletionMilestone(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		prNumber  int
		milestone bool
		wantError bool
	}{
		{"published", corpusReadyPRNumber, true, false},
		{"binding precedes milestone", corpusReadyPRNumber, false, false},
		{"unrelated PR", corpusReadyPRNumber + 1, true, true},
		{"unrelated PR before milestone", corpusReadyPRNumber + 1, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newCorpusFixture(t)
			f.seedAuthIdentity(t)
			runID := domain.RunID("task-opened-pr")
			policy := f.seedPublishedRun(t, runID, "inv-task-opened-pr")
			f.seedCompletionRecordsForPR(t, runID, policy, test.prNumber)
			if test.milestone {
				f.appendPublicationReady(t, runID)
			}
			if _, err := f.service.GetRunTimeline(t.Context(), runID); err != nil {
				t.Fatalf("fixture must pass existing observation gates: %v", err)
			}
			var taskID domain.TaskID
			if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
				run, err := tx.GetRun(t.Context(), runID)
				taskID = run.TaskID
				return err
			}); err != nil {
				t.Fatal(err)
			}
			timeline, err := f.service.GetTaskTimeline(t.Context(), taskID)
			if test.wantError {
				if !errors.Is(err, signet.ErrRunObservationIntegrity) {
					t.Fatalf("unrelated PR error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			events := timeline.Sections[0].Runs[0].Events
			if len(events) != 1 || events[0].Kind != domain.TaskEventPROpened ||
				*events[0].PRNumber != corpusReadyPRNumber || !events[0].RecordedAt.Equal(f.at.Add(time.Hour)) ||
				events[0].PRReference == nil ||
				*events[0].PRReference != (domain.PRReference{Repo: "owner/repo", Number: corpusReadyPRNumber}) {
				t.Fatalf("opened events = %+v", events)
			}
		})
	}
}
