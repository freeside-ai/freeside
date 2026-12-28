package domain

import (
	"errors"
	"fmt"
	"time"
)

var ErrCommandReceiptArms = errors.New("command receipt must set exactly one arm")

type CommandReceipt struct {
	UsageRefresh          *UsageRefreshReceipt
	CollectorReassignment *CollectorReassignmentReceipt
	PoolLimitChange       *PoolLimitChangeReceipt
	TaskLineChange        *TaskLineChangeReceipt
	RoutingPolicyChange   *RoutingPolicyChangeReceipt
	ParkedTaskMove        *ParkedTaskMoveReceipt
	AutomationControl     *AutomationControlReceipt
	WorkflowPolicyChange  *WorkflowPolicyChangeReceipt
}

func (r CommandReceipt) Kind() CommandKind {
	var kinds []CommandKind
	if r.UsageRefresh != nil {
		kinds = append(kinds, CommandKindRefreshUsage)
	}
	if r.CollectorReassignment != nil {
		kinds = append(kinds, CommandKindReassignCollector)
	}
	if r.PoolLimitChange != nil {
		kinds = append(kinds, CommandKindSetPoolLimit)
	}
	if r.TaskLineChange != nil {
		kinds = append(kinds, CommandKindChangeTaskLine)
	}
	if r.RoutingPolicyChange != nil {
		kinds = append(kinds, CommandKindSetRoutingPolicy)
	}
	if r.ParkedTaskMove != nil {
		kinds = append(kinds, CommandKindMoveParkedTask)
	}
	if r.AutomationControl != nil {
		kinds = append(kinds, CommandKindControlAutomation)
	}
	if r.WorkflowPolicyChange != nil {
		kinds = append(kinds, CommandKindSetWorkflowPolicy)
	}
	if len(kinds) != 1 {
		return ""
	}
	return kinds[0]
}

func (r CommandReceipt) CommandID() string {
	switch r.Kind() {
	case CommandKindRefreshUsage:
		return r.UsageRefresh.CommandID
	case CommandKindReassignCollector:
		return r.CollectorReassignment.CommandID
	case CommandKindSetPoolLimit:
		return r.PoolLimitChange.CommandID
	case CommandKindChangeTaskLine:
		return r.TaskLineChange.CommandID
	case CommandKindSetRoutingPolicy:
		return r.RoutingPolicyChange.CommandID
	case CommandKindMoveParkedTask:
		return r.ParkedTaskMove.CommandID
	case CommandKindControlAutomation:
		return r.AutomationControl.CommandID
	case CommandKindSetWorkflowPolicy:
		return r.WorkflowPolicyChange.CommandID
	case CommandKindDecision, CommandKindSubmitTask, CommandKindStopTask, CommandKindCompleteTask, CommandKindDeleteTask,
		CommandKindSendWriterMessage:
	}
	return ""
}

func (r CommandReceipt) Validate() error {
	switch r.Kind() {
	case CommandKindRefreshUsage:
		return r.UsageRefresh.Validate()
	case CommandKindReassignCollector:
		return r.CollectorReassignment.Validate()
	case CommandKindSetPoolLimit:
		return r.PoolLimitChange.Validate()
	case CommandKindChangeTaskLine:
		return r.TaskLineChange.Validate()
	case CommandKindSetRoutingPolicy:
		return r.RoutingPolicyChange.Validate()
	case CommandKindMoveParkedTask:
		return r.ParkedTaskMove.Validate()
	case CommandKindControlAutomation:
		return r.AutomationControl.Validate()
	case CommandKindSetWorkflowPolicy:
		return r.WorkflowPolicyChange.Validate()
	case CommandKindDecision, CommandKindSubmitTask, CommandKindStopTask, CommandKindCompleteTask, CommandKindDeleteTask,
		CommandKindSendWriterMessage:
	}
	return ErrCommandReceiptArms
}

type CommandIdentity struct {
	CommandID string   `json:"command_id"`
	DeviceID  DeviceID `json:"device_id"`
}

func (c CommandIdentity) validate() error {
	if c.CommandID == "" || c.DeviceID == "" {
		return ErrEmptyID
	}
	return nil
}

type AutomationControlAction string

const (
	PauseAutomation     AutomationControlAction = "pause"
	ResumeAutomation    AutomationControlAction = "resume"
	RevokeAutomation    AutomationControlAction = "revoke"
	ReconcileAutomation AutomationControlAction = "reconcile"
)

var AllAutomationControlActions = []AutomationControlAction{PauseAutomation, ResumeAutomation, RevokeAutomation, ReconcileAutomation}

func (a AutomationControlAction) valid() bool {
	switch a {
	case PauseAutomation, ResumeAutomation, RevokeAutomation, ReconcileAutomation:
		return true
	default:
		return false
	}
}

