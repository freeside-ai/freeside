package signet

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var ErrInvalidSyncSnapshot = errors.New("invalid sync snapshot")

var ErrRunObservationIntegrity = errors.New("run observation projection integrity failure")

var errNoProposalSnoozeRelease = errors.New("no proposal snooze release pending")

type ServerRevision struct {
	SyncEpoch           string                      `json:"sync_epoch"`
	Revision            int64                       `json:"revision"`
	UnattendedOperation UnattendedOperationSnapshot `json:"unattended_operation"`
	LineupRevision      *domain.Digest              `json:"lineup_revision"`
	Projects            []ConfiguredProject         `json:"projects"`
}

type AttentionItemSnapshot struct {
	AsOfRevision  int64                `json:"as_of_revision"`
	EntityVersion int64                `json:"entity_version"`
	Item          domain.AttentionItem `json:"item"`
}

type TaskProposalFactsSnapshot struct {
	AsOfRevision      int64                      `json:"as_of_revision"`
	EntityVersion     int64                      `json:"entity_version"`
	ItemVersion       int                        `json:"item_version"`
	ProposalDigest    domain.Digest              `json:"proposal_digest"`
	Supersedes        *TaskProposalRevisionFacts `json:"supersedes"`
	Intent            domain.TaskProposalIntent  `json:"intent"`
	ExpectedCostUnits int                        `json:"expected_cost_units"`
	Scope             domain.TaskProposalScope   `json:"scope"`
}

type TaskProposalRevisionFacts struct {
	ProposalDigest    domain.Digest             `json:"proposal_digest"`
	Intent            domain.TaskProposalIntent `json:"intent"`
	ExpectedCostUnits int                       `json:"expected_cost_units"`
	Scope             domain.TaskProposalScope  `json:"scope"`
}

type EffectProposalFactsSnapshot struct {
	AsOfRevision        int64                        `json:"as_of_revision"`
	EntityVersion       int64                        `json:"entity_version"`
	ItemVersion         int                          `json:"item_version"`
	ProposalDigest      domain.Digest                `json:"proposal_digest"`
	EffectKind          domain.EffectKind            `json:"effect_kind"`
	Supersedes          *EffectProposalRevisionFacts `json:"supersedes"`
	SourceIssueClosure  *SourceIssueClosureFacts     `json:"source_issue_closure"`
	FollowUpFiling      *FollowUpFilingFacts         `json:"follow_up_filing"`
	ImagePolicyAdoption *ImagePolicyAdoptionFacts    `json:"image_policy_adoption"`
	IssueComment        *IssueCommentFacts           `json:"issue_comment"`
}

type IssueCommentFacts struct {
	Repository  domain.FollowUpFilingRepository `json:"repository"`
	IssueNumber int                             `json:"issue_number"`
	Body        domain.ScreenedIssueText        `json:"body"`
	Source      domain.IssueCommentSource       `json:"source"`
}

type ImagePolicyAdoptionFacts struct {
	Repository          domain.FollowUpFilingRepository `json:"repository"`
	RefusalRecordID     domain.Digest                   `json:"refusal_record_id"`
	RecipeDigest        *domain.Digest                  `json:"recipe_digest"`
	RegistryAuthorities []string                        `json:"registry_authorities"`
	SwiftManifests      *SwiftManifestAdoptionFacts     `json:"swift_manifests"`
}

type SwiftManifestAdoptionFacts struct {
	PackageDir            string   `json:"package_dir"`
	ChangedManifests      []string `json:"changed_manifests"`
	PackageSwiftSHA256    string   `json:"package_swift_sha256"`
	PackageResolvedSHA256 string   `json:"package_resolved_sha256"`
}

type FollowUpFilingFacts struct {
	Repository domain.FollowUpFilingRepository `json:"repository"`
	Labels     []string                        `json:"labels"`
	Milestone  *string                         `json:"milestone"`
	Title      domain.ScreenedIssueText        `json:"title"`
	Body       domain.ScreenedIssueText        `json:"body"`
	Source     domain.FollowUpFilingSource     `json:"source"`
}

type SourceIssueClosureFacts struct {
	Target     domain.IssueSubjectRef   `json:"target"`
	Resolves   bool                     `json:"resolves"`
	Provenance domain.ClosureProvenance `json:"provenance"`
	Origin     domain.ClosureFlagOrigin `json:"origin"`
	Merge      ProspectiveMergeFacts    `json:"merge"`
}

type ProspectiveMergeFacts struct {
	PublicationIdentity domain.Digest `json:"publication_identity"`
	CandidateHeadSHA    string        `json:"candidate_head_sha"`
	BaseRef             string        `json:"base_ref"`
	BaseSHA             string        `json:"base_sha"`
}

type EffectProposalRevisionFacts struct {
	ProposalDigest     domain.Digest                       `json:"proposal_digest"`
	SourceIssueClosure *EffectProposalRevisionClosureFacts `json:"source_issue_closure"`
}

type EffectProposalRevisionClosureFacts struct {
	Resolves bool `json:"resolves"`
}

type AttentionDeliverySnapshot struct {
	AsOfRevision  int64                    `json:"as_of_revision"`
	EntityVersion int64                    `json:"entity_version"`
	Delivery      domain.AttentionDelivery `json:"delivery"`
}

type RunSnapshot struct {
	AsOfRevision  int64          `json:"as_of_revision"`
	EntityVersion int64          `json:"entity_version"`
	ContentDigest *domain.Digest `json:"content_digest,omitempty"`
	Run           Run            `json:"run"`
}

type Run struct {
	ID                domain.RunID             `json:"id"`
	TaskID            domain.TaskID            `json:"task_id"`
	ProjectID         domain.ProjectID         `json:"project_id"`
	DisplayNames      *domain.DisplayNames     `json:"display_names"`
	CreatedAt         *time.Time               `json:"created_at"`
	LastActivityAt    *time.Time               `json:"last_activity_at"`
	SpecDigest        domain.Digest            `json:"spec_digest"`
	PolicyDigest      domain.Digest            `json:"policy_digest"`
	CampaignID        *domain.CampaignID       `json:"campaign_id"`
	AttemptNumber     *int                     `json:"attempt_number"`
	AttemptReason     *string                  `json:"attempt_reason"`
	ParentRunID       *domain.RunID            `json:"parent_run_id"`
	RevisesRunID      *domain.RunID            `json:"revises_run_id"`
	Stages            []domain.Stage           `json:"stages"`
	LatestMilestone   *domain.RunMilestoneKind `json:"latest_milestone"`
	Outcome           domain.RunOutcome        `json:"outcome"`
	HoldReason        *domain.RunHoldReason    `json:"hold_reason"`
	HoldUsagePool     *domain.UsagePoolID      `json:"hold_usage_pool"`
	Lifecycle         domain.RunLifecycle      `json:"lifecycle"`
	SupersededBy      *domain.RunID            `json:"superseded_by"`
	Completion        *WorkUnitCompletionFacts `json:"completion"`
	BillableCostSoFar *domain.CostSoFar        `json:"billable_cost_so_far"`
}

type WorkUnitCompletionFacts struct {
	PRNumber       int                `json:"pr_number"`
	PRReference    domain.PRReference `json:"pr_reference"`
	MergeCommitSHA string             `json:"merge_commit_sha"`
	BoundIssue     *int               `json:"bound_issue"`
	RecordedAt     time.Time          `json:"recorded_at"`
}

type RunTimeline struct {
	AsOfRevision      int64                             `json:"as_of_revision"`
	AsOf              time.Time                         `json:"as_of"`
	RunID             domain.RunID                      `json:"run_id"`
	Milestones        []domain.RunMilestone             `json:"milestones"`
	Hold              *domain.RunHoldObservation        `json:"hold"`
	Invocations       []domain.InvocationObservation    `json:"invocations"`
	Completion        *WorkUnitCompletionFacts          `json:"completion"`
	Review            *RunReviewFacts                   `json:"review"`
	BillableCostSoFar *domain.CostSoFar                 `json:"billable_cost_so_far"`
	Admissions        []domain.InvocationAdmissionFacts `json:"admissions"`
	Verifications     []RunVerificationFacts            `json:"verifications"`
	Outcomes          RunOutcomes                       `json:"outcomes"`
	HoldHistory       []domain.RunHoldSpan              `json:"hold_history"`
	Clocks            *domain.RunClocks                 `json:"clocks"`

	CurrentVerificationStep *CurrentVerificationStep `json:"current_verification_step"`
}

type CurrentVerificationStep struct {
	Ordinal   int       `json:"ordinal"`
	StepCount int       `json:"step_count"`
	Argv      []string  `json:"argv"`
	StartedAt time.Time `json:"started_at"`
}

type ConversationSnapshot struct {
	AsOfRevision  int64               `json:"as_of_revision"`
	EntityVersion int64               `json:"entity_version"`
	Conversation  domain.Conversation `json:"conversation"`
}

type ScheduleSnapshot struct {
	AsOfRevision  int64           `json:"as_of_revision"`
	EntityVersion int64           `json:"entity_version"`
	Schedule      domain.Schedule `json:"schedule"`
}

type UnattendedOperationSnapshot struct {
	Admission domain.UnattendedAdmission `json:"admission"`
	Stops     []UnattendedStop           `json:"stops"`
}

type UnattendedStop struct {
	Kind      domain.UnattendedStopKind `json:"kind"`
	ItemID    *domain.ItemID            `json:"item_id"`
	CommandID *string                   `json:"command_id"`
	Since     *time.Time                `json:"since"`
}

type BootstrapSnapshot struct {
	SyncEpoch           string                      `json:"sync_epoch"`
	Revision            int64                       `json:"revision"`
	AttentionItems      []AttentionItemSnapshot     `json:"attention_items"`
	AttentionDeliveries []AttentionDeliverySnapshot `json:"attention_deliveries"`
	Runs                []RunSnapshot               `json:"runs"`
	Tasks               []TaskSnapshot              `json:"tasks"`
	Conversations       []ConversationSnapshot      `json:"conversations"`
	Schedules           []ScheduleSnapshot          `json:"schedules"`
	UnattendedOperation UnattendedOperationSnapshot `json:"unattended_operation"`
	UsagePools          []UsagePoolSnapshot         `json:"usage_pools"`
	RoutingPolicy       *RoutingPolicySnapshot      `json:"routing_policy"`
	WorkflowPolicy      WorkflowPolicySnapshot      `json:"workflow_policy"`
	AgentCatalog        AgentCatalog                `json:"agent_catalog"`
	Projects            []ConfiguredProject         `json:"projects"`
}

