package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// taskRecordVersion names the record's JSON shape. Any change to that shape,
// including to signet.TaskTimeline or proposalCard, which the record embeds,
// changes it.
const taskRecordVersion = "freeside-task-record-v24"

// taskRecord is what `freesided inspect task` prints: one task's recorded
// facts, read under one store revision, for an agent to read. It is built
// here, not in internal/observe, because that package may not import the
// store.
//
// A section that was not read renders null, and the error beside it says
// why. An empty slice means "read, and there are none".
type taskRecord struct {
	Version       string               `json:"version"`
	AsOfRevision  int64                `json:"as_of_revision"`
	AsOf          time.Time            `json:"as_of"`
	TaskID        domain.TaskID        `json:"task_id"`
	Task          *taskRecordTask      `json:"task"`
	TaskError     *taskRecordError     `json:"task_error"`
	Timeline      *signet.TaskTimeline `json:"timeline"`
	TimelineError *taskRecordError     `json:"timeline_error"`
	Runs          []taskRecordRun      `json:"runs"`
	Items         []taskRecordItem     `json:"items"`
	ItemsError    *taskRecordError     `json:"items_error"`
	// TaskLines is every line version of the task, ordered by role and then
	// version, so which agent each role ran on, and who chose it, reads
	// here.
	TaskLines      []taskRecordTaskLine `json:"task_lines"`
	TaskLinesError *taskRecordError     `json:"task_lines_error"`
	// WriterClass is the task's requirement that its writers run warded
	// (#3471), null when it has none and its writers take the project's
	// class.
	WriterClass      *taskRecordWriterClass `json:"writer_class"`
	WriterClassError *taskRecordError       `json:"writer_class_error"`
	// SlotVerification is the task's setting that the host executor's slots
	// verify its cordoned candidates (#3628), null when it has none and its
	// candidates take the project's.
	SlotVerification      *taskRecordSlotVerification `json:"slot_verification"`
	SlotVerificationError *taskRecordError            `json:"slot_verification_error"`
	Counts                taskRecordCounts            `json:"counts"`
}

// taskRecordSlotVerification lists a task slot verification's fields.
type taskRecordSlotVerification struct {
	SetBy string    `json:"set_by"`
	SetAt time.Time `json:"set_at"`
}

// taskRecordWriterClass lists a task writer class requirement's fields.
type taskRecordWriterClass struct {
	Class domain.RunnerBackendClass `json:"class"`
	SetBy string                    `json:"set_by"`
	SetAt time.Time                 `json:"set_at"`
}

// taskRecordTaskLine lists a task line's fields instead of embedding
// domain.TaskLine, whose JSON form follows its encoding. Agent is a v1
// line's agent name and Selection a v2 line's choice; a cleared line has
// neither.
type taskRecordTaskLine struct {
	ID            domain.Digest              `json:"id"`
	Role          domain.RoleName            `json:"role"`
	Version       int                        `json:"version"`
	PredecessorID *domain.Digest             `json:"predecessor_id"`
	Agent         *string                    `json:"agent"`
	Selection     *domain.TaskLineSelection  `json:"selection"`
	Source        domain.TaskLineSource      `json:"source"`
	SetBy         string                     `json:"set_by"`
	SetAt         time.Time                  `json:"set_at"`
	Provenance    *domain.TaskLineProvenance `json:"provenance"`
	Cleared       bool                       `json:"cleared"`
}

// taskRecordTask lists the task's fields instead of embedding domain.Task,
// which also carries the specification source.
type taskRecordTask struct {
	ProjectID      domain.ProjectID           `json:"project_id"`
	CreatedAt      time.Time                  `json:"created_at"`
	LifecycleFacts []domain.TaskLifecycleFact `json:"lifecycle_facts"`
	Cancellation   *taskRecordCancellation    `json:"cancellation"`
}

type taskRecordCancellation struct {
	RequestID       string                       `json:"request_id"`
	State           domain.TaskCancellationState `json:"state"`
	RequestedAt     time.Time                    `json:"requested_at"`
	Acknowledgement *taskRecordAcknowledgement   `json:"acknowledgement"`
}

type taskRecordAcknowledgement struct {
	State          domain.TaskCancellationState `json:"state"`
	EvidenceDigest domain.Digest                `json:"evidence_digest"`
	RecordedAt     time.Time                    `json:"recorded_at"`
}

// taskRecordRun holds one run's facts. Each is read on its own, so a failed
// check leaves the others in place. A null field was not read exactly when
// Errors names its section; otherwise null means the run has none.
type taskRecordRun struct {
	RunID                domain.RunID                   `json:"run_id"`
	Conclusion           *taskRecordConclusion          `json:"conclusion"`
	Hold                 *domain.RunHoldObservation     `json:"hold"`
	Invocations          []domain.InvocationObservation `json:"invocations"`
	Admissions           []taskRecordAdmission          `json:"admissions"`
	ResolvedPolicyDigest *domain.Digest                 `json:"resolved_policy_digest"`
	BillableCost         *domain.CostSoFar              `json:"billable_cost"`
	// Usage is each admitted invocation's token coverage, its token totals,
	// and its wall time, in invocation-id order.
	Usage       []taskRecordInvocationUsage `json:"usage"`
	Publication *taskRecordPublication      `json:"publication"`
	// Verifications are the run's verification steps, in the order each
	// first appears on its milestones; empty for a run that never verified.
	Verifications []taskRecordVerification `json:"verifications"`
	// ClosureCards are the closure cards of the run's work unit, open or
	// closed, in item-id order. Each publication admits its own closure
	// instance, so a run that published more than once can hold several.
	ClosureCards []proposalCard `json:"closure_cards"`
	// Closure is the closure answer of the cycle Publication shows (the
	// current cycle before any publishes), null until that cycle's closure
	// step records one.
	Closure *taskRecordClosure `json:"closure"`
	// SpecificationRetries are the operator's retries of the run's failed
	// specification invocations, oldest first; empty for a run with none.
	SpecificationRetries []taskRecordSpecificationRetry `json:"specification_retries"`
	// ReviewAdmissions are the run's routed and shadow review admissions, in
	// admission order, so the agent, model, and effort each review ran on
	// read here.
	ReviewAdmissions []taskRecordReviewAdmission `json:"review_admissions"`
	// Outcomes is the run's outcome list, as the run timeline serves it:
	// what the run posted or tried to post, and the findings it set aside.
	Outcomes *signet.RunOutcomes  `json:"outcomes"`
	Errors   []taskRecordRunError `json:"errors"`
}

