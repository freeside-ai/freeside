package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var errRoutingPolicyUnchanged = errors.New("the current routing policy already holds the requested rule")

type SetRoutingPolicyRequest struct {
	Roles             []domain.RoutingPolicyRole
	DrainFirstAccount *domain.UsagePoolID
	Source            domain.RoutingPolicySource
	SetBy             string
}

type SetRoutingPolicyResult struct {
	Recorded bool
	Policy   domain.RoutingPolicy
}

func SetRoutingPolicy(
	ctx context.Context, st *store.Store, tree agenttree.Tree, lineupRevision domain.Digest,
	req SetRoutingPolicyRequest, now time.Time,
) (SetRoutingPolicyResult, error) {
	if _, err := routingPolicyRoles(tree, req); err != nil {
		return SetRoutingPolicyResult{}, err
	}
	var result SetRoutingPolicyResult
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		result, err = SetRoutingPolicyTx(ctx, tx, tree, lineupRevision, req, now)
		if err == nil && !result.Recorded {
			return errRoutingPolicyUnchanged
		}
		return err
	})
	if errors.Is(err, errRoutingPolicyUnchanged) {
		return result, nil
	}
	if err != nil {
		return SetRoutingPolicyResult{}, err
	}
	return result, nil
}

func SetRoutingPolicyTx(
	ctx context.Context, tx *store.WriteTx, tree agenttree.Tree, lineupRevision domain.Digest,
	req SetRoutingPolicyRequest, now time.Time,
) (SetRoutingPolicyResult, error) {
	roles, err := routingPolicyRoles(tree, req)
	if err != nil {
		return SetRoutingPolicyResult{}, err
	}
	pools, err := checkRoutingPolicyEnrollments(ctx, &tx.ReadTx, tree, roles)
	if err != nil {
		return SetRoutingPolicyResult{}, err
	}
	if req.DrainFirstAccount != nil && !slices.Contains(pools, *req.DrainFirstAccount) {
		return SetRoutingPolicyResult{}, fmt.Errorf("routing policy drain_first_account: %w",
			domain.ErrRoutingPolicyDrainFirstUnknown)
	}
	current, err := tx.CurrentRoutingPolicy(ctx)
	switch {
	case err == nil:
		if current.SameRule(roles, req.DrainFirstAccount) {
			return SetRoutingPolicyResult{Policy: current}, nil
		}
	case !errors.Is(err, store.ErrNotFound):
		return SetRoutingPolicyResult{}, err
	}
	policy, err := tx.AppendRoutingPolicy(ctx, domain.RoutingPolicyInput{
		Roles: roles, Source: req.Source, SetBy: req.SetBy, LineupRevision: lineupRevision,
		DrainFirstAccount: req.DrainFirstAccount,
	}, now)
	if err != nil {
		return SetRoutingPolicyResult{}, err
	}
	return SetRoutingPolicyResult{Recorded: true, Policy: policy}, nil
}

func routingPolicyRoles(tree agenttree.Tree, req SetRoutingPolicyRequest) ([]domain.RoutingPolicyRole, error) {
	roles, err := domain.CanonicalRoutingPolicyRoles(req.Roles)
	if err != nil {
		return nil, err
	}
	for _, role := range roles {
		if role.AgentsForm() {
			return nil, fmt.Errorf("routing policy role %s: %w", role.Role, domain.ErrRoutingPolicyAgentsForm)
		}
		if _, err := lineupLine(tree, role.Role); err != nil {
			return nil, fmt.Errorf("routing policy role %s: %w", role.Role, domain.ErrRoutingPolicyRoleUnbound)
		}
	}
	return roles, nil
}

func checkRoutingPolicyEnrollments(
	ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, roles []domain.RoutingPolicyRole,
) ([]domain.UsagePoolID, error) {
	var pools []domain.UsagePoolID
	for _, role := range roles {
		line, err := lineupLine(tree, role.Role)
		if err != nil {
			return nil, fmt.Errorf("routing policy role %s: %w", role.Role, domain.ErrRoutingPolicyRoleUnbound)
		}
		for i, id := range role.Enrollments {
			refuse := func(sentinel error) error {
				return fmt.Errorf("routing policy role %s enrollment %d: %w", role.Role, i+1, sentinel)
			}
			enrollment, err := tx.GetClientEnrollment(ctx, id)
			if errors.Is(err, store.ErrNotFound) {
				return nil, refuse(domain.ErrRoutingPolicyEnrollmentUnknown)
			}
			if err != nil {
				return nil, err
			}
			identity, err := tx.GetAuthIdentity(ctx, enrollment.AuthIdentityID)
			if errors.Is(err, store.ErrNotFound) {
				return nil, refuse(domain.ErrRoutingPolicyEnrollmentUnknown)
			}
			if err != nil {
				return nil, err
			}
			if !identity.Enabled {
				return nil, refuse(domain.ErrRoutingPolicyEnrollmentDisabled)
			}
			catalog, err := readCatalog(ctx, tx, enrollment.ID)
			if err != nil {
				return nil, err
			}
			if domain.SelectionServed(enrollment.HarnessClient, catalog, line.Names.Model, line.Names.Effort) != nil {
				return nil, refuse(domain.ErrRoutingPolicyEnrollmentUnserved)
			}
			if pool := identity.EffectiveUsagePool(); !slices.Contains(pools, pool) {
				pools = append(pools, pool)
			}
		}
	}
	return pools, nil
}
