package signet

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type RefreshUsagePayload struct {
	Pool domain.UsagePoolID `json:"pool"`
}

type ReassignCollectorPayload struct {
	Pool         domain.UsagePoolID        `json:"pool"`
	EnrollmentID domain.ClientEnrollmentID `json:"enrollment_id"`
}

type ChangeTaskLinePayload struct {
	TaskID    domain.TaskID             `json:"task_id"`
	Role      domain.RoleName           `json:"role"`
	Selection *domain.TaskLineSelection `json:"selection"`
}

type SetRoutingPolicyPayload struct {
	Roles             []RoutingPolicyRoleInput `json:"roles"`
	DrainFirstAccount *domain.UsagePoolID      `json:"drain_first_account"`
	ExpectedRevision  *int                     `json:"expected_revision"`
}

type RoutingPolicyRoleInput struct {
	Role        domain.RoleName             `json:"role"`
	Enrollments []domain.ClientEnrollmentID `json:"enrollments"`
}

type MoveParkedTaskPayload struct {
	TaskID domain.TaskID         `json:"task_id"`
	Choice *AlternateAgentChoice `json:"choice"`
}

var ErrInvalidOperatorCommandPayload = errors.New("operator command payload is invalid")

var ErrUsageOperationUnavailable = errors.New("usage operation is not available")

var ErrOperatorSettingUnavailable = errors.New("operator setting is not available")

type UsageOperator interface {
	RefreshUsage(ctx context.Context, tx *store.WriteTx, pool domain.UsagePoolID, now time.Time) (after func(), err error)
	ReassignCollector(
		ctx context.Context, tx *store.WriteTx, pool domain.UsagePoolID, collector domain.ClientEnrollmentID, now time.Time,
	) (after func(), err error)
}

type TaskLineChange struct {
	TaskID    domain.TaskID
	Role      domain.RoleName
	Selection *domain.TaskLineSelection
	Clear     bool
	Source    domain.TaskLineSource
}

type TaskLineChangeOutcome struct {
	Recorded bool
	Line     *domain.TaskLine
}

type TaskLineChanger func(ctx context.Context, tx *store.WriteTx, change TaskLineChange, now time.Time) (TaskLineChangeOutcome, error)

type RoutingPolicyChange struct {
	Roles             []domain.RoutingPolicyRole
	DrainFirstAccount *domain.UsagePoolID
	Source            domain.RoutingPolicySource
	SetBy             string
}

type RoutingPolicyOutcome struct {
	Recorded bool
	Policy   domain.RoutingPolicy
}

type RoutingPolicySetter func(ctx context.Context, tx *store.WriteTx, change RoutingPolicyChange, now time.Time) (RoutingPolicyOutcome, error)

type ParkedTaskMover func(
	ctx context.Context, tx *store.WriteTx, request domain.ParkedTaskMoveRequest, now time.Time,
) (domain.ParkedTaskMoveReceipt, error)

type AlternateAgentRetrier func(
	ctx context.Context, tx *store.WriteTx, command domain.Command, item domain.AttentionItem, now time.Time,
) (domain.AlternateAgentRetry, error)

func WithParkedTaskMover(mover ParkedTaskMover) Option {
	return func(s *Service) { s.parkedTaskMover = mover }
}

func WithAlternateAgentRetrier(retrier AlternateAgentRetrier) Option {
	return func(s *Service) { s.alternateAgentRetrier = retrier }
}

func WithUsageOperator(operator UsageOperator) Option {
	return func(s *Service) { s.usageOperator = operator }
}

func WithTaskLineChanger(changer TaskLineChanger) Option {
	return func(s *Service) { s.taskLineChanger = changer }
}

func WithRoutingPolicySetter(setter RoutingPolicySetter) Option {
	return func(s *Service) { s.routingPolicySetter = setter }
}

type TaskLineChangeRejectionError struct {
	Reason          string       `json:"reason"`
	ReplacementTask TaskSnapshot `json:"replacement_task"`
	SyncEpoch       string       `json:"sync_epoch"`
}

func (*TaskLineChangeRejectionError) Error() string { return "an attempt of the role is running" }

type RoutingPolicyRejectionError struct {
	CurrentPolicy *RoutingPolicyWire `json:"current_policy"`
}

func (*RoutingPolicyRejectionError) Error() string { return "the routing policy changed" }

func (in ClientCommand) operatorArmOnly() bool {
	set := 0
	for _, arm := range []any{
		in.Payload, in.StopTask, in.CompleteTask, in.DeleteTask, in.SubmitTask,
		in.RefreshUsage, in.SetPoolLimit, in.ReassignCollector, in.ChangeTaskLine, in.SetRoutingPolicy, in.MoveParkedTask,
		in.SetWorkflowPolicy, in.SendWriterMessage, in.ControlAutomation,
	} {
		if !reflect.ValueOf(arm).IsZero() {
			set++
		}
	}
	return in.ExpectedEntityVersion == 0 && set <= 1
}