// taskRecordInvocationUsage is one invocation's usage. Tokens holds only the
// metrics its route reported, and is empty for a missing invocation.
// WallSeconds is the invocation's working time in the record's timeline
// clocks, rounded down; it is null while the invocation is working, when it
// never started, and when the timeline didn't read (timeline_error).
type taskRecordInvocationUsage struct {
	InvocationID domain.InvocationID  `json:"invocation_id"`
	Coverage     domain.UsageCoverage `json:"coverage"`
	Tokens       []domain.UsageTotal  `json:"tokens"`
	WallSeconds  *int64               `json:"wall_seconds"`
}

// taskRecordVerification is one verification step, read from the run's
// verification milestones. StartedAt is null for a verdict recorded without
// running the verifier (a refused rebuild or host executor); FinishedAt and
// Result are null while it runs. Result is passed or failed.
type taskRecordVerification struct {
	InvocationID domain.InvocationID         `json:"invocation_id"`
	StartedAt    *time.Time                  `json:"started_at"`
	FinishedAt   *time.Time                  `json:"finished_at"`
	Result       *domain.VerificationOutcome `json:"result"`
}

// projectTaskRecordVerifications pairs each verification invocation's start
// with its result. Milestones are first observation wins per kind and
// invocation, so each step has at most one of each.
func projectTaskRecordVerifications(milestones []domain.RunMilestone) []taskRecordVerification {
	steps := []taskRecordVerification{}
	step := func(invocation domain.InvocationID) *taskRecordVerification {
		for i := range steps {
			if steps[i].InvocationID == invocation {
				return &steps[i]
			}
		}
		steps = append(steps, taskRecordVerification{InvocationID: invocation})
		return &steps[len(steps)-1]
	}
	for _, m := range milestones {
		var result domain.VerificationOutcome
		switch m.Kind {
		case domain.MilestoneVerificationStarted:
			at := m.RecordedAt
			step(*m.InvocationID).StartedAt = &at
			continue
		case domain.MilestoneVerificationPassed:
			result = domain.VerificationPassed
		case domain.MilestoneVerificationFailed:
			result = domain.VerificationFailed
		case domain.MilestoneRunSubmitted, domain.MilestoneInvocationAdmitted,
			domain.MilestoneInvocationStarted, domain.MilestoneExecutionExportRecorded,
			domain.MilestoneExecutionOutcomeRecorded, domain.MilestoneTerminalRecorded,
			domain.MilestonePublicationReady, domain.MilestonePublicationBlocked,
			domain.MilestoneWorkUnitCompleted:
			continue
		}
		at := m.RecordedAt
		s := step(*m.InvocationID)
		s.FinishedAt, s.Result = &at, &result
	}
	return steps
}

// taskRecordReviewAdmission is one review invocation's admission. It leaves
// out the auth identity, as taskRecordAdmission does.
type taskRecordReviewAdmission struct {
	InvocationID domain.InvocationID `json:"invocation_id"`
	Role         domain.RoleName     `json:"role"`
	LineageGroup *string             `json:"lineage_group"`
	AdmittedAt   time.Time           `json:"admitted_at"`
	Agent        taskRecordAgent     `json:"agent"`
}

// taskRecordSpecificationRetry is one retry: the iteration it added, the
// failed invocation it repeats, and the operator's reason.
type taskRecordSpecificationRetry struct {
	InvocationID        domain.InvocationID `json:"invocation_id"`
	RetriedInvocationID domain.InvocationID `json:"retried_invocation_id"`
	Reason              string              `json:"reason"`
}

// taskRecordClosure is a publication's source-issue-closure answer. Origin is
// null when no proposal was made, and policy_default when the default policy
// closed without asking the propose site (#3023). Provenance is the admitted
// proposal's provenance, read from its instance through the store's gated
// read, and null exactly when Origin is. FallbackCause is a daemon_fallback's
// fixed-text cause, null for any other origin and for a fallback recorded
// before causes were, except an older control-file refusal, which stored the
// refusal text alone.
type taskRecordClosure struct {
	Origin        *domain.ClosureFlagOrigin `json:"origin"`
	Provenance    *domain.ClosureProvenance `json:"provenance"`
	FallbackCause *string                   `json:"fallback_cause"`
}

// taskRecordPublication is a run's last published pull request and the facts
// that prove it: the head the producing attempt exported, whether the ready
// item carries its evidence, and the outcome the publisher recorded. These
// are the facts the real-run verifier checks, so a run's proof reads here
// without a test binary.
type taskRecordPublication struct {
	ReadyItemID             domain.ItemID                `json:"ready_item_id"`
	ExportHeadSHA           string                       `json:"export_head_sha"`
	EvidenceSnapshotPresent bool                         `json:"evidence_snapshot_present"`
	Outcome                 taskRecordPublicationOutcome `json:"outcome"`
	// Completion is null while the work unit is not done, and also when its
	// read failed, which Errors then names.
	Completion *taskRecordCompletion `json:"completion"`
	// RebaseProofs are the work unit's recorded verdicts on heads a lander
	// pushed (issue #2129), oldest first, read under the completion section.
	// Each is the stored verdict: whether a merge of a proven head was
	// accepted is Completion's to say, because the store honors a proof only
	// while its reviewed pair is still the latest review's.
	RebaseProofs []taskRecordRebaseProof `json:"rebase_proofs"`
}

type taskRecordRebaseProof struct {
	ReviewedBaseSHA string    `json:"reviewed_base_sha"`
	ReviewedHeadSHA string    `json:"reviewed_head_sha"`
	ProvenHeadSHA   string    `json:"proven_head_sha"`
	Proven          bool      `json:"proven"`
	Detail          string    `json:"detail"`
	RecordedAt      time.Time `json:"recorded_at"`
}

type taskRecordPublicationOutcome struct {
	Repo             string `json:"repo"`
	BaseRef          string `json:"base_ref"`
	HeadSHA          string `json:"head_sha"`
	PRNumber         int    `json:"pr_number"`
	EvidenceEligible bool   `json:"evidence_eligible"`
}

type taskRecordCompletion struct {
	Criterion      domain.CompletionCriterionKind `json:"criterion"`
	PRNumber       int                            `json:"pr_number"`
	MergeCommitSHA string                         `json:"merge_commit_sha"`
	BoundIssue     *int                           `json:"bound_issue"`
	RecordedAt     time.Time                      `json:"recorded_at"`
}

// taskRecordRunSection names one of a run's reads.
type taskRecordRunSection string