type AutomationControlRequest struct {
	SyncEpoch       string                  `json:"sync_epoch,case:strict"`
	ProjectID       ProjectID               `json:"project_id,case:strict"`
	RepositoryID    int64                   `json:"repository_id,case:strict"`
	Role            AutomationRole          `json:"role,case:strict"`
	Generation      int64                   `json:"generation,case:strict"`
	ControlRevision int64                   `json:"control_revision,case:strict"`
	Action          AutomationControlAction `json:"action,case:strict"`
}

func (r AutomationControlRequest) Scope() AutomationScope {
	return AutomationScope{Project: r.ProjectID, RepositoryID: r.RepositoryID, Role: r.Role}
}

type AutomationControlReceipt struct {
	CommandIdentity
	AutomationControlRequest
}

func (r AutomationControlReceipt) Validate() error {
	if r.validate() != nil || !automationLine(r.SyncEpoch) || r.Generation < 1 || r.ControlRevision < 1 || !r.Action.valid() {
		return ErrAutomationDenied
	}
	return r.Scope().Validate()
}

type UsageRefreshRequest struct {
	CommandIdentity
	Pool UsagePoolID `json:"pool"`
}

type UsageRefreshReceipt struct {
	UsageRefreshRequest
	RequestedAt time.Time `json:"requested_at"`
}

func (r UsageRefreshReceipt) Validate() error {
	if err := r.validate(); err != nil {
		return fmt.Errorf("usage refresh receipt: %w", err)
	}
	if r.Pool == "" {
		return fmt.Errorf("usage refresh receipt %q pool: %w", r.CommandID, ErrEmptyID)
	}
	if r.RequestedAt.IsZero() {
		return fmt.Errorf("usage refresh receipt %q: %w", r.CommandID, ErrMissingTimestamp)
	}
	return nil
}

type CollectorReassignmentRequest struct {
	CommandIdentity
	Pool      UsagePoolID        `json:"pool"`
	Collector ClientEnrollmentID `json:"collector"`
}

type CollectorReassignmentReceipt struct {
	CollectorReassignmentRequest
	RecordedAt time.Time `json:"recorded_at"`
}

func (r CollectorReassignmentReceipt) Validate() error {
	if err := r.validate(); err != nil {
		return fmt.Errorf("collector reassignment receipt: %w", err)
	}
	if r.Pool == "" || r.Collector == "" {
		return fmt.Errorf("collector reassignment receipt %q: %w", r.CommandID, ErrEmptyID)
	}
	if r.RecordedAt.IsZero() {
		return fmt.Errorf("collector reassignment receipt %q: %w", r.CommandID, ErrMissingTimestamp)
	}
	return nil
}

type TaskLineChangeRequest struct {
	CommandIdentity
	TaskID    TaskID             `json:"task_id"`
	Role      RoleName           `json:"role"`
	Agent     *string            `json:"agent"`
	Selection *TaskLineSelection `json:"selection,omitempty"`
}

func (r TaskLineChangeRequest) Same(other TaskLineChangeRequest) bool {
	sameAgent := (r.Agent == nil) == (other.Agent == nil) && (r.Agent == nil || *r.Agent == *other.Agent)
	sameSelection := (r.Selection == nil) == (other.Selection == nil) &&
		(r.Selection == nil || *r.Selection == *other.Selection)
	return r.CommandIdentity == other.CommandIdentity && r.TaskID == other.TaskID && r.Role == other.Role &&
		sameAgent && sameSelection
}

func (r TaskLineChangeRequest) validate() error {
	if err := r.CommandIdentity.validate(); err != nil {
		return err
	}
	if r.TaskID == "" {
		return fmt.Errorf("task: %w", ErrEmptyID)
	}
	if !r.Role.TaskLineEligible() {
		return ErrTaskLineRoleIneligible
	}
	if r.Agent != nil && !validAgentName(*r.Agent) {
		return fmt.Errorf("role %s agent: %w", r.Role, ErrInvalidAgentName)
	}
	if r.Selection != nil {
		if r.Agent != nil {
			return fmt.Errorf("role %s names an agent and a selection: %w", r.Role, ErrInvalidTaskLineSelection)
		}
		if err := r.Selection.Validate(); err != nil {
			return fmt.Errorf("role %s: %w", r.Role, err)
		}
	}
	return nil
}

type TaskLineChangeReceipt struct {
	TaskLineChangeRequest
	Recorded bool      `json:"recorded"`
	Line     *TaskLine `json:"line"`
}

