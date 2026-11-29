package signet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

// ErrInvalidSyncSnapshot marks state that cannot be served as a canonical
// client snapshot. Store reconstruction checks the lower bound that is valid
// in both reads and writes; signet adds the pure-read upper bound against the
// ServerState read in the same transaction.
var ErrInvalidSyncSnapshot = errors.New("invalid sync snapshot")

// ErrRunObservationIntegrity marks a run whose observation projection cannot
// bind to its own durable authority (issue #767): a powerless observation row
// or milestone that retargets or lacks the run's attempt, admission, execution,
// dispatch, or publication records. A paced status that merely lags
// authenticated terminal authority is projected from that authority instead.
// The listing reads (Bootstrap, ListRuns) isolate an integrity-failing run by
// excluding it and logging the contradiction, so one damaged legacy run cannot
// fail the whole operator observation surface; the single-run reads (GetRun,
// GetRunTimeline) still surface it as this differentiated failure for the
// specifically-requested run rather than a false-empty. An infrastructure
// failure (a store or db read error) never carries this sentinel and still
// fails the whole read closed.
var ErrRunObservationIntegrity = errors.New("run observation projection integrity failure")

var errNoProposalSnoozeRelease = errors.New("no proposal snooze release pending")

// ServerRevision is the revision heartbeat payload. A changed SyncEpoch
// invalidates every client cache; a higher Revision tells a client that it
// missed one or more invalidations and must refetch or bootstrap. A changed
// UnattendedOperation, LineupRevision, or Projects list also requires
// bootstrap, even at the same revision.
type ServerRevision struct {
	SyncEpoch           string                      `json:"sync_epoch"`
	Revision            int64                       `json:"revision"`
	UnattendedOperation UnattendedOperationSnapshot `json:"unattended_operation"`
	// LineupRevision is nil when the daemon holds no committed tree.
	LineupRevision *domain.Digest `json:"lineup_revision"`
	// Projects is never nil: every configured project in project id order,
	// matching BootstrapSnapshot.Projects.
	Projects []ConfiguredProject `json:"projects"`
}

// AttentionItemSnapshot is an AttentionItem with its store-stamped sync
// metadata, matching api/openapi.yaml.
type AttentionItemSnapshot struct {
	AsOfRevision  int64                `json:"as_of_revision"`
	EntityVersion int64                `json:"entity_version"`
	Item          domain.AttentionItem `json:"item"`
}

// TaskProposalFactsSnapshot is the authenticated, bounded review projection
// for one task-proposal card. The opaque subject handle and policy identities
// remain server-side; this tuple proves the facts match the rendered item and
// its digest-bound proposal revision.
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

// TaskProposalRevisionFacts is one bounded side of a revision comparison.
// It contains no opaque handle or policy authority.
type TaskProposalRevisionFacts struct {
	ProposalDigest    domain.Digest             `json:"proposal_digest"`
	Intent            domain.TaskProposalIntent `json:"intent"`
	ExpectedCostUnits int                       `json:"expected_cost_units"`
	Scope             domain.TaskProposalScope  `json:"scope"`
}

// EffectProposalFactsSnapshot is the authenticated, bounded review projection
// for one effect_proposal card. It mirrors TaskProposalFactsSnapshot: the
// opaque subject handle and policy identities remain server-side, and the
// version tuple proves the facts match the rendered item and its digest-bound
// proposal revision. Exactly one kind arm is set, the one EffectKind names;
// every other arm renders an explicit null.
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

// IssueCommentFacts carries the bounded comment facts: the repository and the
// open issue the comment would post on, the screened body it would post, and
// the finding and duplicate search record it answers. The repository is the
// card's project's current record, as followUpFilingFacts explains; the issue
// is the one the store gate re-derived from the search record. It holds no
// opaque handle or policy identity.
type IssueCommentFacts struct {
	Repository  domain.FollowUpFilingRepository `json:"repository"`
	IssueNumber int                             `json:"issue_number"`
	Body        domain.ScreenedIssueText        `json:"body"`
	Source      domain.IssueCommentSource       `json:"source"`
}

// ImagePolicyAdoptionFacts carries an adoption card's parameters: the
// repository the adoption widens, the refusal record it answers, and the
// recipe digest and registry hosts it would adopt. The repository is the
// card's project's current record, so a rename shows the new name, as
// followUpFilingFacts explains. RegistryAuthorities is strictly ascending and
// never nil.
type ImagePolicyAdoptionFacts struct {
	Repository          domain.FollowUpFilingRepository `json:"repository"`
	RefusalRecordID     domain.Digest                   `json:"refusal_record_id"`
	RecipeDigest        *domain.Digest                  `json:"recipe_digest"`
	RegistryAuthorities []string                        `json:"registry_authorities"`
}

// FollowUpFilingFacts carries the bounded filing facts: the daemon-derived
// target repository, labels, and milestone, the screened title and body the
// filing would publish, and the finding the filing answers. It holds no opaque
// handle or policy identity.
type FollowUpFilingFacts struct {
	Repository domain.FollowUpFilingRepository `json:"repository"`
	Labels     []string                        `json:"labels"`
	Milestone  *string                         `json:"milestone"`
	Title      domain.ScreenedIssueText        `json:"title"`
	Body       domain.ScreenedIssueText        `json:"body"`
	Source     domain.FollowUpFilingSource     `json:"source"`
}

// SourceIssueClosureFacts carries the bounded closure facts: the daemon-resolved
// target, the resolve delta and its trust, and the prospective merge the
// approval binds to. It holds no opaque handle or policy identity.
type SourceIssueClosureFacts struct {
	Target     domain.IssueSubjectRef   `json:"target"`
	Resolves   bool                     `json:"resolves"`
	Provenance domain.ClosureProvenance `json:"provenance"`
	Origin     domain.ClosureFlagOrigin `json:"origin"`
	Merge      ProspectiveMergeFacts    `json:"merge"`
}