const (
	taskRecordRunAdmissions taskRecordRunSection = "admissions"
	taskRecordRunPolicy     taskRecordRunSection = "resolved_policy_digest"
	taskRecordRunCost       taskRecordRunSection = "billable_cost"
	taskRecordRunUsage      taskRecordRunSection = "usage"
	// taskRecordRunObservation covers Hold and Invocations, which one read
	// returns.
	taskRecordRunObservation taskRecordRunSection = "observation"
	taskRecordRunConclusion  taskRecordRunSection = "conclusion"
	// taskRecordRunPublication covers Publication other than its Completion.
	taskRecordRunPublication taskRecordRunSection = "publication"
	taskRecordRunCompletion  taskRecordRunSection = "completion"
	// taskRecordRunClosureCards is the enumeration of ClosureCards; a card
	// whose own reads fail carries its error instead.
	taskRecordRunClosureCards taskRecordRunSection = "closure_cards"
	taskRecordRunClosure      taskRecordRunSection = "closure"
	// taskRecordRunSpecificationRetries reads the retries after
	// authenticating the run's specification chain.
	taskRecordRunSpecificationRetries taskRecordRunSection = "specification_retries"
	taskRecordRunReviewAdmissions     taskRecordRunSection = "review_admissions"
	taskRecordRunOutcomes             taskRecordRunSection = "outcomes"
	// taskRecordRunOutcomeEntries is one entry of Outcomes the read could not
	// reconstruct. Outcomes stays, marked incomplete, with that entry
	// unreadable or missing.
	taskRecordRunOutcomeEntries taskRecordRunSection = "outcome_entries"
)

var allTaskRecordRunSections = []taskRecordRunSection{
	taskRecordRunAdmissions, taskRecordRunPolicy, taskRecordRunCost, taskRecordRunUsage,
	taskRecordRunObservation, taskRecordRunConclusion,
	taskRecordRunPublication, taskRecordRunCompletion, taskRecordRunClosureCards,
	taskRecordRunClosure, taskRecordRunSpecificationRetries, taskRecordRunReviewAdmissions,
	taskRecordRunOutcomes, taskRecordRunOutcomeEntries,
}

func (s taskRecordRunSection) valid() bool {
	switch s {
	case taskRecordRunAdmissions, taskRecordRunPolicy, taskRecordRunCost, taskRecordRunUsage,
		taskRecordRunObservation, taskRecordRunConclusion,
		taskRecordRunPublication, taskRecordRunCompletion, taskRecordRunClosureCards,
		taskRecordRunClosure, taskRecordRunSpecificationRetries, taskRecordRunReviewAdmissions,
		taskRecordRunOutcomes, taskRecordRunOutcomeEntries:
		return true
	default:
		return false
	}
}

type taskRecordRunError struct {
	Section taskRecordRunSection `json:"section"`
	Kind    taskRecordErrorKind  `json:"kind"`
	Message string               `json:"message"`
}

type taskRecordConclusion struct {
	Outcome        domain.RunOutcome                `json:"outcome"`
	HoldReason     *domain.RunHoldReason            `json:"hold_reason"`
	TerminalStatus *domain.ObservedInvocationStatus `json:"terminal_status"`
	Final          bool                             `json:"final"`
}

// taskRecordAdmission is the governing identity of one recorded admission.
// It leaves out the workspace and the auth identity.
type taskRecordAdmission struct {
	ID           domain.Digest       `json:"id"`
	InvocationID domain.InvocationID `json:"invocation_id"`
	StageID      domain.StageID      `json:"stage_id"`
	AttemptID    domain.AttemptID    `json:"attempt_id"`
	AdmittedAt   time.Time           `json:"admitted_at"`
	// Backend is the runner class the attempt was placed on, so a reader
	// sees whether a writer ran warded or cordoned (#3472).
	Backend            string                `json:"backend"`
	OperatingMode      domain.OperatingMode  `json:"operating_mode"`
	CredentialMode     domain.CredentialMode `json:"credential_mode"`
	EgressProfile      domain.EgressProfile  `json:"egress_profile"`
	ImageRef           domain.ImageRef       `json:"image_ref"`
	Base               domain.BaseRevision   `json:"base"`
	SpecDigest         domain.Digest         `json:"spec_digest"`
	PolicyDigest       domain.Digest         `json:"policy_digest"`
	InputDigest        domain.Digest         `json:"input_digest"`
	TrustProfileDigest *domain.Digest        `json:"trust_profile_digest"`
	Agent              *taskRecordAgent      `json:"agent"`
}

// taskRecordAgent is an admission's agent binding: which enrollment, model,
// and effort it ran on, and what chose them. An empty value renders null. It
// leaves out the binding's store manifest, egress, pricing, and cost owner.
type taskRecordAgent struct {
	AgentDigest          domain.Digest                `json:"agent_digest"`
	LaunchDigest         domain.Digest                `json:"launch_digest"`
	TreatmentDigest      domain.Digest                `json:"treatment_digest"`
	LineupRevision       domain.Digest                `json:"lineup_revision"`
	RouteModelID         *string                      `json:"route_model_id"`
	EnrollmentID         *domain.ClientEnrollmentID   `json:"enrollment_id"`
	EnrollmentGeneration int                          `json:"enrollment_generation"`
	RequestedEffort      *domain.EffortLevel          `json:"requested_effort"`
	NativeEffort         *string                      `json:"native_effort"`
	SelectionSource      *domain.AgentSelectionSource `json:"selection_source"`
	SelectionRecordID    *domain.Digest               `json:"selection_record_id"`
	SelectionDigest      *domain.Digest               `json:"selection_digest"`
	SelectionModelID     *string                      `json:"selection_model_id"`
	SelectionEffort      *string                      `json:"selection_effort"`
	HarnessClient        *domain.HarnessClientKind    `json:"harness_client"`
	LineageGroup         *string                      `json:"lineage_group"`
}

// taskRecordItem leaves out the item's evidence and claims, and its reason:
// several writers compose the reason from a claim's text, an agent's
// question, a reviewer's finding, or a driver error that names host paths.
// The typed causes say why the item exists. The conclusion's reason is kept:
// the daemon writes it from fixed sentences and identifiers it owns.
//
// An item the store refused to reconstruct carries only its id and Error;
// every other field is null, because nothing else about it was read.
type taskRecordItem struct {
	ID               domain.ItemID                 `json:"id"`
	Error            *taskRecordError              `json:"error"`
	Type             *domain.AttentionType         `json:"type"`
	Status           *domain.ItemStatus            `json:"status"`
	RunID            *domain.RunID                 `json:"run_id"`
	CreatedAt        *time.Time                    `json:"created_at"`
	DecidedAt        *time.Time                    `json:"decided_at"`
	Conclusion       *domain.Conclusion            `json:"conclusion"`
	HealthDiagnostic *domain.HealthDiagnostic      `json:"health_diagnostic"`
	ExecutionFailure *domain.ExecutionFailureFacts `json:"execution_failure"`
	// InterpretationFailure types a failure found after the invocation
	// exported; an item carries it or ExecutionFailure, never both.
	InterpretationFailure *domain.InterpretationFailureFacts `json:"interpretation_failure"`
	PublishBlock          *domain.PublishBlockFacts          `json:"publish_block"`
	BlockedOn             *domain.BlockedWait                `json:"blocked_on"`
	// ConversationID is the item's conversation; its messages read through
	// `freesided inspect conversations`, never here.
	ConversationID *domain.ConversationID `json:"conversation_id"`
	// AlternateAgents are the agents the card offers to retry its failed
	// role on, empty when it offers none.
	AlternateAgents []domain.AlternateAgentOffer `json:"alternate_agents"`
	Commands        []taskRecordCommand          `json:"commands"`
	Deliveries      []taskRecordDelivery         `json:"deliveries"`
}