func (r TaskLineChangeReceipt) Validate() error {
	if err := r.validate(); err != nil {
		return fmt.Errorf("task line change receipt %q: %w", r.CommandID, err)
	}
	if r.Line == nil {
		if r.Agent != nil || r.Selection != nil {
			return fmt.Errorf("task line change receipt %q line: %w", r.CommandID, ErrParentKeyMismatch)
		}
		return nil
	}
	if err := r.Line.Validate(); err != nil {
		return fmt.Errorf("task line change receipt %q line: %w", r.CommandID, err)
	}
	if r.Line.Cleared || r.Line.TaskID != r.TaskID || r.Line.Role != r.Role || !r.lineMatches(*r.Line) {
		return fmt.Errorf("task line change receipt %q line: %w", r.CommandID, ErrParentKeyMismatch)
	}
	if r.Recorded && r.Line.Source != TaskLineSourceClientLineChange {
		return fmt.Errorf("task line change receipt %q line source %q: %w",
			r.CommandID, r.Line.Source, ErrInvalidTaskLineSource)
	}
	return nil
}

func (r TaskLineChangeReceipt) lineMatches(line TaskLine) bool {
	switch {
	case r.Selection != nil:
		return line.Encoding == TaskLineEncodingV2 && line.Selection != nil && *line.Selection == *r.Selection
	case r.Agent != nil:
		return line.Encoding != TaskLineEncodingV1 || line.Agent == *r.Agent
	default:
		return false
	}
}

type RoutingPolicyChangeRequest struct {
	CommandIdentity
	ExpectedRevision *int `json:"expected_revision"`
}

type RoutingPolicyChangeReceipt struct {
	RoutingPolicyChangeRequest
	Recorded bool          `json:"recorded"`
	Policy   RoutingPolicy `json:"policy"`
}

func (r RoutingPolicyChangeReceipt) SameRequest(
	request RoutingPolicyChangeRequest, roles []RoutingPolicyRole, drainFirst *UsagePoolID,
) bool {
	sameExpected := (r.ExpectedRevision == nil) == (request.ExpectedRevision == nil) &&
		(r.ExpectedRevision == nil || *r.ExpectedRevision == *request.ExpectedRevision)
	return r.CommandIdentity == request.CommandIdentity && sameExpected && r.Policy.SameRule(roles, drainFirst)
}

func (r RoutingPolicyChangeReceipt) Validate() error {
	if err := r.validate(); err != nil {
		return fmt.Errorf("routing policy change receipt: %w", err)
	}
	if r.ExpectedRevision != nil && *r.ExpectedRevision < 1 {
		return fmt.Errorf("routing policy change receipt %q expected revision: %w", r.CommandID, ErrNonPositive)
	}
	if err := r.Policy.Validate(); err != nil {
		return fmt.Errorf("routing policy change receipt %q: %w", r.CommandID, err)
	}
	if r.Recorded && r.Policy.Source != RoutingPolicySourceClientSet {
		return fmt.Errorf("routing policy change receipt %q policy source %q: %w",
			r.CommandID, r.Policy.Source, ErrInvalidRoutingPolicySource)
	}
	expected := 0
	if r.ExpectedRevision != nil {
		expected = *r.ExpectedRevision
	}
	if r.Recorded && r.Policy.Revision != expected+1 || !r.Recorded && r.Policy.Revision != expected {
		return fmt.Errorf("routing policy change receipt %q revision %d after %d: %w",
			r.CommandID, r.Policy.Revision, expected, ErrParentKeyMismatch)
	}
	return nil
}

type ParkedTaskMoveRequest struct {
	CommandIdentity
	TaskID    TaskID                `json:"task_id"`
	Choice    *AlternateAgentChoice `json:"choice,omitempty"`
	Agent     string                `json:"agent,omitempty"`
	Selection *TaskLineSelection    `json:"selection,omitempty"`
}

