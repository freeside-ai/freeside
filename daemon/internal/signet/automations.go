package signet

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (h httpHandler) listAutomations(w http.ResponseWriter, r *http.Request, device domain.DeviceID) {
	ctx := r.Context()
	if guard, ok := h.service.automationOperator.(interface {
		PrepareAutomationStatus(context.Context, domain.DeviceID, []domain.ProjectID) (context.Context, error)
	}); ok {
		err := h.service.store.Read(ctx, func(tx *store.ReadTx) error {
			return gateActiveCommandSender(ctx, tx, device, domain.CommandKindControlAutomation)
		})
		if err == nil {
			ctx, err = guard.PrepareAutomationStatus(ctx, device, h.service.servedProjects)
		}
		if err != nil {
			writeAutomationError(w, err)
			return
		}
	}
	var result AutomationStatus
	err := h.service.store.Read(ctx, func(tx *store.ReadTx) error {
		if err := gateActiveCommandSender(ctx, tx, device, domain.CommandKindControlAutomation); err != nil {
			return err
		}
		var err error
		result, err = h.service.automationStatus(ctx, tx, device, h.service.now().UTC())
		return err
	})
	if err != nil {
		writeAutomationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Service) automationStatus(ctx context.Context, tx *store.ReadTx, device domain.DeviceID, now time.Time) (AutomationStatus, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return AutomationStatus{}, err
	}
	result := AutomationStatus{SyncEpoch: state.SyncEpoch, AsOfRevision: state.Revision, ReadAt: now, Roles: []AutomationRoleStatus{}}
	for _, project := range s.servedProjects {
		p, err := tx.GetProject(ctx, project)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return AutomationStatus{}, err
		}
		for _, role := range domain.AllAutomationRoles {
			scope := domain.AutomationScope{Project: project, RepositoryID: p.RepositoryID, Role: role}
			view := AutomationRoleStatus{
				ProjectID: project, Role: role, Authority: "unavailable", Activity: "unavailable", Skips: "unavailable", ProgressFreshness: "unavailable",
				AvailableControls: []domain.AutomationControlAction{}, Grants: []AutomationGrantStatus{}, History: []AutomationHistory{}, Attention: []AutomationAttention{},
				Guidance: AutomationGuidanceStatus{PendingStatus: "unavailable", Freshness: "unavailable", SourceHold: "unavailable", Rollback: "unavailable"},
			}
			if p.RepositoryID > 0 {
				view.RepositoryID = &p.RepositoryID
			}
			if scope.Validate() == nil {
				if err := view.loadEvidence(ctx, tx, scope, now); err != nil {
					return AutomationStatus{}, err
				}
				c, err := tx.AutomationControl(ctx, scope)
				if err != nil {
					return AutomationStatus{}, err
				}
				if c.Revision > 0 {
					if c.Designation.Scope != scope {
						return AutomationStatus{}, domain.ErrAutomationDenied
					}
					if err := view.loadControl(ctx, tx, c); err != nil {
						return AutomationStatus{}, err
					}
					latest, err := tx.LatestAutomationControl(ctx, scope.RepositoryID, scope.Role)
					if err != nil {
						return AutomationStatus{}, err
					}
					if latest.Designation != c.Designation {
						view.Authority = "superseded"
					} else if err := s.offerAutomationControls(ctx, tx, device, c, now, &view, domain.AllAutomationControlActions); err != nil {
						return AutomationStatus{}, err
					}
				}
			}
			result.Roles = append(result.Roles, view)
		}
	}
	return result, nil
}

func (v *AutomationRoleStatus) loadControl(ctx context.Context, tx *store.ReadTx, c domain.AutomationControl) error {
	holder, err := domain.AutomationDigest(c.Designation)
	if err != nil {
		return err
	}
	v.Holder = &holder
	v.Generation = &c.Designation.Generation
	v.ControlRevision, v.Enabled, v.Paused = c.Revision, c.Enabled, c.Paused
	v.Revoked, err = tx.AutomationRevoked(ctx, holder)
	if err != nil {
		return err
	}
	if c.Source != nil {
		source, err := domain.AutomationDigest(c.Source)
		if err != nil {
			return err
		}
		v.Guidance.SourceID = &source
		v.Guidance.SourceRepositoryID = &c.Source.RepositoryID
		v.Guidance.SourceRevoked, err = tx.AutomationRevoked(ctx, source)
		if err != nil {
			return err
		}
		status, err := tx.GuidanceStatus(ctx, c.Designation.Scope)
		if err != nil {
			return err
		}
		v.Guidance.PendingStatus, v.Guidance.Freshness = status.Pending, status.Freshness
		v.Guidance.SourceHold, v.Guidance.Rollback = status.SourceHold, status.Rollback
	}
	p, err := tx.LastAutomationSnapshot(ctx, c.Designation.Scope)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !p.Matches(c) {
		v.Guidance.Freshness = "stale"
		return nil
	}
	pin, err := automationPin(ctx, tx, p)
	if err != nil {
		return err
	}
	v.Guidance.Effective = &pin
	for _, id := range p.Grants {
		g, err := tx.AutomationGrant(ctx, id)
		if err != nil {
			return err
		}
		if !p.Includes(g) {
			return domain.ErrAutomationDenied
		}
		revoked, err := tx.AutomationRevoked(ctx, domain.Digest(id))
		if err != nil {
			return err
		}
		usage, err := tx.AutomationUsage(ctx, id)
		if err != nil {
			return err
		}
		v.Grants = append(v.Grants, AutomationGrantStatus{
			GrantID: id, Action: g.Action, HostID: automationHostID(g.Host), Revoked: pin.Revoked || revoked,
			ValidFrom: g.ValidFrom, ValidUntil: g.ValidUntil, Uses: usage.Uses, UseLimit: g.Uses,
			Cost: usage.Cost, CostLimit: g.Cost, InFlight: usage.InFlight, ConcurrencyLimit: g.Concurrency, AttemptLimit: g.Attempts,
		})
	}
	return nil
}

var automationRelease = regexp.MustCompile(`^v?[0-9]{1,9}(\.[0-9]{1,9}){0,3}$`)

func automationPin(ctx context.Context, tx *store.ReadTx, p domain.AutomationSnapshot) (AutomationPin, error) {
	id, err := domain.AutomationDigest(p)
	if err != nil {
		return AutomationPin{}, err
	}
	pin := AutomationPin{SnapshotID: id, Generation: p.Holder.Generation, Revision: p.Revision, Build: p.Build}
	if err := tx.CheckAutomationSnapshotRevocations(ctx, p); err != nil {
		if !errors.Is(err, domain.ErrAutomationDenied) {
			return AutomationPin{}, err
		}
		pin.Revoked = true
	}
	if g := p.Guidance; g != nil {
		source, err := domain.AutomationDigest(g.Source)
		if err != nil {
			return AutomationPin{}, err
		}
		version, err := domain.AutomationDigest(g.Version)
		if err != nil {
			return AutomationPin{}, err
		}
		pin.Skill = &AutomationSkill{SourceID: source, Commit: g.Commit, VersionDigest: version, Digest: g.Digest}
		if automationRelease.MatchString(g.Version) {
			pin.Skill.Version = &g.Version
		}
	}
	return pin, nil
}

func automationHostID(host *domain.AutomationHost) *domain.ExecutionHostID {
	if host == nil {
		return nil
	}
	return &host.ID
}