// ProspectiveMergeFacts is the wire projection of domain.ProspectiveMerge: the
// exact merge a closure approval binds to.
type ProspectiveMergeFacts struct {
	PublicationIdentity domain.Digest `json:"publication_identity"`
	CandidateHeadSHA    string        `json:"candidate_head_sha"`
	BaseRef             string        `json:"base_ref"`
	BaseSHA             string        `json:"base_sha"`
}

// EffectProposalRevisionFacts is one bounded side of an effect-proposal revision
// comparison. It carries the prior digest and, for a source_issue_closure
// effect, the prior resolve delta, so the card can show what an
// approve_with_changes changed.
type EffectProposalRevisionFacts struct {
	ProposalDigest     domain.Digest                       `json:"proposal_digest"`
	SourceIssueClosure *EffectProposalRevisionClosureFacts `json:"source_issue_closure"`
}

// EffectProposalRevisionClosureFacts is the bounded closure delta of a prior
// revision: only the resolve flag, since the daemon owns target, provenance,
// and origin.
type EffectProposalRevisionClosureFacts struct {
	Resolves bool `json:"resolves"`
}

// AttentionDeliverySnapshot is an AttentionDelivery with its store-stamped
// sync metadata, matching api/openapi.yaml.
type AttentionDeliverySnapshot struct {
	AsOfRevision  int64                    `json:"as_of_revision"`
	EntityVersion int64                    `json:"entity_version"`
	Delivery      domain.AttentionDelivery `json:"delivery"`
}

// RunSnapshot is a Run with its store-stamped sync metadata, matching
// api/openapi.yaml.
type RunSnapshot struct {
	AsOfRevision  int64 `json:"as_of_revision"`
	EntityVersion int64 `json:"entity_version"`
	Run           Run   `json:"run"`
}

// Run is the synchronized run aggregate plus its current daemon-derived
// progress pulse. The summary is presentation, never workflow authority.
type Run struct {
	ID             domain.RunID         `json:"id"`
	TaskID         domain.TaskID        `json:"task_id"`
	ProjectID      domain.ProjectID     `json:"project_id"`
	DisplayNames   *domain.DisplayNames `json:"display_names"`
	CreatedAt      *time.Time           `json:"created_at"`
	LastActivityAt *time.Time           `json:"last_activity_at"`
	SpecDigest     domain.Digest        `json:"spec_digest"`
	PolicyDigest   domain.Digest        `json:"policy_digest"`
	CampaignID     *domain.CampaignID   `json:"campaign_id"`
	AttemptNumber  *int                 `json:"attempt_number"`
	AttemptReason  *string              `json:"attempt_reason"`
	ParentRunID    *domain.RunID        `json:"parent_run_id"`
	// RevisesRunID names the blocked implementation run this run's campaign
	// revises, on both runs of a specification-revision campaign, or null
	// (#1083 D4). It is the forward half of the same link whose reverse half is
	// the blocked run's SupersededBy.
	RevisesRunID    *domain.RunID            `json:"revises_run_id"`
	Stages          []domain.Stage           `json:"stages"`
	LatestMilestone *domain.RunMilestoneKind `json:"latest_milestone"`
	Outcome         domain.RunOutcome        `json:"outcome"`
	HoldReason      *domain.RunHoldReason    `json:"hold_reason"`
	// HoldUsagePool names the pool of a usage_pool_exhausted hold, read from
	// the same hold row the timeline's RunHold.usage_pool reads, so the two
	// surfaces never disagree; nil renders explicit null beside every other
	// reason and when there is no hold.
	HoldUsagePool *domain.UsagePoolID `json:"hold_usage_pool"`
	// Lifecycle splits the runs list into active and finished (#1134); it
	// is derived from Outcome and SupersededBy, never stored. A superseded run
	// reads finished whatever its outcome, which is how a bound specification
	// run leaves the active list with a pending outcome (#1183).
	Lifecycle domain.RunLifecycle `json:"lifecycle"`
	// SupersededBy names the run that now owns this run's work, or null: the
	// attempt that retried this run, or the implementation run a bound
	// specification run's approved specification handed off to (#1183). The
	// matching supervisor rule is deriveSupervisionState in observe/follow.go.
	SupersededBy *domain.RunID `json:"superseded_by"`
	// Completion carries the merge facts once the work unit is done, read
	// from the re-gated completion row, or null.
	Completion *WorkUnitCompletionFacts `json:"completion"`
	// BillableCostSoFar is the run's render-only spend figure, computed the
	// same way the attention cards compute theirs, or null before any
	// billable observation. Like the other facts runProjectionFactsFor reads
	// from other rows, it refreshes with as_of_revision: a usage append raises
	// the server revision and leaves this run's entity_version alone (#1145).
	BillableCostSoFar *domain.CostSoFar `json:"billable_cost_so_far"`
}

// WorkUnitCompletionFacts is the wire projection of the work unit's
// completion record: the PR whose merge satisfied the criterion, the merge
// commit, the bound issue when the criterion names one, and the instant the
// daemon recorded it. The milestone that ends the timeline carries none of
// these; they are read from the store's re-gated completion row.
// PRReference is the same PR with its repository, taken from the
// authenticated work-unit binding at read time rather than stored on the
// completion, so a completion recorded before the field existed serves it.
type WorkUnitCompletionFacts struct {
	PRNumber       int                `json:"pr_number"`
	PRReference    domain.PRReference `json:"pr_reference"`
	MergeCommitSHA string             `json:"merge_commit_sha"`
	BoundIssue     *int               `json:"bound_issue"`
	RecordedAt     time.Time          `json:"recorded_at"`
}