func (s *Service) Bootstrap(ctx context.Context) (BootstrapSnapshot, error) {
	now := s.now().UTC()
	if err := s.convergeProposalSnoozes(ctx, now); err != nil {
		return BootstrapSnapshot{}, fmt.Errorf("bootstrap proposal snoozes: %w", err)
	}
	var out BootstrapSnapshot
	var excluded []excludedRun
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		if err := validateServerState(state); err != nil {
			return err
		}
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		deliveries, err := tx.ListAttentionDeliveries(ctx)
		if err != nil {
			return err
		}
		runs, err := tx.ListRuns(ctx)
		if err != nil {
			return err
		}
		tasks, err := tx.ListTasks(ctx)
		if err != nil {
			return err
		}
		conversations, err := tx.ListConversations(ctx)
		if err != nil {
			return err
		}
		schedules, err := tx.ListSchedules(ctx)
		if err != nil {
			return err
		}
		gate, err := tx.UnattendedOperationGate(ctx)
		if err != nil {
			return fmt.Errorf("unattended operation gate: %w", err)
		}
		drain, err := tx.UpdateDrainInForce(ctx)
		if err != nil {
			return fmt.Errorf("update drain: %w", err)
		}
		usagePools, err := usagePoolSnapshots(ctx, tx, state, s.usageRefreshAge)
		if err != nil {
			return err
		}
		routingPolicy, err := currentRoutingPolicySnapshot(ctx, tx, state)
		if err != nil {
			return err
		}
		agentCatalog, err := agentCatalogSnapshot(ctx, tx, s.agentCatalog())
		if err != nil {
			return err
		}
		workflowPolicy, err := s.workflowPolicySnapshot(ctx, tx, state.Revision)
		if err != nil {
			return fmt.Errorf("workflow policy: %w", err)
		}
		projects, err := configuredProjects(ctx, tx, s.servedProjects)
		if err != nil {
			return fmt.Errorf("configured projects: %w", err)
		}
		deleted, err := loadDeletedTasks(ctx, tx)
		if err != nil {
			return err
		}
		runs = deleted.visibleRuns(runs)
		tasks = slices.DeleteFunc(tasks, func(task store.Snapshotted[domain.Task]) bool { return deleted[task.Value.ID] })
		items, hiddenItems, err := deleted.visibleItems(ctx, tx, items)
		if err != nil {
			return err
		}
		if schedules, err = deleted.visibleSchedules(ctx, tx, schedules); err != nil {
			return err
		}
		hidden := make(map[domain.ItemID]bool, len(hiddenItems))
		hiddenConversations := make(map[domain.ConversationID]bool)
		for _, item := range hiddenItems {
			hidden[item.ID] = true
			if item.ConversationID != nil {
				hiddenConversations[*item.ConversationID] = true
			}
		}
		deliveries = slices.DeleteFunc(deliveries, func(delivery store.Snapshotted[domain.AttentionDelivery]) bool {
			return hidden[delivery.Value.ItemID]
		})
		conversations = slices.DeleteFunc(conversations, func(conversation store.Snapshotted[domain.Conversation]) bool {
			return hiddenConversations[conversation.Value.ID]
		})

		out = BootstrapSnapshot{
			SyncEpoch: state.SyncEpoch, Revision: state.Revision,
			AttentionItems:      make([]AttentionItemSnapshot, 0, len(items)),
			AttentionDeliveries: make([]AttentionDeliverySnapshot, 0, len(deliveries)),
			Runs:                make([]RunSnapshot, 0, len(runs)),
			Tasks:               make([]TaskSnapshot, 0, len(tasks)),
			Conversations:       make([]ConversationSnapshot, 0, len(conversations)),
			Schedules:           make([]ScheduleSnapshot, 0, len(schedules)),
			UnattendedOperation: unattendedOperationSnapshot(gate, drain),
			UsagePools:          usagePools,
			RoutingPolicy:       routingPolicy,
			WorkflowPolicy:      workflowPolicy,
			AgentCatalog:        agentCatalog,
			Projects:            projects,
		}
		snoozedItems := make(map[domain.ItemID]bool)
		for _, item := range items {
			if err := validateSnapshot(state, item.Snapshot); err != nil {
				return fmt.Errorf("attention item %q: %w", item.Value.ID, err)
			}
			snoozed, err := proposalSnoozed(ctx, tx, item.Value, now)
			if err != nil {
				return fmt.Errorf("attention item %q snooze: %w", item.Value.ID, err)
			}
			if snoozed {
				snoozedItems[item.Value.ID] = true
				continue
			}
			out.AttentionItems = append(out.AttentionItems, s.viewedItemSnapshot(ctx, tx, item.Value, item.Snapshot))
		}
		for _, delivery := range deliveries {
			if snoozedItems[delivery.Value.ItemID] {
				continue
			}
			if err := validateSnapshot(state, delivery.Snapshot); err != nil {
				return fmt.Errorf("attention delivery %q/%q/%s/%d: %w",
					delivery.Value.ItemID, delivery.Value.DeviceID, delivery.Value.Channel, delivery.Value.Attempt, err)
			}
			out.AttentionDeliveries = append(out.AttentionDeliveries,
				deliverySnapshot(delivery.Value, delivery.Snapshot))
		}
		itemsByRun, err := bucketAttentionItemsByRun(state, items)
		if err != nil {
			return err
		}
		projectedRuns := make(map[domain.RunID]Run, len(runs))
		runsByTask := make(map[domain.TaskID]map[domain.RunID]store.Snapshotted[domain.Run])
		for _, run := range runs {
			if run.Value.TaskID == "" {
				continue
			}
			byID := runsByTask[run.Value.TaskID]
			if byID == nil {
				byID = make(map[domain.RunID]store.Snapshotted[domain.Run])
				runsByTask[run.Value.TaskID] = byID
			}
			byID[run.Value.ID] = run
		}
		batch := loadRunBatchFacts(ctx, tx, runs)
		loadedRuns := make(map[domain.RunID]loadedRun, len(runs))
		for _, run := range runs {
			if err := validateSnapshot(state, run.Snapshot); err != nil {
				return fmt.Errorf("run %q: %w", run.Value.ID, err)
			}
			loaded, err := loadRun(ctx, tx, state, run, itemsByRun[run.Value.ID], batch)
			if err != nil {
				if errors.Is(err, ErrRunObservationIntegrity) {
					excluded = append(excluded, excludedRun{
						id: run.Value.ID, projectID: run.Value.ProjectID, err: err,
					})
					continue
				}
				return err
			}
			snapshot, err := projectLoadedRunSnapshot(ctx, tx, state, loaded)
			if err != nil {
				if errors.Is(err, ErrRunObservationIntegrity) {
					excluded = append(excluded, excludedRun{
						id: run.Value.ID, projectID: run.Value.ProjectID, err: err,
					})
					continue
				}
				return err
			}
			loadedRuns[run.Value.ID] = loaded
			out.Runs = append(out.Runs, snapshot)
			projectedRuns[snapshot.Run.ID] = snapshot.Run
		}
		for _, task := range tasks {
			if err := validateSnapshot(state, task.Snapshot); err != nil {
				return err
			}
			snapshot, err := projectTaskSnapshot(ctx, tx, state, task.Value, projectedRuns, taskTimelineContext{
				runsByID:   runsByTask[task.Value.ID],
				loadedRuns: loadedRuns,
				itemsByRun: itemsByRun,
			})
			if errors.Is(err, ErrRunObservationIntegrity) {
				s.logger.Warn("task projection integrity failure; excluding task from bootstrap", "task_id", task.Value.ID, "error", err)
				continue
			}
			if err != nil {
				return err
			}
			out.Tasks = append(out.Tasks, snapshot)
		}
		for _, conversation := range conversations {
			if err := validateSnapshot(state, conversation.Snapshot); err != nil {
				return fmt.Errorf("conversation %q: %w", conversation.Value.ID, err)
			}
			out.Conversations = append(out.Conversations,
				conversationSnapshot(conversation.Value, conversation.Snapshot))
		}
		for _, schedule := range schedules {
			if err := validateSnapshot(state, schedule.Snapshot); err != nil {
				return fmt.Errorf("schedule %q: %w", schedule.Value.ID, err)
			}
			out.Schedules = append(out.Schedules,
				scheduleSnapshot(schedule.Value, schedule.Snapshot))
		}
		return nil
	})
	if err != nil {
		return BootstrapSnapshot{}, fmt.Errorf("bootstrap sync: %w", err)
	}
	s.logExcludedRuns(excluded)
	s.convergeRunProjectionHealth(ctx, excluded)
	return out, nil
}

func (s *Service) Revision(ctx context.Context) (ServerRevision, error) {
	if err := s.convergeProposalSnoozes(ctx, s.now().UTC()); err != nil {
		return ServerRevision{}, fmt.Errorf("sync revision proposal snoozes: %w", err)
	}
	var out ServerRevision
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		if err := validateServerState(state); err != nil {
			return err
		}
		gate, err := tx.UnattendedOperationGate(ctx)
		if err != nil {
			return fmt.Errorf("unattended operation gate: %w", err)
		}
		drain, err := tx.UpdateDrainInForce(ctx)
		if err != nil {
			return fmt.Errorf("update drain: %w", err)
		}
		projects, err := configuredProjects(ctx, tx, s.servedProjects)
		if err != nil {
			return fmt.Errorf("configured projects: %w", err)
		}
		out = ServerRevision{
			SyncEpoch: state.SyncEpoch, Revision: state.Revision,
			UnattendedOperation: unattendedOperationSnapshot(gate, drain),
			LineupRevision:      lineupRevision(s.agentCatalog()),
			Projects:            projects,
		}
		return nil
	})
	if err != nil {
		return ServerRevision{}, fmt.Errorf("sync revision: %w", err)
	}
	return out, nil
}

const RevisionWaitBound = 25 * time.Second

func (s *Service) RevisionAfter(ctx context.Context, after int64) (ServerRevision, error) {
	bound := time.NewTimer(RevisionWaitBound)
	defer bound.Stop()
	var epoch string
	for {
		changed := s.store.RevisionChanged()
		out, err := s.Revision(ctx)
		if err != nil {
			return ServerRevision{}, err
		}
		if epoch == "" {
			epoch = out.SyncEpoch
		}
		if out.Revision != after || out.SyncEpoch != epoch {
			return out, nil
		}
		select {
		case <-changed:
		case <-bound.C:
			return s.Revision(ctx)
		case <-s.closing:
			return out, nil
		case <-ctx.Done():
			return ServerRevision{}, ctx.Err()
		}
	}
}

func (s *Service) Shutdown() {
	s.closeOnce.Do(func() { close(s.closing) })
}

func (s *Service) ListAttentionItems(ctx context.Context) ([]AttentionItemSnapshot, error) {
	now := s.now().UTC()
	if err := s.convergeProposalSnoozes(ctx, now); err != nil {
		return nil, fmt.Errorf("list attention items proposal snoozes: %w", err)
	}
	var out []AttentionItemSnapshot
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		values, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		deleted, err := loadDeletedTasks(ctx, tx)
		if err != nil {
			return err
		}
		if values, _, err = deleted.visibleItems(ctx, tx, values); err != nil {
			return err
		}
		out = make([]AttentionItemSnapshot, 0, len(values))
		for _, value := range values {
			if err := validateSnapshot(state, value.Snapshot); err != nil {
				return fmt.Errorf("item %q: %w", value.Value.ID, err)
			}
			snoozed, err := proposalSnoozed(ctx, tx, value.Value, now)
			if err != nil {
				return fmt.Errorf("item %q snooze: %w", value.Value.ID, err)
			}
			if !snoozed {
				out = append(out, s.viewedItemSnapshot(ctx, tx, value.Value, value.Snapshot))
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list attention items: %w", err)
	}
	return out, nil
}

type AttentionItemLookup func(domain.ItemID) (AttentionItemSnapshot, error)

func (s *Service) ReadAttentionItems(ctx context.Context, visit func(AttentionItemLookup) error) error {
	now := s.now().UTC()
	if err := s.convergeProposalSnoozes(ctx, now); err != nil {
		return fmt.Errorf("proposal snoozes: %w", err)
	}
	return s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		return visit(func(id domain.ItemID) (AttentionItemSnapshot, error) {
			item, snapshot, err := visibleItem(ctx, tx, id)
			if err != nil {
				return AttentionItemSnapshot{}, err
			}
			if err := validateSnapshot(state, snapshot); err != nil {
				return AttentionItemSnapshot{}, err
			}
			snoozed, err := proposalSnoozed(ctx, tx, item, now)
			if err != nil {
				return AttentionItemSnapshot{}, err
			}
			if snoozed {
				return AttentionItemSnapshot{}, ErrProposalSnoozed
			}
			return s.viewedItemSnapshot(ctx, tx, item, snapshot), nil
		})
	})
}

func (s *Service) GetAttentionItem(ctx context.Context, id domain.ItemID) (AttentionItemSnapshot, error) {
	var out AttentionItemSnapshot
	err := s.ReadAttentionItems(ctx, func(get AttentionItemLookup) error {
		var err error
		out, err = get(id)
		return err
	})
	if err != nil {
		return AttentionItemSnapshot{}, fmt.Errorf("get attention item %q: %w", id, err)
	}
	return out, nil
}

func (s *Service) GetTaskProposalFacts(ctx context.Context, id domain.ItemID) (TaskProposalFactsSnapshot, error) {
	now := s.now().UTC()
	if err := s.convergeProposalSnoozes(ctx, now); err != nil {
		return TaskProposalFactsSnapshot{}, fmt.Errorf("get task proposal facts %q snoozes: %w", id, err)
	}
	var out TaskProposalFactsSnapshot
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		item, snapshot, err := visibleItem(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, snapshot); err != nil {
			return err
		}
		if item.Type != domain.AttentionTaskProposal {
			return store.ErrNotFound
		}
		snoozed, err := proposalSnoozed(ctx, tx, item, now)
		if err != nil {
			return err
		}
		if snoozed {
			return ErrProposalSnoozed
		}
		_, proposal, superseded, err := tx.ProposalForItemWithRevisionContext(ctx, id)
		if err != nil {
			return err
		}
		if proposal.TaskProposal == nil || len(item.ArtifactDigests) != 1 ||
			item.ArtifactDigests[0] != proposal.Digest {
			return ErrInvalidSyncSnapshot
		}
		var supersedes *TaskProposalRevisionFacts
		if superseded != nil {
			supersedes = &TaskProposalRevisionFacts{
				ProposalDigest: superseded.Digest, Intent: superseded.TaskProposal.Intent,
				ExpectedCostUnits: superseded.TaskProposal.ExpectedCostUnits,
				Scope:             superseded.TaskProposal.Scope,
			}
		}
		_, snapshot = s.withSurfaceView(ctx, tx, item, snapshot)
		out = TaskProposalFactsSnapshot{
			AsOfRevision: snapshot.AsOfRevision, EntityVersion: snapshot.EntityVersion,
			ItemVersion: item.ItemVersion, ProposalDigest: proposal.Digest,
			Supersedes: supersedes, Intent: proposal.TaskProposal.Intent,
			ExpectedCostUnits: proposal.TaskProposal.ExpectedCostUnits,
			Scope:             proposal.TaskProposal.Scope,
		}
		return nil
	})
	if err != nil {
		return TaskProposalFactsSnapshot{}, fmt.Errorf("get task proposal facts %q: %w", id, err)
	}
	return out, nil
}

