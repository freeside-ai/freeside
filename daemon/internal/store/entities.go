package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const putRunSQL = `
INSERT INTO runs (
    id, project_id, task_id, policy_digest, campaign_id, attempt_number,
    attempt_reason, parent_run_id, entity_version, as_of_revision, body
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    project_id     = excluded.project_id,
    task_id        = excluded.task_id,
    policy_digest  = excluded.policy_digest,
    campaign_id    = excluded.campaign_id,
    attempt_number = excluded.attempt_number,
    attempt_reason = excluded.attempt_reason,
    parent_run_id  = excluded.parent_run_id,
    entity_version = runs.entity_version + 1,
    as_of_revision = excluded.as_of_revision,
    body           = excluded.body`

func (tx *WriteTx) PutRun(ctx context.Context, run domain.Run) error {
	existing, err := tx.existingBody(ctx, `SELECT body FROM runs WHERE id = ?`, run.ID)
	if err != nil {
		return fmt.Errorf("put run %q: %w", run.ID, err)
	}
	if existing == nil {
		if err := tx.captureClosedWorkflowMembership(ctx); err != nil {
			return err
		}
	}
	if existing != nil {
		old, err := decode[domain.Run](existing)
		if err != nil {
			return fmt.Errorf("put run %q: %w", run.ID, err)
		}
		if run.TaskID == "" {
			run.TaskID = old.TaskID
		}
		if err := domain.ValidateRunTransition(old, run); err != nil {
			return fmt.Errorf("put run %q: %w", run.ID, mapTransition(err))
		}
		advancing := len(run.Stages) > len(old.Stages)
		for _, stage := range run.Stages {
			for _, prior := range old.Stages {
				if stage.ID == prior.ID && len(stage.Attempts) > len(prior.Attempts) {
					advancing = true
				}
			}
		}
		if advancing {
			if err := tx.RequireRunWorkflowOpen(ctx, run.ID); err != nil {
				return err
			}
		}
	}
	if err := tx.AssignTask(ctx, &run, nil); err != nil {
		return err
	}
	if err := tx.authenticateRunProductionLineage(ctx, run); err != nil {
		return fmt.Errorf("put run %q: %w", run.ID, err)
	}
	body, err := encode(run)
	if err != nil {
		return fmt.Errorf("put run %q: %w", run.ID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, putRunSQL,
		run.ID, run.ProjectID, run.TaskID, run.PolicyDigest, nullableString(string(run.CampaignID)),
		nullableInt(run.AttemptNumber), nullableString(run.AttemptReason),
		nullableString(string(run.ParentRunID)), tx.asOfRevision, body); err != nil {
		return fmt.Errorf("put run %q: %w", run.ID, err)
	}
	return tx.recordTaskRun(ctx, run)
}

func (tx *ReadTx) scanRunSnapshot(ctx context.Context, sc scanner) (domain.Run, Snapshot, error) {
	var (
		id           string
		projectID    string
		policyDigest string
		taskID       domain.TaskID
		campaignID   sql.NullString
		attempt      sql.NullInt64
		reason       sql.NullString
		parentRunID  sql.NullString
		snap         Snapshot
		body         []byte
	)
	if err := sc.Scan(
		&id, &projectID, &taskID, &policyDigest, &campaignID, &attempt, &reason,
		&parentRunID, &snap.EntityVersion, &snap.AsOfRevision, &body,
	); err != nil {
		return domain.Run{}, Snapshot{}, err
	}
	run, err := decode[domain.Run](body)
	if err != nil {
		return domain.Run{}, Snapshot{}, err
	}
	if run.TaskID == "" || run.TaskID != taskID || run.ID != domain.RunID(id) || run.ProjectID != domain.ProjectID(projectID) ||
		run.PolicyDigest != domain.Digest(policyDigest) ||
		!optionalStringEqual(campaignID, string(run.CampaignID)) ||
		!optionalIntEqual(attempt, run.AttemptNumber) ||
		!optionalStringEqual(reason, run.AttemptReason) ||
		!optionalStringEqual(parentRunID, string(run.ParentRunID)) ||
		snap.EntityVersion < 1 || snap.AsOfRevision < 1 {
		return domain.Run{}, Snapshot{}, errRowInconsistent
	}
	if err := tx.authenticateRunProductionLineage(ctx, run); err != nil {
		return domain.Run{}, Snapshot{}, err
	}
	if err := tx.gateRunTask(ctx, run); err != nil {
		return domain.Run{}, Snapshot{}, err
	}
	tx.rememberRunBinding(run)
	return run, snap, nil
}

func (tx *ReadTx) GetRun(ctx context.Context, id domain.RunID) (domain.Run, error) {
	snapshot, err := tx.GetRunSnapshot(ctx, id)
	return snapshot.Value, err
}

func (tx *ReadTx) GetRunSnapshot(ctx context.Context, id domain.RunID) (Snapshotted[domain.Run], error) {
	query := `SELECT id, project_id, task_id, policy_digest, campaign_id, attempt_number, attempt_reason,
                parent_run_id, entity_version, as_of_revision, body
         FROM runs WHERE id = ?`
	run, snapshot, err := tx.scanRunSnapshot(ctx, tx.tx.QueryRowContext(ctx, query, id))
	if err != nil {
		return Snapshotted[domain.Run]{}, fmt.Errorf("get run %q: %w", id, notFoundOr(err))
	}
	return Snapshotted[domain.Run]{Value: run, Snapshot: snapshot}, nil
}

func (tx *ReadTx) RunSuccessor(ctx context.Context, runID domain.RunID) (domain.RunID, bool, error) {
	successor, _, err := tx.scanRunSnapshot(ctx, tx.tx.QueryRowContext(ctx,
		`SELECT id, project_id, task_id, policy_digest, campaign_id, attempt_number, attempt_reason,
                parent_run_id, entity_version, as_of_revision, body
         FROM runs WHERE parent_run_id = ?
         ORDER BY attempt_number IS NULL, attempt_number, id LIMIT 1`,
		runID))
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("run %q successor: %w", runID, err)
	}
	if successor.ParentRunID != runID {
		return "", false, fmt.Errorf("run %q successor %q: %w", runID, successor.ID, errRowInconsistent)
	}
	return successor.ID, true, nil
}

const putConversationSQL = `
INSERT INTO conversations (id, entity_version, as_of_revision, body)
VALUES (?, 1, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    entity_version = conversations.entity_version + 1,
    as_of_revision = excluded.as_of_revision,
    body           = excluded.body`

func (tx *WriteTx) PutConversation(ctx context.Context, conversation domain.Conversation) error {
	body, err := encode(conversation)
	if err != nil {
		return fmt.Errorf("put conversation %q: %w", conversation.ID, err)
	}
	existing, err := tx.existingBody(ctx, `SELECT body FROM conversations WHERE id = ?`, conversation.ID)
	if err != nil {
		return fmt.Errorf("put conversation %q: %w", conversation.ID, err)
	}
	if existing != nil {
		old, err := decode[domain.Conversation](existing)
		if err != nil {
			return fmt.Errorf("put conversation %q: %w", conversation.ID, err)
		}
		if err := domain.ValidateConversationTransition(old, conversation); err != nil {
			return fmt.Errorf("put conversation %q: %w", conversation.ID, mapTransition(err))
		}
	}
	if _, err := tx.tx.ExecContext(ctx, putConversationSQL, conversation.ID, tx.asOfRevision, body); err != nil {
		return fmt.Errorf("put conversation %q: %w", conversation.ID, err)
	}
	return nil
}

func (tx *ReadTx) scanConversationSnapshot(sc scanner) (domain.Conversation, Snapshot, error) {
	var (
		id   string
		snap Snapshot
		body []byte
	)
	if err := sc.Scan(&id, &snap.EntityVersion, &snap.AsOfRevision, &body); err != nil {
		return domain.Conversation{}, Snapshot{}, err
	}
	conversation, err := decode[domain.Conversation](body)
	if err != nil {
		return domain.Conversation{}, Snapshot{}, err
	}
	if conversation.ID != domain.ConversationID(id) ||
		snap.EntityVersion < 1 || snap.AsOfRevision < 1 {
		return domain.Conversation{}, Snapshot{}, errRowInconsistent
	}
	return conversation, snap, nil
}

func (tx *ReadTx) GetConversation(ctx context.Context, id domain.ConversationID) (domain.Conversation, error) {
	conversation, _, err := tx.scanConversationSnapshot(tx.tx.QueryRowContext(ctx,
		`SELECT id, entity_version, as_of_revision, body FROM conversations WHERE id = ?`, id))
	if err != nil {
		return domain.Conversation{}, fmt.Errorf("get conversation %q: %w", id, notFoundOr(err))
	}
	return conversation, nil
}

const putAgentInvocationSQL = `
INSERT INTO agent_invocations (id, entity_version, as_of_revision, body)
VALUES (?, 1, ?, ?)
ON CONFLICT (id) DO NOTHING`

func (tx *WriteTx) PutAgentInvocation(ctx context.Context, invocation domain.AgentInvocation) error {
	body, err := encode(invocation)
	if err != nil {
		return fmt.Errorf("put agent invocation %q: %w", invocation.ID, err)
	}
	if err := tx.putImmutable(ctx, putAgentInvocationSQL,
		[]any{invocation.ID, tx.asOfRevision, body},
		`SELECT body FROM agent_invocations WHERE id = ?`, []any{invocation.ID}, body); err != nil {
		return fmt.Errorf("put agent invocation %q: %w", invocation.ID, err)
	}
	return nil
}

func (tx *ReadTx) GetAgentInvocation(ctx context.Context, id domain.InvocationID) (domain.AgentInvocation, error) {
	var body []byte
	err := tx.tx.QueryRowContext(ctx,
		`SELECT body FROM agent_invocations WHERE id = ?`, id).Scan(&body)
	if err != nil {
		return domain.AgentInvocation{}, fmt.Errorf("get agent invocation %q: %w", id, notFoundOr(err))
	}
	invocation, err := decode[domain.AgentInvocation](body)
	if err != nil {
		return domain.AgentInvocation{}, fmt.Errorf("get agent invocation %q: %w", id, err)
	}
	if invocation.ID != id {
		return domain.AgentInvocation{}, fmt.Errorf("get agent invocation %q: %w", id, errRowInconsistent)
	}
	return invocation, nil
}