func (r ParkedTaskMoveRequest) validate() error {
	if err := r.CommandIdentity.validate(); err != nil {
		return err
	}
	if r.TaskID == "" {
		return fmt.Errorf("task: %w", ErrEmptyID)
	}
	if r.Choice != nil {
		if r.Agent != "" || r.Selection != nil {
			return fmt.Errorf("choice beside an agent: %w", ErrInvalidTaskLineSelection)
		}
		return r.Choice.Validate()
	}
	if !validAgentName(r.Agent) {
		return fmt.Errorf("agent: %w", ErrInvalidAgentName)
	}
	if r.Selection != nil {
		if err := r.Selection.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func (r ParkedTaskMoveRequest) Same(other ParkedTaskMoveRequest) bool {
	return r.CommandIdentity == other.CommandIdentity && r.TaskID == other.TaskID && r.Agent == other.Agent &&
		samePtr(r.Choice, other.Choice) && samePtr(r.Selection, other.Selection)
}

func samePtr[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

type ParkedTaskMoveReceipt struct {
	ParkedTaskMoveRequest
	Retry AlternateAgentRetry `json:"retry"`
	Lines []TaskLine          `json:"lines"`
}

func (r ParkedTaskMoveReceipt) Validate() error {
	if err := r.validate(); err != nil {
		return fmt.Errorf("parked task move receipt %q: %w", r.CommandID, err)
	}
	if err := r.Retry.Validate(); err != nil {
		return fmt.Errorf("parked task move receipt %q: %w", r.CommandID, err)
	}
	chose := r.Retry.Agent == r.Agent && r.Selection == nil && r.Choice == nil
	switch {
	case r.Retry.Selection != nil && r.Choice != nil:
		chose = r.Choice.Chose(*r.Retry.Selection)
	case r.Retry.Selection != nil:
		chose = r.Selection != nil && *r.Selection == *r.Retry.Selection
	}
	if !r.Retry.ParkedMove() || r.Retry.CommandID != r.CommandID || r.Retry.TaskID != r.TaskID || !chose {
		return fmt.Errorf("parked task move receipt %q retry: %w", r.CommandID, ErrParentKeyMismatch)
	}
	moved := false
	for _, line := range r.Lines {
		if err := line.Validate(); err != nil {
			return fmt.Errorf("parked task move receipt %q line: %w", r.CommandID, err)
		}
		if line.TaskID != r.TaskID || line.Source != TaskLineSourceAlternateAgentMove ||
			line.SetBy != string(r.Retry.ID) {
			return fmt.Errorf("parked task move receipt %q line %s: %w", r.CommandID, line.ID, ErrParentKeyMismatch)
		}
		moved = moved || line.Role == r.Retry.Role && r.movesTo(line)
	}
	if !moved {
		return fmt.Errorf("parked task move receipt %q moves no %s line: %w",
			r.CommandID, r.Retry.Role, ErrParentKeyMismatch)
	}
	return nil
}

func (r ParkedTaskMoveReceipt) movesTo(line TaskLine) bool {
	if r.Retry.Selection != nil {
		return line.Selection != nil && *line.Selection == *r.Retry.Selection
	}
	return line.Encoding == TaskLineEncodingV2 || line.Agent == r.Agent
}

type PoolLimitResult struct {
	Pool                          UsagePoolID `json:"pool"`
	PreviousMaxParallelExecutions int         `json:"previous_max_parallel_executions"`
	MaxParallelExecutions         int         `json:"max_parallel_executions"`
	PreviousMaxCallsPerSite       int         `json:"previous_max_calls_per_site"`
	MaxCallsPerSite               int         `json:"max_calls_per_site"`
	Recorded                      bool        `json:"recorded"`
}

type PoolLimitChangeRequest struct {
	CommandIdentity
	Pool                           UsagePoolID `json:"pool"`
	RequestedMaxParallelExecutions *int        `json:"requested_max_parallel_executions,omitempty"`
	RequestedMaxCallsPerSite       *int        `json:"requested_max_calls_per_site,omitempty"`
}

type PoolLimitChangeReceipt struct {
	PoolLimitChangeRequest
	PreviousMaxParallelExecutions int       `json:"previous_max_parallel_executions"`
	MaxParallelExecutions         int       `json:"max_parallel_executions"`
	PreviousMaxCallsPerSite       int       `json:"previous_max_calls_per_site"`
	MaxCallsPerSite               int       `json:"max_calls_per_site"`
	Recorded                      bool      `json:"recorded"`
	RecordedAt                    time.Time `json:"recorded_at"`
}

func ValidPoolLimits(launches, calls *int) bool {
	return (launches != nil || calls != nil) && (launches == nil || ValidLaunchLimit(*launches)) && (calls == nil || *calls > 0)
}

func (r PoolLimitChangeReceipt) Validate() error {
	if err := r.validate(); err != nil {
		return err
	}
	if r.Pool == "" {
		return ErrEmptyID
	}
	if r.RecordedAt.IsZero() {
		return ErrMissingTimestamp
	}
	launches, calls := r.RequestedMaxParallelExecutions, r.RequestedMaxCallsPerSite
	if !ValidPoolLimits(launches, calls) || !ValidLaunchLimit(r.PreviousMaxParallelExecutions) || r.PreviousMaxCallsPerSite < 1 {
		return ErrNonPositive
	}
	expectedLaunches, expectedCalls := r.PreviousMaxParallelExecutions, r.PreviousMaxCallsPerSite
	if launches != nil {
		expectedLaunches = *launches
	}
	if calls != nil {
		expectedCalls = *calls
	}
	if expectedLaunches != r.MaxParallelExecutions || expectedCalls != r.MaxCallsPerSite ||
		r.Recorded != (r.PreviousMaxParallelExecutions != r.MaxParallelExecutions ||
			r.PreviousMaxCallsPerSite != r.MaxCallsPerSite) {
		return errors.New("inconsistent pool limits")
	}
	return nil
}