func (s *Service) GetEffectProposalFacts(ctx context.Context, id domain.ItemID) (EffectProposalFactsSnapshot, error) {
	now := s.now().UTC()
	if err := s.convergeProposalSnoozes(ctx, now); err != nil {
		return EffectProposalFactsSnapshot{}, fmt.Errorf("get effect proposal facts %q snoozes: %w", id, err)
	}
	var out EffectProposalFactsSnapshot
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		item, snapshot, err := visibleItem(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, snapshot); err != nil {
			return err
		}
		if item.Type != domain.AttentionEffectProposal {
			return store.ErrNotFound
		}
		snoozed, err := proposalSnoozed(ctx, tx, item, now)
		if err != nil {
			return err
		}
		if snoozed {
			return ErrProposalSnoozed
		}
		_, proposal, superseded, err := tx.ProposalForItemWithRevisionContext(ctx, id)
		if err != nil {
			return err
		}
		if len(item.ArtifactDigests) != 1 || item.ArtifactDigests[0] != proposal.Digest {
			return ErrInvalidSyncSnapshot
		}
		merge, err := tx.ProspectiveMergeForItem(ctx, id)
		if err != nil {
			return err
		}
		_, snapshot = s.withSurfaceView(ctx, tx, item, snapshot)
		out = EffectProposalFactsSnapshot{
			AsOfRevision: snapshot.AsOfRevision, EntityVersion: snapshot.EntityVersion,
			ItemVersion: item.ItemVersion, ProposalDigest: proposal.Digest,
			EffectKind: proposal.Kind,
		}
		switch proposal.Kind {
		case domain.EffectSourceIssueClosure:
			out.Supersedes, out.SourceIssueClosure, err = sourceIssueClosureFacts(item, proposal, superseded, merge)
			return err
		case domain.EffectFollowUpFiling:
			project, err := tx.GetProject(ctx, item.ProjectID)
			if err != nil {
				return err
			}
			out.FollowUpFiling, err = followUpFilingFacts(project, proposal, superseded, merge)
			return err
		case domain.EffectImagePolicyAdoption:
			project, err := tx.GetProject(ctx, item.ProjectID)
			if err != nil {
				return err
			}
			out.ImagePolicyAdoption, err = imagePolicyAdoptionFacts(project, proposal, superseded, merge)
			if err != nil {
				return err
			}
			out.ImagePolicyAdoption.SwiftManifests, err = swiftManifestAdoptionFacts(ctx, tx, proposal.AdoptionProposal)
			return err
		case domain.EffectIssueComment:
			project, err := tx.GetProject(ctx, item.ProjectID)
			if err != nil {
				return err
			}
			out.IssueComment, err = issueCommentFacts(project, proposal, superseded, merge)
			return err
		case domain.EffectTaskProposal:
		}
		return ErrInvalidSyncSnapshot
	})
	if err != nil {
		return EffectProposalFactsSnapshot{}, fmt.Errorf("get effect proposal facts %q: %w", id, err)
	}
	return out, nil
}

func imagePolicyAdoptionFacts(
	project domain.Project, proposal domain.EffectProposal,
	superseded *domain.EffectProposal, merge *domain.ProspectiveMerge,
) (*ImagePolicyAdoptionFacts, error) {
	params := proposal.AdoptionProposal
	if params == nil || superseded != nil || merge != nil {
		return nil, ErrInvalidSyncSnapshot
	}
	facts := &ImagePolicyAdoptionFacts{
		Repository:          domain.FollowUpFilingRepository{Repo: project.Repo, RepositoryID: project.RepositoryID},
		RefusalRecordID:     params.RefusalRecordID,
		RegistryAuthorities: slices.Clone(params.RegistryAuthorities),
	}
	if params.RecipeDigest != nil {
		digest := *params.RecipeDigest
		facts.RecipeDigest = &digest
	}
	return facts, nil
}

func swiftManifestAdoptionFacts(
	ctx context.Context, tx *store.ReadTx, params *domain.ImagePolicyAdoptionParameters,
) (*SwiftManifestAdoptionFacts, error) {
	adopted := params.SwiftManifests
	if adopted == nil {
		return nil, nil
	}
	refusal, err := tx.GetImageUpkeepRefusal(ctx, params.RefusalRecordID)
	if err != nil {
		return nil, err
	}
	image, err := tx.GetProjectImage(ctx, refusal.MeasuredFromImageID)
	if err != nil {
		return nil, err
	}
	measured := image.Environment
	if measured == nil || measured.SwiftPackageDir != adopted.PackageDir {
		return nil, ErrInvalidSyncSnapshot
	}
	changed := []string{}
	for _, manifest := range []struct{ name, measured, adopted string }{
		{"Package.swift", measured.PackageSwiftSHA256, adopted.PackageSwiftSHA256},
		{"Package.resolved", measured.PackageResolvedSHA256, adopted.PackageResolvedSHA256},
	} {
		if manifest.measured != manifest.adopted {
			changed = append(changed, path.Join(adopted.PackageDir, manifest.name))
		}
	}
	return &SwiftManifestAdoptionFacts{
		PackageDir: adopted.PackageDir, ChangedManifests: changed,
		PackageSwiftSHA256: adopted.PackageSwiftSHA256, PackageResolvedSHA256: adopted.PackageResolvedSHA256,
	}, nil
}

func sourceIssueClosureFacts(
	item domain.AttentionItem, proposal domain.EffectProposal, superseded *domain.EffectProposal,
	merge *domain.ProspectiveMerge,
) (*EffectProposalRevisionFacts, *SourceIssueClosureFacts, error) {
	closure := proposal.ClosureProposal
	if closure == nil || merge == nil {
		return nil, nil, ErrInvalidSyncSnapshot
	}
	if merge.CandidateHeadSHA != item.PRHeadSHA {
		return nil, nil, ErrInvalidSyncSnapshot
	}
	var supersedes *EffectProposalRevisionFacts
	if superseded != nil {
		if superseded.ClosureProposal == nil {
			return nil, nil, ErrInvalidSyncSnapshot
		}
		supersedes = &EffectProposalRevisionFacts{
			ProposalDigest: superseded.Digest,
			SourceIssueClosure: &EffectProposalRevisionClosureFacts{
				Resolves: superseded.ClosureProposal.Resolves,
			},
		}
	}
	return supersedes, &SourceIssueClosureFacts{
		Target: closure.Target, Resolves: closure.Resolves,
		Provenance: closure.Provenance, Origin: closure.Origin,
		Merge: ProspectiveMergeFacts{
			PublicationIdentity: merge.PublicationIdentity,
			CandidateHeadSHA:    merge.CandidateHeadSHA,
			BaseRef:             merge.BaseRef, BaseSHA: merge.BaseSHA,
		},
	}, nil
}

func followUpFilingFacts(
	project domain.Project, proposal domain.EffectProposal,
	superseded *domain.EffectProposal, merge *domain.ProspectiveMerge,
) (*FollowUpFilingFacts, error) {
	filing := proposal.FilingProposal
	if filing == nil || merge != nil || superseded != nil ||
		filing.Repository.RepositoryID != project.RepositoryID {
		return nil, ErrInvalidSyncSnapshot
	}
	return &FollowUpFilingFacts{
		Repository: domain.FollowUpFilingRepository{Repo: project.Repo, RepositoryID: project.RepositoryID},
		Labels:     slices.Clone(filing.Labels),
		Milestone:  filing.Milestone, Title: filing.Title, Body: filing.Body,
		Source: filing.Source,
	}, nil
}

func issueCommentFacts(
	project domain.Project, proposal domain.EffectProposal,
	superseded *domain.EffectProposal, merge *domain.ProspectiveMerge,
) (*IssueCommentFacts, error) {
	comment := proposal.CommentProposal
	if comment == nil || merge != nil || superseded != nil ||
		comment.Repository.RepositoryID != project.RepositoryID {
		return nil, ErrInvalidSyncSnapshot
	}
	return &IssueCommentFacts{
		Repository:  domain.FollowUpFilingRepository{Repo: project.Repo, RepositoryID: project.RepositoryID},
		IssueNumber: comment.IssueNumber, Body: comment.Body, Source: comment.Source,
	}, nil
}

func (s *Service) convergeProposalSnoozes(ctx context.Context, now time.Time) error {
	var pending bool
	if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		pending, err = tx.ProposalSnoozeReleasePending(ctx, now)
		return err
	}); err != nil || !pending {
		return err
	}
	err := s.store.Write(ctx, func(tx *store.WriteTx) error {
		released, err := tx.ReleaseExpiredProposalSnoozes(ctx, now)
		if err != nil {
			return err
		}
		if !released {
			return errNoProposalSnoozeRelease
		}
		return nil
	})
	if errors.Is(err, errNoProposalSnoozeRelease) {
		return nil
	}
	return err
}

func (s *Service) ListAttentionItemDeliveries(ctx context.Context, id domain.ItemID) ([]AttentionDeliverySnapshot, error) {
	var out []AttentionDeliverySnapshot
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		_, itemState, err := visibleItem(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, itemState); err != nil {
			return err
		}
		values, err := tx.ListAttentionDeliveriesForItem(ctx, id)
		if err != nil {
			return err
		}
		out = make([]AttentionDeliverySnapshot, 0, len(values))
		for _, value := range values {
			if err := validateSnapshot(state, value.Snapshot); err != nil {
				return err
			}
			out = append(out, deliverySnapshot(value.Value, value.Snapshot))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list attention item %q deliveries: %w", id, err)
	}
	return out, nil
}

func (s *Service) ListSchedules(ctx context.Context) ([]ScheduleSnapshot, error) {
	state, values, err := readSnapshots(ctx, s.store, func(tx *store.ReadTx, ctx context.Context) ([]store.Snapshotted[domain.Schedule], error) {
		schedules, err := tx.ListSchedules(ctx)
		if err != nil {
			return nil, err
		}
		deleted, err := loadDeletedTasks(ctx, tx)
		if err != nil {
			return nil, err
		}
		return deleted.visibleSchedules(ctx, tx, schedules)
	})
	if err != nil {
		return nil, fmt.Errorf("list schedules: %w", err)
	}
	out := make([]ScheduleSnapshot, 0, len(values))
	for _, value := range values {
		if err := validateSnapshot(state, value.Snapshot); err != nil {
			return nil, fmt.Errorf("list schedules: schedule %q: %w", value.Value.ID, err)
		}
		out = append(out, scheduleSnapshot(value.Value, value.Snapshot))
	}
	return out, nil
}

func (s *Service) ListRuns(ctx context.Context) ([]RunSnapshot, error) {
	var out []RunSnapshot
	var excluded []excludedRun
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		if err := validateServerState(state); err != nil {
			return err
		}
		values, err := tx.ListRuns(ctx)
		if err != nil {
			return err
		}
		deleted, err := loadDeletedTasks(ctx, tx)
		if err != nil {
			return err
		}
		values = deleted.visibleRuns(values)
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		itemsByRun, err := bucketAttentionItemsByRun(state, items)
		if err != nil {
			return err
		}
		batch := loadRunBatchFacts(ctx, tx, values)
		out = make([]RunSnapshot, 0, len(values))
		for _, value := range values {
			if err := validateSnapshot(state, value.Snapshot); err != nil {
				return fmt.Errorf("run %q: %w", value.Value.ID, err)
			}
			loaded, err := loadRun(ctx, tx, state, value, itemsByRun[value.Value.ID], batch)
			if err != nil {
				if errors.Is(err, ErrRunObservationIntegrity) {
					excluded = append(excluded, excludedRun{
						id: value.Value.ID, projectID: value.Value.ProjectID, err: err,
					})
					continue
				}
				return err
			}
			snapshot, err := projectLoadedRunSnapshot(ctx, tx, state, loaded)
			if err != nil {
				if errors.Is(err, ErrRunObservationIntegrity) {
					excluded = append(excluded, excludedRun{
						id: value.Value.ID, projectID: value.Value.ProjectID, err: err,
					})
					continue
				}
				return err
			}
			out = append(out, snapshot)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	s.logExcludedRuns(excluded)
	s.convergeRunProjectionHealth(ctx, excluded)
	return out, nil
}

func (s *Service) GetRun(ctx context.Context, id domain.RunID) (RunSnapshot, error) {
	var out RunSnapshot
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		if err := validateServerState(state); err != nil {
			return err
		}
		value, err := visibleRunSnapshot(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, value.Snapshot); err != nil {
			return err
		}
		items, err := tx.ListAttentionItemsForRun(ctx, id)
		if err != nil {
			return err
		}
		out, err = projectRunSnapshot(ctx, tx, state, value.Value, value.Snapshot, items)
		return err
	})
	if err != nil {
		return RunSnapshot{}, fmt.Errorf("get run %q: %w", id, err)
	}
	return out, nil
}