const putArtifactSQL = `
INSERT INTO artifacts (id, digest, entity_version, as_of_revision, body)
VALUES (?, ?, 1, ?, ?)
ON CONFLICT (id) DO NOTHING`

func (tx *WriteTx) PutArtifact(ctx context.Context, artifact domain.Artifact) error {
	body, err := encode(artifact)
	if err != nil {
		return fmt.Errorf("put artifact %q: %w", artifact.ID, err)
	}
	recipes, err := tx.storeRecipeSet(ctx)
	if err != nil {
		return fmt.Errorf("put artifact %q: %w", artifact.ID, err)
	}
	if err := domain.ValidatePublishEligibility(artifact, recipes); err != nil {
		return fmt.Errorf("put artifact %q: %w", artifact.ID, err)
	}
	if err := tx.gateEffectProposalArtifact(ctx, artifact); err != nil {
		return fmt.Errorf("put artifact %q: %w", artifact.ID, err)
	}
	if err := tx.putImmutable(ctx, putArtifactSQL,
		[]any{artifact.ID, artifact.Digest, tx.asOfRevision, body},
		`SELECT body FROM artifacts WHERE id = ?`, []any{artifact.ID}, body); err != nil {
		return fmt.Errorf("put artifact %q: %w", artifact.ID, err)
	}
	return nil
}

func (tx *ReadTx) GetArtifact(ctx context.Context, id domain.ArtifactID) (domain.Artifact, error) {
	var (
		digest string
		body   []byte
	)
	err := tx.tx.QueryRowContext(ctx,
		`SELECT digest, body FROM artifacts WHERE id = ?`, id).Scan(&digest, &body)
	if err != nil {
		return domain.Artifact{}, fmt.Errorf("get artifact %q: %w", id, notFoundOr(err))
	}
	artifact, err := decode[domain.Artifact](body)
	if err != nil {
		return domain.Artifact{}, fmt.Errorf("get artifact %q: %w", id, err)
	}
	if artifact.ID != id || artifact.Digest != domain.Digest(digest) {
		return domain.Artifact{}, fmt.Errorf("get artifact %q: %w", id, errRowInconsistent)
	}
	recipes, err := tx.storeRecipeSet(ctx)
	if err != nil {
		return domain.Artifact{}, fmt.Errorf("get artifact %q: %w", id, err)
	}
	if err := domain.ValidatePublishEligibility(artifact, recipes); err != nil {
		return domain.Artifact{}, fmt.Errorf("get artifact %q: %w", id, err)
	}
	if err := tx.gateEffectProposalArtifact(ctx, artifact); err != nil {
		return domain.Artifact{}, fmt.Errorf("get artifact %q: %w", id, err)
	}
	return artifact, nil
}

const putAttentionItemSQL = `
INSERT INTO attention_items (id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    project_id      = excluded.project_id,
    conversation_id = excluded.conversation_id,
    item_type       = excluded.item_type,
    status          = excluded.status,
    health_posture  = excluded.health_posture,
    subject_run_id  = excluded.subject_run_id,
    subject_task_id = excluded.subject_task_id,
    entity_version  = attention_items.entity_version + 1,
    as_of_revision  = excluded.as_of_revision,
    body            = excluded.body`

func (tx *WriteTx) PutAttentionItem(ctx context.Context, item domain.AttentionItem) error {
	return tx.putAttentionItem(ctx, item, false, "")
}

func (tx *WriteTx) PutAttentionItemTiming(ctx context.Context, id domain.ItemID, timing domain.TimingSummary) error {
	item, _, err := tx.GetAttentionItemSnapshot(ctx, id)
	if err != nil {
		return fmt.Errorf("put attention item %q timing: %w", id, err)
	}
	item.Timing = timing
	return tx.putAttentionItem(ctx, item, true, "")
}

func (tx *WriteTx) putAttentionItem(ctx context.Context, item domain.AttentionItem, timingUpdate bool, taskRunID domain.RunID) error {
	item.Recommendation = nil
	item.DecisionSurface = domain.DecisionSurfaceRef{}
	if _, err := encode(item); err != nil {
		return fmt.Errorf("put attention item %q: %w", item.ID, err)
	}
	if err := tx.gateEvidence(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q: %w", item.ID, err)
	}
	if err := tx.gateFindingAdjudicationItem(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q finding adjudication binding: %w", item.ID, err)
	}
	if err := tx.gateReviewDisputeItem(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q review dispute binding: %w", item.ID, err)
	}
	deferSpecRevisionGate := item.Type == domain.AttentionSpecApproval &&
		item.SpecRevision == nil && len(item.AgentClaims) == 3
	if !deferSpecRevisionGate {
		if err := tx.gateSpecRevisionItem(ctx, item); err != nil {
			return fmt.Errorf("put attention item %q spec revision binding: %w", item.ID, err)
		}
	}
	if err := tx.gateBlockedItem(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q blocked binding: %w", item.ID, err)
	}
	if err := tx.gateAgentQuestionItem(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q agent question binding: %w", item.ID, err)
	}
	if err := tx.gateReviewDiminishingItem(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q review diminishing facts: %w", item.ID, err)
	}
	existing, err := tx.existingBody(ctx, `SELECT body FROM attention_items WHERE id = ?`, item.ID)
	if err != nil {
		return fmt.Errorf("put attention item %q: %w", item.ID, err)
	}
	var old *domain.AttentionItem
	if existing != nil {
		decoded, err := decode[domain.AttentionItem](existing)
		if err != nil {
			return fmt.Errorf("put attention item %q: %w", item.ID, err)
		}
		if err := tx.validateReviewDisputeRowsUpdate(ctx, decoded, item); err != nil {
			return fmt.Errorf("put attention item %q displayed findings: %w", item.ID, err)
		}
		if item.Subject.TaskID == nil {
			item.Subject.TaskID = decoded.Subject.TaskID
		}
		if item.ProjectID != decoded.ProjectID || !reflect.DeepEqual(item.Subject, decoded.Subject) {
			return fmt.Errorf("put attention item %q: %w", item.ID, ErrImmutableConflict)
		}
		if err := tx.bindSubjectTask(ctx, item.ProjectID, &item.Subject); err != nil {
			return err
		}
		item.Recommendation = decoded.Recommendation
		item.DecisionSurface = decoded.DecisionSurface
		if !timingUpdate {
			item.Timing = decoded.Timing
		}
		if item.DisplayNames == nil && decoded.DisplayNames != nil {
			item.DisplayNames = decoded.DisplayNames
		}
		if item.Status != domain.StatusOpen && item.Conclusion == nil && decoded.Conclusion != nil {
			item.Conclusion = decoded.Conclusion
		}
		if item.DisplayNames != nil && decoded.DisplayNames != nil {
			names := *item.DisplayNames
			names.Task = decoded.DisplayNames.Task
			item.DisplayNames = &names
		}
		if item.Type == decoded.Type {
			if item.BillableCostSoFar == nil && decoded.BillableCostSoFar != nil {
				item.BillableCostSoFar = decoded.BillableCostSoFar
			}
			if item.ExecutionFailure == nil && decoded.ExecutionFailure != nil {
				item.ExecutionFailure = decoded.ExecutionFailure
			}
			if item.InterpretationFailure == nil && decoded.InterpretationFailure != nil {
				item.InterpretationFailure = decoded.InterpretationFailure
			}
			if item.PublishBlock == nil && decoded.PublishBlock != nil {
				item.PublishBlock = decoded.PublishBlock
			}
			if item.DiffStats == nil && decoded.DiffStats != nil {
				item.DiffStats = decoded.DiffStats
			}
			if item.BlockedOn == nil && decoded.BlockedOn != nil {
				item.BlockedOn = decoded.BlockedOn
			}
			if item.HealthDiagnostic == nil && decoded.HealthDiagnostic != nil {
				item.HealthDiagnostic = decoded.HealthDiagnostic
			}
			if item.SpecRevision == nil && decoded.SpecRevision != nil {
				item.SpecRevision = decoded.SpecRevision
			}
			if item.AgentQuestion == nil && decoded.AgentQuestion != nil {
				item.AgentQuestion = decoded.AgentQuestion
			}
		}
		if item.ItemVersion == decoded.ItemVersion {
			if decoded.DisplayNames == nil {
				item.DisplayNames = nil
			}
			if item.DisplayNames != nil && decoded.DisplayNames != nil {
				names := *item.DisplayNames
				names.Project = decoded.DisplayNames.Project
				item.DisplayNames = &names
			}
			if decoded.BillableCostSoFar == nil {
				item.BillableCostSoFar = nil
			}
			if decoded.ExecutionFailure == nil {
				item.ExecutionFailure = nil
			}
			if decoded.InterpretationFailure == nil {
				item.InterpretationFailure = nil
			}
			if decoded.PublishBlock == nil {
				item.PublishBlock = nil
			}
			if decoded.DiffStats == nil {
				item.DiffStats = nil
			}
			if decoded.BlockedOn == nil {
				item.BlockedOn = nil
			}
			if decoded.HealthDiagnostic == nil {
				item.HealthDiagnostic = nil
			}
			if decoded.SpecRevision == nil {
				item.SpecRevision = nil
			}
			if decoded.AgentQuestion == nil {
				item.AgentQuestion = nil
			}
			if decoded.ReviewDiminishing == nil {
				item.ReviewDiminishing = nil
			}
		}
		body, err := encode(item)
		if err != nil {
			return fmt.Errorf("put attention item %q: %w", item.ID, err)
		}
		if string(existing) == body {
			return tx.putAttentionItemPRReference(ctx, item)
		}
		old = &decoded
		oldCanonical, err := encode(decoded)
		if err != nil {
			return fmt.Errorf("put attention item %q: %w", item.ID, err)
		}
		if oldCanonical == body {
			if err := tx.gateSpecRevisionItem(ctx, item); err != nil {
				return fmt.Errorf("put attention item %q spec revision binding: %w", item.ID, err)
			}
			if err := tx.gateAgentQuestionItem(ctx, item); err != nil {
				return fmt.Errorf("put attention item %q agent question binding: %w", item.ID, err)
			}
			return tx.putAttentionItemPRReference(ctx, item)
		}
		validate := domain.ValidateAttentionItemTransition
		if timingUpdate {
			validate = domain.ValidateAttentionItemTimingUpdate
		}
		if err := validate(decoded, item); err != nil {
			return fmt.Errorf("put attention item %q: %w", item.ID, mapTransition(err))
		}
	}
	if existing == nil && item.Status != domain.StatusOpen && item.Conclusion == nil {
		return fmt.Errorf("put attention item %q status %q: %w", item.ID, item.Status, domain.ErrConclusionMissing)
	}
	if !timingUpdate && item.Status != domain.StatusExpired {
		if taskRunID != "" {
			err = tx.RequireRunWorkflowOpen(ctx, taskRunID)
		} else if existing != nil || (item.Type != domain.AttentionEffectProposal && item.Type != domain.AttentionTaskProposal) {
			err = tx.RequireItemWorkflowOpen(ctx, item)
		}
		if err != nil {
			return err
		}
	}
	if err := tx.gateExecutionFailureItem(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q execution failure binding: %w", item.ID, err)
	}
	if err := tx.gateBlockedItem(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q blocked binding: %w", item.ID, err)
	}
	if err := tx.gateSpecRevisionItem(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q spec revision binding: %w", item.ID, err)
	}
	if err := tx.gateAgentQuestionItem(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q agent question binding: %w", item.ID, err)
	}
	if err := tx.bindSubjectTask(ctx, item.ProjectID, &item.Subject); err != nil {
		return err
	}
	if !timingUpdate {
		if err := tx.projectTaskName(ctx, &item); err != nil {
			return err
		}
	}
	surface, createdSurface, changedSurface, err := tx.prepareDecisionSurface(ctx, item, old)
	if err != nil {
		return fmt.Errorf("put attention item %q decision surface: %w", item.ID, err)
	}
	item.DecisionSurface = domain.DecisionSurfaceRef{Epoch: surface.Epoch, Digest: surface.Digest}
	if !timingUpdate {
		recommendation, err := tx.deriveRecommendation(ctx, item, surface)
		if err != nil {
			return fmt.Errorf("put attention item %q recommendation: %w", item.ID, err)
		}
		item.Recommendation = recommendation
	}
	body, err := encode(item)
	if err != nil {
		return fmt.Errorf("put attention item %q: %w", item.ID, err)
	}
	var readinessSummary *string
	if item.Readiness != nil {
		encoded, err := encode(*item.Readiness)
		if err != nil {
			return fmt.Errorf("put attention item %q readiness summary: %w", item.ID, err)
		}
		readinessSummary = &encoded
	}
	var readinessDetail *string
	if item.ReadinessDetail != nil {
		encoded, err := encode(*item.ReadinessDetail)
		if err != nil {
			return fmt.Errorf("put attention item %q readiness detail: %w", item.ID, err)
		}
		readinessDetail = &encoded
	}
	var yieldHistory *string
	if item.YieldHistory != nil {
		encoded, err := encode(*item.YieldHistory)
		if err != nil {
			return fmt.Errorf("put attention item %q yield history: %w", item.ID, err)
		}
		yieldHistory = &encoded
	}
	if _, err := tx.tx.ExecContext(ctx, putAttentionItemSQL,
		item.ID, item.ProjectID, item.ConversationID, item.Type, item.Status,
		item.Posture, item.Subject.RunID, item.Subject.TaskID, readinessSummary, readinessDetail, yieldHistory, tx.asOfRevision, body); err != nil {
		return fmt.Errorf("put attention item %q: %w", item.ID, err)
	}
	if err := tx.putAttentionItemPRReference(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q pr reference: %w", item.ID, err)
	}
	if err := tx.persistDecisionSurface(ctx, surface, createdSurface, changedSurface); err != nil {
		return fmt.Errorf("put attention item %q decision surface: %w", item.ID, err)
	}
	if err := tx.persistReviewDisputeRows(ctx, item); err != nil {
		return fmt.Errorf("put attention item %q displayed findings: %w", item.ID, err)
	}
	if existing == nil && item.Type == domain.AttentionReadyForFinalReview && item.Status == domain.StatusOpen {
		tx.readyItemCreated = true
	}
	if taskRunID != "" {
		return tx.bindTaskAttentionWorkflow(ctx, item, taskRunID)
	}
	return nil
}