// taskRecordCommand leaves out the command's message and attachments, which
// are conversation content.
type taskRecordCommand struct {
	CommandID string          `json:"command_id"`
	Action    domain.Action   `json:"action"`
	DeviceID  domain.DeviceID `json:"device_id"`
}

type taskRecordDelivery struct {
	DeviceID          domain.DeviceID       `json:"device_id"`
	Channel           string                `json:"channel"`
	Attempt           int                   `json:"attempt"`
	Status            domain.DeliveryStatus `json:"status"`
	SubmittedAt       time.Time             `json:"submitted_at"`
	ChannelAcceptedAt *time.Time            `json:"channel_accepted_at"`
	OpenedAt          *time.Time            `json:"opened_at"`
}

// taskRecordCounts counts what the record holds. The three item counts are
// null when the items were not read, and FailedStops when the task was not.
//
// UnattributedRefusedItems counts the refused item rows the record did not
// attribute to this task. A refused row is attributed by its stored subject
// columns, which nothing verified, so a corrupt row of this task can land
// here instead of in Items; a nonzero count says the store refused rows this
// record does not show.
// RunsHeld counts the holds that were read.
type taskRecordCounts struct {
	ItemsByType         []taskRecordTypeCount `json:"items_by_type"`
	HealthNoticesByCode []taskRecordCodeCount `json:"health_notices_by_code"`
	RunsHeld            int                   `json:"runs_held"`
	FailedStops         *int                  `json:"failed_stops"`
	// UnattributedRefusedItems: see the type comment.
	UnattributedRefusedItems *int `json:"unattributed_refused_items"`
}

type taskRecordTypeCount struct {
	Type  domain.AttentionType `json:"type"`
	Count int                  `json:"count"`
}

type taskRecordCodeCount struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
}

// taskRecordErrorKind says which class of check left a section unread.
type taskRecordErrorKind string

const (
	// taskRecordErrorIntegrity is a stored row that contradicts its own
	// history or a row it is bound to.
	taskRecordErrorIntegrity taskRecordErrorKind = "integrity"
	// taskRecordErrorUnapprovedRecipe is evidence the reading store does not
	// approve: the usual cause is a read with no daemon and no
	// -approved-recipe.
	taskRecordErrorUnapprovedRecipe taskRecordErrorKind = "unapproved_recipe"
	// taskRecordErrorOther is a failure the store does not classify, a
	// database error included. The record reports it instead of failing: the
	// message is in the output either way, and failing would drop the whole
	// record for a check the store leaves untyped.
	taskRecordErrorOther taskRecordErrorKind = "other"
)

var allTaskRecordErrorKinds = []taskRecordErrorKind{
	taskRecordErrorIntegrity, taskRecordErrorUnapprovedRecipe, taskRecordErrorOther,
}

func (k taskRecordErrorKind) valid() bool {
	switch k {
	case taskRecordErrorIntegrity, taskRecordErrorUnapprovedRecipe, taskRecordErrorOther:
		return true
	default:
		return false
	}
}

type taskRecordError struct {
	Kind    taskRecordErrorKind `json:"kind"`
	Message string              `json:"message"`
}

func newTaskRecordError(err error) *taskRecordError {
	kind := taskRecordErrorOther
	switch {
	case errors.Is(err, domain.ErrUnapprovedRecipe):
		kind = taskRecordErrorUnapprovedRecipe
	case errors.Is(err, signet.ErrRunObservationIntegrity), store.IsRowVerdict(err),
		errors.Is(err, errSystemHealthUnexplained):
		kind = taskRecordErrorIntegrity
	}
	return &taskRecordError{Kind: kind, Message: err.Error()}
}

// hasErrorKind reports whether any section of the record, or any item or
// run in it, was left unread by an error of the given kind.
func (r taskRecord) hasErrorKind(kind taskRecordErrorKind) bool {
	for _, e := range []*taskRecordError{
		r.TaskError, r.TimelineError, r.ItemsError, r.TaskLinesError, r.WriterClassError, r.SlotVerificationError,
	} {
		if e != nil && e.Kind == kind {
			return true
		}
	}
	for _, item := range r.Items {
		if item.Error != nil && item.Error.Kind == kind {
			return true
		}
	}
	for _, run := range r.Runs {
		for _, e := range run.Errors {
			if e.Kind == kind {
				return true
			}
		}
		if cardsHaveErrorKind(run.ClosureCards, kind) {
			return true
		}
	}
	return false
}