func (s *Service) GetRunTimeline(ctx context.Context, id domain.RunID) (RunTimeline, error) {
	var out RunTimeline
	var faults []error
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		if err := validateServerState(state); err != nil {
			return err
		}
		run, err := visibleRunSnapshot(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, run.Snapshot); err != nil {
			return err
		}
		items, err := tx.ListAttentionItemsForRun(ctx, id)
		if err != nil {
			return err
		}
		loaded, err := loadRun(ctx, tx, state, run, items, nil)
		if err != nil {
			return err
		}
		if loaded.timelineErr != nil {
			return loaded.timelineErr
		}
		faults = loaded.outcomeFaults
		observation := loaded.observation
		observation.Hold = renderHold(observation.Hold)
		out = runTimeline(observation, state.Revision, time.Now().UTC(), loaded.facts, loaded.outcomes)
		return nil
	})
	if err != nil {
		return RunTimeline{}, fmt.Errorf("get run %q timeline: %w", id, err)
	}
	for _, fault := range faults {
		s.logger.Warn("run outcome list incomplete", "run_id", id, "error", fault)
	}
	if s.verificationProgress != nil {
		out.CurrentVerificationStep = s.verificationProgress(id)
	}
	return out, nil
}

func (s *Service) GetConversation(ctx context.Context, id domain.ConversationID) (ConversationSnapshot, error) {
	var out ConversationSnapshot
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		if err := validateServerState(state); err != nil {
			return err
		}
		if err := requireVisibleConversation(ctx, tx, id); err != nil {
			return err
		}
		value, err := tx.GetConversationSnapshot(ctx, id)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, value.Snapshot); err != nil {
			return err
		}
		out = conversationSnapshot(value.Value, value.Snapshot)
		return nil
	})
	if err != nil {
		return ConversationSnapshot{}, fmt.Errorf("get conversation %q: %w", id, err)
	}
	return out, nil
}

func readSnapshots[T any](ctx context.Context, st *store.Store, list func(*store.ReadTx, context.Context) ([]store.Snapshotted[T], error)) (store.ServerState, []store.Snapshotted[T], error) {
	var (
		state  store.ServerState
		values []store.Snapshotted[T]
	)
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		state, err = tx.ServerState(ctx)
		if err != nil {
			return err
		}
		if err := validateServerState(state); err != nil {
			return err
		}
		values, err = list(tx, ctx)
		return err
	})
	return state, values, err
}

func validateServerState(state store.ServerState) error {
	if state.SyncEpoch == "" || state.Revision < 0 {
		return fmt.Errorf("server state epoch %q revision %d: %w",
			state.SyncEpoch, state.Revision, ErrInvalidSyncSnapshot)
	}
	return nil
}

func validateSnapshot(state store.ServerState, snapshot store.Snapshot) error {
	if err := validateServerState(state); err != nil {
		return err
	}
	if snapshot.EntityVersion < 1 || snapshot.AsOfRevision < 1 || snapshot.AsOfRevision > state.Revision {
		return fmt.Errorf("entity_version %d as_of_revision %d exceeds server revision %d: %w",
			snapshot.EntityVersion, snapshot.AsOfRevision, state.Revision, ErrInvalidSyncSnapshot)
	}
	return nil
}

func (s *Service) viewedItemSnapshot(
	ctx context.Context, tx *store.ReadTx, item domain.AttentionItem, snapshot store.Snapshot,
) AttentionItemSnapshot {
	item, snapshot = s.withSurfaceView(ctx, tx, item, snapshot)
	return s.itemSnapshot(item, snapshot)
}

func (s *Service) withSurfaceView(
	ctx context.Context, tx *store.ReadTx, item domain.AttentionItem, snapshot store.Snapshot,
) (domain.AttentionItem, store.Snapshot) {
	item.SurfaceFirstOpenedAt = nil
	view, asOfRevision, err := tx.GetAttentionItemView(ctx, item.ID, item.DecisionSurface.Digest)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.logger.Warn("serve attention item without view state", "item_id", item.ID, "error", err)
		}
		return item, snapshot
	}
	opened := view.FirstOpenedAt
	item.SurfaceFirstOpenedAt = &opened
	snapshot.AsOfRevision = max(snapshot.AsOfRevision, asOfRevision)
	return item, snapshot
}

func (s *Service) itemSnapshot(item domain.AttentionItem, snapshot store.Snapshot) AttentionItemSnapshot {
	normalized := projectEvidenceAvailability(normalizeAttentionItem(renderItem(item)), s.blobs)
	return AttentionItemSnapshot{
		AsOfRevision: snapshot.AsOfRevision, EntityVersion: snapshot.EntityVersion, Item: normalized,
	}
}

func projectEvidenceAvailability(item domain.AttentionItem, blobs *BlobStore) domain.AttentionItem {
	if len(item.EvidenceSnapshot) > 0 {
		evidence := slices.Clone(item.EvidenceSnapshot)
		for i := range evidence {
			evidence[i].Metadata.Availability = blobAvailability(blobs, evidence[i].Digest)
		}
		item.EvidenceSnapshot = evidence
	}
	if len(item.AgentClaims) > 0 {
		claims := slices.Clone(item.AgentClaims)
		for i := range claims {
			if claims[i].Text != nil {
				claims[i].Metadata.Availability = domain.EvidenceAvailable
			} else {
				claims[i].Metadata.Availability = blobAvailability(blobs, claims[i].Digest)
			}
		}
		item.AgentClaims = claims
	}
	return item
}

func blobAvailability(blobs *BlobStore, digest domain.Digest) domain.EvidenceAvailability {
	if blobs == nil {
		return domain.EvidenceBytesAbsent
	}
	has, err := blobs.Has(digest)
	if err != nil || !has {
		return domain.EvidenceBytesAbsent
	}
	return domain.EvidenceAvailable
}

func deliverySnapshot(delivery domain.AttentionDelivery, snapshot store.Snapshot) AttentionDeliverySnapshot {
	return AttentionDeliverySnapshot{
		AsOfRevision: snapshot.AsOfRevision, EntityVersion: snapshot.EntityVersion, Delivery: delivery,
	}
}

func runSnapshot(
	run domain.Run,
	snapshot store.Snapshot,
	observation domain.RunObservation,
	conclusion domain.RunConclusion,
	asOfRevision int64,
	displayNames *domain.DisplayNames,
	facts runProjectionFacts,
) RunSnapshot {
	normalized := normalizeRun(run)
	projection := Run{
		ID: normalized.ID, TaskID: normalized.TaskID, ProjectID: normalized.ProjectID,
		DisplayNames: displayNames,
		SpecDigest:   normalized.SpecDigest, PolicyDigest: normalized.PolicyDigest,
		Stages:            normalized.Stages,
		Outcome:           conclusion.Outcome,
		Lifecycle:         domain.LifecycleOf(conclusion, facts.supersededBy != nil),
		SupersededBy:      facts.supersededBy,
		RevisesRunID:      facts.revisesRunID,
		Completion:        facts.completion,
		BillableCostSoFar: facts.cost,
	}
	if normalized.CampaignID != "" {
		campaignID := normalized.CampaignID
		attemptNumber := normalized.AttemptNumber
		projection.CampaignID = &campaignID
		projection.AttemptNumber = &attemptNumber
		if normalized.AttemptReason != "" {
			reason := normalized.AttemptReason
			projection.AttemptReason = &reason
		}
		if normalized.ParentRunID != "" {
			parentRunID := normalized.ParentRunID
			projection.ParentRunID = &parentRunID
		}
	}
	if createdAt, ok := observation.SubmittedAt(); ok {
		projection.CreatedAt = &createdAt
	}
	if lastActivityAt, ok := observation.LastObservedAt(); ok {
		projection.LastActivityAt = &lastActivityAt
	}
	if len(observation.Milestones) > 0 {
		latest := observation.Milestones[len(observation.Milestones)-1].Kind
		projection.LatestMilestone = &latest
	}
	if observation.Hold != nil {
		reason := observation.Hold.Reason
		projection.HoldReason = &reason
		projection.HoldUsagePool = observation.Hold.UsagePool
	}
	return RunSnapshot{
		AsOfRevision: asOfRevision, EntityVersion: snapshot.EntityVersion, Run: projection,
	}
}

func runTimeline(
	observation domain.RunObservation, asOfRevision int64, asOf time.Time, facts runProjectionFacts,
	outcomes RunOutcomes,
) RunTimeline {
	return RunTimeline{
		AsOfRevision:      asOfRevision,
		AsOf:              asOf,
		RunID:             observation.RunID,
		Milestones:        nonNilSlice(observation.Milestones),
		Hold:              observation.Hold,
		Invocations:       nonNilSlice(observation.Invocations),
		Completion:        facts.completion,
		Review:            facts.review,
		BillableCostSoFar: facts.cost,
		Admissions:        nonNilSlice(facts.admissions),
		Verifications:     nonNilSlice(facts.verifications),
		Outcomes:          outcomes,
		HoldHistory:       nonNilSlice(facts.holdHistory),
		Clocks:            domain.RunClocksOf(observation.Milestones, facts.finished, asOf),
	}
}

type runProjectionFacts struct {
	review        *RunReviewFacts
	completion    *WorkUnitCompletionFacts
	supersededBy  *domain.RunID
	revisesRunID  *domain.RunID
	cost          *domain.CostSoFar
	admissions    []domain.InvocationAdmissionFacts
	verifications []RunVerificationFacts
	holdHistory   []domain.RunHoldSpan
	finished      bool
}

func runProjectionFactsFor(
	ctx context.Context, tx *store.ReadTx, run domain.Run, observation domain.RunObservation,
) (runProjectionFacts, error) {
	var facts runProjectionFacts
	for _, milestone := range observation.Milestones {
		if milestone.Kind != domain.MilestoneWorkUnitCompleted {
			continue
		}
		completion, binding, err := authenticatedWorkUnitCompletion(ctx, tx, run.ID, milestone)
		if err != nil {
			return runProjectionFacts{}, err
		}
		facts.completion = &WorkUnitCompletionFacts{
			PRReference: domain.PRReference{Repo: binding.Repo, Number: completion.PRNumber},
			PRNumber:    completion.PRNumber, MergeCommitSHA: completion.MergeCommitSHA,
			BoundIssue: completion.BoundIssue, RecordedAt: completion.RecordedAt,
		}
		break
	}
	successor, ok, err := tx.RunSuccessor(ctx, run.ID)
	if err != nil {
		return runProjectionFacts{}, err
	}
	switch {
	case ok:
		facts.supersededBy = &successor
	case run.CampaignID != "":
		attempt, err := tx.GetProductionAttempt(ctx, run.CampaignID, run.AttemptNumber)
		if err != nil {
			return runProjectionFacts{}, err
		}
		if implementationRun, bound := boundImplementationRun(run, attempt); bound {
			facts.supersededBy = &implementationRun
		}
	}
	if run.CampaignID != "" {
		initial, err := tx.GetProductionAttempt(ctx, run.CampaignID, 1)
		if err != nil {
			return runProjectionFacts{}, err
		}
		facts.revisesRunID = initial.RevisesRunID
	}
	if facts.supersededBy == nil {
		revisionSpec, revised, err := tx.RevisionSpecificationRunFor(ctx, run.ID)
		if err != nil {
			return runProjectionFacts{}, err
		}
		if revised {
			facts.supersededBy = &revisionSpec
		}
	}
	facts.cost, err = tx.BillableCostSoFar(ctx, run.ID)
	if err != nil {
		return runProjectionFacts{}, err
	}
	return facts, nil
}

func boundImplementationRun(run domain.Run, attempt domain.ProductionAttempt) (domain.RunID, bool) {
	if attempt.ApprovedSpecDigest == "" {
		return "", false
	}
	if attempt.SpecificationRunID != run.ID || attempt.ImplementationRunID == run.ID {
		return "", false
	}
	return attempt.ImplementationRunID, true
}

func runAttemptBindings(run domain.Run) map[domain.InvocationID]runAttemptBinding {
	attempts := make(map[domain.InvocationID]runAttemptBinding)
	for _, stage := range run.Stages {
		for _, attempt := range stage.Attempts {
			attempts[attempt.InvocationID] = runAttemptBinding{
				stageID: stage.ID, attemptID: attempt.ID,
			}
		}
	}
	return attempts
}

func authenticatedCompletionMilestone(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	milestone domain.RunMilestone,
	attempts map[domain.InvocationID]runAttemptBinding,
) (domain.WorkUnitCompletion, error) {
	publication, err := tx.PublishedPublicationInvocationID(ctx, run.ID)
	if err != nil {
		return domain.WorkUnitCompletion{}, err
	}
	if err := authenticatePublicationInvocation(
		run.ID, *milestone.InvocationID, publication, attempts,
	); err != nil {
		return domain.WorkUnitCompletion{}, fmt.Errorf("milestone %s: %w", milestone.Kind, err)
	}
	completion, _, err := authenticatedWorkUnitCompletion(ctx, tx, run.ID, milestone)
	return completion, err
}