// RunTimeline is the typed daemon-observation projection read under one
// server revision. Its only free agent-authored text is the bounded finding
// messages and reasons in Outcomes.
type RunTimeline struct {
	AsOfRevision      int64                          `json:"as_of_revision"`
	AsOf              time.Time                      `json:"as_of"`
	RunID             domain.RunID                   `json:"run_id"`
	Milestones        []domain.RunMilestone          `json:"milestones"`
	Hold              *domain.RunHoldObservation     `json:"hold"`
	Invocations       []domain.InvocationObservation `json:"invocations"`
	Completion        *WorkUnitCompletionFacts       `json:"completion"`
	Review            *RunReviewFacts                `json:"review"`
	BillableCostSoFar *domain.CostSoFar              `json:"billable_cost_so_far"`
	// Admissions is what ran each admitted invocation of the run, as its
	// execution or review admission recorded it, in admission order (#979).
	Admissions []domain.InvocationAdmissionFacts `json:"admissions"`
	// Verifications is where each verification of the run ran its recipe,
	// command by command (#3627).
	Verifications []RunVerificationFacts `json:"verifications"`
	// Outcomes is what the run produced besides its pull request (#3149).
	Outcomes RunOutcomes `json:"outcomes"`
	// HoldHistory is every hold the run has been under, oldest first; the
	// current hold, when there is one, is the last entry, with no clear
	// time (#3236).
	HoldHistory []domain.RunHoldSpan `json:"hold_history"`
	// Clocks is the run's elapsed and active time as of AsOf
	// (domain.RunClocksOf); nil for a run with no milestone.
	Clocks *domain.RunClocks `json:"clocks"`
}

// ConversationSnapshot is a whole Conversation with its store-stamped sync
// metadata, matching the Phase 1 whole-snapshot contract.
type ConversationSnapshot struct {
	AsOfRevision  int64               `json:"as_of_revision"`
	EntityVersion int64               `json:"entity_version"`
	Conversation  domain.Conversation `json:"conversation"`
}

// ScheduleSnapshot is a §5.16 Schedule with its store-stamped sync metadata,
// matching api/openapi.yaml. The synced aggregate carries the binding,
// cadence or deadline, and terminal resolution; the daemon-internal tick
// bookkeeping (timers, occurrences) deliberately never rides sync
// (migration 0025).
type ScheduleSnapshot struct {
	AsOfRevision  int64           `json:"as_of_revision"`
	EntityVersion int64           `json:"entity_version"`
	Schedule      domain.Schedule `json:"schedule"`
}

// UnattendedOperationSnapshot is the daemon's unattended-admission state,
// matching api/openapi.yaml: the verdict of the one gate admission enforces
// (store.UnattendedOperationGate) and every stop that closes it, plus an
// update drain in force, which holds launches in every mode. It carries
// no sync metadata of its own because it is not an entity: it is derived
// at the read that produced it. Live inputs can change the verdict without
// moving the sync revision.
type UnattendedOperationSnapshot struct {
	Admission domain.UnattendedAdmission `json:"admission"`
	Stops     []UnattendedStop           `json:"stops"`
}

// UnattendedStop is one stop in force. ItemID is the open system_health item
// whose decision or resolution reopens admission: the blocking item itself,
// or for an operator stop the notice offering resume_unattended (null when
// none is open). CommandID is the accepted stop_unattended command, null for
// a blocking item. Since is null only for an item recorded without a
// creation instant.
type UnattendedStop struct {
	Kind      domain.UnattendedStopKind `json:"kind"`
	ItemID    *domain.ItemID            `json:"item_id"`
	CommandID *string                   `json:"command_id"`
	Since     *time.Time                `json:"since"`
}

// BootstrapSnapshot is one canonical view of all synchronized resources.
// Service.Bootstrap constructs every field inside one Store.Read callback, so
// Revision is the upper bound for every resource's AsOfRevision and no write
// can tear the collections apart.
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
	// RoutingPolicy is nil until a policy is first set.
	RoutingPolicy *RoutingPolicySnapshot `json:"routing_policy"`
	// WorkflowPolicy is never nil: with no revision every key projects its
	// default.
	WorkflowPolicy WorkflowPolicySnapshot `json:"workflow_policy"`
	// AgentCatalog is never nil: its enrollments are read in the snapshot's
	// transaction and its agents and lineup from the tree loaded at startup,
	// empty when the daemon holds no committed tree.
	AgentCatalog AgentCatalog `json:"agent_catalog"`
	// Projects is never nil: every configured project in project id order.
	Projects []ConfiguredProject `json:"projects"`
}