func (tx *ReadTx) gateFindingAdjudicationItem(
	ctx context.Context, item domain.AttentionItem,
) error {
	if item.Type != domain.AttentionFindingAdjudication {
		return nil
	}
	binding := item.FindingAdjudication
	artifact, err := tx.GetFindingAdjudication(ctx, binding.AdjudicationDigest)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return domain.ErrParentKeyMismatch
		}
		return err
	}
	if artifact.RunID != binding.RunID || artifact.Round != binding.Round {
		return domain.ErrParentKeyMismatch
	}
	record, err := tx.reviewRecordForRound(ctx, binding.RunID, binding.Round)
	if err != nil {
		return err
	}
	if item.PRHeadSHA != record.HeadSHA {
		return domain.ErrParentKeyMismatch
	}
	if len(binding.Proposals) != len(artifact.Entries) {
		return domain.ErrParentKeyMismatch
	}
	entries := make(map[domain.FindingID]domain.FindingAdjudicationEntry, len(artifact.Entries))
	for _, entry := range artifact.Entries {
		entries[entry.FindingID] = entry
	}
	for _, proposal := range binding.Proposals {
		entry, ok := entries[proposal.FindingID]
		if !ok || proposal.Producer != entry.Producer ||
			proposal.GoalRelationship != entry.GoalRelationship ||
			!sameOptionalComparable(proposal.Compatibility, entry.Compatibility) ||
			proposal.Route != entry.Route ||
			proposal.Rationale != entry.Rationale ||
			!sameSlice(proposal.Evidence, entry.Evidence) ||
			!sameSlice(proposal.CitedRules, entry.CitedRules) ||
			!sameSlice(proposal.Assumptions, entry.Assumptions) ||
			!sameSlice(proposal.OpenQuestions, entry.OpenQuestions) ||
			!sameOptionalComparable(proposal.Confidence, entry.Confidence) ||
			!sameSlice(proposal.OfferedAlternatives, entry.OfferedAlternatives) {
			return domain.ErrParentKeyMismatch
		}
		finding, err := tx.GetFinding(ctx, proposal.FindingID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return domain.ErrParentKeyMismatch
			}
			return err
		}
		if proposal.FindingMessage != domain.NormalizeFindingMessage(finding.Message) ||
			!sameOptionalComparable(proposal.FindingLocation, finding.Location) {
			return domain.ErrParentKeyMismatch
		}
	}
	return nil
}

func (tx *ReadTx) gateReviewDisputeItem(
	ctx context.Context, item domain.AttentionItem,
) error {
	if item.ReviewDispute == nil {
		return nil
	}
	binding := item.ReviewDispute
	if len(binding.Findings) > 0 {
		return tx.gateExecutableReviewDispute(ctx, item)
	}
	record, err := tx.reviewRecordForRound(ctx, binding.RunID, binding.Round)
	if err != nil {
		return err
	}
	if reviewDisputeBindingMatches(binding, record.CompletionEvidence, record.FindingIDs) {
		return nil
	}
	shadowRecords, err := tx.ListShadowReviewRecords(ctx, binding.RunID)
	if err != nil {
		return err
	}
	for _, shadow := range shadowRecords {
		if shadow.ShadowedRound == binding.Round && reviewDisputeBindingMatches(
			binding, shadow.CompletionEvidence, shadow.FindingIDs,
		) {
			return nil
		}
	}
	return domain.ErrParentKeyMismatch
}