func authenticatedWorkUnitCompletion(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, milestone domain.RunMilestone,
) (domain.WorkUnitCompletion, domain.WorkUnitPRBinding, error) {
	declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, runID)
	if store.IsRowVerdict(err) {
		return domain.WorkUnitCompletion{}, domain.WorkUnitPRBinding{}, fmt.Errorf("milestone %s run %q has no supported work unit: %w (%w)",
			milestone.Kind, runID, domain.ErrParentKeyMismatch, err)
	}
	if err != nil {
		return domain.WorkUnitCompletion{}, domain.WorkUnitPRBinding{}, fmt.Errorf("milestone %s: %w", milestone.Kind, err)
	}
	completion, err := tx.GetWorkUnitCompletion(ctx, declaration.ID)
	if store.IsRowVerdict(err) {
		return domain.WorkUnitCompletion{}, domain.WorkUnitPRBinding{}, fmt.Errorf("milestone %s has no supported completion record: %w (%w)",
			milestone.Kind, domain.ErrParentKeyMismatch, err)
	}
	if err != nil {
		return domain.WorkUnitCompletion{}, domain.WorkUnitPRBinding{}, fmt.Errorf("milestone %s: %w", milestone.Kind, err)
	}
	if !completion.RecordedAt.Equal(milestone.RecordedAt) {
		return domain.WorkUnitCompletion{}, domain.WorkUnitPRBinding{}, fmt.Errorf("milestone %s instant disagrees with the completion record: %w",
			milestone.Kind, domain.ErrParentKeyMismatch)
	}
	binding, err := authenticatedCompletionPRBinding(ctx, tx, runID, declaration.ID)
	if err != nil {
		return domain.WorkUnitCompletion{}, domain.WorkUnitPRBinding{}, fmt.Errorf("milestone %s: %w", milestone.Kind, err)
	}
	return completion, binding, nil
}

func authenticatedCompletionPRBinding(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, unitID domain.WorkUnitID,
) (domain.WorkUnitPRBinding, error) {
	binding, err := tx.EffectiveWorkUnitPRBinding(ctx, unitID)
	if store.IsRowVerdict(err) {
		return domain.WorkUnitPRBinding{}, fmt.Errorf("work unit %s has no supported pr binding: %w (%w)",
			unitID, domain.ErrParentKeyMismatch, err)
	}
	if err != nil {
		return domain.WorkUnitPRBinding{}, err
	}
	itemID, err := tx.PublishedProductionReadyItemID(ctx, runID)
	if err != nil {
		return domain.WorkUnitPRBinding{}, err
	}
	ready, err := tx.GetReadyItemPRBinding(ctx, itemID)
	if store.IsRowVerdict(err) {
		return domain.WorkUnitPRBinding{}, fmt.Errorf("run %q has no supported ready resource binding: %w (%w)",
			runID, domain.ErrParentKeyMismatch, err)
	}
	if err != nil {
		return domain.WorkUnitPRBinding{}, err
	}
	covers, err := tx.WorkUnitBindingCovers(ctx, binding, ready.HeadSHA)
	if err != nil {
		return domain.WorkUnitPRBinding{}, err
	}
	if ready.RunID != runID || binding.Repo != ready.Repo || binding.RepositoryID != ready.RepositoryID ||
		binding.PRNumber != ready.PRNumber || binding.BaseRef != ready.BaseRef || !covers {
		return domain.WorkUnitPRBinding{}, fmt.Errorf("work-unit binding %s disagrees with ready resource %s: %w",
			binding.UnitID, ready.ItemID, domain.ErrParentKeyMismatch)
	}
	return binding, nil
}

func bucketAttentionItemsByRun(
	state store.ServerState,
	items []store.Snapshotted[domain.AttentionItem],
) (map[domain.RunID][]store.Snapshotted[domain.AttentionItem], error) {
	byRun := make(map[domain.RunID][]store.Snapshotted[domain.AttentionItem])
	for _, snapshot := range items {
		if err := validateSnapshot(state, snapshot.Snapshot); err != nil {
			return nil, fmt.Errorf("attention item %q authority: %w", snapshot.Value.ID, err)
		}
		if snapshot.Value.Subject.RunID == nil {
			continue
		}
		runID := *snapshot.Value.Subject.RunID
		byRun[runID] = append(byRun[runID], snapshot)
	}
	return byRun, nil
}

type loadedRun struct {
	run           domain.Run
	snapshot      store.Snapshot
	observation   domain.RunObservation
	conclusion    domain.RunConclusion
	facts         runProjectionFacts
	outcomes      RunOutcomes
	outcomeFaults []error
	reviewErr     error
	holdErr       error
	timelineErr   error
}

type runBatchFacts struct {
	reviewErr    error
	reviewByRun  map[domain.RunID]preloadedReviewInputs
	taskAdmErr   map[domain.TaskID]error
	execAdmByRun map[domain.RunID][]domain.ExecutionAdmission
}

func loadRunBatchFacts(
	ctx context.Context, tx *store.ReadTx, runs []store.Snapshotted[domain.Run],
) *runBatchFacts {
	batch := &runBatchFacts{
		reviewByRun:  make(map[domain.RunID]preloadedReviewInputs),
		taskAdmErr:   make(map[domain.TaskID]error),
		execAdmByRun: make(map[domain.RunID][]domain.ExecutionAdmission),
	}
	if len(runs) == 0 {
		return batch
	}
	if requests, err := tx.ListAllReviewRequests(ctx); err != nil {
		batch.reviewErr = err
	} else if records, err := tx.ListAllReviewRecords(ctx); err != nil {
		batch.reviewErr = err
	} else if failures, err := tx.ListAllReviewFailures(ctx); err != nil {
		batch.reviewErr = err
	} else if dispositions, err := tx.ListAllFindingDispositions(ctx); err != nil {
		batch.reviewErr = err
	} else {
		for _, r := range requests {
			entry := batch.reviewByRun[r.RunID]
			entry.requests = append(entry.requests, r)
			batch.reviewByRun[r.RunID] = entry
		}
		for _, r := range records {
			entry := batch.reviewByRun[r.RunID]
			entry.records = append(entry.records, r)
			batch.reviewByRun[r.RunID] = entry
		}
		for _, f := range failures {
			entry := batch.reviewByRun[f.RunID]
			entry.failures = append(entry.failures, f)
			batch.reviewByRun[f.RunID] = entry
		}
		for _, d := range dispositions {
			entry := batch.reviewByRun[d.RunID]
			entry.dispositions = append(entry.dispositions, d)
			batch.reviewByRun[d.RunID] = entry
		}
	}

	seenTasks := make(map[domain.TaskID]struct{})
	for _, stored := range runs {
		taskID := stored.Value.TaskID
		if taskID == "" {
			continue
		}
		if _, seen := seenTasks[taskID]; seen {
			continue
		}
		seenTasks[taskID] = struct{}{}
		admissions, err := tx.ListTaskExecutionAdmissionRecords(ctx, taskID)
		if err != nil {
			batch.taskAdmErr[taskID] = err
			continue
		}
		for _, admission := range admissions {
			batch.execAdmByRun[admission.RunID] = append(batch.execAdmByRun[admission.RunID], admission)
		}
	}
	return batch
}

func asTimelineIntegrityError(err error) error {
	if errors.Is(err, ErrRunObservationIntegrity) {
		return err
	}
	if store.IsRowVerdict(err) {
		return fmt.Errorf("%w: %w", ErrRunObservationIntegrity, err)
	}
	return err
}

func loadRun(
	ctx context.Context,
	tx *store.ReadTx,
	state store.ServerState,
	stored store.Snapshotted[domain.Run],
	items []store.Snapshotted[domain.AttentionItem],
	batch *runBatchFacts,
) (loadedRun, error) {
	run := stored.Value
	observation, err := observeAuthenticatedRun(ctx, tx, state, run, items)
	if err != nil {
		return loadedRun{}, fmt.Errorf("run %q timeline: %w", run.ID, err)
	}
	conclusion, err := settledRunConclusion(ctx, tx, run, observation)
	if err != nil {
		return loadedRun{}, err
	}
	facts, err := runProjectionFactsFor(ctx, tx, run, observation)
	if err != nil {
		return loadedRun{}, fmt.Errorf("run %q facts: %w", run.ID, asRunObservationIntegrityError(err))
	}
	facts.finished = domain.LifecycleOf(conclusion, facts.supersededBy != nil) == domain.RunLifecycleFinished
	loaded := loadedRun{
		run:         run,
		snapshot:    stored.Snapshot,
		observation: observation,
		conclusion:  conclusion,
		facts:       facts,
	}
	var review *RunReviewFacts
	if batch != nil {
		if batch.reviewErr != nil {
			err = batch.reviewErr
		} else {
			review, err = runReviewFactsFromInputs(ctx, tx, run.ID, observation.Invocations, batch.reviewByRun[run.ID])
		}
	} else {
		review, err = runReviewFacts(ctx, tx, run.ID, observation.Invocations)
	}
	if err != nil {
		wrapped := asTimelineIntegrityError(err)
		if !errors.Is(wrapped, ErrRunObservationIntegrity) {
			return loadedRun{}, err
		}
		loaded.reviewErr = wrapped
		loaded.timelineErr = wrapped
		return loaded, nil
	}
	loaded.facts.review = review

	var admissions []domain.InvocationAdmissionFacts
	if batch != nil && run.TaskID != "" {
		if admErr := batch.taskAdmErr[run.TaskID]; admErr != nil {
			err = admErr
		} else {
			admissions, err = runAdmissionFactsWithExecutions(ctx, tx, run.ID, batch.execAdmByRun[run.ID])
		}
	} else {
		admissions, err = runAdmissionFacts(ctx, tx, run.ID)
	}
	if err != nil {
		wrapped := asTimelineIntegrityError(err)
		if !errors.Is(wrapped, ErrRunObservationIntegrity) {
			return loadedRun{}, err
		}
		loaded.timelineErr = wrapped
	} else {
		loaded.facts.admissions = admissions
	}

	if loaded.timelineErr == nil {
		verifications, err := runVerificationFacts(ctx, tx, run.ID)
		if err != nil {
			wrapped := asTimelineIntegrityError(err)
			if !errors.Is(wrapped, ErrRunObservationIntegrity) {
				return loadedRun{}, err
			}
			loaded.timelineErr = wrapped
		} else {
			loaded.facts.verifications = verifications
		}
	}

	spans, err := tx.ListRunHoldSpans(ctx, run.ID)
	if err != nil {
		wrapped := asTimelineIntegrityError(err)
		if !errors.Is(wrapped, ErrRunObservationIntegrity) {
			return loadedRun{}, err
		}
		loaded.holdErr = wrapped
		if loaded.timelineErr == nil {
			loaded.timelineErr = wrapped
		}
	} else {
		loaded.facts.holdHistory = spans
	}

	if loaded.timelineErr == nil {
		outcomes, faults, err := ReadRunOutcomes(ctx, tx, run.ID)
		if err != nil {
			return loadedRun{}, err
		}
		loaded.outcomes = outcomes
		loaded.outcomeFaults = faults
	}
	return loaded, nil
}

func projectLoadedRunSnapshot(
	ctx context.Context,
	tx *store.ReadTx,
	state store.ServerState,
	loaded loadedRun,
) (RunSnapshot, error) {
	displayNames, err := tx.DisplayNamesFor(ctx, loaded.run.ProjectID, domain.Subject{
		Type: domain.SubjectRun, ID: domain.SubjectID(loaded.run.ID), RunID: &loaded.run.ID,
	})
	if err != nil {
		return RunSnapshot{}, fmt.Errorf("run %q display names: %w", loaded.run.ID, err)
	}
	snapshot := runSnapshot(loaded.run, loaded.snapshot, loaded.observation, loaded.conclusion, state.Revision, displayNames, loaded.facts)
	if loaded.timelineErr == nil {
		observation := loaded.observation
		observation.Hold = renderHold(observation.Hold)
		timeline := runTimeline(observation, 0, time.Time{}, loaded.facts, loaded.outcomes)
		digest, err := runContentDigest(snapshot.Run, timeline)
		if err != nil {
			return RunSnapshot{}, fmt.Errorf("run %q content digest: %w", loaded.run.ID, err)
		}
		snapshot.ContentDigest = &digest
	}
	return snapshot, nil
}

func projectRunSnapshot(
	ctx context.Context,
	tx *store.ReadTx,
	state store.ServerState,
	run domain.Run,
	snapshot store.Snapshot,
	items []store.Snapshotted[domain.AttentionItem],
) (RunSnapshot, error) {
	loaded, err := loadRun(ctx, tx, state, store.Snapshotted[domain.Run]{Value: run, Snapshot: snapshot}, items, nil)
	if err != nil {
		return RunSnapshot{}, err
	}
	return projectLoadedRunSnapshot(ctx, tx, state, loaded)
}

