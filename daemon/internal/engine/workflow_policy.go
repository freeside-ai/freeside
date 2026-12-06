package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func ResolveWorkflowPolicyKeys(
	ctx context.Context, tx *store.ReadTx, project domain.ProjectID, base []domain.PolicyKey,
) ([]domain.PolicyKey, error) {
	layers, err := tx.WorkflowPolicyLayers(ctx)
	if err != nil {
		return nil, err
	}
	return layers.Overlay(project, base), nil
}

func ResolveRunWorkflowPolicyKeys(
	ctx context.Context, tx *store.ReadTx, project domain.ProjectID, base []domain.PolicyKey,
	specificationRunID domain.RunID,
) ([]domain.PolicyKey, error) {
	stored, err := tx.GetResolvedPolicy(ctx, specificationRunID)
	if err == nil {
		reserved := slices.DeleteFunc(slices.Clone(stored.Keys), func(k domain.PolicyKey) bool {
			return !domain.IsWorkflowPolicyKey(k.Key)
		})
		return append(domain.WithoutWorkflowPolicyKeys(base), reserved...), nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	return ResolveWorkflowPolicyKeys(ctx, tx, project, base)
}

type SetWorkflowPolicyRequest struct {
	Scope     domain.WorkflowPolicyScope
	ProjectID *domain.ProjectID
	Key       domain.WorkflowPolicyKey
	Value     *string
	SetBy     string
}

type SetWorkflowPolicyResult struct {
	Recorded bool
	Revision int
}

func SetWorkflowPolicyTx(
	ctx context.Context, tx *store.WriteTx, req SetWorkflowPolicyRequest, now time.Time,
) (SetWorkflowPolicyResult, error) {
	layers, err := tx.WorkflowPolicyLayers(ctx)
	if err != nil {
		return SetWorkflowPolicyResult{}, err
	}
	held, set := layers.Layer(req.Scope, req.ProjectID, req.Key)
	if set == (req.Value != nil) && (!set || *held.Value == *req.Value) {
		return SetWorkflowPolicyResult{Revision: layers.Revision()}, nil
	}
	revision, err := tx.AppendWorkflowPolicyRevision(ctx, domain.WorkflowPolicyInput{
		Scope: req.Scope, ProjectID: req.ProjectID, Key: req.Key, Value: req.Value, SetBy: req.SetBy,
	}, now)
	if err != nil {
		return SetWorkflowPolicyResult{}, fmt.Errorf("set workflow policy: %w", err)
	}
	return SetWorkflowPolicyResult{Recorded: true, Revision: revision.Revision}, nil
}