// Bootstrap returns the one response that advances a client's
// last_full_snapshot_revision. All other reads below are partial resource
// fetches and deliberately carry no whole-cache revision cursor.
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
		for _, run := range runs {
			if err := validateSnapshot(state, run.Snapshot); err != nil {
				return fmt.Errorf("run %q: %w", run.Value.ID, err)
			}
			snapshot, err := projectRunSnapshot(ctx, tx, state, run.Value, run.Snapshot, items)
			if err != nil {
				if errors.Is(err, ErrRunObservationIntegrity) {
					excluded = append(excluded, excludedRun{
						id: run.Value.ID, projectID: run.Value.ProjectID, err: err,
					})
					continue
				}
				return err
			}
			out.Runs = append(out.Runs, snapshot)
		}
		projectedRuns := make(map[domain.RunID]Run, len(out.Runs))
		for _, run := range out.Runs {
			projectedRuns[run.Run.ID] = run.Run
		}
		for _, task := range tasks {
			if err := validateSnapshot(state, task.Snapshot); err != nil {
				return err
			}
			snapshot, err := projectTaskSnapshot(ctx, tx, state, task.Value, projectedRuns)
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

// Revision returns the periodic heartbeat. Only Bootstrap advances the
// client's full-snapshot cursor; this value reveals revision gaps and gate
// changes caused by live inputs that move no revision.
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

// RevisionWaitBound is the longest RevisionAfter holds a request. It sits
// well under the app's 60-second staleness threshold, so an idle client still
// stamps a fresh heartbeat several times before it would call itself stale,
// and under URLSession's 60-second request timeout. Shutdown does not wait it
// out: Shutdown releases waiters inside the daemon's 5-second drain budget.
const RevisionWaitBound = 25 * time.Second

// RevisionAfter is the heartbeat as a long poll, a latency channel only (plan
// §5.14). It answers at once unless the revision equals after, and otherwise
// waits until a commit moves the revision or epoch, RevisionWaitBound
// elapses, or the service shuts down. Every answer is a fresh Revision read,
// so a verdict, lineup, or configured-project change that moves no revision
// still reaches the client by the bound. A cancelled ctx returns ctx.Err().
func (s *Service) RevisionAfter(ctx context.Context, after int64) (ServerRevision, error) {
	bound := time.NewTimer(RevisionWaitBound)
	defer bound.Stop()
	var epoch string
	for {
		// Taken before the read, so a commit between the read and the
		// select still wakes this request.
		changed := s.store.RevisionChanged()
		out, err := s.Revision(ctx)
		if err != nil {
			return ServerRevision{}, err
		}
		if epoch == "" {
			epoch = out.SyncEpoch
		}
		// A restore rotates the epoch and may leave the revision equal to
		// after; the client must still learn of it at once.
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

// Shutdown releases every open RevisionAfter wait with its last read, and
// makes later ones answer at once, so stopping the HTTP server never waits
// out RevisionWaitBound. The daemon composition registers it with
// http.Server.RegisterOnShutdown. Safe to call more than once.
func (s *Service) Shutdown() {
	s.closeOnce.Do(func() { close(s.closing) })
}

// ListAttentionItems returns a partial resource fetch. Its snapshots are
// validated against one same-transaction ServerState, but that state is not
// included in the result and therefore cannot be mistaken for a full-cache
// cursor.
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

// GetAttentionItem returns one current canonical item snapshot.
func (s *Service) GetAttentionItem(ctx context.Context, id domain.ItemID) (AttentionItemSnapshot, error) {
	now := s.now().UTC()
	if err := s.convergeProposalSnoozes(ctx, now); err != nil {
		return AttentionItemSnapshot{}, fmt.Errorf("get attention item %q proposal snoozes: %w", id, err)
	}
	var out AttentionItemSnapshot
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		item, snapshot, err := tx.GetAttentionItemSnapshot(ctx, id)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, snapshot); err != nil {
			return err
		}
		snoozed, err := proposalSnoozed(ctx, tx, item, now)
		if err != nil {
			return err
		}
		if snoozed {
			return ErrProposalSnoozed
		}
		out = s.viewedItemSnapshot(ctx, tx, item, snapshot)
		return nil
	})
	if err != nil {
		return AttentionItemSnapshot{}, fmt.Errorf("get attention item %q: %w", id, err)
	}
	return out, nil
}

// GetTaskProposalFacts returns only store-authenticated proposal facts whose
// item/entity/digest tuple can be matched to the decision card. It follows the
// same active-snooze visibility rule as the item reads.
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
		item, snapshot, err := tx.GetAttentionItemSnapshot(ctx, id)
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
		// The card matches facts to the served item by as_of_revision, so
		// the facts carry the same view-raised revision the item does.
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