func settledRunConclusion(
	ctx context.Context, tx *store.ReadTx, run domain.Run, observation domain.RunObservation,
) (domain.RunConclusion, error) {
	conclusion, err := AuthenticatedRunConclusion(
		ctx, tx, run, observation, publicationReadyMilestone(observation),
	)
	if err != nil {
		return domain.RunConclusion{}, fmt.Errorf("run %q conclusion: %w", run.ID, asRunObservationIntegrityError(err))
	}
	conclusion, err = SettledRunConclusion(ctx, tx, run, observation, conclusion)
	if err != nil {
		return domain.RunConclusion{}, fmt.Errorf("run %q conclusion: %w", run.ID, asRunObservationIntegrityError(err))
	}
	return conclusion, nil
}

func readTimelineTimeFacts(
	ctx context.Context, tx *store.ReadTx, run domain.Run, observation domain.RunObservation,
	facts *runProjectionFacts,
) error {
	conclusion, err := settledRunConclusion(ctx, tx, run, observation)
	if err != nil {
		return err
	}
	spans, err := tx.ListRunHoldSpans(ctx, run.ID)
	if err != nil {
		return asRunObservationIntegrityError(err)
	}
	facts.holdHistory = spans
	facts.finished = domain.LifecycleOf(conclusion, facts.supersededBy != nil) == domain.RunLifecycleFinished
	return nil
}

func observeAuthenticatedRun(
	ctx context.Context,
	tx *store.ReadTx,
	state store.ServerState,
	run domain.Run,
	items []store.Snapshotted[domain.AttentionItem],
) (domain.RunObservation, error) {
	observation, err := tx.ObserveRun(ctx, run.ID) //nolint:forbidigo // the full authentication pass and the overlay follow
	if err != nil {
		return domain.RunObservation{}, err
	}
	if err := authenticateRunObservation(ctx, tx, state, run, observation, items); err != nil {
		return domain.RunObservation{}, asRunObservationIntegrityError(err)
	}
	return withAuthoritativeInvocationStatuses(observation), nil
}

func publicationReadyMilestone(observation domain.RunObservation) bool {
	for _, milestone := range observation.Milestones {
		if milestone.Kind == domain.MilestonePublicationReady {
			return true
		}
	}
	return false
}

func asRunObservationIntegrityError(err error) error {
	if errors.Is(err, domain.ErrParentKeyMismatch) {
		return fmt.Errorf("%w: %w", ErrRunObservationIntegrity, err)
	}
	return err
}

type excludedRun struct {
	id        domain.RunID
	projectID domain.ProjectID
	err       error
}

func (s *Service) logExcludedRuns(excluded []excludedRun) {
	for _, run := range excluded {
		s.logger.Warn("run observation projection integrity failure; excluding run from listing",
			"run", run.id, "error", run.err)
	}
}

type runAttemptBinding struct {
	stageID   domain.StageID
	attemptID domain.AttemptID
}

func authenticateRunObservation(
	ctx context.Context,
	tx *store.ReadTx,
	state store.ServerState,
	run domain.Run,
	observation domain.RunObservation,
	items []store.Snapshotted[domain.AttentionItem],
) error {
	attempts := runAttemptBindings(run)
	readyBindings := make(map[domain.InvocationID]domain.ReadyItemPRBinding)
	publications := map[domain.InvocationID]bool{domain.ProductionPublicationInvocationID(run.ID): true}
	readyIDs := map[domain.ItemID]bool{domain.ProductionReadyItemID(run.ID): true}
	blockedIDs := make(map[domain.ItemID]bool)
	currentPublication := domain.ProductionPublicationInvocationID(run.ID)
	chain, err := tx.PublicationSuccessorChain(ctx, run.ID)
	if err != nil {
		return err
	}
	for _, successor := range chain {
		currentPublication = successor.PublicationID()
		publications[successor.PublicationID()] = true
		readyIDs[successor.ReadyItemID()] = true
		blockedIDs[successor.BlockedItemID()] = true
	}
	blockedReasons := make(map[domain.RunHoldReason]bool)
	reevaluationCommands := make(map[string]bool)
	allDefinitiveBlocksRerun := true
	openDefinitiveBlocks := 0
	readyMilestone := false
	blockedMilestone := false
	lastReadyMilestone := -1
	lastBlockedMilestone := -1
	for _, snapshot := range items {
		if err := validateSnapshot(state, snapshot.Snapshot); err != nil {
			return fmt.Errorf("attention item %q authority: %w", snapshot.Value.ID, err)
		}
		item := snapshot.Value
		if item.Subject.RunID == nil || *item.Subject.RunID != run.ID {
			continue
		}
		if item.ProjectID != run.ProjectID || item.Subject.Type != domain.SubjectRun ||
			item.Subject.ID != domain.SubjectID(run.ID) {
			return fmt.Errorf("attention item %q does not bind to run %q: %w",
				item.ID, run.ID, domain.ErrParentKeyMismatch)
		}
		switch item.Type {
		case domain.AttentionReadyForFinalReview:
			if !readyIDs[item.ID] {
				continue
			}
			if binding, err := tx.GetReadyItemPRBinding(ctx, item.ID); err == nil {
				if !publications[binding.PublicationInvocationID] {
					return domain.ErrParentKeyMismatch
				}
				readyBindings[binding.PublicationInvocationID] = binding
			} else if !errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("ready item %q authority: %w", item.ID, err)
			}
		case domain.AttentionPublishBlocked:
			reason, definitive := domain.DefinitivePublicationBlockReason(item.Reason)
			if !definitive {
				continue
			}
			identityValid := item.ID == domain.ProductionBlockedItemID(run.ID) || blockedIDs[item.ID]
			if !identityValid {
				var err error
				identityValid, err = AuthenticateReevaluatedBlockedItemIdentity(
					ctx, tx, item.ID, run.ID, run.ProjectID,
				)
				if err != nil {
					return err
				}
			}
			legacyActions := []domain.Action{domain.ActionInspectTrustFailure, domain.ActionStop}
			rerunnableActions := []domain.Action{
				domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
			}
			if identityValid && (slices.Equal(item.RequestedDecision, legacyActions) ||
				slices.Equal(item.RequestedDecision, rerunnableActions)) {
				blockedReasons[reason] = true
				if _, commandID, ok := ReevaluatedBlockedItemCoordinates(item.ID); ok {
					reevaluationCommands[commandID] = true
				}
				if item.Status == domain.StatusOpen {
					openDefinitiveBlocks++
					allDefinitiveBlocksRerun = false
				} else {
					rerun, err := definitiveBlockResolvedByRerun(ctx, tx, item)
					if err != nil {
						return err
					}
					allDefinitiveBlocksRerun = allDefinitiveBlocksRerun && rerun
				}
			}
		case domain.AttentionSpecApproval, domain.AttentionExecutionFailure,
			domain.AttentionAgentQuestion, domain.AttentionReviewDiminishing,
			domain.AttentionReviewDispute, domain.AttentionReviewContradiction,
			domain.AttentionReviewConfiguration, domain.AttentionFindingAdjudication,
			domain.AttentionTaskProposal, domain.AttentionEffectProposal,
			domain.AttentionSystemHealth, domain.AttentionBlocked:
		}
	}
	for _, invocation := range observation.Invocations {
		if _, ok := attempts[invocation.InvocationID]; !ok {
			if err := authenticateReviewObservation(ctx, tx, run.ID, invocation.InvocationID); err != nil {
				return fmt.Errorf("invocation observation %q is not bound to run %q: %w: %w",
					invocation.InvocationID, run.ID, domain.ErrParentKeyMismatch, err)
			}
		}
	}
	if observation.Hold != nil {
		if observation.Hold.InvocationID == nil {
			return fmt.Errorf("hold invocation is not bound to run %q: %w",
				run.ID, domain.ErrParentKeyMismatch)
		}
		holdInvocation := *observation.Hold.InvocationID
		if !publications[holdInvocation] && !runObservationInvocation(run.ID, holdInvocation, attempts) {
			if _, err := authenticateReservedRunInvocation(ctx, tx, run, holdInvocation); err != nil {
				return fmt.Errorf("hold invocation is not bound to run %q: %w",
					run.ID, domain.ErrParentKeyMismatch)
			}
		}
	}
	for index, milestone := range observation.Milestones {
		invocation := *milestone.InvocationID
		publicationInvocation := domain.ProductionPublicationInvocationID(run.ID)
		if publications[invocation] {
			publicationInvocation = invocation
		}
		switch milestone.Kind {
		case domain.MilestoneRunSubmitted:
			kind, err := authenticateReservedRunInvocation(ctx, tx, run, invocation)
			if err != nil {
				return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
			}
			if kind == domain.OperatorFeedbackInvocationRequestedKind {
				return fmt.Errorf("feedback continuation cannot submit run %q: %w", run.ID, domain.ErrParentKeyMismatch)
			}
		case domain.MilestoneInvocationAdmitted:
			if err := authenticateAdmissionRun(ctx, tx, invocation, run.ID, attempts[invocation]); err != nil {
				return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
			}
		case domain.MilestoneInvocationStarted:
			if _, ok := attempts[invocation]; !ok {
				return fmt.Errorf("milestone %s invocation %q is not an attempt of run %q: %w",
					milestone.Kind, invocation, run.ID, domain.ErrParentKeyMismatch)
			}
			entry, err := tx.GetOutbox(ctx, string(invocation))
			if err != nil {
				return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
			}
			if !entry.Dispatched() {
				return fmt.Errorf("milestone %s invocation %q was not dispatched: %w",
					milestone.Kind, invocation, domain.ErrParentKeyMismatch)
			}
			if err := domain.AuthenticateInvocationDispatchIntent(domain.InvocationDispatchIntent{
				Kind: entry.Kind, IdempotencyKey: entry.IdempotencyKey, Payload: entry.Payload,
			}, invocation, run.ID, attempts[invocation].stageID); err != nil {
				return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
			}
			if err := authenticateConversationInvocationIntent(ctx, tx, entry, invocation, run.ID); err != nil {
				return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
			}
			if entry.Kind == string(domain.AgentInvocationRequestedKind) &&
				attempts[invocation].attemptID != attemptIDForInvocation(invocation) {
				return fmt.Errorf("milestone %s conversation invocation %q is not its own attempt: %w",
					milestone.Kind, invocation, domain.ErrParentKeyMismatch)
			}
		case domain.MilestoneExecutionExportRecorded, domain.MilestoneExecutionOutcomeRecorded,
			domain.MilestoneTerminalRecorded:
			if err := authenticateStatusMilestone(ctx, tx, run.ID, attempts, milestone); err != nil {
				return err
			}
		case domain.MilestoneVerificationStarted, domain.MilestoneVerificationPassed,
			domain.MilestoneVerificationFailed:
		case domain.MilestonePublicationReady:
			if invocation == currentPublication {
				readyMilestone = true
				lastReadyMilestone = index
			}
			if err := authenticatePublicationInvocation(
				run.ID, invocation, publicationInvocation, attempts,
			); err != nil {
				return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
			}
			if _, found := readyBindings[invocation]; !found {
				return fmt.Errorf("milestone %s has no durable ready item: %w",
					milestone.Kind, domain.ErrParentKeyMismatch)
			}
		case domain.MilestonePublicationBlocked:
			currentBlock := invocation == currentPublication || len(chain) == 0
			if !currentBlock {
				if milestoneRun, commandID, ok := publicationReevaluationBlockedMilestoneCoordinates(invocation); ok && milestoneRun == run.ID {
					root, err := publicationReevaluationRoot(ctx, tx, run.ID, commandID)
					if err != nil {
						return err
					}
					currentBlock = root == chain[len(chain)-1].BlockedItemID()
				}
			}
			if currentBlock {
				blockedMilestone = true
				lastBlockedMilestone = index
			}
			if err := authenticateBlockedMilestoneInvocation(
				run.ID, invocation, publicationInvocation, attempts, reevaluationCommands,
			); err != nil {
				return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
			}
			if !blockedReasons[*milestone.Reason] {
				return fmt.Errorf("milestone %s reason has no matching definitive blocked item: %w",
					milestone.Kind, domain.ErrParentKeyMismatch)
			}
		case domain.MilestoneWorkUnitCompleted:
			publication, err := tx.PublishedPublicationInvocationID(ctx, run.ID)
			if err != nil {
				return err
			}
			prior := observation
			prior.Milestones = observation.Milestones[:index]
			published, err := PublicationCycleObservation(ctx, tx, prior, publication)
			if err != nil {
				return err
			}
			if !domain.PublicationReadyStands(published) {
				return fmt.Errorf("milestone %s has no authenticated publication_ready after the last block: %w",
					milestone.Kind, domain.ErrParentKeyMismatch)
			}
			if _, err := authenticatedCompletionMilestone(ctx, tx, run, milestone, attempts); err != nil {
				return err
			}
		}
	}
	if openDefinitiveBlocks > 1 {
		return fmt.Errorf("run %q has %d open definitive publication blocks: %w",
			run.ID, openDefinitiveBlocks, domain.ErrParentKeyMismatch)
	}
	if err := validatePublicationAuthorityExclusivity(
		run.ID, readyMilestone, blockedMilestone, allDefinitiveBlocksRerun,
		lastReadyMilestone > lastBlockedMilestone,
	); err != nil {
		return err
	}
	return nil
}