// readTaskRecord builds the record in the caller's transaction, so every
// section is read at one store revision. Only an unknown task and a failed
// transaction fail it: a section that fails a store check is reported in the
// record instead, so a broken task still reads.
func readTaskRecord(ctx context.Context, tx *store.ReadTx, id domain.TaskID, asOf time.Time) (taskRecord, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return taskRecord{}, err
	}
	record := taskRecord{Version: taskRecordVersion, AsOfRevision: state.Revision, AsOf: asOf, TaskID: id}
	switch task, err := tx.GetTask(ctx, id); {
	case err == nil:
		projected := projectTaskRecordTask(task)
		record.Task = &projected
	case errors.Is(err, store.ErrNotFound):
		// The store also answers not-found for a task whose own rows are
		// incomplete; no read tells the two apart.
		return taskRecord{}, fmt.Errorf("task %q: %w", id, err)
	default:
		record.TaskError = newTaskRecordError(err)
	}
	if timeline, err := signet.ReadTaskTimeline(ctx, tx, id, asOf); err != nil {
		record.TimelineError = newTaskRecordError(err)
	} else {
		record.Timeline = &timeline
	}
	runIDs, err := tx.TaskRunIDs(ctx, id)
	if err != nil {
		return taskRecord{}, err
	}
	record.Runs = make([]taskRecordRun, 0, len(runIDs))
	for _, runID := range runIDs {
		run := readTaskRecordRun(ctx, tx, runID)
		if run.Hold != nil {
			record.Counts.RunsHeld++
		}
		record.Runs = append(record.Runs, run)
	}
	if record.Timeline != nil {
		fillTaskRecordWallSeconds(*record.Timeline, record.Runs)
	}
	if lines, err := tx.TaskLines(ctx, id); err != nil {
		record.TaskLinesError = newTaskRecordError(err)
	} else {
		record.TaskLines = projectTaskRecordTaskLines(lines)
	}
	if requirement, err := tx.TaskWriterClass(ctx, id); err != nil {
		record.WriterClassError = newTaskRecordError(err)
	} else if requirement != nil {
		record.WriterClass = &taskRecordWriterClass{
			Class: requirement.Class, SetBy: requirement.SetBy, SetAt: requirement.SetAt,
		}
	}
	if setting, err := tx.TaskSlotVerification(ctx, id); err != nil {
		record.SlotVerificationError = newTaskRecordError(err)
	} else if setting != nil {
		record.SlotVerification = &taskRecordSlotVerification{SetBy: setting.SetBy, SetAt: setting.SetAt}
	}
	var unattributed int
	if record.Items, unattributed, err = readTaskRecordItems(ctx, tx, id, record.Runs); err != nil {
		record.Items, record.ItemsError = nil, newTaskRecordError(err)
	} else {
		record.Counts.ItemsByType, record.Counts.HealthNoticesByCode = countTaskRecordItems(record.Items)
		record.Counts.UnattributedRefusedItems = &unattributed
	}
	if record.Task != nil {
		// The store keeps the latest cancellation only, so this is 0 or 1.
		failedStops := 0
		if c := record.Task.Cancellation; c != nil && c.Acknowledgement != nil &&
			c.Acknowledgement.State == domain.TaskCancellationFailed {
			failedStops = 1
		}
		record.Counts.FailedStops = &failedStops
	}
	// A cancelled or expired read fails every later section the same way;
	// that is a failed transaction, not a finding about the task.
	if err := ctx.Err(); err != nil {
		return taskRecord{}, err
	}
	return record, nil
}

// fillTaskRecordWallSeconds sets each usage entry's wall time from its run's
// clocks in the timeline, so the two can't disagree. An invocation's wall
// time sums its active intervals, and stays null if any is still open.
func fillTaskRecordWallSeconds(timeline signet.TaskTimeline, runs []taskRecordRun) {
	clocks := make(map[domain.RunID]*domain.RunClocks)
	for _, section := range timeline.Sections {
		for _, run := range section.Runs {
			clocks[run.RunID] = run.Clocks
		}
	}
	for i := range runs {
		runClocks := clocks[runs[i].RunID]
		if runClocks == nil {
			continue
		}
		for j := range runs[i].Usage {
			usage := &runs[i].Usage[j]
			var wall time.Duration
			found, open := false, false
			for _, interval := range runClocks.ActiveIntervals {
				if interval.InvocationID != usage.InvocationID {
					continue
				}
				found = true
				if interval.EndedAt == nil {
					open = true
					break
				}
				wall += interval.EndedAt.Sub(interval.StartedAt)
			}
			if found && !open {
				usage.WallSeconds = new(int64(wall / time.Second))
			}
		}
	}
}

func projectTaskRecordTask(task domain.Task) taskRecordTask {
	out := taskRecordTask{
		ProjectID: task.ProjectID, CreatedAt: task.CreatedAt,
		LifecycleFacts: append([]domain.TaskLifecycleFact{}, task.LifecycleFacts...),
	}
	if c := task.Cancellation; c != nil {
		out.Cancellation = &taskRecordCancellation{RequestID: c.RequestID, State: c.State, RequestedAt: c.RequestedAt}
		if a := c.Acknowledgement; a != nil {
			out.Cancellation.Acknowledgement = &taskRecordAcknowledgement{
				State: a.State, EvidenceDigest: a.EvidenceDigest, RecordedAt: a.RecordedAt,
			}
		}
	}
	return out
}