// GetEffectProposalFacts returns only store-authenticated source-issue-closure
// facts whose item/entity/digest tuple can be matched to the decision card. It
// follows GetTaskProposalFacts step for step, including the active-snooze and
// wrong-type visibility rules, then rebuilds the closure facts and the merge the
// approval binds to from the store rows alone. The opaque subject handle is left
// out.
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
		item, snapshot, err := tx.GetAttentionItemSnapshot(ctx, id)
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
		// Matched to the served item as the task-proposal facts are.
		_, snapshot = s.withSurfaceView(ctx, tx, item, snapshot)
		out = EffectProposalFactsSnapshot{
			AsOfRevision: snapshot.AsOfRevision, EntityVersion: snapshot.EntityVersion,
			ItemVersion: item.ItemVersion, ProposalDigest: proposal.Digest,
			EffectKind: proposal.Kind,
		}
		// The store gate already re-derived the proposal from current rows;
		// each arm below re-checks only the item-level shape its kind binds.
		// The run_proposal kind is served by the task-proposal facts read, so
		// it falls through to the refusal with the invalid zero value.
		switch proposal.Kind {
		case domain.EffectSourceIssueClosure:
			out.Supersedes, out.SourceIssueClosure, err = sourceIssueClosureFacts(item, proposal, superseded, merge)
			return err
		case domain.EffectFollowUpFiling:
			// ProposalForItem tied the item's project to the proposal's
			// subject, so this is the project the gate derived the target
			// from.
			project, err := tx.GetProject(ctx, item.ProjectID)
			if err != nil {
				return err
			}
			out.FollowUpFiling, err = followUpFilingFacts(project, proposal, superseded, merge)
			return err
		case domain.EffectImagePolicyAdoption:
			// ProposalForItem re-gated the card against its project and
			// refusal record, and tied the item's project to the card's.
			project, err := tx.GetProject(ctx, item.ProjectID)
			if err != nil {
				return err
			}
			out.ImagePolicyAdoption, err = imagePolicyAdoptionFacts(project, proposal, superseded, merge)
			return err
		case domain.EffectIssueComment:
			// ProposalForItem re-ran the comment gate, which re-derived the
			// issue from the search record and tied the repository to this
			// project.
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

// imagePolicyAdoptionFacts rebuilds the adoption arm. A card binds no merge
// and has no revision, so either is an inconsistent row.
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

// sourceIssueClosureFacts rebuilds the closure arm and the merge the approval
// binds to.
func sourceIssueClosureFacts(
	item domain.AttentionItem, proposal domain.EffectProposal, superseded *domain.EffectProposal,
	merge *domain.ProspectiveMerge,
) (*EffectProposalRevisionFacts, *SourceIssueClosureFacts, error) {
	closure := proposal.ClosureProposal
	if closure == nil || merge == nil {
		return nil, nil, ErrInvalidSyncSnapshot
	}
	// Re-gate the merge candidate head against the item head, the same
	// invariant ClosureApprovalForInstance enforces at approval time. This
	// reconstruction boundary must fail closed rather than serve a
	// candidate the approval path would later reject as row-inconsistent.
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

// followUpFilingFacts rebuilds the filing arm. A filing binds no merge and
// admits no revision, so a row carrying either is inconsistent and the read
// fails closed instead of serving a card the decision path would refuse.
//
// The repository shown is the project's current record, not the stored one.
// The gate compares repositories by id alone so a rename keeps a proposal
// valid (#1537), which leaves the stored name unchecked; the approver must
// see where the issue will be filed, and that is the project's repository.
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

// issueCommentFacts rebuilds the comment arm. A comment binds no merge and
// admits no revision, so a row carrying either is inconsistent and the read
// fails closed, as followUpFilingFacts does.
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

// ListAttentionItemDeliveries returns every delivery attempt for one item in
// the store's deterministic composite-key order. A missing parent is a
// not-found result rather than an indistinguishable empty delivery history.
func (s *Service) ListAttentionItemDeliveries(ctx context.Context, id domain.ItemID) ([]AttentionDeliverySnapshot, error) {
	var out []AttentionDeliverySnapshot
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		_, itemState, err := tx.GetAttentionItemSnapshot(ctx, id)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, itemState); err != nil {
			return err
		}
		values, err := tx.ListAttentionDeliveries(ctx)
		if err != nil {
			return err
		}
		out = make([]AttentionDeliverySnapshot, 0)
		for _, value := range values {
			if value.Value.ItemID != id {
				continue
			}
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

// ListSchedules returns the current §5.16 schedule aggregates as partial
// resource snapshots.
func (s *Service) ListSchedules(ctx context.Context) ([]ScheduleSnapshot, error) {
	state, values, err := readSnapshots(ctx, s.store, (*store.ReadTx).ListSchedules)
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

// ListRuns returns the current run aggregates as partial resource snapshots.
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
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		out = make([]RunSnapshot, 0, len(values))
		for _, value := range values {
			if err := validateSnapshot(state, value.Snapshot); err != nil {
				return fmt.Errorf("run %q: %w", value.Value.ID, err)
			}
			snapshot, err := projectRunSnapshot(ctx, tx, state, value.Value, value.Snapshot, items)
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

// GetRun returns one current run aggregate snapshot.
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
		value, err := tx.GetRunSnapshot(ctx, id)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, value.Snapshot); err != nil {
			return err
		}
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		observation, err := observeAuthenticatedRun(ctx, tx, state, value.Value, items)
		if err != nil {
			return err
		}
		conclusion, err := AuthenticatedRunConclusion(
			ctx, tx, value.Value, observation, publicationReadyMilestone(observation),
		)
		if err != nil {
			return asRunObservationIntegrityError(err)
		}
		conclusion, err = SettledRunConclusion(ctx, tx, value.Value, observation, conclusion)
		if err != nil {
			return asRunObservationIntegrityError(err)
		}
		facts, err := runProjectionFactsFor(ctx, tx, value.Value, observation)
		if err != nil {
			return asRunObservationIntegrityError(err)
		}
		displayNames, err := tx.DisplayNamesFor(ctx, value.Value.ProjectID, domain.Subject{
			Type: domain.SubjectRun, ID: domain.SubjectID(value.Value.ID), RunID: &value.Value.ID,
		})
		if err != nil {
			return err
		}
		out = runSnapshot(value.Value, value.Snapshot, observation, conclusion, state.Revision, displayNames, facts)
		return nil
	})
	if err != nil {
		return RunSnapshot{}, fmt.Errorf("get run %q: %w", id, err)
	}
	return out, nil
}

// GetRunTimeline returns one run's observation timeline from a single store
// transaction, after proving the run itself exists under the current trust
// gate. The server revision is the upper bound for every returned fact.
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
		run, err := tx.GetRunSnapshot(ctx, id)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, run.Snapshot); err != nil {
			return err
		}
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		observation, err := observeAuthenticatedRun(ctx, tx, state, run.Value, items)
		if err != nil {
			return err
		}
		facts, err := runProjectionFactsFor(ctx, tx, run.Value, observation)
		if err != nil {
			return asRunObservationIntegrityError(err)
		}
		facts.review, err = runReviewFacts(ctx, tx, id, observation.Invocations)
		if err != nil {
			return asRunObservationIntegrityError(err)
		}
		facts.admissions, err = runAdmissionFacts(ctx, tx, id)
		if err != nil {
			return asRunObservationIntegrityError(err)
		}
		facts.verifications, err = runVerificationFacts(ctx, tx, id)
		if err != nil {
			return asRunObservationIntegrityError(err)
		}
		if err := readTimelineTimeFacts(ctx, tx, run.Value, observation, &facts); err != nil {
			return err
		}
		// An outcome that cannot be read is listed as such and never fails
		// the timeline.
		var outcomes RunOutcomes
		outcomes, faults, err = ReadRunOutcomes(ctx, tx, id)
		if err != nil {
			return err
		}
		observation.Hold = renderHold(observation.Hold)
		out = runTimeline(observation, state.Revision, time.Now().UTC(), facts, outcomes)
		return nil
	})
	if err != nil {
		return RunTimeline{}, fmt.Errorf("get run %q timeline: %w", id, err)
	}
	// Logged after the read transaction closes, never inside it.
	for _, fault := range faults {
		s.logger.Warn("run outcome list incomplete", "run_id", id, "error", fault)
	}
	return out, nil
}

