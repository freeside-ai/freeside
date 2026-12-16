package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const systemHealthVersion = "freeside-system-health-v1"

type systemHealth struct {
	Version        string                   `json:"version"`
	AsOfRevision   int64                    `json:"as_of_revision"`
	AsOf           time.Time                `json:"as_of"`
	OperatorStop   *systemHealthStop        `json:"operator_stop"`
	AdmissionError *taskRecordError         `json:"admission_error"`
	Items          []systemHealthItem       `json:"items"`
	RefusedRows    []systemHealthRefusedRow `json:"refused_rows"`
}

type systemHealthStop struct {
	CommandID  *string   `json:"command_id"`
	Reason     string    `json:"reason"`
	OccurredAt time.Time `json:"occurred_at"`
}

type systemHealthItem struct {
	ID                domain.ItemID                `json:"id"`
	ProjectID         domain.ProjectID             `json:"project_id"`
	Subject           domain.Subject               `json:"subject"`
	Posture           domain.HealthPosture         `json:"posture"`
	HealthDiagnostic  *domain.HealthDiagnostic     `json:"health_diagnostic"`
	RequestedDecision []domain.Action              `json:"requested_decision"`
	CreatedAt         *time.Time                   `json:"created_at"`
	Supersession      *domain.BlockingSupersession `json:"supersession"`
	Admission         *systemHealthAdmission       `json:"admission"`
	HoldReason        *string                      `json:"hold_reason"`
	AdmissionError    *taskRecordError             `json:"admission_error"`
}

type systemHealthRefusedRow struct {
	ID    domain.ItemID    `json:"id"`
	Error *taskRecordError `json:"error"`
}

type systemHealthAdmission string

const (
	systemHealthHolds          systemHealthAdmission = "holds"
	systemHealthAdvisory       systemHealthAdmission = "advisory"
	systemHealthSuperseded     systemHealthAdmission = "superseded"
	systemHealthWorkflowClosed systemHealthAdmission = "workflow_closed"
)

var allSystemHealthAdmissions = []systemHealthAdmission{
	systemHealthHolds, systemHealthAdvisory, systemHealthSuperseded, systemHealthWorkflowClosed,
}

func (a systemHealthAdmission) valid() bool {
	switch a {
	case systemHealthHolds, systemHealthAdvisory, systemHealthSuperseded, systemHealthWorkflowClosed:
		return true
	default:
		return false
	}
}

func (h systemHealth) hasErrorKind(kind taskRecordErrorKind) bool {
	for _, row := range h.RefusedRows {
		if row.Error.Kind == kind {
			return true
		}
	}
	return false
}

func readSystemHealthFrom(ctx context.Context, st *store.Store) (systemHealth, error) {
	var health systemHealth
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		health, err = readSystemHealth(ctx, tx, time.Now().UTC())
		return err
	})
	return health, err
}

func readSystemHealth(ctx context.Context, tx *store.ReadTx, asOf time.Time) (systemHealth, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return systemHealth{}, err
	}
	rows, err := tx.ListAttentionItemRows(ctx)
	if err != nil {
		return systemHealth{}, err
	}
	health := systemHealth{
		Version: systemHealthVersion, AsOfRevision: state.Revision, AsOf: asOf,
		Items: []systemHealthItem{}, RefusedRows: []systemHealthRefusedRow{},
	}
	gate, gateErr := tx.UnattendedOperationGate(ctx)
	if gateErr != nil {
		health.AdmissionError = newTaskRecordError(gateErr)
	} else if stop := gate.OperatorStop; stop != nil {
		health.OperatorStop = &systemHealthStop{CommandID: stop.CommandID, Reason: stop.Reason, OccurredAt: stop.OccurredAt}
	}
	for _, row := range rows {
		if row.Err != nil {
			health.RefusedRows = append(health.RefusedRows, systemHealthRefusedRow{ID: row.ID, Error: newTaskRecordError(row.Err)})
			continue
		}
		item := *row.Item
		if item.Type != domain.AttentionSystemHealth || item.Status != domain.StatusOpen {
			continue
		}
		out := systemHealthItem{
			ID: item.ID, ProjectID: item.ProjectID, Subject: item.Subject, Posture: *item.Posture,
			HealthDiagnostic: item.HealthDiagnostic, RequestedDecision: item.RequestedDecision,
			CreatedAt: item.CreatedAt, Supersession: item.BlockingSupersession,
		}
		if gateErr == nil {
			admission, reason, err := classifySystemHealthItem(gate, item, func() error {
				return tx.RequireItemWorkflowOpen(ctx, item)
			})
			if err != nil {
				out.AdmissionError = newTaskRecordError(err)
			} else {
				out.Admission, out.HoldReason = &admission, reason
			}
		}
		health.Items = append(health.Items, out)
	}
	return health, nil
}

var errSystemHealthUnexplained = errors.New("blocking item in an open workflow with no supersession, but the gate does not list it")

func classifySystemHealthItem(
	gate domain.UnattendedOperationGate, item domain.AttentionItem, workflowOpen func() error,
) (systemHealthAdmission, *string, error) {
	for _, blocking := range gate.Blocking {
		if blocking.Item.ID == item.ID {
			reason := blocking.Err.Error()
			if notice, ok := daemoncompose.JanitorMintHoldRetryNotice(item); ok {
				reason += " " + notice
			}
			if notice, ok := daemoncompose.ContainerCLIRecheckNotice(item); ok {
				reason += " " + notice
			}
			return systemHealthHolds, &reason, nil
		}
	}
	if *item.Posture == domain.HealthPostureAdvisory {
		return systemHealthAdvisory, nil, nil
	}
	switch err := workflowOpen(); {
	case errors.Is(err, store.ErrTaskWorkflowClosed):
		return systemHealthWorkflowClosed, nil, nil
	case err != nil:
		return "", nil, err
	}
	if item.BlockingSupersession != nil {
		return systemHealthSuperseded, nil, nil
	}
	return "", nil, fmt.Errorf("item %q: %w", item.ID, errSystemHealthUnexplained)
}