func (tx *ReadTx) gateSpecRevisionItem(ctx context.Context, item domain.AttentionItem) error {
	if item.SpecRevision == nil {
		if item.Type != domain.AttentionSpecApproval || !hasSpecificationClaim(item) {
			return nil
		}
		return tx.gateInitialSpecificationItem(ctx, item)
	}
	facts := item.SpecRevision
	itemSuffix, ok := domain.CutSpecificationApprovalPrefix(string(item.ID))
	currentPrefix, suffixOK := strings.CutSuffix(string(item.ID), fmt.Sprintf("-%d", facts.Iteration))
	if !ok || !suffixOK || item.ID == domain.SpecificationApprovalItemID("", facts.Iteration) ||
		item.Subject.RunID == nil {
		return domain.ErrParentKeyMismatch
	}
	currentClaim, err := tx.gateSpecificationClaim(
		ctx, item, domain.ArtifactID("spec-"+itemSuffix), "",
	)
	if err != nil {
		return err
	}
	if currentClaim.Provenance.ProducerInvocationID != domain.SpecificationInvocationID(*item.Subject.RunID, facts.Iteration) {
		return domain.ErrParentKeyMismatch
	}
	currentArtifact, err := tx.GetArtifact(ctx, currentClaim.Artifact)
	if err != nil {
		return err
	}
	terminalEntry, err := tx.GetInbox(
		ctx, string(currentClaim.Provenance.ProducerInvocationID),
	)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return domain.ErrParentKeyMismatch
		}
		return err
	}
	terminal, err := decodeBlockedWaitSpecificationTerminal(terminalEntry)
	if err != nil || terminal.Iteration != facts.Iteration ||
		terminal.SpecArtifactID == nil || *terminal.SpecArtifactID != currentArtifact.ID ||
		terminal.ApprovalItemID == nil || *terminal.ApprovalItemID != item.ID ||
		!blockedWaitTerminalIdentityMatches(terminal, item, currentArtifact) ||
		len(item.AgentClaims) != 3 ||
		item.AgentClaims[0].Label != "Specification" ||
		item.AgentClaims[1].Label != "freeside.summary" ||
		item.AgentClaims[2].Label != "Addressals" ||
		!blockedWaitTerminalSummaryMatches(terminal, item, currentArtifact) {
		return domain.ErrParentKeyMismatch
	}
	priorIteration := facts.PriorComments[len(facts.PriorComments)-1].Iteration
	expectedPriorItemID := domain.ItemID(fmt.Sprintf("%s-%d", currentPrefix, priorIteration))
	if facts.PriorItemID != expectedPriorItemID {
		return domain.ErrParentKeyMismatch
	}
	priorItem, err := tx.getAttentionItemBindingRecord(ctx, facts.PriorItemID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return domain.ErrParentKeyMismatch
		}
		return err
	}
	if priorItem.Type != domain.AttentionSpecApproval ||
		priorItem.ProjectID != item.ProjectID ||
		priorItem.Subject.Type != item.Subject.Type || priorItem.Subject.ID != item.Subject.ID ||
		!sameOptionalComparable(priorItem.Subject.RunID, item.Subject.RunID) {
		return domain.ErrParentKeyMismatch
	}
	if priorItem.SpecRevision == nil {
		if len(facts.PriorComments) != 1 {
			return domain.ErrParentKeyMismatch
		}
	} else if len(facts.PriorComments) != len(priorItem.SpecRevision.PriorComments)+1 ||
		!slices.Equal(
			facts.PriorComments[:len(priorItem.SpecRevision.PriorComments)],
			priorItem.SpecRevision.PriorComments,
		) {
		return domain.ErrParentKeyMismatch
	}
	if err := tx.gateSpecRevisionItem(ctx, priorItem); err != nil {
		return err
	}
	priorSuffix, ok := domain.CutSpecificationApprovalPrefix(string(priorItem.ID))
	if !ok || facts.PriorSpecArtifactID != domain.ArtifactID("spec-"+priorSuffix) {
		return domain.ErrParentKeyMismatch
	}
	priorClaim, err := tx.gateSpecificationClaim(
		ctx, priorItem, facts.PriorSpecArtifactID, facts.PriorSpecDigest,
	)
	if err != nil {
		return err
	}
	if priorClaim.Provenance.ProducerInvocationID != domain.SpecificationInvocationID(*item.Subject.RunID, priorIteration) {
		return domain.ErrParentKeyMismatch
	}
	if facts.Diff != domain.DeriveSpecDiff(priorClaim.Text.Content, currentClaim.Text.Content) {
		return domain.ErrParentKeyMismatch
	}
	for _, comment := range facts.PriorComments {
		artifact, err := tx.GetArtifact(ctx, comment.ArtifactID)
		if err != nil {
			return err
		}
		if artifact.Type != domain.ArtifactKindResearch || artifact.Digest != comment.Digest {
			return domain.ErrParentKeyMismatch
		}
		command, err := tx.GetCommand(ctx, comment.CommentID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return domain.ErrParentKeyMismatch
			}
			return err
		}
		expectedItemID := domain.ItemID(fmt.Sprintf("%s-%d", currentPrefix, comment.Iteration))
		if command.CommandID != comment.CommentID ||
			command.Action != domain.ActionRequestChanges ||
			command.ItemID != expectedItemID || comment.RaisedOnItemID != expectedItemID ||
			strings.TrimSpace(command.Message) != comment.Body {
			return domain.ErrParentKeyMismatch
		}
	}
	implementationRunID, ok := domain.CutSpecificationApprovalPrefix(currentPrefix)
	if !ok {
		return domain.ErrParentKeyMismatch
	}
	expectedAddressalsID := domain.ArtifactID(fmt.Sprintf(
		"spec-addressals-%s-%d", implementationRunID, facts.Iteration,
	))
	var addressalsClaim *domain.AgentClaim
	for index := range item.AgentClaims {
		claim := &item.AgentClaims[index]
		if claim.Label != "Addressals" {
			continue
		}
		if addressalsClaim != nil {
			return domain.ErrParentKeyMismatch
		}
		addressalsClaim = claim
	}
	if addressalsClaim == nil || addressalsClaim.Artifact != expectedAddressalsID ||
		addressalsClaim.Digest != facts.AddressalsDigest ||
		addressalsClaim.Provenance != currentClaim.Provenance {
		return domain.ErrParentKeyMismatch
	}
	artifact, err := tx.GetArtifact(ctx, addressalsClaim.Artifact)
	if err != nil {
		return err
	}
	if artifact.Type != domain.ArtifactKindSpecification ||
		artifact.Digest != addressalsClaim.Digest ||
		artifact.Provenance != currentClaim.Provenance {
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func hasSpecificationClaim(item domain.AttentionItem) bool {
	return slices.ContainsFunc(item.AgentClaims, func(claim domain.AgentClaim) bool {
		return claim.Label == "Specification"
	})
}

func (tx *ReadTx) gateInitialSpecificationItem(
	ctx context.Context, item domain.AttentionItem,
) error {
	if len(item.AgentClaims) < 1 || len(item.AgentClaims) > 2 ||
		item.AgentClaims[0].Label != "Specification" ||
		len(item.AgentClaims) == 2 && item.AgentClaims[1].Label != "freeside.summary" {
		return domain.ErrParentKeyMismatch
	}
	claim, err := tx.gateSpecificationArtifactClaim(ctx, item, "", "")
	if err != nil {
		return err
	}
	artifact, err := tx.GetArtifact(ctx, claim.Artifact)
	if err != nil {
		return err
	}
	entry, err := tx.GetInbox(ctx, string(claim.Provenance.ProducerInvocationID))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return domain.ErrParentKeyMismatch
		}
		return err
	}
	terminal, err := decodeBlockedWaitSpecificationTerminal(entry)
	if err != nil || terminal.SpecArtifactID == nil || *terminal.SpecArtifactID != artifact.ID ||
		terminal.ApprovalItemID == nil || *terminal.ApprovalItemID != item.ID ||
		!blockedWaitTerminalIdentityMatches(terminal, item, artifact) ||
		!blockedWaitTerminalSummaryMatches(terminal, item, artifact) {
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func (tx *ReadTx) gateSpecificationClaim(
	ctx context.Context,
	item domain.AttentionItem,
	expectedID domain.ArtifactID,
	expectedDigest domain.Digest,
) (domain.AgentClaim, error) {
	claim, err := tx.gateSpecificationArtifactClaim(ctx, item, expectedID, expectedDigest)
	if err != nil {
		return domain.AgentClaim{}, err
	}
	if claim.Text == nil || claim.Text.MediaType != domain.MediaTypeTextMarkdown {
		return domain.AgentClaim{}, domain.ErrParentKeyMismatch
	}
	return claim, nil
}

func (tx *ReadTx) gateSpecificationArtifactClaim(
	ctx context.Context,
	item domain.AttentionItem,
	expectedID domain.ArtifactID,
	expectedDigest domain.Digest,
) (domain.AgentClaim, error) {
	var matched *domain.AgentClaim
	for index := range item.AgentClaims {
		claim := &item.AgentClaims[index]
		if claim.Label != "Specification" {
			continue
		}
		if matched != nil {
			return domain.AgentClaim{}, domain.ErrParentKeyMismatch
		}
		matched = claim
	}
	if matched == nil || expectedID != "" && matched.Artifact != expectedID ||
		expectedDigest != "" && matched.Digest != expectedDigest {
		return domain.AgentClaim{}, domain.ErrParentKeyMismatch
	}
	artifact, err := tx.GetArtifact(ctx, matched.Artifact)
	if err != nil {
		return domain.AgentClaim{}, err
	}
	if artifact.Type != domain.ArtifactKindSpecification ||
		artifact.Digest != matched.Digest || artifact.Provenance != matched.Provenance {
		return domain.AgentClaim{}, domain.ErrParentKeyMismatch
	}
	return *matched, nil
}

func (tx *ReadTx) gateBlockedItem(ctx context.Context, item domain.AttentionItem) error {
	if item.BlockedOn == nil {
		return nil
	}
	if item.Type != domain.AttentionBlocked ||
		item.BlockedOn.Kind != domain.BlockedWaitSpecApproval ||
		item.BlockedOn.ItemID == nil {
		return domain.ErrParentKeyMismatch
	}
	referenced, err := tx.getAttentionItemBindingRecord(ctx, *item.BlockedOn.ItemID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return domain.ErrParentKeyMismatch
		}
		return err
	}
	if referenced.Type != domain.AttentionSpecApproval ||
		item.Subject.Type != domain.SubjectRun || referenced.Subject.Type != domain.SubjectRun ||
		item.Subject.RunID == nil || referenced.Subject.RunID == nil ||
		item.Subject.ID != domain.SubjectID(*item.Subject.RunID) ||
		referenced.Subject.ID != domain.SubjectID(*referenced.Subject.RunID) ||
		*item.Subject.RunID != *referenced.Subject.RunID ||
		item.ProjectID != referenced.ProjectID {
		return domain.ErrParentKeyMismatch
	}
	waitStart, err := tx.blockedWaitStart(ctx, referenced)
	if err != nil {
		return err
	}
	if !item.BlockedOn.Since.Equal(waitStart) {
		return domain.ErrParentKeyMismatch
	}
	run, err := tx.GetRun(ctx, *item.Subject.RunID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return domain.ErrParentKeyMismatch
		}
		return err
	}
	if run.ProjectID != item.ProjectID {
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func (tx *ReadTx) blockedWaitStart(
	ctx context.Context, approval domain.AttentionItem,
) (time.Time, error) {
	if approval.CreatedAt != nil {
		return *approval.CreatedAt, nil
	}
	if len(approval.AgentClaims) == 0 {
		return time.Time{}, domain.ErrParentKeyMismatch
	}
	claim := approval.AgentClaims[0]
	specification, err := tx.GetArtifact(ctx, claim.Artifact)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return time.Time{}, domain.ErrParentKeyMismatch
		}
		return time.Time{}, err
	}
	if claim.Label != "Specification" ||
		specification.Type != domain.ArtifactKindSpecification ||
		claim.Digest != specification.Digest ||
		claim.Provenance != specification.Provenance {
		return time.Time{}, domain.ErrParentKeyMismatch
	}
	entry, err := tx.GetInbox(
		ctx, string(specification.Provenance.ProducerInvocationID),
	)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return time.Time{}, domain.ErrParentKeyMismatch
		}
		return time.Time{}, err
	}
	terminal, err := decodeBlockedWaitSpecificationTerminal(entry)
	if err != nil || terminal.SpecArtifactID == nil ||
		*terminal.SpecArtifactID != specification.ID ||
		terminal.ApprovalItemID == nil || *terminal.ApprovalItemID != approval.ID ||
		!blockedWaitTerminalIdentityMatches(terminal, approval, specification) ||
		!blockedWaitTerminalSummaryMatches(terminal, approval, specification) {
		return time.Time{}, domain.ErrParentKeyMismatch
	}
	return entry.CreatedAt, nil
}