func readTaskRecordRun(ctx context.Context, tx *store.ReadTx, runID domain.RunID) taskRecordRun {
	out := taskRecordRun{RunID: runID, Errors: []taskRecordRunError{}}
	fail := func(section taskRecordRunSection, err error) {
		classified := newTaskRecordError(err)
		out.Errors = append(out.Errors, taskRecordRunError{
			Section: section, Kind: classified.Kind, Message: classified.Message,
		})
	}
	// The record read, not the re-gated one: a later policy change must not
	// hide what a run was admitted under. It scans every run's admissions,
	// so one unreadable admission row fails this section for every run.
	if admissions, err := tx.ListRunExecutionAdmissionRecords(ctx, runID); err != nil {
		fail(taskRecordRunAdmissions, err)
	} else {
		out.Admissions = make([]taskRecordAdmission, 0, len(admissions))
		for _, admission := range admissions {
			out.Admissions = append(out.Admissions, projectTaskRecordAdmission(admission))
		}
	}
	switch policy, err := tx.GetResolvedPolicy(ctx, runID); {
	case err == nil:
		out.ResolvedPolicyDigest = &policy.Digest
	case !errors.Is(err, store.ErrNotFound):
		fail(taskRecordRunPolicy, err)
	}
	if cost, err := tx.BillableCostSoFar(ctx, runID); err != nil {
		fail(taskRecordRunCost, err)
	} else {
		out.BillableCost = cost
	}
	if usage, err := tx.InvocationUsage(ctx, runID); err != nil {
		fail(taskRecordRunUsage, err)
	} else {
		out.Usage = make([]taskRecordInvocationUsage, 0, len(usage))
		for _, entry := range usage {
			out.Usage = append(out.Usage, taskRecordInvocationUsage{
				InvocationID: entry.InvocationID, Coverage: entry.Coverage, Tokens: entry.Tokens,
			})
		}
	}
	if publication, binding, err := readTaskRecordPublication(ctx, tx, runID); err != nil {
		fail(taskRecordRunPublication, err)
	} else if publication != nil {
		out.Publication = publication
		if publication.Completion, err = readTaskRecordCompletion(ctx, tx, runID, binding); err != nil {
			fail(taskRecordRunCompletion, err)
		} else if publication.RebaseProofs, err = readTaskRecordRebaseProofs(ctx, tx, runID, binding); err != nil {
			fail(taskRecordRunCompletion, err)
		}
	}
	handle := domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(runID))
	if ids, err := tx.ProposalItemIDsForSubject(ctx, handle, domain.EffectSourceIssueClosure); err != nil {
		fail(taskRecordRunClosureCards, err)
	} else {
		out.ClosureCards = make([]proposalCard, 0, len(ids))
		for _, id := range ids {
			out.ClosureCards = append(out.ClosureCards, readProposalCard(ctx, tx, id))
		}
	}
	if closure, err := readTaskRecordClosure(ctx, tx, runID); err != nil {
		fail(taskRecordRunClosure, err)
	} else {
		out.Closure = closure
	}
	if retries, err := engine.SpecificationRetries(ctx, tx, runID); err != nil {
		fail(taskRecordRunSpecificationRetries, err)
	} else {
		out.SpecificationRetries = make([]taskRecordSpecificationRetry, 0, len(retries))
		for _, retry := range retries {
			out.SpecificationRetries = append(out.SpecificationRetries, taskRecordSpecificationRetry{
				InvocationID: retry.InvocationID, RetriedInvocationID: retry.RetriedInvocationID,
				Reason: retry.Reason,
			})
		}
	}
	if admissions, err := tx.ListRunReviewAdmissions(ctx, runID); err != nil {
		fail(taskRecordRunReviewAdmissions, err)
	} else {
		out.ReviewAdmissions = make([]taskRecordReviewAdmission, 0, len(admissions))
		for _, admission := range admissions {
			out.ReviewAdmissions = append(out.ReviewAdmissions, taskRecordReviewAdmission{
				InvocationID: admission.InvocationID, Role: admission.Role,
				LineageGroup: optionalString(admission.LineageGroup), AdmittedAt: admission.AdmittedAt,
				Agent: projectTaskRecordAgent(admission.AgentBinding),
			})
		}
	}
	if outcomes, faults, err := signet.ReadRunOutcomes(ctx, tx, runID); err != nil {
		fail(taskRecordRunOutcomes, err)
	} else {
		out.Outcomes = &outcomes
		for _, fault := range faults {
			fail(taskRecordRunOutcomeEntries, fault)
		}
	}
	observation, err := tx.ObserveRun(ctx, runID) //nolint:forbidigo // the conclusion reads the stored observation, so a status authentication failure leaves it standing
	if err != nil {
		// The conclusion is classified from the observation.
		fail(taskRecordRunObservation, err)
		fail(taskRecordRunConclusion, err)
		return out
	}
	// The verification milestones are projection, which the overlay below
	// leaves as stored, so a failed status check doesn't hide them.
	out.Verifications = projectTaskRecordVerifications(observation.Milestones)
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		// The invocations' statuses are authenticated against the run, and
		// the raw rows would print a status a recorded terminal overrides.
		fail(taskRecordRunObservation, err)
		fail(taskRecordRunConclusion, err)
		return out
	}
	// An invocation row is a paced last look and can lag the invocation's
	// recorded terminal indefinitely, so the record shows the authenticated
	// terminal status the app's run views show (#785's authority rule). A
	// terminal fact that fails authentication blanks this section only.
	settleWith := observation
	if overlaid, err := signet.ReadRunObservation(ctx, tx, run); err != nil {
		fail(taskRecordRunObservation, err)
	} else {
		out.Hold = overlaid.Hold
		out.Invocations = append([]domain.InvocationObservation{}, overlaid.Invocations...)
		settleWith = overlaid
	}
	// The conclusion reads the store's observation, so a status failure
	// above leaves it standing. It matches `freesided follow`'s, which
	// reads the overlaid one: the overlay changes no milestone.
	conclusion, err := authenticatedTaskRecordConclusion(ctx, tx, run, observation)
	if err != nil {
		fail(taskRecordRunConclusion, err)
		return out
	}
	// Settlement reads invocation statuses, so it takes the overlaid ones
	// follow settles with (#3043). The overlay only turns a lagging row
	// terminal, so when it failed the stored rows can keep an abandoned run
	// pending longer but never settle one early.
	conclusion, err = signet.SettledRunConclusion(ctx, tx, run, settleWith, conclusion)
	if err != nil {
		fail(taskRecordRunConclusion, err)
		return out
	}
	out.Conclusion = &taskRecordConclusion{
		Outcome: conclusion.Outcome, HoldReason: conclusion.Reason,
		TerminalStatus: conclusion.Terminal, Final: conclusion.Final,
	}
	return out
}

// authenticatedTaskRecordConclusion classifies a run the way `freesided
// follow` does (observedb's authenticateRunConclusion), so the two reads
// cannot disagree about one run. A milestone-only domain.ConcludeRun would
// report a block that a later accepted reevaluation resolved, and a
// completion nothing authenticates.
func authenticatedTaskRecordConclusion(
	ctx context.Context, tx *store.ReadTx, run domain.Run, observation domain.RunObservation,
) (domain.RunConclusion, error) {
	identity, completed, err := engine.ProductionPublicationCompletion(ctx, tx, run)
	if err != nil {
		return domain.RunConclusion{}, err
	}
	readyAuthenticated := false
	if completed {
		readyAuthenticated, err = engine.AuthenticateProductionPublicationReady(ctx, tx, run, observation, identity)
		if err != nil {
			return domain.RunConclusion{}, err
		}
	}
	return signet.AuthenticatedRunConclusion(ctx, tx, run, observation, readyAuthenticated)
}

// readTaskRecordClosure reads the closure answer of the run's published cycle
// and, when a proposal was made, the provenance of the instance it names. It
// returns nil until that cycle records an answer. A proposal whose instance
// the store refuses, or that is not a closure proposal, fails the whole
// answer, so the record never shows an origin without its provenance.
func readTaskRecordClosure(ctx context.Context, tx *store.ReadTx, runID domain.RunID) (*taskRecordClosure, error) {
	answer, found, err := engine.ProductionPublicationClosure(ctx, tx, runID)
	if err != nil || !found {
		return nil, err
	}
	out := &taskRecordClosure{}
	if !answer.HasProposal {
		return out, nil
	}
	instance, err := tx.GetProposalInstance(ctx, answer.InstanceID)
	if err != nil {
		return nil, err
	}
	if instance.Proposal.Kind != domain.EffectSourceIssueClosure || instance.Proposal.ClosureProposal == nil {
		return nil, fmt.Errorf("closure instance %q has kind %q: %w",
			answer.InstanceID, instance.Proposal.Kind, domain.ErrParentKeyMismatch)
	}
	origin, provenance := answer.Origin, instance.Proposal.ClosureProposal.Provenance
	out.Origin, out.Provenance = &origin, &provenance
	if origin == domain.ClosureFlagOriginDaemonFallback && answer.Reason != "" {
		cause := answer.Reason
		out.FallbackCause = &cause
	}
	return out, nil
}