// GetConversation returns one whole Phase 1 conversation snapshot.
func (s *Service) GetConversation(ctx context.Context, id domain.ConversationID) (ConversationSnapshot, error) {
	state, values, err := readSnapshots(ctx, s.store, (*store.ReadTx).ListConversations)
	if err != nil {
		return ConversationSnapshot{}, fmt.Errorf("get conversation %q: %w", id, err)
	}
	for _, value := range values {
		if value.Value.ID != id {
			continue
		}
		if err := validateSnapshot(state, value.Snapshot); err != nil {
			return ConversationSnapshot{}, fmt.Errorf("get conversation %q: %w", id, err)
		}
		return conversationSnapshot(value.Value, value.Snapshot), nil
	}
	return ConversationSnapshot{}, fmt.Errorf("get conversation %q: %w", id, store.ErrNotFound)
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

// itemSnapshot is the item as the wire carries it: normalized, its evidence
// availability re-derived, and its alternate-agent offers as the wire carries
// them (renderItem).
// viewedItemSnapshot is itemSnapshot after projecting the item's view state
// (withSurfaceView), for every read that serves a stored item.
func (s *Service) viewedItemSnapshot(
	ctx context.Context, tx *store.ReadTx, item domain.AttentionItem, snapshot store.Snapshot,
) AttentionItemSnapshot {
	item, snapshot = s.withSurfaceView(ctx, tx, item, snapshot)
	return s.itemSnapshot(item, snapshot)
}

// withSurfaceView sets SurfaceFirstOpenedAt on a served copy of item from the
// view recorded for its current decision-surface digest (issue #2930), and
// raises the snapshot's as_of_revision to the view's so a client sees the
// value move with the revision that wrote it. Every read that serves an
// item's revision goes through it, the proposal facts reads included, since
// the card requires their as_of_revision to equal the item's. entity_version
// stays the item row's, so a view on one device never stales another device's command
// precondition. The view is a Tier C display hint: a missing row serves nil,
// and an unreadable one is logged and served as nil, so it can never fail a
// listing.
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

// projectEvidenceAvailability recomputes every evidence and claim reference's
// EvidenceMetadata.Availability from the blob store immediately before
// serialization (§5.15). Availability is a daemon read-time fact, never a
// trusted persisted value (the same re-gate discipline as publish_eligible):
// a digest whose bytes are in the store projects available, one held without
// bytes projects bytes_absent. A nil blob store (none configured) or a store
// that cannot confirm presence projects bytes_absent for everything, the
// truthful conservative state, since a fetch could not be served either way.
// The mutated slices are cloned first, so the store's decoded value is never
// touched (nonNilSlice returns the input slice unchanged when non-nil).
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
			// An inline text claim carries its content in-band (ClaimText), so
			// the client renders it without a fetch: it is available regardless
			// of blob-store state. Only a referenced claim (an image, or text
			// carried out of line) is gated on the blob store.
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

// blobAvailability is the read-time availability of one digest's bytes, the
// rule projectEvidenceAvailability applies to every referenced item. A nil
// store or a failed presence check reads as bytes_absent, since a fetch could
// not be served either way.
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
		// RunHoldObservation.Validate owns the rule that a pool is present
		// exactly beside usage_pool_exhausted; copying it carries the rule.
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

// runProjectionFacts are the store-read facts the run summary and timeline
// carry beyond the observation itself (#1134): the authenticated completion
// record's wire facts, the superseding attempt, and the spend figure.
type runProjectionFacts struct {
	review       *RunReviewFacts
	completion   *WorkUnitCompletionFacts
	supersededBy *domain.RunID
	revisesRunID *domain.RunID
	cost         *domain.CostSoFar
	// admissions is read only for the run timeline, beside review, so the
	// run list never pays for it.
	admissions []domain.InvocationAdmissionFacts
	// verifications is read only for the run timeline, beside admissions.
	verifications []RunVerificationFacts
	// holdHistory and finished are read only for the two timelines
	// (readTimelineTimeFacts).
	holdHistory []domain.RunHoldSpan
	finished    bool
}

// runProjectionFactsFor reads the projection facts inside the same
// transaction as the observation. It runs after authenticateRunObservation,
// so a work_unit_completed milestone has already been bound to its re-gated
// completion row; the row is re-read here rather than threaded out of the
// authentication pass. A missing row at this point is the same integrity
// contradiction and fails closed the same way.
//
// It takes the whole run, not just its id, so it can resolve the specification
// hand-off: a bound specification run has no retry successor but is superseded
// by the implementation run its approved specification bound (#1183). A retry
// successor keeps precedence over that hand-off.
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
		// No retry successor: a bound specification run is instead superseded by
		// the implementation run its approved specification bound. GetProductionAttempt
		// re-authenticates the reconstructed attempt row (returned-object trust
		// boundary); every campaign run has one, so a missing row is the same
		// integrity failure the run read already fails on, propagated here.
		attempt, err := tx.GetProductionAttempt(ctx, run.CampaignID, run.AttemptNumber)
		if err != nil {
			return runProjectionFacts{}, err
		}
		if implementationRun, bound := boundImplementationRun(run, attempt); bound {
			facts.supersededBy = &implementationRun
		}
	}
	// A specification-revision campaign carries the forward link on its initial
	// attempt, projected onto every run of that campaign (#1083 D4).
	if run.CampaignID != "" {
		initial, err := tx.GetProductionAttempt(ctx, run.CampaignID, 1)
		if err != nil {
			return runProjectionFacts{}, err
		}
		facts.revisesRunID = initial.RevisesRunID
	}
	// The reverse half: a run a later revision campaign revises is superseded by
	// that campaign's specification run. A retry successor and the spec-to-impl
	// hand-off keep precedence, so this only fills an otherwise-empty successor.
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

