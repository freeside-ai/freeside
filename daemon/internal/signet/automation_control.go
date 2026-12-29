package signet

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type AutomationOperator interface {
	Authorized(ctx context.Context, tx *store.ReadTx, device domain.DeviceID, holder domain.AutomationHolder,
		revision int64, snapshot domain.Digest, action domain.AutomationControlAction, now time.Time) (bool, error)
	Record(ctx context.Context, tx *store.InternalTx, receipt domain.AutomationControlReceipt,
		attempts []domain.Digest, now time.Time) error
}

func WithAutomationOperator(op AutomationOperator) Option {
	return func(s *Service) { s.automationOperator = op }
}

type automationConflict struct {
	Message string           `json:"message"`
	Current AutomationStatus `json:"current_automations"`
}

func (e *automationConflict) Error() string { return e.Message }

func (h httpHandler) automationCommand(w http.ResponseWriter, r *http.Request, raw []byte) {
	var request struct {
		CommandID string          `json:"command_id,case:strict"`
		DeviceID  domain.DeviceID `json:"device_id,case:strict"`
		Payload   struct {
			Kind domain.CommandKind `json:"kind,case:strict"`
			domain.AutomationControlRequest
		} `json:"payload,case:strict"`
	}
	if err := strictjson.Decode(raw, &request, strictjson.RejectInvalidUTF8, strictjson.Limit(maxCommandBodyBytes)); err != nil {
		writeAutomationError(w, ErrInvalidOperatorCommandPayload)
		return
	}
	result, err := h.service.Submit(r.Context(), ClientCommand{
		CommandID: request.CommandID, DeviceID: request.DeviceID, Kind: domain.CommandKindControlAutomation,
		ControlAutomation: request.Payload.AutomationControlRequest,
	})
	if err != nil {
		writeAutomationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func writeAutomationError(w http.ResponseWriter, err error) {
	var conflict *automationConflict
	switch {
	case errors.As(err, &conflict):
		writeJSON(w, http.StatusConflict, conflict)
	case errors.Is(err, ErrDeviceNotActive), errors.Is(err, ErrDeviceScopeRefused):
		writeJSON(w, http.StatusForbidden, errorResponse{Message: ErrDeviceScopeRefused.Error()})
	case errors.Is(err, domain.ErrAutomationDenied), errors.Is(err, domain.ErrAutomationUnsupported),
		errors.Is(err, store.ErrImmutableConflict), errors.Is(err, ErrInvalidOperatorCommandPayload):
		writeJSON(w, http.StatusBadRequest, errorResponse{Message: "automation control refused"})
	default:
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
	}
}

func (s *Service) offerAutomationControls(ctx context.Context, tx *store.ReadTx, device domain.DeviceID,
	c domain.AutomationControl, now time.Time, v *AutomationRoleStatus, actions []domain.AutomationControlAction,
) error {
	pin := v.Guidance.Effective
	if s.automationOperator == nil || v.Revoked || pin == nil || pin.Revoked {
		return nil
	}
	for _, action := range actions {
		if !v.permits(action, now) {
			continue
		}
		allowed, err := s.automationOperator.Authorized(ctx, tx, device, c.Designation, c.Revision, pin.SnapshotID, action, now)
		if errors.Is(err, domain.ErrAutomationDenied) || errors.Is(err, domain.ErrAutomationUnsupported) {
			continue
		}
		if err != nil {
			return err
		}
		if allowed {
			v.Authority = "verified"
			v.AvailableControls = append(v.AvailableControls, action)
		}
	}
	return nil
}

func (v AutomationRoleStatus) permits(action domain.AutomationControlAction, now time.Time) bool {
	switch action {
	case domain.PauseAutomation:
		return v.Enabled && !v.Paused
	case domain.RevokeAutomation:
		return true
	case domain.ResumeAutomation:
		if !v.Enabled || !v.Paused || (v.Guidance.SourceID != nil && v.Guidance.SourceHold != "clear") {
			return false
		}
		for _, g := range v.Grants {
			if g.Revoked || now.Before(g.ValidFrom) || !now.Before(g.ValidUntil) {
				return false
			}
		}
		return len(v.Grants) > 0
	case domain.ReconcileAutomation:
		return len(v.reconciliationTargets(now)) > 0
	}
	return false
}

func (v AutomationRoleStatus) reconciliationTargets(now time.Time) []domain.Digest {
	var targets []domain.Digest
	for _, item := range v.History {
		if item.Pin.SnapshotID != v.Guidance.Effective.SnapshotID {
			continue
		}
		for _, effect := range item.Effects {
			if effect.State != "uncertain" {
				continue
			}
			last := effect.Attempts[len(effect.Attempts)-1]
			for _, g := range v.Grants {
				if g.GrantID == last.GrantID && !g.Revoked && !now.Before(g.ValidFrom) && now.Before(g.ValidUntil) {
					targets = append(targets, last.AttemptID)
					break
				}
			}
		}
	}
	return targets
}

func (s *Service) controlAutomation(ctx context.Context, in ClientCommand) (CommandResult, error) {
	p := in.ControlAutomation
	receipt := domain.AutomationControlReceipt{
		CommandIdentity:          domain.CommandIdentity{CommandID: in.CommandID, DeviceID: in.DeviceID},
		AutomationControlRequest: p,
	}
	if !in.operatorArmOnly() || receipt.Validate() != nil {
		return CommandResult{}, ErrInvalidOperatorCommandPayload
	}
	if guard, ok := s.automationOperator.(interface {
		PrepareAutomation(context.Context, domain.AutomationControlReceipt) (context.Context, func())
	}); ok {
		if err := s.store.Read(ctx, func(tx *store.ReadTx) error { return gateActiveCommandSender(ctx, tx, in.DeviceID, in.Kind) }); err != nil {
			return CommandResult{}, err
		}
		var unlock func()
		ctx, unlock = guard.PrepareAutomation(ctx, receipt)
		defer unlock()
	}
	return s.commitReceipt(ctx, in, func(old domain.CommandReceipt) bool {
		return old.AutomationControl != nil && *old.AutomationControl == receipt
	}, func(tx *store.WriteTx, now time.Time) (domain.CommandReceipt, error) {
		var zero domain.CommandReceipt
		if !slices.Contains(s.servedProjects, p.ProjectID) {
			return zero, domain.ErrAutomationDenied
		}
		state, err := tx.ServerState(ctx)
		if err != nil {
			return zero, err
		}
		project, err := tx.GetProject(ctx, p.ProjectID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return zero, err
		}
		var c domain.AutomationControl
		if project.RepositoryID == p.RepositoryID {
			c, err = tx.LatestAutomationControl(ctx, p.RepositoryID, p.Role)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return zero, err
			}
		}
		if state.SyncEpoch != p.SyncEpoch || c.Designation.Scope != p.Scope() || c.Designation.Generation != p.Generation || c.Revision != p.ControlRevision {
			status, err := s.automationStatus(ctx, &tx.ReadTx, in.DeviceID, now)
			if err != nil {
				return zero, err
			}
			return zero, &automationConflict{Message: "automation binding changed", Current: status}
		}
		if s.automationOperator == nil {
			return zero, domain.ErrAutomationUnsupported
		}
		var view AutomationRoleStatus
		if err := view.loadControl(ctx, &tx.ReadTx, c); err != nil {
			return zero, err
		}
		if p.Action == domain.ReconcileAutomation {
			if err := view.loadEvidence(ctx, &tx.ReadTx, p.Scope(), now); err != nil {
				return zero, err
			}
		}
		if err := s.offerAutomationControls(ctx, &tx.ReadTx, in.DeviceID, c, now, &view, []domain.AutomationControlAction{p.Action}); err != nil {
			return zero, err
		}
		if !slices.Contains(view.AvailableControls, p.Action) {
			return zero, domain.ErrAutomationDenied
		}
		var targets []domain.Digest
		switch p.Action {
		case domain.PauseAutomation, domain.ResumeAutomation:
			c.Paused = p.Action == domain.PauseAutomation
		case domain.RevokeAutomation:
			evidence, err := domain.AutomationDigest(receipt)
			if err != nil {
				return zero, err
			}
			if err := tx.RevokeAutomation(ctx, *view.Holder, evidence, now); err != nil {
				return zero, err
			}
			c.Enabled = false
		case domain.ReconcileAutomation:
			targets = view.reconciliationTargets(now)
		}
		if p.Action != domain.ReconcileAutomation {
			c.Revision++
			if err := tx.SetAutomationControl(ctx, c); err != nil {
				return zero, err
			}
		}
		if err := s.automationOperator.Record(ctx, &tx.InternalTx, receipt, targets, now); err != nil {
			return zero, err
		}
		return domain.CommandReceipt{AutomationControl: &receipt}, nil
	})
}