// readTaskRecordPublication reads the run's last published cycle the way the
// real-run verifier does (readRealRunCheckpoint in internal/integration),
// keeping the history reads so a later policy change cannot hide what was
// published. A run that never published returns nil and no error.
func readTaskRecordPublication(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID,
) (*taskRecordPublication, domain.ReadyItemPRBinding, error) {
	itemID, err := tx.PublishedProductionReadyItemID(ctx, runID)
	if err != nil {
		return nil, domain.ReadyItemPRBinding{}, err
	}
	binding, err := tx.GetReadyItemPRBinding(ctx, itemID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, domain.ReadyItemPRBinding{}, nil
	}
	if err != nil {
		return nil, domain.ReadyItemPRBinding{}, err
	}
	ready, err := tx.GetAttentionItemRecord(ctx, itemID)
	if err != nil {
		return nil, domain.ReadyItemPRBinding{}, err
	}
	export, err := tx.GetExecutionExportRecord(ctx, binding.ProducingInvocationID)
	if err != nil {
		return nil, domain.ReadyItemPRBinding{}, err
	}
	entry, err := tx.GetInbox(ctx, publicationrecord.OutcomeKey(binding.PublicationIdentity))
	if err != nil {
		return nil, domain.ReadyItemPRBinding{}, err
	}
	if entry.Kind != publicationrecord.IntentKindOutcome {
		return nil, domain.ReadyItemPRBinding{}, fmt.Errorf(
			"publication outcome row has kind %q: %w", entry.Kind, domain.ErrParentKeyMismatch)
	}
	outcome, err := publicationrecord.DecodeOutcome(entry.Payload)
	if err != nil {
		return nil, domain.ReadyItemPRBinding{}, err
	}
	return &taskRecordPublication{
		ReadyItemID: itemID, ExportHeadSHA: export.HeadSHA,
		EvidenceSnapshotPresent: len(ready.EvidenceSnapshot) > 0,
		Outcome: taskRecordPublicationOutcome{
			Repo: outcome.Repo, BaseRef: outcome.BaseRef, HeadSHA: outcome.HeadSHA,
			PRNumber: outcome.PRNumber, EvidenceEligible: outcome.EvidenceEligible,
		},
	}, binding, nil
}