func (s *Service) commitReceipt(
	ctx context.Context, in ClientCommand,
	same func(domain.CommandReceipt) bool,
	apply func(*store.WriteTx, time.Time) (domain.CommandReceipt, error),
) (CommandResult, error) {
	var result CommandResult
	err := s.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := gateActiveCommandSender(ctx, &tx.ReadTx, in.DeviceID, in.Kind); err != nil {
			return err
		}
		if old, snap, err := tx.GetCommandReceipt(ctx, in.CommandID); err == nil {
			if !same(old) {
				return fmt.Errorf("command %q: %w", in.CommandID, store.ErrImmutableConflict)
			}
			result = CommandResult{Receipt: &old, Revision: snap.AsOfRevision}
			return errReplay
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := tx.RequireCommandIDFree(ctx, in.CommandID); err != nil {
			return err
		}
		receipt, err := apply(tx, s.now().UTC())
		if err != nil {
			return err
		}
		snap, err := tx.RecordCommandReceipt(ctx, receipt)
		if err != nil {
			return err
		}
		result = CommandResult{Receipt: &receipt, Revision: snap.AsOfRevision}
		return nil
	})
	if err != nil && !errors.Is(err, errReplay) {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, err)
	}
	return result, nil
}

func (s *Service) refreshUsage(ctx context.Context, in ClientCommand) (CommandResult, error) {
	request := domain.UsageRefreshRequest{
		CommandIdentity: domain.CommandIdentity{CommandID: in.CommandID, DeviceID: in.DeviceID},
		Pool:            in.RefreshUsage.Pool,
	}
	if !in.operatorArmOnly() || request.Pool == "" {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrInvalidOperatorCommandPayload)
	}
	var after func()
	result, err := s.commitReceipt(ctx, in,
		func(old domain.CommandReceipt) bool {
			return old.UsageRefresh != nil && old.UsageRefresh.UsageRefreshRequest == request
		},
		func(tx *store.WriteTx, now time.Time) (domain.CommandReceipt, error) {
			if _, err := tx.GetUsagePool(ctx, request.Pool); err != nil {
				return domain.CommandReceipt{}, err
			}
			if s.usageOperator == nil {
				return domain.CommandReceipt{}, ErrUsageOperationUnavailable
			}
			var err error
			if after, err = s.usageOperator.RefreshUsage(ctx, tx, request.Pool, now); err != nil {
				return domain.CommandReceipt{}, err
			}
			return domain.CommandReceipt{UsageRefresh: &domain.UsageRefreshReceipt{
				UsageRefreshRequest: request, RequestedAt: now,
			}}, nil
		})
	runAfterCommit(err, after)
	return result, err
}

func runAfterCommit(err error, after func()) {
	if err == nil && after != nil {
		after()
	}
}

func (s *Service) reassignCollector(ctx context.Context, in ClientCommand) (CommandResult, error) {
	request := domain.CollectorReassignmentRequest{
		CommandIdentity: domain.CommandIdentity{CommandID: in.CommandID, DeviceID: in.DeviceID},
		Pool:            in.ReassignCollector.Pool, Collector: in.ReassignCollector.EnrollmentID,
	}
	if !in.operatorArmOnly() || request.Pool == "" || request.Collector == "" {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrInvalidOperatorCommandPayload)
	}
	var after func()
	result, err := s.commitReceipt(ctx, in,
		func(old domain.CommandReceipt) bool {
			return old.CollectorReassignment != nil && old.CollectorReassignment.CollectorReassignmentRequest == request
		},
		func(tx *store.WriteTx, now time.Time) (domain.CommandReceipt, error) {
			if _, err := tx.GetUsagePool(ctx, request.Pool); err != nil {
				return domain.CommandReceipt{}, err
			}
			if err := tx.RequireEnrollmentOnPool(ctx, request.Pool, request.Collector); err != nil {
				return domain.CommandReceipt{}, err
			}
			if s.usageOperator == nil {
				return domain.CommandReceipt{}, ErrUsageOperationUnavailable
			}
			var err error
			if after, err = s.usageOperator.ReassignCollector(ctx, tx, request.Pool, request.Collector, now); err != nil {
				return domain.CommandReceipt{}, err
			}
			return domain.CommandReceipt{CollectorReassignment: &domain.CollectorReassignmentReceipt{
				CollectorReassignmentRequest: request, RecordedAt: now,
			}}, nil
		})
	runAfterCommit(err, after)
	return result, err
}