func blockedWaitTerminalIdentityMatches(
	terminal blockedWaitSpecificationTerminal,
	approval domain.AttentionItem,
	specification domain.Artifact,
) bool {
	if approval.Subject.RunID == nil ||
		terminal.InvocationID != domain.SpecificationInvocationID(*approval.Subject.RunID, terminal.Iteration) {
		return false
	}
	implementationIteration, ok := strings.CutPrefix(string(specification.ID), "spec-")
	if !ok {
		return false
	}
	implementationRun, ok := strings.CutSuffix(
		implementationIteration, fmt.Sprintf("-%d", terminal.Iteration),
	)
	if !ok || implementationRun == "" ||
		domain.RunID(implementationRun) == *approval.Subject.RunID {
		return false
	}
	return approval.ID == domain.SpecificationApprovalItemID(domain.RunID(implementationRun), terminal.Iteration)
}

func blockedWaitTerminalSummaryMatches(
	terminal blockedWaitSpecificationTerminal,
	approval domain.AttentionItem,
	specification domain.Artifact,
) bool {
	if len(approval.AgentClaims) == 1 {
		return terminal.SummaryDigest == nil
	}
	if len(approval.AgentClaims) != 2 && len(approval.AgentClaims) != 3 ||
		terminal.SummaryDigest == nil {
		return false
	}
	for _, claim := range approval.AgentClaims {
		if claim.Label != export.SummaryEvidenceLabel {
			continue
		}
		implementationIteration := strings.TrimPrefix(string(specification.ID), "spec-")
		return claim.Validate() == nil && claim.Text != nil &&
			claim.Text.MediaType == domain.MediaTypeTextMarkdown &&
			claim.Artifact == domain.ArtifactID("spec-summary-"+implementationIteration) &&
			claim.Digest == *terminal.SummaryDigest &&
			claim.Provenance == specification.Provenance
	}
	return false
}

const blockedWaitSpecificationTerminalKind = "specification_stage_terminal"

type blockedWaitSpecificationTerminal struct {
	InvocationID        domain.InvocationID `json:"invocation_id"`
	Iteration           int                 `json:"iteration"`
	Status              string              `json:"status"`
	ResearchArtifactIDs []domain.ArtifactID `json:"research_artifact_ids"`
	SpecArtifactID      *domain.ArtifactID  `json:"spec_artifact_id,omitempty"`
	ApprovalItemID      *domain.ItemID      `json:"approval_item_id,omitempty"`
	SummaryDigest       *domain.Digest      `json:"summary_digest,omitempty"`
}

func decodeBlockedWaitSpecificationTerminal(
	entry QueueEntry,
) (blockedWaitSpecificationTerminal, error) {
	if entry.Kind != blockedWaitSpecificationTerminalKind {
		return blockedWaitSpecificationTerminal{}, domain.ErrParentKeyMismatch
	}
	var terminal blockedWaitSpecificationTerminal
	if err := strictjson.Decode(
		entry.Payload, &terminal, strictjson.RejectInvalidUTF8, strictjson.Limit(1<<20),
	); err != nil {
		return blockedWaitSpecificationTerminal{}, domain.ErrParentKeyMismatch
	}
	if terminal.InvocationID == "" ||
		string(terminal.InvocationID) != entry.IdempotencyKey ||
		terminal.Iteration < 1 || terminal.Status != "completed" ||
		terminal.ResearchArtifactIDs == nil || len(terminal.ResearchArtifactIDs) != 0 ||
		terminal.SpecArtifactID == nil || *terminal.SpecArtifactID == "" ||
		terminal.ApprovalItemID == nil || *terminal.ApprovalItemID == "" {
		return blockedWaitSpecificationTerminal{}, domain.ErrParentKeyMismatch
	}
	if terminal.SummaryDigest != nil {
		if _, ok := contentaddr.Parse(string(*terminal.SummaryDigest)); !ok {
			return blockedWaitSpecificationTerminal{}, domain.ErrParentKeyMismatch
		}
	}
	canonical, err := json.Marshal(terminal)
	if err != nil || !bytes.Equal(canonical, entry.Payload) {
		return blockedWaitSpecificationTerminal{}, domain.ErrParentKeyMismatch
	}
	return terminal, nil
}

func (tx *ReadTx) getAttentionItemBindingRecord(
	ctx context.Context, id domain.ItemID,
) (domain.AttentionItem, error) {
	item, _, err := scanAttentionItemRecord(tx.tx.QueryRowContext(ctx,
		`SELECT id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body FROM attention_items WHERE id = ?`, id))
	if err != nil {
		return domain.AttentionItem{}, notFoundOr(err)
	}
	if item.ID != id {
		return domain.AttentionItem{}, errRowInconsistent
	}
	if err := tx.gateDecisionSurface(ctx, item); err != nil {
		return domain.AttentionItem{}, err
	}
	return item, nil
}

func (tx *ReadTx) gateExecutionFailureItem(ctx context.Context, item domain.AttentionItem) error {
	if facts := item.ExecutionFailure; facts != nil {
		outcome, err := tx.GetExecutionOutcomeRecord(ctx, facts.InvocationID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return domain.ErrParentKeyMismatch
			}
			return err
		}
		if outcome.Status != facts.Outcome || outcome.Cause != facts.Cause ||
			!outcome.CheckFailure.Equal(facts.CheckFailure) {
			return domain.ErrParentKeyMismatch
		}
		if err := tx.gateExportRejectionFacts(ctx, facts); err != nil {
			return err
		}
		if err := tx.gateAdmittedStage(ctx, item, facts.InvocationID, facts.Stage); err != nil {
			return err
		}
	}
	if facts := item.InterpretationFailure; facts != nil {
		if _, err := tx.GetExecutionExportRecord(ctx, facts.InvocationID); err != nil {
			if errors.Is(err, ErrNotFound) {
				return domain.ErrParentKeyMismatch
			}
			return err
		}
		if err := tx.gateAdmittedStage(ctx, item, facts.InvocationID, facts.Stage); err != nil {
			return err
		}
	}
	return nil
}

func (tx *ReadTx) gateExportRejectionFacts(ctx context.Context, facts *domain.ExecutionFailureFacts) error {
	if facts.ExportRejection == nil {
		return nil
	}
	rejection, err := tx.GetExportRejection(ctx, facts.InvocationID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return domain.ErrParentKeyMismatch
		}
		return err
	}
	if !reflect.DeepEqual(domain.NewExportRejectionFacts(rejection), *facts.ExportRejection) {
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func (tx *ReadTx) gateAdmittedStage(
	ctx context.Context, item domain.AttentionItem, invocationID domain.InvocationID, factStage domain.StageName,
) error {
	admission, err := tx.GetExecutionAdmissionRecord(ctx, invocationID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return domain.ErrParentKeyMismatch
		}
		return err
	}
	if item.Subject.Type != domain.SubjectRun || item.Subject.RunID == nil ||
		*item.Subject.RunID != admission.RunID || item.Subject.ID != domain.SubjectID(admission.RunID) {
		return domain.ErrParentKeyMismatch
	}
	run, err := tx.GetRun(ctx, admission.RunID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return domain.ErrParentKeyMismatch
		}
		return err
	}
	if run.ProjectID != item.ProjectID {
		return domain.ErrParentKeyMismatch
	}
	for _, stage := range run.Stages {
		if stage.ID != admission.StageID {
			continue
		}
		mapped, err := domain.CanonicalStageRole(stage.Name)
		if err != nil || mapped != factStage {
			return domain.ErrParentKeyMismatch
		}
		return nil
	}
	return domain.ErrParentKeyMismatch
}

func reviewDisputeBindingMatches(
	binding *domain.ReviewDisputeBinding,
	completionEvidence domain.Digest,
	findingIDs []domain.FindingID,
) bool {
	if binding.CompletionEvidence != completionEvidence ||
		len(binding.FindingIDs) != len(findingIDs) {
		return false
	}
	for _, id := range binding.FindingIDs {
		if !slices.Contains(findingIDs, id) {
			return false
		}
	}
	return true
}

func sameOptionalComparable[T comparable](left, right *T) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}

func sameSlice[T comparable](left, right []T) bool {
	return (left == nil) == (right == nil) && slices.Equal(left, right)
}

func (tx *ReadTx) GetAttentionItem(ctx context.Context, id domain.ItemID) (domain.AttentionItem, error) {
	item, _, err := tx.GetAttentionItemSnapshot(ctx, id)
	return item, err
}

func (tx *ReadTx) GetAttentionItemSnapshot(ctx context.Context, id domain.ItemID) (domain.AttentionItem, Snapshot, error) {
	item, snap, err := tx.scanAttentionItemSnapshot(ctx, tx.tx.QueryRowContext(ctx,
		`SELECT id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body FROM attention_items WHERE id = ?`, id))
	if err != nil {
		return domain.AttentionItem{}, Snapshot{}, fmt.Errorf("get attention item %q: %w", id, notFoundOr(err))
	}
	return item, snap, nil
}

func (tx *ReadTx) GetAttentionItemRecord(
	ctx context.Context,
	id domain.ItemID,
) (domain.AttentionItem, error) {
	item, _, err := tx.scanAttentionItemHistory(ctx, tx.tx.QueryRowContext(ctx,
		`SELECT id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body FROM attention_items WHERE id = ?`, id))
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("get attention item record %q: %w", id, notFoundOr(err))
	}
	if item.ID != id {
		return domain.AttentionItem{}, fmt.Errorf("get attention item record %q: %w", id, errRowInconsistent)
	}
	return item, nil
}