// boundImplementationRun reports the implementation run that has taken over a
// bound specification run's work, if any. The run is that hand-off when the
// production attempt names it as the specification run and carries an approved
// specification digest, which the engine sets when it submits the
// implementation run (store.ApproveProductionAttempt via
// engine.authenticateProductionAttempt). It is the same fact the supervisor
// reads as implementation_bound (observe/follow.go deriveSupervisionState).
//
// It never names the run itself: an implementation run reads its own attempt
// row, whose specification run is a different run, so an implementation run is
// never reported as superseded by its own attempt.
func boundImplementationRun(run domain.Run, attempt domain.ProductionAttempt) (domain.RunID, bool) {
	if attempt.ApprovedSpecDigest == "" {
		return "", false
	}
	if attempt.SpecificationRunID != run.ID || attempt.ImplementationRunID == run.ID {
		return "", false
	}
	return attempt.ImplementationRunID, true
}

// runAttemptBindings indexes a run's attempt invocations. The invocation
// bindings are a pure projection of the run, so both the observation pass and
// the conclusion can build them from the run alone.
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

// authenticatedCompletionMilestone binds one work_unit_completed milestone to
// both of the authorities a completion rests on: the run's own publication
// invocation, and the store's re-gated completion record. The observation
// pass and the conclusion both go through it, so the sync boundary and the
// direct-store observers cannot drift apart on which completions they accept.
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

// authenticatedWorkUnitCompletion binds a work_unit_completed milestone to the
// store's completion record for the run's work unit. The milestone is a
// powerless mirror: the record is the authority, the store re-gates it
// against the declaration, binding, and fact timelines on read, and the
// milestone must restate the record's instant, so a milestone with no
// supported record behind it, or one recorded at another instant, fails
// closed as a parent-key mismatch. Every fail-closed verdict the store can
// give about one of those rows (store.IsRowVerdict) is that per-run
// contradiction, so one damaged row excludes its run rather than failing the
// whole listing read; anything else is infrastructure and propagates. The
// binding the record was derived from must also restate the run's ready
// resource, so the completion is bound to the pull request this run
// published rather than to any consistent set of rows. It returns that
// authenticated binding beside the completion, for the PR's repository.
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
		// No done bit, a done bit the store's own evidence does not derive,
		// or a row it cannot reconstruct: either way there is no authority
		// for this milestone, and the contradiction belongs to this run, so
		// the listing reads exclude it instead of failing the whole request.
		// Any other error is infrastructure and propagates unwrapped, so a
		// transient failure never reads as an integrity contradiction.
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

// authenticatedCompletionPRBinding requires the work-unit binding the
// completion was derived from to restate the run's independently
// reconstructed ready resource. The store re-derives a completion from the
// declaration, the binding, and the merge facts, which binds those rows to
// each other but not to the pull request this run actually published: a
// consistently forged binding and merge fact would otherwise report a run
// published as one PR as completed by another PR's merge. The capture pass
// makes the same comparison before it observes anything through the binding
// (scheduler.go, "work-unit binding disagrees with ready resource"), but a
// write-time check is not read-time evidence, which is the whole reason the
// store re-gates on read. It returns the effective binding it checked.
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
	// A proven rebase moves the work-unit head past the published one
	// (issue #2129); the store re-gates that move on this read.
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

// projectRunSnapshot re-derives one run's authenticated observation projection
// for the listing reads (Bootstrap, ListRuns). A returned error wrapping
// ErrRunObservationIntegrity marks a per-run semantic contradiction the caller
// isolates by excluding that run; any other error is an infrastructure failure
// the caller propagates to fail the whole read closed.
func projectRunSnapshot(
	ctx context.Context,
	tx *store.ReadTx,
	state store.ServerState,
	run domain.Run,
	snapshot store.Snapshot,
	items []store.Snapshotted[domain.AttentionItem],
) (RunSnapshot, error) {
	observation, err := observeAuthenticatedRun(ctx, tx, state, run, items)
	if err != nil {
		return RunSnapshot{}, fmt.Errorf("run %q timeline: %w", run.ID, err)
	}
	conclusion, err := settledRunConclusion(ctx, tx, run, observation)
	if err != nil {
		return RunSnapshot{}, err
	}
	facts, err := runProjectionFactsFor(ctx, tx, run, observation)
	if err != nil {
		return RunSnapshot{}, fmt.Errorf("run %q facts: %w", run.ID, asRunObservationIntegrityError(err))
	}
	displayNames, err := tx.DisplayNamesFor(ctx, run.ProjectID, domain.Subject{
		Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &run.ID,
	})
	if err != nil {
		return RunSnapshot{}, fmt.Errorf("run %q display names: %w", run.ID, err)
	}
	return runSnapshot(run, snapshot, observation, conclusion, state.Revision, displayNames, facts), nil
}

// settledRunConclusion is the run's authenticated, settled conclusion, the
// input LifecycleOf reads. The run summary and both timelines read it, so a
// timeline's clocks stop exactly when its run reads finished.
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

// readTimelineTimeFacts reads what both timelines serve beside the
// observation and the summary does not: the run's hold spans, oldest first,
// and whether the run is finished, which stops its clocks.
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

// observeAuthenticatedRun is signet's own read of one run's observation for
// the client run reads: the full authentication pass over every milestone,
// the hold, and the attention items, then the authenticated status overlay.
// An authentication failure that is a parent-key mismatch comes back tagged
// ErrRunObservationIntegrity, so a listing read excludes the run; any other
// error, a missing record or a failed read, comes back as it is and fails
// the read whole, as these reads classified it before they shared this one.
// Readers outside signet, which have neither the server state nor the
// attention items, use ReadRunObservation.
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