func (s *Service) changeTaskLine(ctx context.Context, in ClientCommand) (CommandResult, error) {
	p := in.ChangeTaskLine
	request := domain.TaskLineChangeRequest{
		CommandIdentity: domain.CommandIdentity{CommandID: in.CommandID, DeviceID: in.DeviceID},
		TaskID:          p.TaskID, Role: p.Role, Selection: p.Selection,
	}
	if !in.operatorArmOnly() || p.TaskID == "" {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrInvalidOperatorCommandPayload)
	}
	change := TaskLineChange{
		TaskID: p.TaskID, Role: p.Role, Selection: p.Selection, Clear: p.Selection == nil,
		Source: domain.TaskLineSourceClientLineChange,
	}
	if p.Selection != nil {
		if err := domain.ValidateTaskLineChoices([]domain.TaskLineChoice{{Role: p.Role, Selection: p.Selection}}); err != nil {
			return CommandResult{}, fmt.Errorf("submit command %q: %w: %w", in.CommandID, ErrInvalidOperatorCommandPayload, err)
		}
	} else if !p.Role.TaskLineEligible() {
		return CommandResult{}, fmt.Errorf("submit command %q: %w: %w",
			in.CommandID, ErrInvalidOperatorCommandPayload, domain.ErrTaskLineRoleIneligible)
	}
	return s.commitReceipt(ctx, in,
		func(old domain.CommandReceipt) bool {
			return old.TaskLineChange != nil && old.TaskLineChange.Same(request)
		},
		func(tx *store.WriteTx, now time.Time) (domain.CommandReceipt, error) {
			if s.taskLineChanger == nil {
				return domain.CommandReceipt{}, ErrOperatorSettingUnavailable
			}
			if err := requireVisibleTask(ctx, &tx.ReadTx, p.TaskID); err != nil {
				return domain.CommandReceipt{}, err
			}
			if p.Selection != nil {
				if err := validateLineSelection(ctx, &tx.ReadTx, *p.Selection, "selection"); err != nil {
					return domain.CommandReceipt{}, err
				}
			}
			outcome, err := s.taskLineChanger(ctx, tx, change, now)
			if errors.Is(err, domain.ErrTaskLineRoleRunning) {
				return domain.CommandReceipt{}, s.taskLineRoleRunning(ctx, tx, p.TaskID)
			}
			if err != nil {
				return domain.CommandReceipt{}, err
			}
			line := outcome.Line
			if line != nil && line.Cleared {
				line = nil
			}
			return domain.CommandReceipt{TaskLineChange: &domain.TaskLineChangeReceipt{
				TaskLineChangeRequest: request, Recorded: outcome.Recorded, Line: line,
			}}, nil
		})
}

func (s *Service) taskLineRoleRunning(ctx context.Context, tx *store.WriteTx, id domain.TaskID) error {
	task, err := tx.GetTask(ctx, id)
	if err != nil {
		return err
	}
	state, err := tx.ServerState(ctx)
	if err != nil {
		return err
	}
	snapshot, err := currentTaskSnapshot(ctx, &tx.ReadTx, state, task)
	if err != nil {
		return err
	}
	return &TaskLineChangeRejectionError{Reason: "role_running", ReplacementTask: snapshot, SyncEpoch: state.SyncEpoch}
}

func (s *Service) setRoutingPolicy(ctx context.Context, in ClientCommand) (CommandResult, error) {
	p := in.SetRoutingPolicy
	request := domain.RoutingPolicyChangeRequest{
		CommandIdentity:  domain.CommandIdentity{CommandID: in.CommandID, DeviceID: in.DeviceID},
		ExpectedRevision: p.ExpectedRevision,
	}
	if !in.operatorArmOnly() || p.ExpectedRevision != nil && *p.ExpectedRevision < 1 ||
		p.DrainFirstAccount != nil && *p.DrainFirstAccount == "" {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrInvalidOperatorCommandPayload)
	}
	requested := make([]domain.RoutingPolicyRole, 0, len(p.Roles))
	for _, role := range p.Roles {
		requested = append(requested, domain.RoutingPolicyRole{Role: role.Role, Enrollments: role.Enrollments})
	}
	roles, err := domain.CanonicalRoutingPolicyRoles(requested)
	if err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w: %w", in.CommandID, ErrInvalidOperatorCommandPayload, err)
	}
	return s.commitReceipt(ctx, in,
		func(old domain.CommandReceipt) bool {
			return old.RoutingPolicyChange != nil && old.RoutingPolicyChange.SameRequest(request, roles, p.DrainFirstAccount)
		},
		func(tx *store.WriteTx, now time.Time) (domain.CommandReceipt, error) {
			if s.routingPolicySetter == nil {
				return domain.CommandReceipt{}, ErrOperatorSettingUnavailable
			}
			var current *domain.RoutingPolicy
			switch policy, err := tx.CurrentRoutingPolicy(ctx); {
			case err == nil:
				current = &policy
			case !errors.Is(err, store.ErrNotFound):
				return domain.CommandReceipt{}, err
			}
			if !sameRevision(current, p.ExpectedRevision) {
				rejection := &RoutingPolicyRejectionError{}
				if current != nil {
					rendered := renderRoutingPolicy(*current)
					rejection.CurrentPolicy = &rendered
				}
				return domain.CommandReceipt{}, rejection
			}
			outcome, err := s.routingPolicySetter(ctx, tx, RoutingPolicyChange{
				Roles: roles, DrainFirstAccount: p.DrainFirstAccount,
				Source: domain.RoutingPolicySourceClientSet, SetBy: "device:" + string(in.DeviceID),
			}, now)
			if err != nil {
				return domain.CommandReceipt{}, err
			}
			return domain.CommandReceipt{RoutingPolicyChange: &domain.RoutingPolicyChangeReceipt{
				RoutingPolicyChangeRequest: request, Recorded: outcome.Recorded, Policy: outcome.Policy,
			}}, nil
		})
}