func (tx *ReadTx) scanAttentionItemHistory(ctx context.Context, sc scanner) (domain.AttentionItem, Snapshot, error) {
	item, snap, err := scanAttentionItemRecord(sc)
	if err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateReviewDisputeRows(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateSubjectTask(ctx, item.ProjectID, item.Subject); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateReviewDisputeItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateSpecRevisionItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateBlockedItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateExecutionFailureItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateAgentQuestionItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateReviewDiminishingItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateDecisionSurface(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	return item, snap, nil
}

func (tx *ReadTx) scanAttentionItemSnapshot(ctx context.Context, sc scanner) (domain.AttentionItem, Snapshot, error) {
	columns, err := scanAttentionItemColumns(sc)
	if err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	return tx.reconstructAttentionItemSnapshot(ctx, columns)
}

func (tx *ReadTx) reconstructAttentionItemSnapshot(ctx context.Context, columns attentionItemColumns) (domain.AttentionItem, Snapshot, error) {
	item, snap, err := columns.reconstruct()
	if err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateReviewDisputeRows(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateSubjectTask(ctx, item.ProjectID, item.Subject); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateEvidence(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateFindingAdjudicationItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateReviewDisputeItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateSpecRevisionItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateBlockedItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateExecutionFailureItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateAgentQuestionItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateReviewDiminishingItem(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateItemPRReference(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	if err := tx.gateDecisionSurface(ctx, item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	tx.gateRecommendation(ctx, &item)
	if err := tx.projectTaskName(ctx, &item); err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	return item, snap, nil
}

func scanAttentionItemRecord(sc scanner) (domain.AttentionItem, Snapshot, error) {
	columns, err := scanAttentionItemColumns(sc)
	if err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	return columns.reconstruct()
}

type attentionItemColumns struct {
	id             string
	projectID      string
	conversationID sql.NullString
	itemType       string
	status         string
	healthPosture  sql.NullString
	subjectRunID   sql.NullString
	subjectTaskID  sql.NullString
	readinessBody  sql.NullString
	detailBody     sql.NullString
	yieldBody      sql.NullString
	snap           Snapshot
	body           []byte
}

func scanAttentionItemColumns(sc scanner) (attentionItemColumns, error) {
	var c attentionItemColumns
	err := sc.Scan(&c.id, &c.projectID, &c.conversationID, &c.itemType, &c.status, &c.healthPosture,
		&c.subjectRunID, &c.subjectTaskID, &c.readinessBody, &c.detailBody, &c.yieldBody,
		&c.snap.EntityVersion, &c.snap.AsOfRevision, &c.body)
	return c, err
}

func (c attentionItemColumns) reconstruct() (domain.AttentionItem, Snapshot, error) {
	id, projectID, conversationID, itemType, status := c.id, c.projectID, c.conversationID, c.itemType, c.status
	healthPosture, subjectRunID, subjectTaskID := c.healthPosture, c.subjectRunID, c.subjectTaskID
	readinessBody, detailBody, yieldBody, snap := c.readinessBody, c.detailBody, c.yieldBody, c.snap
	item, err := decode[domain.AttentionItem](c.body)
	if err != nil {
		return domain.AttentionItem{}, Snapshot{}, err
	}
	consistent := item.ID == domain.ItemID(id) && item.ProjectID == domain.ProjectID(projectID) &&
		item.Type == domain.AttentionType(itemType) && item.Status == domain.ItemStatus(status)
	if conversationID.Valid {
		consistent = consistent && item.ConversationID != nil &&
			*item.ConversationID == domain.ConversationID(conversationID.String)
	} else {
		consistent = consistent && item.ConversationID == nil
	}
	if healthPosture.Valid {
		consistent = consistent && item.Posture != nil &&
			*item.Posture == domain.HealthPosture(healthPosture.String)
	} else {
		consistent = consistent && item.Posture == nil
	}
	if subjectRunID.Valid {
		consistent = consistent && item.Subject.RunID != nil &&
			*item.Subject.RunID == domain.RunID(subjectRunID.String)
	} else {
		consistent = consistent && item.Subject.RunID == nil
	}
	if subjectTaskID.Valid {
		consistent = consistent && item.Subject.TaskID != nil && string(*item.Subject.TaskID) == subjectTaskID.String
	} else {
		consistent = consistent && item.Subject.TaskID == nil
	}
	if readinessBody.Valid {
		readiness, err := decode[domain.ReadinessSummary]([]byte(readinessBody.String))
		if err != nil {
			return domain.AttentionItem{}, Snapshot{}, err
		}
		consistent = consistent && item.Readiness != nil && *item.Readiness == readiness
	} else {
		consistent = consistent && item.Readiness == nil
	}
	if detailBody.Valid {
		detail, err := decode[domain.ReadinessDetail]([]byte(detailBody.String))
		if err != nil {
			return domain.AttentionItem{}, Snapshot{}, err
		}
		encoded, err := encode(detail)
		if err != nil {
			return domain.AttentionItem{}, Snapshot{}, err
		}
		consistent = consistent && item.ReadinessDetail != nil && detailBody.String == encoded
		if consistent {
			itemEncoded, err := encode(*item.ReadinessDetail)
			if err != nil {
				return domain.AttentionItem{}, Snapshot{}, err
			}
			consistent = itemEncoded == encoded
		}
	} else {
		consistent = consistent && item.ReadinessDetail == nil
	}
	if yieldBody.Valid {
		history, err := decode[domain.ReviewYieldHistory]([]byte(yieldBody.String))
		if err != nil {
			return domain.AttentionItem{}, Snapshot{}, err
		}
		encoded, err := encode(history)
		if err != nil {
			return domain.AttentionItem{}, Snapshot{}, err
		}
		consistent = consistent && item.YieldHistory != nil && yieldBody.String == encoded
		if consistent {
			itemEncoded, err := encode(*item.YieldHistory)
			if err != nil {
				return domain.AttentionItem{}, Snapshot{}, err
			}
			consistent = itemEncoded == encoded
		}
	} else {
		consistent = consistent && item.YieldHistory == nil
	}
	consistent = consistent && snap.EntityVersion >= 1 && snap.AsOfRevision >= 1
	if !consistent {
		return domain.AttentionItem{}, Snapshot{}, errRowInconsistent
	}
	return item, snap, nil
}

func (tx *ReadTx) gateEvidence(ctx context.Context, item domain.AttentionItem) error {
	if len(item.EvidenceSnapshot) == 0 {
		return nil
	}
	recipes, err := tx.itemRecipeSet(ctx, item)
	if err != nil {
		return err
	}
	for _, a := range item.EvidenceSnapshot {
		if err := domain.EligibleForEvidenceSnapshot(a, recipes); err != nil {
			if recipe := a.Provenance.VerificationRecipeDigest; recipe != nil && errors.Is(err, domain.ErrUnapprovedRecipe) {
				return fmt.Errorf("%w: recipe %s", err, *recipe)
			}
			return err
		}
		if err := tx.gateEffectProposalArtifact(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

func (tx *ReadTx) itemRecipeSet(ctx context.Context, item domain.AttentionItem) (map[domain.Digest]bool, error) {
	adoptions, err := tx.imagePolicyAdoptions(ctx)
	if err != nil {
		return nil, err
	}
	if len(adoptions) == 0 {
		return tx.recipeBase(ctx)
	}
	project, err := tx.GetProject(ctx, item.ProjectID)
	if errors.Is(err, ErrNotFound) {
		return tx.recipeBase(ctx)
	}
	if err != nil {
		return nil, err
	}
	return tx.EffectiveApprovedRecipes(ctx, project.RepositoryID)
}

func (tx *ReadTx) gateItemPRReference(ctx context.Context, item domain.AttentionItem) error {
	if item.Type != domain.AttentionReadyForFinalReview && item.Type != domain.AttentionPublishBlocked {
		return nil
	}
	anchored, err := tx.getAttentionItemPRReference(ctx, item.ID)
	if errors.Is(err, ErrNotFound) && item.Type == domain.AttentionPublishBlocked {
		if item.PRReference != nil {
			return errRowInconsistent
		}
		return nil
	}
	if err != nil {
		return err
	}
	if item.PRReference == nil || *item.PRReference != anchored {
		return errRowInconsistent
	}
	if item.Type == domain.AttentionPublishBlocked {
		return tx.gateHeldItemPRBinding(ctx, item.ID)
	}
	binding, err := tx.GetReadyItemPRBinding(ctx, item.ID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if item.PRReference.Repo != binding.Repo || item.PRReference.Number != binding.PRNumber {
		return errRowInconsistent
	}
	return nil
}

func (tx *ReadTx) gateHeldItemPRBinding(ctx context.Context, itemID domain.ItemID) error {
	if _, err := tx.GetHeldItemPRBinding(ctx, itemID); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

const putAttentionDeliverySQL = `
INSERT INTO attention_deliveries (item_id, device_id, channel, attempt, entity_version, as_of_revision, body)
VALUES (?, ?, ?, ?, 1, ?, ?)
ON CONFLICT (item_id, device_id, channel, attempt) DO UPDATE SET
    entity_version = attention_deliveries.entity_version + 1,
    as_of_revision = excluded.as_of_revision,
    body           = excluded.body`

func (tx *WriteTx) PutAttentionDelivery(ctx context.Context, delivery domain.AttentionDelivery) error {
	wrap := func(err error) error {
		return fmt.Errorf("put attention delivery %q/%q/%q/%d: %w",
			delivery.ItemID, delivery.DeviceID, delivery.Channel, delivery.Attempt, err)
	}
	body, err := encode(delivery)
	if err != nil {
		return wrap(err)
	}
	existing, err := tx.existingBody(ctx,
		`SELECT body FROM attention_deliveries WHERE item_id = ? AND device_id = ? AND channel = ? AND attempt = ?`,
		delivery.ItemID, delivery.DeviceID, delivery.Channel, delivery.Attempt)
	if err != nil {
		return wrap(err)
	}
	if existing != nil {
		if string(existing) == body {
			return nil
		}
		old, err := decode[domain.AttentionDelivery](existing)
		if err != nil {
			return wrap(err)
		}
		if err := domain.ValidateAttentionDeliveryTransition(old, delivery); err != nil {
			return wrap(mapTransition(err))
		}
	}
	if _, err := tx.tx.ExecContext(ctx, putAttentionDeliverySQL,
		delivery.ItemID, delivery.DeviceID, delivery.Channel, delivery.Attempt,
		tx.asOfRevision, body); err != nil {
		return wrap(err)
	}
	return nil
}

func (tx *ReadTx) scanAttentionDeliverySnapshot(sc scanner) (domain.AttentionDelivery, Snapshot, error) {
	var (
		itemID   string
		deviceID string
		channel  string
		attempt  int
		snap     Snapshot
		body     []byte
	)
	if err := sc.Scan(&itemID, &deviceID, &channel, &attempt, &snap.EntityVersion, &snap.AsOfRevision, &body); err != nil {
		return domain.AttentionDelivery{}, Snapshot{}, err
	}
	delivery, err := decode[domain.AttentionDelivery](body)
	if err != nil {
		return domain.AttentionDelivery{}, Snapshot{}, err
	}
	if delivery.ItemID != domain.ItemID(itemID) || delivery.DeviceID != domain.DeviceID(deviceID) ||
		delivery.Channel != channel || delivery.Attempt != attempt ||
		snap.EntityVersion < 1 || snap.AsOfRevision < 1 {
		return domain.AttentionDelivery{}, Snapshot{}, errRowInconsistent
	}
	return delivery, snap, nil
}

func (tx *ReadTx) GetAttentionDelivery(ctx context.Context, itemID domain.ItemID, deviceID domain.DeviceID, channel string, attempt int) (domain.AttentionDelivery, error) {
	delivery, _, err := tx.scanAttentionDeliverySnapshot(tx.tx.QueryRowContext(ctx,
		`SELECT item_id, device_id, channel, attempt, entity_version, as_of_revision, body FROM attention_deliveries WHERE item_id = ? AND device_id = ? AND channel = ? AND attempt = ?`,
		itemID, deviceID, channel, attempt))
	if err != nil {
		return domain.AttentionDelivery{}, fmt.Errorf("get attention delivery %q/%q/%q/%d: %w", itemID, deviceID, channel, attempt, notFoundOr(err))
	}
	return delivery, nil
}

const putFindingSQL = `
INSERT INTO findings (id, run_id, entity_version, as_of_revision, body)
VALUES (?, ?, 1, ?, ?)
ON CONFLICT (id) DO NOTHING`

func (tx *WriteTx) PutFinding(ctx context.Context, finding domain.Finding) error {
	if finding.External != nil {
		return fmt.Errorf("put finding %q: %w", finding.ID, domain.ErrExternalFindingQuarantined)
	}
	return tx.putFinding(ctx, finding)
}

func (tx *WriteTx) putFinding(ctx context.Context, finding domain.Finding) error {
	body, err := encode(finding)
	if err != nil {
		return fmt.Errorf("put finding %q: %w", finding.ID, err)
	}
	if err := tx.putImmutable(ctx, putFindingSQL,
		[]any{finding.ID, finding.RunID, tx.asOfRevision, body},
		`SELECT body FROM findings WHERE id = ?`, []any{finding.ID}, body); err != nil {
		return fmt.Errorf("put finding %q: %w", finding.ID, err)
	}
	return nil
}

func (tx *ReadTx) GetFinding(ctx context.Context, id domain.FindingID) (domain.Finding, error) {
	var (
		runID string
		body  []byte
	)
	err := tx.tx.QueryRowContext(ctx,
		`SELECT run_id, body FROM findings WHERE id = ?`, id).Scan(&runID, &body)
	if err != nil {
		return domain.Finding{}, fmt.Errorf("get finding %q: %w", id, notFoundOr(err))
	}
	finding, err := decode[domain.Finding](body)
	if err != nil {
		return domain.Finding{}, fmt.Errorf("get finding %q: %w", id, err)
	}
	if finding.ID != id || finding.RunID != domain.RunID(runID) {
		return domain.Finding{}, fmt.Errorf("get finding %q: %w", id, errRowInconsistent)
	}
	return finding, nil
}

const putClassificationSQL = `
INSERT INTO classifications (finding_id, version, entity_version, as_of_revision, body)
VALUES (?, ?, 1, ?, ?)
ON CONFLICT (finding_id, version) DO NOTHING`

func (tx *WriteTx) PutClassification(ctx context.Context, classification domain.Classification) error {
	body, err := encode(classification)
	if err != nil {
		return fmt.Errorf("put classification %q v%d: %w", classification.FindingID, classification.Version, err)
	}
	if err := tx.putImmutable(ctx, putClassificationSQL,
		[]any{classification.FindingID, classification.Version, tx.asOfRevision, body},
		`SELECT body FROM classifications WHERE finding_id = ? AND version = ?`,
		[]any{classification.FindingID, classification.Version}, body); err != nil {
		return fmt.Errorf("put classification %q v%d: %w", classification.FindingID, classification.Version, err)
	}
	return nil
}

func (tx *ReadTx) GetClassification(ctx context.Context, findingID domain.FindingID, version int) (domain.Classification, error) {
	var body []byte
	err := tx.tx.QueryRowContext(ctx,
		`SELECT body FROM classifications WHERE finding_id = ? AND version = ?`, findingID, version).Scan(&body)
	if err != nil {
		return domain.Classification{}, fmt.Errorf("get classification %q v%d: %w", findingID, version, notFoundOr(err))
	}
	classification, err := decode[domain.Classification](body)
	if err != nil {
		return domain.Classification{}, fmt.Errorf("get classification %q v%d: %w", findingID, version, err)
	}
	if classification.FindingID != findingID || classification.Version != version {
		return domain.Classification{}, fmt.Errorf("get classification %q v%d: %w", findingID, version, errRowInconsistent)
	}
	return classification, nil
}

const putResolvedPolicySQL = `
INSERT INTO resolved_policies (run_id, digest, entity_version, as_of_revision, body)
VALUES (?, ?, 1, ?, ?)
ON CONFLICT (run_id) DO NOTHING`

func (tx *WriteTx) PutResolvedPolicy(ctx context.Context, policy domain.ResolvedPolicy) error {
	body, err := encode(policy)
	if err != nil {
		return fmt.Errorf("put resolved policy %q: %w", policy.RunID, err)
	}
	var runPolicyDigest string
	err = tx.tx.QueryRowContext(ctx,
		`SELECT policy_digest FROM runs WHERE id = ?`, policy.RunID).Scan(&runPolicyDigest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("put resolved policy %q: %w", policy.RunID, err)
	}
	if err == nil && policy.Digest != domain.Digest(runPolicyDigest) {
		return fmt.Errorf("put resolved policy %q: digest %q does not match the run's policy_digest %q",
			policy.RunID, policy.Digest, runPolicyDigest)
	}
	if err := tx.putImmutable(ctx, putResolvedPolicySQL,
		[]any{policy.RunID, policy.Digest, tx.asOfRevision, body},
		`SELECT body FROM resolved_policies WHERE run_id = ?`, []any{policy.RunID}, body); err != nil {
		return fmt.Errorf("put resolved policy %q: %w", policy.RunID, err)
	}
	return nil
}

func (tx *ReadTx) GetResolvedPolicy(ctx context.Context, runID domain.RunID) (domain.ResolvedPolicy, error) {
	var (
		digest string
		body   []byte
	)
	err := tx.tx.QueryRowContext(ctx,
		`SELECT digest, body FROM resolved_policies WHERE run_id = ?`, runID).Scan(&digest, &body)
	if err != nil {
		return domain.ResolvedPolicy{}, fmt.Errorf("get resolved policy %q: %w", runID, notFoundOr(err))
	}
	policy, err := decode[domain.ResolvedPolicy](body)
	if err != nil {
		return domain.ResolvedPolicy{}, fmt.Errorf("get resolved policy %q: %w", runID, err)
	}
	if policy.RunID != runID || policy.Digest != domain.Digest(digest) {
		return domain.ResolvedPolicy{}, fmt.Errorf("get resolved policy %q: %w", runID, errRowInconsistent)
	}
	return policy, nil
}

const putCommandSQL = `
INSERT INTO commands (command_id, item_id, item_version, pr_head_sha, device_id, action, entity_version, as_of_revision, backup_binding_digest, body)
VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`

type storedInlineClaim struct {
	Digest  domain.Digest `json:"digest"`
	Content string        `json:"content"`
}

type storedCommandEnvelope struct {
	Command      domain.Command      `json:"command"`
	InlineClaims []storedInlineClaim `json:"inline_claims"`
}

func encodeStoredCommand(
	command domain.Command, inlineOnly map[domain.Digest]string,
) (string, domain.Digest, error) {
	claims := make([]storedInlineClaim, 0, len(inlineOnly))
	for digest, content := range inlineOnly {
		claims = append(claims, storedInlineClaim{Digest: digest, Content: content})
	}
	sort.Slice(claims, func(i, j int) bool { return claims[i].Digest < claims[j].Digest })
	body, err := json.Marshal(storedCommandEnvelope{Command: command, InlineClaims: claims})
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(body)
	return string(body), domain.Digest(contentaddr.Format(sum[:])), nil
}

func decodeStoredCommand(
	body []byte,
) (domain.Command, map[domain.Digest]struct{}, domain.Digest, error) {
	var probe struct {
		Command json.RawMessage `json:"command"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return domain.Command{}, nil, "", err
	}
	if len(probe.Command) == 0 {
		command, err := decode[domain.Command](body)
		return command, map[domain.Digest]struct{}{}, "", err
	}

	var envelope storedCommandEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return domain.Command{}, nil, "", err
	}
	if err := envelope.Command.Validate(); err != nil {
		return domain.Command{}, nil, "", fmt.Errorf("stored row invalid: %w", err)
	}
	inline := make(map[domain.Digest]struct{}, len(envelope.InlineClaims))
	var previous domain.Digest
	for idx, claim := range envelope.InlineClaims {
		if claim.Digest == "" || claim.Content == "" ||
			!utf8.ValidString(claim.Content) ||
			len(claim.Content) > domain.MaxClaimTextBytes ||
			(domain.ClaimText{Content: claim.Content}).ComputeDigest() != claim.Digest ||
			!slices.Contains(envelope.Command.ArtifactDigests, claim.Digest) ||
			(idx > 0 && claim.Digest <= previous) {
			return domain.Command{}, nil, "", errRowInconsistent
		}
		inline[claim.Digest] = struct{}{}
		previous = claim.Digest
	}
	sum := sha256.Sum256(body)
	return envelope.Command, inline,
		domain.Digest(contentaddr.Format(sum[:])), nil
}

func (tx *WriteTx) PutCommand(ctx context.Context, command domain.Command) error {
	if err := tx.rejectTaskCommandID(ctx, command.CommandID); err != nil {
		return err
	}
	if err := tx.rejectRecordedCommandID(ctx, command.CommandID); err != nil {
		return err
	}
	commandBody, err := encode(command)
	if err != nil {
		return fmt.Errorf("put command %q: %w", command.CommandID, err)
	}
	existing, err := tx.existingBody(ctx, `SELECT body FROM commands WHERE command_id = ?`, command.CommandID)
	if err != nil {
		return fmt.Errorf("put command %q: %w", command.CommandID, err)
	}
	if existing != nil {
		stored, _, _, err := decodeStoredCommand(existing)
		if err != nil {
			return fmt.Errorf("put command %q: %w", command.CommandID, err)
		}
		storedBody, err := encode(stored)
		if err != nil {
			return fmt.Errorf("put command %q: %w", command.CommandID, err)
		}
		if storedBody == commandBody {
			return nil
		}
		return fmt.Errorf("put command %q: %w", command.CommandID, ErrImmutableConflict)
	}
	if conflict, err := tx.existingBody(ctx,
		`SELECT body FROM task_submission_commands WHERE command_id = ?`, command.CommandID); err != nil {
		return fmt.Errorf("put command %q: %w", command.CommandID, err)
	} else if conflict != nil {
		return fmt.Errorf("put command %q: %w", command.CommandID, ErrImmutableConflict)
	}
	item, err := tx.GetAttentionItem(ctx, command.ItemID)
	if err != nil {
		return fmt.Errorf("put command %q: %w", command.CommandID, err)
	}
	if err := tx.RequireItemWorkflowOpen(ctx, item); err != nil {
		return err
	}
	if item.Status != domain.StatusOpen {
		return fmt.Errorf("put command %q: %w", command.CommandID,
			&ClosedItemError{CommandID: command.CommandID, Item: item})
	}
	if command.Action == domain.ActionReturnToAgent {
		var reserved bool
		if err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ready_item_pr_bindings b JOIN landing_repair_slots s
 ON b.repository_id=s.repository AND b.pr_number=s.pr WHERE b.item_id=?)`, item.ID).Scan(&reserved); err != nil || reserved {
			return errors.Join(err, ErrStaleWrite)
		}
	}
	if !command.BindsSameAs(item) {
		return fmt.Errorf("put command %q: %w", command.CommandID,
			&StaleCommandError{CommandID: command.CommandID, Replacement: item})
	}
	if !item.Offers(command.Action) {
		return fmt.Errorf("put command %q: action %q not offered by item %q: %w",
			command.CommandID, command.Action, command.ItemID, ErrActionNotOffered)
	}
	externallyBacked := make(map[domain.Digest]struct{},
		len(item.EvidenceSnapshot)+len(item.AgentClaims))
	for _, artifact := range item.EvidenceSnapshot {
		externallyBacked[artifact.Digest] = struct{}{}
	}
	for _, claim := range item.AgentClaims {
		if claim.Text == nil {
			externallyBacked[claim.Digest] = struct{}{}
		}
	}
	inlineOnly := make(map[domain.Digest]string, len(item.AgentClaims))
	for _, claim := range item.AgentClaims {
		if claim.Text == nil {
			continue
		}
		if _, external := externallyBacked[claim.Digest]; external {
			continue
		}
		inlineOnly[claim.Digest] = claim.Text.Content
	}
	body, bindingDigest, err := encodeStoredCommand(command, inlineOnly)
	if err != nil {
		return fmt.Errorf("put command %q backup binding: %w", command.CommandID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, putCommandSQL,
		command.CommandID, command.ItemID, command.ItemVersion, command.PRHeadSHA,
		command.DeviceID, string(command.Action), tx.asOfRevision, bindingDigest, body); err != nil {
		return fmt.Errorf("put command %q: %w", command.CommandID, err)
	}
	return nil
}

func (tx *ReadTx) GetCommand(ctx context.Context, commandID string) (domain.Command, error) {
	command, _, err := tx.GetCommandSnapshot(ctx, commandID)
	return command, err
}

func (tx *ReadTx) GetCommandSnapshot(ctx context.Context, commandID string) (domain.Command, Snapshot, error) {
	command, _, snap, err := tx.getStoredCommandSnapshot(ctx, commandID)
	return command, snap, err
}

func (tx *ReadTx) getStoredCommandSnapshot(
	ctx context.Context, commandID string,
) (domain.Command, map[domain.Digest]struct{}, Snapshot, error) {
	var (
		itemID              string
		itemVersion         int
		prHeadSHA           string
		deviceID            string
		action              string
		backupBindingDigest domain.Digest
		snap                Snapshot
		body                []byte
	)
	err := tx.tx.QueryRowContext(ctx,
		`SELECT item_id, item_version, pr_head_sha, device_id, action, entity_version, as_of_revision, backup_binding_digest, body FROM commands WHERE command_id = ?`, commandID).
		Scan(&itemID, &itemVersion, &prHeadSHA, &deviceID, &action,
			&snap.EntityVersion, &snap.AsOfRevision, &backupBindingDigest, &body)
	if err != nil {
		return domain.Command{}, nil, Snapshot{},
			fmt.Errorf("get command %q: %w", commandID, notFoundOr(err))
	}
	command, inline, computedBindingDigest, err := decodeStoredCommand(body)
	if err != nil {
		return domain.Command{}, nil, Snapshot{}, fmt.Errorf("get command %q: %w", commandID, err)
	}
	if command.CommandID != commandID ||
		command.ItemID != domain.ItemID(itemID) ||
		command.ItemVersion != itemVersion ||
		command.PRHeadSHA != prHeadSHA ||
		command.DeviceID != domain.DeviceID(deviceID) ||
		command.Action != domain.Action(action) ||
		computedBindingDigest != backupBindingDigest ||
		snap.EntityVersion != 1 || snap.AsOfRevision < 1 {
		return domain.Command{}, nil, Snapshot{},
			fmt.Errorf("get command %q: %w", commandID, errRowInconsistent)
	}
	return command, inline, snap, nil
}

const putDeviceSQL = `
INSERT INTO devices (id, status, entity_version, as_of_revision, body)
VALUES (?, ?, 1, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    status         = excluded.status,
    entity_version = devices.entity_version + 1,
    as_of_revision = excluded.as_of_revision,
    body           = excluded.body`

func (tx *WriteTx) PutDevice(ctx context.Context, device domain.Device) error {
	body, err := encode(device)
	if err != nil {
		return fmt.Errorf("put device %q: %w", device.ID, err)
	}
	existing, err := tx.existingBody(ctx, `SELECT body FROM devices WHERE id = ?`, device.ID)
	if err != nil {
		return fmt.Errorf("put device %q: %w", device.ID, err)
	}
	if existing != nil {
		if string(existing) == body {
			return nil
		}
		old, err := decode[domain.Device](existing)
		if err != nil {
			return fmt.Errorf("put device %q: %w", device.ID, err)
		}
		if err := domain.ValidateDeviceTransition(old, device); err != nil {
			return fmt.Errorf("put device %q: %w", device.ID, mapTransition(err))
		}
	}
	if _, err := tx.tx.ExecContext(ctx, putDeviceSQL,
		device.ID, string(device.Status), tx.asOfRevision, body); err != nil {
		return fmt.Errorf("put device %q: %w", device.ID, err)
	}
	return nil
}

func (tx *ReadTx) GetDevice(ctx context.Context, id domain.DeviceID) (domain.Device, error) {
	device, _, err := tx.GetDeviceSnapshot(ctx, id)
	return device, err
}

func (tx *ReadTx) GetDeviceSnapshot(ctx context.Context, id domain.DeviceID) (domain.Device, Snapshot, error) {
	device, snap, err := tx.scanDeviceSnapshot(tx.tx.QueryRowContext(ctx,
		`SELECT id, status, entity_version, as_of_revision, body FROM devices WHERE id = ?`, id))
	if err != nil {
		return domain.Device{}, Snapshot{}, fmt.Errorf("get device %q: %w", id, notFoundOr(err))
	}
	return device, snap, nil
}

const listDevicesSQL = `
SELECT id, status, entity_version, as_of_revision, body
FROM devices ORDER BY id`

func (tx *ReadTx) ListDevices(ctx context.Context) ([]Snapshotted[domain.Device], error) {
	devices, err := listSnapshotted(ctx, tx, listDevicesSQL, (*ReadTx).scanDeviceSnapshot)
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	return devices, nil
}

func (tx *ReadTx) scanDeviceSnapshot(sc scanner) (domain.Device, Snapshot, error) {
	var (
		id, status string
		snap       Snapshot
		body       []byte
	)
	if err := sc.Scan(&id, &status, &snap.EntityVersion, &snap.AsOfRevision, &body); err != nil {
		return domain.Device{}, Snapshot{}, err
	}
	device, err := decode[domain.Device](body)
	if err != nil {
		return domain.Device{}, Snapshot{}, err
	}
	if device.ID != domain.DeviceID(id) || device.Status != domain.DeviceStatus(status) ||
		snap.EntityVersion < 1 || snap.AsOfRevision < 1 {
		return domain.Device{}, Snapshot{}, errRowInconsistent
	}
	return device, snap, nil
}
