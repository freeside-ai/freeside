package signet

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type SetWorkflowPolicyPayload struct {
	Scope            domain.WorkflowPolicyScope `json:"scope"`
	ProjectID        *domain.ProjectID          `json:"project_id"`
	Key              domain.WorkflowPolicyKey   `json:"key"`
	Value            *string                    `json:"value"`
	ExpectedRevision *int                       `json:"expected_revision"`
}

type WorkflowPolicyChange struct {
	Scope     domain.WorkflowPolicyScope
	ProjectID *domain.ProjectID
	Key       domain.WorkflowPolicyKey
	Value     *string
	SetBy     string
}

type WorkflowPolicyOutcome struct {
	Recorded bool
	Revision int
}

type WorkflowPolicySetter func(
	ctx context.Context, tx *store.WriteTx, change WorkflowPolicyChange, now time.Time,
) (WorkflowPolicyOutcome, error)

func WithWorkflowPolicySetter(setter WorkflowPolicySetter) Option {
	return func(s *Service) { s.workflowPolicySetter = setter }
}

type WorkflowPolicyRejectionError struct {
	CurrentWorkflowPolicy WorkflowPolicySnapshot `json:"current_workflow_policy"`
}

func (*WorkflowPolicyRejectionError) Error() string { return "the workflow policy changed" }

type WorkflowPolicySnapshot struct {
	AsOfRevision int64                       `json:"as_of_revision"`
	Revision     int                         `json:"revision"`
	General      []WorkflowPolicySettingWire `json:"general"`
	Projects     []WorkflowPolicyProjectWire `json:"projects"`
}

type WorkflowPolicyProjectWire struct {
	ProjectID domain.ProjectID            `json:"project_id"`
	Settings  []WorkflowPolicySettingWire `json:"settings"`
}

type WorkflowPolicySettingWire struct {
	Key    domain.WorkflowPolicyKey    `json:"key"`
	Value  string                      `json:"value"`
	Origin domain.WorkflowPolicyOrigin `json:"origin"`
	SetBy  *string                     `json:"set_by"`
	SetAt  *time.Time                  `json:"set_at"`
}

func renderWorkflowPolicySetting(setting domain.WorkflowPolicySetting) WorkflowPolicySettingWire {
	wire := WorkflowPolicySettingWire{Key: setting.Key, Value: setting.Value, Origin: setting.Origin}
	if setting.Revision != nil {
		wire.SetBy = &setting.Revision.SetBy
		wire.SetAt = &setting.Revision.SetAt
	}
	return wire
}

func (s *Service) workflowPolicySnapshot(
	ctx context.Context, tx *store.ReadTx, asOfRevision int64,
) (WorkflowPolicySnapshot, error) {
	layers, err := tx.WorkflowPolicyLayers(ctx)
	if err != nil {
		return WorkflowPolicySnapshot{}, err
	}
	return renderWorkflowPolicy(layers, s.servedProjects, asOfRevision), nil
}

func renderWorkflowPolicy(
	layers domain.WorkflowPolicyLayers, projects []domain.ProjectID, asOfRevision int64,
) WorkflowPolicySnapshot {
	snapshot := WorkflowPolicySnapshot{
		AsOfRevision: asOfRevision, Revision: layers.Revision(),
		General:  make([]WorkflowPolicySettingWire, 0, len(domain.AllWorkflowPolicyKeys)),
		Projects: make([]WorkflowPolicyProjectWire, 0, len(projects)),
	}
	for _, key := range domain.AllWorkflowPolicyKeys {
		snapshot.General = append(snapshot.General, renderWorkflowPolicySetting(layers.GeneralSetting(key)))
	}
	for _, project := range projects {
		wire := WorkflowPolicyProjectWire{
			ProjectID: project, Settings: make([]WorkflowPolicySettingWire, 0, len(domain.AllWorkflowPolicyKeys)),
		}
		for _, key := range domain.AllWorkflowPolicyKeys {
			wire.Settings = append(wire.Settings, renderWorkflowPolicySetting(layers.ProjectSetting(project, key)))
		}
		snapshot.Projects = append(snapshot.Projects, wire)
	}
	return snapshot
}

func (s *Service) setWorkflowPolicy(ctx context.Context, in ClientCommand) (CommandResult, error) {
	p := in.SetWorkflowPolicy
	request := domain.WorkflowPolicyChangeRequest{
		CommandIdentity: domain.CommandIdentity{CommandID: in.CommandID, DeviceID: in.DeviceID},
		Scope:           p.Scope, ProjectID: p.ProjectID, Key: p.Key, Value: p.Value,
		ExpectedRevision: p.ExpectedRevision,
	}
	if !in.operatorArmOnly() {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrInvalidOperatorCommandPayload)
	}
	if err := request.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w: %w", in.CommandID, ErrInvalidOperatorCommandPayload, err)
	}
	return s.commitReceipt(ctx, in,
		func(old domain.CommandReceipt) bool {
			return old.WorkflowPolicyChange != nil && old.WorkflowPolicyChange.Same(request)
		},
		func(tx *store.WriteTx, now time.Time) (domain.CommandReceipt, error) {
			if s.workflowPolicySetter == nil {
				return domain.CommandReceipt{}, ErrOperatorSettingUnavailable
			}
			if p.ProjectID != nil && !slices.Contains(s.servedProjects, *p.ProjectID) {
				return domain.CommandReceipt{}, domain.ErrWorkflowPolicyProjectUnserved
			}
			layers, err := tx.WorkflowPolicyLayers(ctx)
			if err != nil {
				return domain.CommandReceipt{}, err
			}
			expected := 0
			if p.ExpectedRevision != nil {
				expected = *p.ExpectedRevision
			}
			if layers.Revision() != expected {
				return domain.CommandReceipt{}, s.workflowPolicyChanged(ctx, tx)
			}
			outcome, err := s.workflowPolicySetter(ctx, tx, WorkflowPolicyChange{
				Scope: p.Scope, ProjectID: p.ProjectID, Key: p.Key, Value: p.Value,
				SetBy: "device:" + string(in.DeviceID),
			}, now)
			if err != nil {
				return domain.CommandReceipt{}, err
			}
			return domain.CommandReceipt{WorkflowPolicyChange: &domain.WorkflowPolicyChangeReceipt{
				WorkflowPolicyChangeRequest: request, Recorded: outcome.Recorded, Revision: outcome.Revision,
			}}, nil
		})
}

func (s *Service) workflowPolicyChanged(ctx context.Context, tx *store.WriteTx) error {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return err
	}
	snapshot, err := s.workflowPolicySnapshot(ctx, &tx.ReadTx, state.Revision)
	if err != nil {
		return err
	}
	return &WorkflowPolicyRejectionError{CurrentWorkflowPolicy: snapshot}
}