// readTaskRecordCompletion reads the run's work-unit completion and binds it
// to the published pull request, as the verifier's
// realRunCompletedCheckpoint does: a completion of some other pull request,
// or a ready binding of some other run, is a contradiction, not this run's
// done fact. No declaration or no completion is nil and no error.
func readTaskRecordCompletion(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, ready domain.ReadyItemPRBinding,
) (*taskRecordCompletion, error) {
	if ready.RunID != runID {
		return nil, fmt.Errorf("published ready binding belongs to run %s, not %s: %w",
			ready.RunID, runID, domain.ErrParentKeyMismatch)
	}
	declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	completion, err := tx.GetWorkUnitCompletion(ctx, declaration.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	binding, err := tx.EffectiveWorkUnitPRBinding(ctx, declaration.ID)
	if err != nil {
		return nil, err
	}
	covers, err := tx.WorkUnitBindingCovers(ctx, binding, ready.HeadSHA)
	if err != nil {
		return nil, err
	}
	if binding.Repo != ready.Repo || binding.RepositoryID != ready.RepositoryID ||
		binding.PRNumber != ready.PRNumber || binding.BaseRef != ready.BaseRef || !covers {
		return nil, fmt.Errorf("completed work-unit binding disagrees with the published ready resource: %w",
			domain.ErrParentKeyMismatch)
	}
	return &taskRecordCompletion{
		Criterion: completion.Criterion, PRNumber: completion.PRNumber,
		MergeCommitSHA: completion.MergeCommitSHA, BoundIssue: completion.BoundIssue,
		RecordedAt: completion.RecordedAt,
	}, nil
}

// readTaskRecordRebaseProofs lists the run's work-unit rebase proofs. A
// proof of some other pull request is a contradiction, as a completion of one
// is. No declaration is nil and no error.
func readTaskRecordRebaseProofs(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, ready domain.ReadyItemPRBinding,
) ([]taskRecordRebaseProof, error) {
	declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	proofs, err := tx.ListWorkUnitRebaseProofs(ctx, declaration.ID)
	if err != nil {
		return nil, err
	}
	var out []taskRecordRebaseProof
	for _, p := range proofs {
		if p.RepositoryID != ready.RepositoryID || p.PRNumber != ready.PRNumber {
			return nil, fmt.Errorf("rebase proof of %s names pull request %d, not the published %d: %w",
				p.ProvenHeadSHA, p.PRNumber, ready.PRNumber, domain.ErrParentKeyMismatch)
		}
		out = append(out, taskRecordRebaseProof{
			ReviewedBaseSHA: p.ReviewedBaseSHA, ReviewedHeadSHA: p.ReviewedHeadSHA,
			ProvenHeadSHA: p.ProvenHeadSHA, Proven: p.Proven, Detail: p.Detail, RecordedAt: p.RecordedAt,
		})
	}
	return out, nil
}

func projectTaskRecordAdmission(admission domain.ExecutionAdmission) taskRecordAdmission {
	out := taskRecordAdmission{
		ID: admission.ID, InvocationID: admission.InvocationID,
		StageID: admission.StageID, AttemptID: admission.AttemptID, AdmittedAt: admission.AdmittedAt,
		Backend:       admission.Backend,
		OperatingMode: admission.OperatingMode, CredentialMode: admission.CredentialMode,
		EgressProfile: admission.EgressProfile, ImageRef: admission.ImageRef, Base: admission.Base,
		SpecDigest: admission.SpecDigest, PolicyDigest: admission.PolicyDigest, InputDigest: admission.InputDigest,
		TrustProfileDigest: admission.TrustProfileDigest,
	}
	if binding := admission.AgentBinding; binding != nil {
		agent := projectTaskRecordAgent(*binding)
		out.Agent = &agent
	}
	return out
}

func projectTaskRecordAgent(binding domain.AdmissionAgentBinding) taskRecordAgent {
	return taskRecordAgent{
		AgentDigest: binding.AgentDigest, LaunchDigest: binding.LaunchDigest,
		TreatmentDigest: binding.TreatmentDigest, LineupRevision: binding.LineupRevision,
		RouteModelID:         optionalString(binding.RouteModelID),
		EnrollmentID:         optionalString(binding.EnrollmentID),
		EnrollmentGeneration: binding.EnrollmentGeneration,
		RequestedEffort:      optionalString(binding.RequestedEffort),
		NativeEffort:         optionalString(binding.NativeEffort),
		SelectionSource:      optionalString(binding.SelectionSource),
		SelectionRecordID:    optionalString(binding.SelectionRecordID),
		SelectionDigest:      optionalString(binding.SelectionDigest),
		SelectionModelID:     optionalString(binding.SelectionModelID),
		SelectionEffort:      optionalString(binding.SelectionEffort),
		HarnessClient:        optionalString(binding.HarnessClient),
		LineageGroup:         optionalString(binding.LineageGroup),
	}
}

func projectTaskRecordTaskLines(lines []domain.TaskLine) []taskRecordTaskLine {
	out := make([]taskRecordTaskLine, 0, len(lines))
	for _, line := range lines {
		out = append(out, taskRecordTaskLine{
			ID: line.ID, Role: line.Role, Version: line.Version, PredecessorID: line.PredecessorID,
			Agent: optionalString(line.Agent), Selection: line.Selection, Source: line.Source,
			SetBy: line.SetBy, SetAt: line.SetAt, Provenance: line.Provenance, Cleared: line.Cleared,
		})
	}
	return out
}

// optionalString renders an empty value as null.
func optionalString[T ~string](value T) *T {
	if value == "" {
		return nil
	}
	return &value
}

// readTaskRecordItems returns every attention item that belongs to the task,
// open or closed, in item-id order. The store has no read of items by task,
// so this filters the whole list. ListAttentionItemRows re-runs every
// reconstruction gate on each row and reports a refused row in place, so one
// refused row, this task's or another's, hides no other item. The error is
// the enumeration's own failure.
func readTaskRecordItems(
	ctx context.Context, tx *store.ReadTx, id domain.TaskID, runs []taskRecordRun,
) (items []taskRecordItem, unattributed int, err error) {
	stored, err := tx.ListAttentionItemRows(ctx)
	if err != nil {
		return nil, 0, err
	}
	deliveries, err := tx.ListAttentionDeliveries(ctx)
	if err != nil {
		return nil, 0, err
	}
	deliveriesByItem := make(map[domain.ItemID][]taskRecordDelivery)
	for _, delivery := range deliveries {
		d := delivery.Value
		deliveriesByItem[d.ItemID] = append(deliveriesByItem[d.ItemID], taskRecordDelivery{
			DeviceID: d.DeviceID, Channel: d.Channel, Attempt: d.Attempt, Status: d.Status,
			SubmittedAt: d.SubmittedAt, ChannelAcceptedAt: d.ChannelAcceptedAt, OpenedAt: d.OpenedAt,
		})
	}
	// A run's closure_cards already place a refused closure card in this
	// task, with its error, so it is not counted as unattributed.
	closureCards := make(map[domain.ItemID]bool)
	for _, run := range runs {
		for _, card := range run.ClosureCards {
			closureCards[card.ItemID] = true
		}
	}
	items = []taskRecordItem{}
	for _, row := range stored {
		// A refused row's subject columns are unverified; they only route
		// its id and error to this record, and nothing else of it is read.
		if !taskRecordOwnsItem(row.ID, row.SubjectTaskID, row.SubjectRunID, id, runs) {
			if row.Err != nil && !closureCards[row.ID] {
				unattributed++
			}
			continue
		}
		if row.Err != nil {
			items = append(items, taskRecordItem{ID: row.ID, Error: newTaskRecordError(row.Err)})
			continue
		}
		item := row.Item
		commands, err := tx.ListCommandsForItem(ctx, item.ID)
		if err != nil {
			return nil, 0, err
		}
		out := taskRecordItem{
			ID: item.ID, Type: &item.Type, Status: &item.Status, RunID: item.Subject.RunID,
			CreatedAt: item.CreatedAt, DecidedAt: item.DecidedAt, Conclusion: item.Conclusion,
			HealthDiagnostic: item.HealthDiagnostic, ExecutionFailure: item.ExecutionFailure,
			InterpretationFailure: item.InterpretationFailure, PublishBlock: item.PublishBlock,
			BlockedOn:       item.BlockedOn,
			ConversationID:  item.ConversationID,
			AlternateAgents: append([]domain.AlternateAgentOffer{}, item.AlternateAgents...),
			Commands:        make([]taskRecordCommand, 0, len(commands)),
			Deliveries:      append([]taskRecordDelivery{}, deliveriesByItem[item.ID]...),
		}
		for _, command := range commands {
			out.Commands = append(out.Commands, taskRecordCommand{
				CommandID: command.CommandID, Action: command.Action, DeviceID: command.DeviceID,
			})
		}
		items = append(items, out)
	}
	return items, unattributed, nil
}

// taskRecordOwnsItem reports whether an item belongs to the task: its
// subject names the task or one of its runs, or it is the writer-stall or
// stalled-recovery notice of one of the task's invocations. Both notices have
// the system as their subject, so only the id ties one to an invocation; the
// invocation ids come from the run's admissions and observations, whichever
// were read.
func taskRecordOwnsItem(
	itemID domain.ItemID, subjectTaskID *domain.TaskID, subjectRunID *domain.RunID,
	id domain.TaskID, runs []taskRecordRun,
) bool {
	if subjectTaskID != nil && *subjectTaskID == id {
		return true
	}
	for _, run := range runs {
		if subjectRunID != nil && *subjectRunID == run.RunID {
			return true
		}
		for _, admission := range run.Admissions {
			if isInvocationNotice(itemID, admission.InvocationID) {
				return true
			}
		}
		for _, invocation := range run.Invocations {
			if isInvocationNotice(itemID, invocation.InvocationID) {
				return true
			}
		}
	}
	return false
}

// isInvocationNotice reports whether itemID is a system-subject notice filed
// for exactly this invocation.
func isInvocationNotice(itemID domain.ItemID, id domain.InvocationID) bool {
	return daemoncompose.IsInvocationStallNotice(string(itemID), id) ||
		daemoncompose.IsStageRecoveryNotice(string(itemID), id)
}

// countTaskRecordItems counts the items that were read by type, listing
// every type so a zero is explicit, and health notices by code, listing only
// the codes that occur. A refused item has no type to count; it shows in the
// items list with its error.
func countTaskRecordItems(items []taskRecordItem) ([]taskRecordTypeCount, []taskRecordCodeCount) {
	byType := make([]taskRecordTypeCount, len(domain.AllAttentionTypes))
	for index, attentionType := range domain.AllAttentionTypes {
		byType[index].Type = attentionType
	}
	byCode := []taskRecordCodeCount{}
	for _, item := range items {
		if item.Type == nil {
			continue
		}
		if index := slices.Index(domain.AllAttentionTypes, *item.Type); index >= 0 {
			byType[index].Count++
		}
		if item.HealthDiagnostic == nil {
			continue
		}
		code := item.HealthDiagnostic.Code
		index := slices.IndexFunc(byCode, func(c taskRecordCodeCount) bool { return c.Code == code })
		if index < 0 {
			byCode = append(byCode, taskRecordCodeCount{Code: code})
			index = len(byCode) - 1
		}
		byCode[index].Count++
	}
	slices.SortFunc(byCode, func(a, b taskRecordCodeCount) int { return cmp.Compare(a.Code, b.Code) })
	return byType, byCode
}