func authenticateStatusMilestone(
	ctx context.Context,
	tx *store.ReadTx,
	runID domain.RunID,
	attempts map[domain.InvocationID]runAttemptBinding,
	milestone domain.RunMilestone,
) error {
	invocation := *milestone.InvocationID
	switch milestone.Kind {
	case domain.MilestoneExecutionExportRecorded:
		if _, err := tx.GetExecutionExportRecord(ctx, invocation); err != nil {
			return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
		}
		if err := authenticateAdmissionRun(ctx, tx, invocation, runID, attempts[invocation]); err != nil {
			return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
		}
	case domain.MilestoneExecutionOutcomeRecorded:
		outcome, err := tx.GetExecutionOutcomeRecord(ctx, invocation)
		if err != nil {
			return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
		}
		if outcome.Status != *milestone.Outcome {
			return fmt.Errorf("milestone %s outcome disagrees with authority: %w",
				milestone.Kind, domain.ErrParentKeyMismatch)
		}
		if err := authenticateAdmissionRun(ctx, tx, invocation, runID, attempts[invocation]); err != nil {
			return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
		}
	case domain.MilestoneTerminalRecorded:
		if err := authenticateTerminal(ctx, tx, invocation, runID, attempts[invocation], *milestone.Terminal); err != nil {
			return fmt.Errorf("milestone %s: %w", milestone.Kind, err)
		}
	case domain.MilestoneRunSubmitted, domain.MilestoneInvocationAdmitted,
		domain.MilestoneInvocationStarted, domain.MilestonePublicationReady,
		domain.MilestonePublicationBlocked, domain.MilestoneWorkUnitCompleted,
		domain.MilestoneVerificationStarted, domain.MilestoneVerificationPassed,
		domain.MilestoneVerificationFailed:
	}
	return nil
}

func ReadRunObservation(
	ctx context.Context, tx *store.ReadTx, run domain.Run,
) (domain.RunObservation, error) {
	observation, err := tx.ObserveRun(ctx, run.ID) //nolint:forbidigo // this is the authenticated read the rule points to
	if err != nil {
		return domain.RunObservation{}, err
	}
	attempts := runAttemptBindings(run)
	for _, milestone := range observation.Milestones {
		if err := authenticateStatusMilestone(ctx, tx, run.ID, attempts, milestone); err != nil {
			if store.IsRowVerdict(err) {
				err = fmt.Errorf("%w: %w", ErrRunObservationIntegrity, err)
			}
			return domain.RunObservation{}, fmt.Errorf("run %q invocation status: %w", run.ID, err)
		}
	}
	return withAuthoritativeInvocationStatuses(observation), nil
}

func withAuthoritativeInvocationStatuses(observation domain.RunObservation) domain.RunObservation {
	terminalByInvocation := make(map[domain.InvocationID]domain.ObservedInvocationStatus)
	for _, milestone := range observation.Milestones {
		invocation := *milestone.InvocationID
		switch milestone.Kind {
		case domain.MilestoneExecutionExportRecorded:
			terminalByInvocation[invocation] = domain.ObservedStatusCompleted
		case domain.MilestoneExecutionOutcomeRecorded:
			terminalByInvocation[invocation] = observedStatusForExecutionOutcome(*milestone.Outcome)
		case domain.MilestoneTerminalRecorded:
			terminalByInvocation[invocation] = *milestone.Terminal
		case domain.MilestoneRunSubmitted, domain.MilestoneInvocationAdmitted,
			domain.MilestoneInvocationStarted, domain.MilestonePublicationReady,
			domain.MilestonePublicationBlocked, domain.MilestoneWorkUnitCompleted,
			domain.MilestoneVerificationStarted, domain.MilestoneVerificationPassed,
			domain.MilestoneVerificationFailed:
		}
	}
	if len(terminalByInvocation) == 0 || len(observation.Invocations) == 0 {
		return observation
	}
	observation.Invocations = slices.Clone(observation.Invocations)
	for index := range observation.Invocations {
		status, ok := terminalByInvocation[observation.Invocations[index].InvocationID]
		if !ok {
			continue
		}
		observation.Invocations[index].Status = status
		observation.Invocations[index].Live = false
	}
	return observation
}

func observedStatusForExecutionOutcome(status domain.ExecutionOutcomeStatus) domain.ObservedInvocationStatus {
	switch status {
	case domain.ExecutionOutcomeFailed:
		return domain.ObservedStatusFailed
	case domain.ExecutionOutcomeCanceled:
		return domain.ObservedStatusCanceled
	case domain.ExecutionOutcomeLost:
		return domain.ObservedStatusGone
	case domain.ExecutionOutcomeBlocked:
		return domain.ObservedStatusBlocked
	}
	return ""
}

func authenticateReservedRunInvocation(
	ctx context.Context, tx *store.ReadTx, run domain.Run, invocation domain.InvocationID,
) (domain.InvocationIntentKind, error) {
	entry, err := tx.GetOutbox(ctx, string(invocation))
	if err != nil {
		return "", err
	}
	for _, stage := range run.Stages {
		if err := domain.AuthenticateInvocationDispatchIntent(domain.InvocationDispatchIntent{
			Kind: entry.Kind, IdempotencyKey: entry.IdempotencyKey, Payload: entry.Payload,
		}, invocation, run.ID, stage.ID); err == nil {
			return domain.InvocationIntentKind(entry.Kind), authenticateConversationInvocationIntent(ctx, tx, entry, invocation, run.ID)
		}
	}
	return "", fmt.Errorf("reserved invocation %q does not bind to a stage of run %q: %w",
		invocation, run.ID, domain.ErrParentKeyMismatch)
}

func validatePublicationAuthorityExclusivity(
	runID domain.RunID, ready, blocked, everyBlockResolvedByRerun, readyAfterLastBlock bool,
) error {
	if ready && blocked && (!everyBlockResolvedByRerun || !readyAfterLastBlock) {
		return fmt.Errorf("run %q has both ready and blocked publication authority: %w",
			runID, domain.ErrParentKeyMismatch)
	}
	return nil
}

func AuthenticateReevaluatedBlockedItemIdentity(
	ctx context.Context, tx *store.ReadTx, itemID domain.ItemID,
	runID domain.RunID, projectID domain.ProjectID,
) (bool, error) {
	return authenticateReevaluatedBlockedItemIdentity(
		ctx, tx, itemID, runID, projectID, make(map[string]bool),
	)
}

func authenticateReevaluatedBlockedItemIdentity(
	ctx context.Context, tx *store.ReadTx, itemID domain.ItemID,
	runID domain.RunID, projectID domain.ProjectID, visited map[string]bool,
) (bool, error) {
	if successor, err := tx.PublicationSuccessorForBlockedItem(ctx, runID, itemID); err != nil || successor != nil {
		return successor != nil, err
	}
	itemRunID, commandID, ok := ReevaluatedBlockedItemCoordinates(itemID)
	if !ok || itemRunID != runID {
		return false, nil
	}
	if visited[commandID] {
		return false, domain.ErrParentKeyMismatch
	}
	visited[commandID] = true
	command, err := tx.GetCommand(ctx, commandID)
	if err != nil {
		return false, err
	}
	carrier, err := tx.GetAttentionItem(ctx, command.ItemID)
	if err != nil {
		return false, err
	}
	if command.Action != domain.ActionRerunTrustEvaluation || carrier.Subject.RunID == nil ||
		*carrier.Subject.RunID != runID || carrier.Subject.Type != domain.SubjectRun ||
		carrier.Subject.ID != domain.SubjectID(runID) || carrier.ProjectID != projectID ||
		carrier.Type != domain.AttentionPublishBlocked ||
		carrier.Status != domain.StatusResolved || carrier.DecidedAt == nil ||
		command.ItemVersion+1 != carrier.ItemVersion || command.PRHeadSHA != carrier.PRHeadSHA ||
		!slices.Equal(command.ArtifactDigests, carrier.ArtifactDigests) ||
		!slices.Equal(carrier.RequestedDecision, []domain.Action{
			domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
		}) {
		return false, domain.ErrParentKeyMismatch
	}
	if _, definitive := domain.DefinitivePublicationBlockReason(carrier.Reason); !definitive {
		return false, domain.ErrParentKeyMismatch
	}
	if carrier.ID == domain.ProductionBlockedItemID(runID) {
		return true, nil
	}
	return authenticateReevaluatedBlockedItemIdentity(
		ctx, tx, carrier.ID, runID, projectID, visited,
	)
}

func definitiveBlockResolvedByRerun(
	ctx context.Context, tx *store.ReadTx, item domain.AttentionItem,
) (bool, error) {
	_, found, err := definitiveBlockRerunCommand(ctx, tx, item)
	return found, err
}

func definitiveBlockRerunCommand(
	ctx context.Context, tx *store.ReadTx, item domain.AttentionItem,
) (domain.Command, bool, error) {
	if item.Status != domain.StatusResolved || item.DecidedAt == nil || item.ItemVersion < 2 {
		return domain.Command{}, false, nil
	}
	commands, err := tx.ListCommandsForItem(ctx, item.ID)
	if err != nil {
		return domain.Command{}, false, err
	}
	var found *domain.Command
	for _, command := range commands {
		if command.Action != domain.ActionRerunTrustEvaluation ||
			command.ItemVersion+1 != item.ItemVersion || command.PRHeadSHA != item.PRHeadSHA ||
			!slices.Equal(command.ArtifactDigests, item.ArtifactDigests) {
			continue
		}
		if found != nil {
			return domain.Command{}, false, domain.ErrParentKeyMismatch
		}
		command := command
		found = &command
	}
	if found == nil {
		return domain.Command{}, false, nil
	}
	return *found, true, nil
}

func authenticateConversationInvocationIntent(
	ctx context.Context, tx *store.ReadTx, entry store.QueueEntry,
	invocation domain.InvocationID, runID domain.RunID,
) error {
	if entry.Kind == string(domain.SpecificationDiscussionRequestedKind) {
		return authenticateSpecificationDiscussionInvocationIntent(ctx, tx, entry, invocation, runID)
	}
	if entry.Kind != string(domain.AgentInvocationRequestedKind) {
		return nil
	}
	request, err := domain.DecodeConversationInvocationIntent(entry.Payload)
	if err != nil {
		return err
	}
	durable, err := tx.GetAgentInvocation(ctx, invocation)
	if err != nil {
		return err
	}
	item, err := tx.GetAttentionItem(ctx, request.ItemID)
	if err != nil {
		return err
	}
	if durable.ConversationID == nil || *durable.ConversationID != request.ConversationID {
		return fmt.Errorf("conversation invocation %q does not bind conversation %q: %w",
			invocation, request.ConversationID, domain.ErrParentKeyMismatch)
	}
	if item.ConversationID == nil || *item.ConversationID != request.ConversationID ||
		item.ItemVersion < request.ItemVersion || item.Subject.RunID == nil || *item.Subject.RunID != runID {
		return fmt.Errorf("conversation invocation intent does not bind run %q: %w", runID, domain.ErrParentKeyMismatch)
	}
	return nil
}