func sameRevision(current *domain.RoutingPolicy, expected *int) bool {
	if current == nil || expected == nil {
		return current == nil && expected == nil
	}
	return current.Revision == *expected
}

func (s *Service) moveParkedTask(ctx context.Context, in ClientCommand) (CommandResult, error) {
	p := in.MoveParkedTask
	if !in.operatorArmOnly() || p.TaskID == "" || p.Choice == nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrInvalidOperatorCommandPayload)
	}
	choice, err := p.Choice.choice()
	if err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w: %w", in.CommandID, ErrInvalidOperatorCommandPayload, err)
	}
	request := domain.ParkedTaskMoveRequest{
		CommandIdentity: domain.CommandIdentity{CommandID: in.CommandID, DeviceID: in.DeviceID},
		TaskID:          p.TaskID, Choice: &choice,
	}
	return s.commitReceipt(ctx, in,
		func(old domain.CommandReceipt) bool {
			return old.ParkedTaskMove != nil && old.ParkedTaskMove.Same(request)
		},
		func(tx *store.WriteTx, now time.Time) (domain.CommandReceipt, error) {
			if s.parkedTaskMover == nil {
				return domain.CommandReceipt{}, ErrOperatorSettingUnavailable
			}
			if _, err := visibleTask(ctx, &tx.ReadTx, request.TaskID); err != nil {
				return domain.CommandReceipt{}, err
			}
			receipt, err := s.parkedTaskMover(ctx, tx, request, now)
			if err != nil {
				return domain.CommandReceipt{}, err
			}
			return domain.CommandReceipt{ParkedTaskMove: &receipt}, nil
		})
}

type SetPoolLimitPayload struct {
	Pool                  domain.UsagePoolID `json:"pool"`
	MaxParallelExecutions *int               `json:"max_parallel_executions,omitempty"`
	MaxCallsPerSite       *int               `json:"max_calls_per_site,omitempty"`
}

func (s *Service) setPoolLimit(ctx context.Context, in ClientCommand) (CommandResult, error) {
	p := in.SetPoolLimit
	if !in.operatorArmOnly() || p.Pool == "" || !domain.ValidPoolLimits(p.MaxParallelExecutions, p.MaxCallsPerSite) {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrInvalidOperatorCommandPayload)
	}
	request := domain.PoolLimitChangeRequest{
		CommandIdentity:                domain.CommandIdentity{CommandID: in.CommandID, DeviceID: in.DeviceID},
		Pool:                           p.Pool,
		RequestedMaxParallelExecutions: p.MaxParallelExecutions,
		RequestedMaxCallsPerSite:       p.MaxCallsPerSite,
	}
	return s.commitReceipt(ctx, in, func(old domain.CommandReceipt) bool {
		return old.PoolLimitChange != nil && reflect.DeepEqual(old.PoolLimitChange.PoolLimitChangeRequest, request)
	}, func(tx *store.WriteTx, now time.Time) (domain.CommandReceipt, error) {
		result, err := tx.SetUsagePoolLimits(ctx, p.Pool, p.MaxParallelExecutions, p.MaxCallsPerSite, now)
		if err != nil {
			return domain.CommandReceipt{}, err
		}
		return domain.CommandReceipt{PoolLimitChange: &domain.PoolLimitChangeReceipt{
			PoolLimitChangeRequest: request, RecordedAt: now, Recorded: result.Recorded,
			PreviousMaxParallelExecutions: result.PreviousMaxParallelExecutions, MaxParallelExecutions: result.MaxParallelExecutions,
			PreviousMaxCallsPerSite: result.PreviousMaxCallsPerSite, MaxCallsPerSite: result.MaxCallsPerSite,
		}}, nil
	})
}