// asRunObservationIntegrityError tags a semantic projection contradiction with
// the ErrRunObservationIntegrity sentinel the listing reads isolate on, so the
// skip keys on an intentional signal rather than the broadly-reused
// domain.ErrParentKeyMismatch. An infrastructure error (a store or db read
// failure) carries no ErrParentKeyMismatch and is returned unwrapped, so it
// still fails the whole read closed.
func asRunObservationIntegrityError(err error) error {
	if errors.Is(err, domain.ErrParentKeyMismatch) {
		return fmt.Errorf("%w: %w", ErrRunObservationIntegrity, err)
	}
	return err
}

// excludedRun pairs a run the listing reads dropped with the integrity
// contradiction that dropped it, so logExcludedRuns can name both after the
// read transaction closes. projectID carries the run's project so the durable
// AttentionSystemHealth item the converge mints binds to the same project the
// run does (#770); a mis-bound item would itself trip authenticateRunObservation.
type excludedRun struct {
	id        domain.RunID
	projectID domain.ProjectID
	err       error
}

// logExcludedRuns records one durable Warn per run a listing read excluded for
// a projection integrity contradiction (#767), so the cause is diagnosable
// server-side instead of vanishing into an undifferentiated 500. Called after
// the read transaction closes, never inside it.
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

// authenticateRunObservation re-binds every outcome-bearing projection row
// to the durable authority it summarizes. Observation rows are deliberately
// powerless workflow mirrors; serving one as an operator observation therefore
// requires more than structural decoding. A forged milestone must fail the
// read, not turn a failed run into a ready one.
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
			// Admission can hold either an initial invocation or a feedback
			// continuation before it becomes an attempt. Both require a
			// reserved intent bound to this run and a declared stage.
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
			// A conversation intent omits its run and stage (see
			// AuthenticateInvocationDispatchIntent) and, unlike a production or
			// specification attempt, has no execution admission to bind against:
			// the engine dispatches a conversation invocation unbound, so no
			// admission record exists and demanding one would fail a legitimate
			// start closed. Its attempt identity is still deterministic, so bind
			// the started attempt to that identity: a run graph that retargets
			// the conversation invocation to a different attempt fails this
			// equality while a legitimately unbound start passes. Stage
			// retargeting has no first-order authority for an unbound invocation
			// and is left to run-record integrity (the note's boundary line).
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
			// Projection only: they show when the run verified and grant
			// nothing. The verdict's authority stays on the verification
			// checkpoint and the readiness item, which publication re-gates.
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
			// The completion ends a published timeline: it carries the
			// publication invocation, follows an authenticated ready that
			// itself follows the last definitive block, and mirrors the
			// store's re-gated completion record.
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

// authenticateStatusMilestone binds one status-bearing milestone (an export,
// an outcome, or a terminal) to the durable record it summarizes and to the
// run attempt it names. withAuthoritativeInvocationStatuses reads exactly
// these kinds, so the full observation pass and ReadRunObservation
// both go through it and cannot drift apart on which statuses they accept.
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

// ReadRunObservation is the read a reader outside signet uses for one run's
// observation. It reads the run's observation in the caller's transaction,
// authenticates every status-bearing milestone with the checks the full
// observation pass runs for those kinds, and overlays each invocation's
// authenticated terminal status (withAuthoritativeInvocationStatuses), the
// status rule the client run reads apply. It does the read itself so a caller
// cannot hand it a raw observation or stop before the overlay, which is how
// `freesided inspect task` and `freesided follow` once showed a finished
// invocation as running.
//
// A status milestone the durable records do not back fails the read with
// ErrRunObservationIntegrity, whether the record contradicts it or is missing:
// it must fail the read, never print a status. A failed observation read
// returns its error untagged.
//
// It deliberately checks nothing else. The other milestone kinds, the hold,
// the invocation rows' run binding, and attention items stay the full pass's
// job, so one damaged attention item cannot blank every run's invocations
// (devlog/2026-10-26-1500-task-record-invocation-authority.md). The returned
// observation's milestones and hold are as stored.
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

// withAuthoritativeInvocationStatuses overlays each authenticated terminal
// fact on the paced driver observation returned to clients. An invocation
// observation is a last-look cache and can legitimately lag an export,
// outcome, or terminal record; the durable fact is the status authority while
// the observation still owns its timestamp. A terminal invocation cannot be
// live, so the projection also clears a stale live bit. The store-returned
// slice is cloned before rewriting it.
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

// AuthenticateReevaluatedBlockedItemIdentity proves that itemID names the
// successor of an accepted production reevaluation command. Each prior
// reevaluation carrier is authenticated recursively back to the original
// production blocked-item identity.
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
	// Later agent and operator actions supersede the item version after the
	// request commits. It may advance but can never regress below the version
	// named by the immutable dispatch intent.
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

// attemptIDForInvocation mirrors the engine's deterministic attempt identity
// (engine.attemptIDFor: "attempt-<invocation>"), which the engine enforces when
// it records an attempt. The read boundary re-derives it to bind a conversation
// start, which carries no run/stage-bearing dispatch intent and no execution
// admission, to its own attempt. This is the same recompute-an-engine-id pattern
// as productionPublicationInvocationID; both stay in step with their engine
// convention by construction.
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

// authenticateBlockedMilestoneInvocation accepts the run's publication
// invocation, or the reevaluation identity of a command whose reevaluated
// blocked item this pass already authenticated. A reevaluation identity
// naming any other command fails closed before the reason check.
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

// The OpenAPI domain mirrors make every slice a required, non-null array.
// Domain validation permits nil for empty optional collections, so the wire
// projection replaces those nils without mutating the store-returned value.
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
	// A submit_task result carries a TaskSubmission, not a decision record, so
	// the decision-record array normalization does not apply.
	if result.Submission != nil || result.Stop != nil {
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