func authenticateSpecificationDiscussionInvocationIntent(
	ctx context.Context, tx *store.ReadTx, entry store.QueueEntry,
	invocation domain.InvocationID, runID domain.RunID,
) error {
	request, err := domain.DecodeSpecificationDiscussionInvocationIntent(entry.Payload)
	if err != nil {
		return err
	}
	baseInvocationID := domain.SpecificationInvocationID(request.SpecificationRunID, request.Iteration)
	baseEntry, err := tx.GetOutbox(ctx, string(baseInvocationID))
	if err != nil {
		return err
	}
	var base struct {
		SpecificationRunID  domain.RunID        `json:"specification_run_id"`
		ImplementationRunID domain.RunID        `json:"implementation_run_id"`
		ProjectID           domain.ProjectID    `json:"project_id"`
		InvocationID        domain.InvocationID `json:"invocation_id"`
		Iteration           int                 `json:"iteration"`
		InputArtifactIDs    []domain.ArtifactID `json:"input_artifact_ids"`
		PriorSpecArtifactID *domain.ArtifactID  `json:"prior_spec_artifact_id"`
		FeedbackArtifactIDs []domain.ArtifactID `json:"feedback_artifact_ids"`
		PolicyArtifactID    domain.ArtifactID   `json:"policy_artifact_id"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		baseEntry.Payload, &base, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return err
	}
	terminalEntry, err := tx.GetInbox(ctx, string(baseInvocationID))
	if err != nil {
		return err
	}
	var terminal struct {
		InvocationID   domain.InvocationID `json:"invocation_id"`
		Iteration      int                 `json:"iteration"`
		Status         string              `json:"status"`
		SpecArtifactID *domain.ArtifactID  `json:"spec_artifact_id"`
		ApprovalItemID *domain.ItemID      `json:"approval_item_id"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		terminalEntry.Payload, &terminal, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return err
	}
	providerInvocation, err := tx.GetAgentInvocation(ctx, invocation)
	if err != nil {
		return err
	}
	discussEntry, err := tx.GetOutbox(ctx, string(request.DiscussInvocationID))
	if err != nil {
		return err
	}
	discussRequest, err := domain.DecodeConversationInvocationIntent(discussEntry.Payload)
	if err != nil {
		return err
	}
	discussInvocation, err := tx.GetAgentInvocation(ctx, request.DiscussInvocationID)
	if err != nil {
		return err
	}
	conversation, err := tx.GetConversation(ctx, request.ConversationID)
	if err != nil {
		return err
	}
	prefixDigest, _, err := conversation.PrefixContent(request.ThroughSequence)
	if err != nil {
		return err
	}
	item, err := tx.GetAttentionItem(ctx, request.ItemID)
	if err != nil {
		return err
	}
	expectedInputs := slices.DeleteFunc(slices.Clone(base.InputArtifactIDs), func(id domain.ArtifactID) bool {
		return base.PriorSpecArtifactID != nil && id == *base.PriorSpecArtifactID ||
			slices.Contains(base.FeedbackArtifactIDs, id)
	})
	if !slices.Contains(expectedInputs, request.SpecArtifactID) {
		expectedInputs = append(expectedInputs, request.SpecArtifactID)
	}
	expectedInputs = append(expectedInputs, base.FeedbackArtifactIDs...)
	discussionArtifactID := domain.SpecificationDiscussionArtifactID(
		strings.TrimPrefix(string(request.DiscussInvocationID), "inv-"),
	)
	discussionArtifact, err := tx.GetArtifact(ctx, discussionArtifactID)
	if err != nil {
		return err
	}
	expectedInputs = append(expectedInputs, discussionArtifactID)
	if request.InvocationID != invocation || request.SpecificationRunID != runID ||
		baseEntry.Kind != string(domain.SpecificationInvocationRequestedKind) ||
		baseEntry.IdempotencyKey != string(baseInvocationID) || !baseEntry.Dispatched() ||
		base.SpecificationRunID != request.SpecificationRunID ||
		base.ImplementationRunID != request.ImplementationRunID || base.ProjectID != request.ProjectID ||
		base.InvocationID != baseInvocationID || base.Iteration != request.Iteration ||
		base.PolicyArtifactID != request.PolicyArtifactID ||
		terminalEntry.Kind != "specification_stage_terminal" ||
		terminalEntry.IdempotencyKey != string(baseInvocationID) ||
		terminal.InvocationID != baseInvocationID || terminal.Iteration != request.Iteration ||
		terminal.Status != "completed" || terminal.SpecArtifactID == nil ||
		*terminal.SpecArtifactID != request.SpecArtifactID || terminal.ApprovalItemID == nil ||
		*terminal.ApprovalItemID != request.ItemID ||
		!slices.Equal(request.InputArtifactIDs, expectedInputs) ||
		providerInvocation.ConversationID == nil || *providerInvocation.ConversationID != request.ConversationID ||
		providerInvocation.ThroughSequence != request.ThroughSequence ||
		!slices.Equal(providerInvocation.InputIDs, expectedInputs) ||
		discussEntry.Kind != string(domain.AgentInvocationRequestedKind) || discussEntry.Quarantined() ||
		discussRequest.InvocationID != request.DiscussInvocationID ||
		discussRequest.ConversationID != request.ConversationID || discussRequest.ItemID != request.ItemID ||
		discussRequest.ItemVersion != request.ItemVersion || discussInvocation.ConversationID == nil ||
		*discussInvocation.ConversationID != request.ConversationID ||
		discussInvocation.ThroughSequence != request.ThroughSequence || prefixDigest != request.PrefixDigest ||
		!authenticatesSpecificationDiscussionArtifact(
			discussionArtifact, discussionArtifactID, request.PrefixDigest, baseInvocationID,
		) ||
		item.ConversationID == nil || *item.ConversationID != request.ConversationID ||
		item.ItemVersion < request.ItemVersion || item.ProjectID != request.ProjectID ||
		item.Subject.RunID == nil || *item.Subject.RunID != request.SpecificationRunID {
		return fmt.Errorf("specification discussion invocation intent does not bind durable discussion state: %w",
			domain.ErrParentKeyMismatch)
	}
	return nil
}

func authenticatesSpecificationDiscussionArtifact(
	artifact domain.Artifact,
	id domain.ArtifactID,
	digest domain.Digest,
	producer domain.InvocationID,
) bool {
	provenance := artifact.Provenance
	return artifact.ID == id && artifact.Type == domain.ArtifactKindResearch && artifact.Digest == digest &&
		provenance.ProducerClass == domain.ProducerDaemon && provenance.ProducerInvocationID == producer &&
		provenance.HeadBinding == domain.HeadIndependent && provenance.SourceHeadSHA == "" &&
		provenance.VerificationRecipeDigest == nil && provenance.SensitivityClass == domain.SensitivityNormal
}

func attemptIDForInvocation(invocation domain.InvocationID) domain.AttemptID {
	return domain.AttemptID("attempt-" + string(invocation))
}

func authenticatePublicationInvocation(
	runID domain.RunID,
	invocation, publicationInvocation domain.InvocationID,
	attempts map[domain.InvocationID]runAttemptBinding,
) error {
	if invocation != publicationInvocation {
		return fmt.Errorf("invocation %q is not the publication invocation of run %q: %w",
			invocation, runID, domain.ErrParentKeyMismatch)
	}
	if _, isAttempt := attempts[invocation]; isAttempt {
		return fmt.Errorf("publication invocation %q is also an attempt of run %q: %w",
			invocation, runID, domain.ErrParentKeyMismatch)
	}
	return nil
}

func authenticateBlockedMilestoneInvocation(
	runID domain.RunID,
	invocation, publicationInvocation domain.InvocationID,
	attempts map[domain.InvocationID]runAttemptBinding,
	reevaluationCommands map[string]bool,
) error {
	milestoneRunID, commandID, ok := publicationReevaluationBlockedMilestoneCoordinates(invocation)
	if !ok {
		return authenticatePublicationInvocation(runID, invocation, publicationInvocation, attempts)
	}
	if milestoneRunID != runID || !reevaluationCommands[commandID] {
		return fmt.Errorf("invocation %q names no authenticated reevaluation of run %q: %w",
			invocation, runID, domain.ErrParentKeyMismatch)
	}
	if _, isAttempt := attempts[invocation]; isAttempt {
		return fmt.Errorf("publication invocation %q is also an attempt of run %q: %w",
			invocation, runID, domain.ErrParentKeyMismatch)
	}
	return nil
}

func runObservationInvocation[T any](
	runID domain.RunID,
	invocation domain.InvocationID,
	attempts map[domain.InvocationID]T,
) bool {
	if _, ok := attempts[invocation]; ok {
		return true
	}
	return invocation == domain.ProductionPublicationInvocationID(runID)
}

func authenticateAdmissionRun(
	ctx context.Context, tx *store.ReadTx, invocation domain.InvocationID, runID domain.RunID,
	attempt runAttemptBinding,
) error {
	admission, err := tx.GetExecutionAdmissionRecord(ctx, invocation)
	if err != nil {
		return err
	}
	if admission.RunID != runID || admission.StageID != attempt.stageID ||
		admission.AttemptID != attempt.attemptID {
		return fmt.Errorf("invocation %q admission does not match run %q attempt: %w",
			invocation, runID, domain.ErrParentKeyMismatch)
	}
	return nil
}

func authenticateTerminal(
	ctx context.Context,
	tx *store.ReadTx,
	invocation domain.InvocationID,
	runID domain.RunID,
	attempt runAttemptBinding,
	terminal domain.ObservedInvocationStatus,
) error {
	if err := authenticateAdmissionRun(ctx, tx, invocation, runID, attempt); err != nil {
		return err
	}
	if terminal == domain.ObservedStatusCompleted {
		_, err := tx.GetExecutionExportRecord(ctx, invocation)
		return err
	}
	outcome, err := tx.GetExecutionOutcomeRecord(ctx, invocation)
	if err != nil {
		return err
	}
	want := domain.ExecutionOutcomeFailed
	switch terminal {
	case domain.ObservedStatusFailed:
		want = domain.ExecutionOutcomeFailed
	case domain.ObservedStatusCanceled:
		want = domain.ExecutionOutcomeCanceled
	case domain.ObservedStatusGone:
		want = domain.ExecutionOutcomeLost
	case domain.ObservedStatusBlocked:
		want = domain.ExecutionOutcomeBlocked
	case domain.ObservedStatusPending, domain.ObservedStatusRunning,
		domain.ObservedStatusCompleted:
	}
	if outcome.Status != want {
		return fmt.Errorf("terminal %q disagrees with outcome %q: %w",
			terminal, outcome.Status, domain.ErrParentKeyMismatch)
	}
	return nil
}

func scheduleSnapshot(schedule domain.Schedule, snapshot store.Snapshot) ScheduleSnapshot {
	return ScheduleSnapshot{
		AsOfRevision: snapshot.AsOfRevision, EntityVersion: snapshot.EntityVersion, Schedule: schedule,
	}
}

func conversationSnapshot(conversation domain.Conversation, snapshot store.Snapshot) ConversationSnapshot {
	return ConversationSnapshot{
		AsOfRevision: snapshot.AsOfRevision, EntityVersion: snapshot.EntityVersion, Conversation: normalizeConversation(conversation),
	}
}

func normalizeAttentionItem(item domain.AttentionItem) domain.AttentionItem {
	item.RequestedDecision = nonNilSlice(item.RequestedDecision)
	item.EvidenceSnapshot = nonNilSlice(item.EvidenceSnapshot)
	item.AgentClaims = nonNilSlice(item.AgentClaims)
	item.ArtifactDigests = nonNilSlice(item.ArtifactDigests)
	if item.YieldHistory != nil {
		history := *item.YieldHistory
		history.Rounds = nonNilSlice(slices.Clone(history.Rounds))
		item.YieldHistory = &history
	}
	if item.FindingAdjudication != nil {
		binding := *item.FindingAdjudication
		binding.Proposals = nonNilSlice(binding.Proposals)
		if len(binding.Proposals) > 0 {
			binding.Proposals = slices.Clone(binding.Proposals)
			for idx := range binding.Proposals {
				proposal := &binding.Proposals[idx]
				proposal.Evidence = nonNilSlice(proposal.Evidence)
				proposal.CitedRules = nonNilSlice(proposal.CitedRules)
				proposal.Assumptions = nonNilSlice(proposal.Assumptions)
				proposal.OpenQuestions = nonNilSlice(proposal.OpenQuestions)
				proposal.OfferedAlternatives = nonNilSlice(proposal.OfferedAlternatives)
			}
		}
		item.FindingAdjudication = &binding
	}
	if item.ReviewDispute != nil {
		binding := *item.ReviewDispute
		binding.FindingIDs = nonNilSlice(slices.Clone(binding.FindingIDs))
		binding.Findings = slices.Clone(binding.Findings)
		item.ReviewDispute = &binding
	}
	if item.SpecRevision != nil {
		facts := *item.SpecRevision
		facts.PriorComments = nonNilSlice(slices.Clone(facts.PriorComments))
		facts.ClaimedAddressals = nonNilSlice(slices.Clone(facts.ClaimedAddressals))
		item.SpecRevision = &facts
	}
	if item.ReviewGuide != nil {
		guide := *item.ReviewGuide
		guide.Questions = nonNilSlice(slices.Clone(guide.Questions))
		guide.Stops = slices.Clone(guide.Stops)
		for idx := range guide.Stops {
			guide.Stops[idx].Excerpts = nonNilSlice(slices.Clone(guide.Stops[idx].Excerpts))
		}
		item.ReviewGuide = &guide
	}
	if item.ReviewGuideNotice != nil {
		notice := *item.ReviewGuideNotice
		notice.Trims = nonNilSlice(slices.Clone(notice.Trims))
		item.ReviewGuideNotice = &notice
	}
	return item
}

func normalizeRun(run domain.Run) domain.Run {
	run.Stages = nonNilSlice(run.Stages)
	if len(run.Stages) == 0 {
		return run
	}
	run.Stages = slices.Clone(run.Stages)
	for idx := range run.Stages {
		run.Stages[idx].Attempts = nonNilSlice(run.Stages[idx].Attempts)
	}
	return run
}

func normalizeConversation(conversation domain.Conversation) domain.Conversation {
	conversation.Messages = nonNilSlice(conversation.Messages)
	if len(conversation.Messages) == 0 {
		return conversation
	}
	conversation.Messages = slices.Clone(conversation.Messages)
	for idx := range conversation.Messages {
		conversation.Messages[idx].Attachments = nonNilSlice(conversation.Messages[idx].Attachments)
	}
	return conversation
}

func normalizeCommandResult(result CommandResult) CommandResult {
	if result.Submission != nil || result.Stop != nil || result.Complete != nil {
		return result
	}
	result.Record.ArtifactDigests = nonNilSlice(result.Record.ArtifactDigests)
	return result
}

func nonNilSlice[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}
