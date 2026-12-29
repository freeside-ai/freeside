package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type landingCheck struct {
	Host            domain.ExecutionHostID
	Class           domain.RunnerBackendClass
	Tip, Head, Tree string
	Recipe          domain.Digest
	Commands        []engine.HostCheckCommand
}

func (l *landingRefresh) verify(ctx context.Context, dir string, recipe verify.Recipe) (exec.ReviewVerificationEvidence, error) {
	var empty exec.ReviewVerificationEvidence
	key := fmt.Sprintf("checks/%s/%s/%s", l.selected.Occurrence, l.evidence, l.recipe)
	var cached store.QueueEntry
	err := l.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		cached, err = tx.GetInbox(ctx, "landing/v1/"+key)
		return err
	})
	if err == nil {
		var v exec.ReviewVerificationEvidence
		if err = json.Unmarshal(cached.Payload, &v); err != nil {
			return empty, err
		}
		if v.RecipeDigest != l.recipe || len(v.ArtifactDigests) != len(l.replay.Commits) {
			return empty, domain.ErrAutomationDenied
		}
		for _, id := range append(slices.Clone(v.ArtifactDigests), v.EvidenceSnapshotDigest) {
			blob, err := l.landing.artifacts.Open(id)
			if err != nil {
				return empty, err
			}
			if err := blob.Close(); err != nil {
				return empty, err
			}
		}
		return v, v.Validate()
	}
	if !errors.Is(err, store.ErrNotFound) {
		return empty, err
	}
	var attemptKey string
	if err = l.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		for n := range 3 {
			attempt := fmt.Sprintf("%s/attempt/%d", key, n)
			if _, err := tx.GetInbox(ctx, "landing/v1/"+attempt); errors.Is(err, store.ErrNotFound) {
				attemptKey = attempt
				return keepLanding(ctx, tx, attempt, l.selected.Serial)
			} else if err != nil {
				return err
			}
		}
		return engine.ErrJudgmentHeld
	}); err != nil {
		return empty, err
	}
	var artifacts []domain.Digest
	for _, c := range l.replay.Commits {
		materialize := tipTrees(dir, l.checkout.Dir(), c.Head)
		tree := func(ctx context.Context) (string, func() error, error) {
			if _, err := l.fresh(ctx); err != nil {
				return "", nil, err
			}
			return materialize(ctx)
		}
		result := landingCheck{Host: domain.DaemonHostID, Class: domain.BackendCordonedHostProcess, Tip: l.selected.Tip, Head: c.Head, Tree: c.Tree, Recipe: l.recipe}
		failed, runErr := l.landing.check(ctx, engine.HostCheck{Host: result.Host, Repository: l.watch.Repo, BaseRef: l.inventory.Target.Branch, Tip: l.selected.Tip, Commands: recipe.Commands, RetryEvery: hostCheckRetryInterval, Tree: tree, Waiting: func(string) {}, Ended: func(cmd engine.HostCheckCommand) {
			result.Commands = append(result.Commands, cmd)
		}})
		id, err := l.retain(result)
		if err != nil {
			return empty, err
		}
		if err = l.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return keepLanding(ctx, tx, attemptKey+"/"+c.Head, id)
		}); err != nil {
			return empty, err
		}
		if runErr != nil || failed != 0 || len(result.Commands) != len(recipe.Commands) {
			return empty, errors.Join(runErr, domain.ErrAutomationDenied)
		}
		for i, cmd := range result.Commands {
			if !cmd.Passed() || cmd.Position != i+1 || !slices.Equal(cmd.Argv, recipe.Commands[i].Argv) {
				return empty, domain.ErrAutomationDenied
			}
		}
		artifacts = append(artifacts, id)
	}
	snapshot, err := l.retain(artifacts)
	if err != nil {
		return empty, err
	}
	v, err := exec.NewReviewVerificationEvidence(exec.ReviewVerificationEvidence{Outcome: domain.VerificationPassed, RecipeDigest: l.recipe, EvidenceSnapshotDigest: snapshot, ArtifactDigests: artifacts})
	if err != nil {
		return empty, err
	}
	return v, l.Store.WriteInternal(ctx, func(tx *store.InternalTx) error { return keepLanding(ctx, tx, key, v) })
}

func recordLandingChecks(ctx context.Context, tx *store.InternalTx, profile domain.AutomationTrustProfile, bounds domain.AutomationBounds, base domain.BaseRevision, recipe domain.Digest, tr *domain.LandingTransition) error {
	policy, err := tr.CheckPolicy(bounds)
	if err != nil {
		return err
	}
	generation := domain.CurrentVerificationFloorRegistryGeneration
	set, err := domain.ProductionRequirementSetDigest(generation)
	if err != nil {
		return err
	}
	for _, def := range domain.ProductionRequirementDefinitions() {
		resolution, err := domain.NewRequirementResolution(domain.RequirementResolutionInput{RequirementKey: def.Key, CheckClass: def.Class, Kind: def.Kind, Applicable: true, BaseDependent: true, RequirementSetDigest: set, FloorRegistryGeneration: generation, ResolvedPolicyDigest: policy})
		if err != nil {
			return err
		}
		if err = tx.RecordRequirementResolution(ctx, resolution); err != nil {
			return err
		}
		target, r := &tr.Verification, recipe
		if def.Class == domain.CheckClassIndependentReview {
			target = &tr.Review
			r, err = domain.LandingReviewRecipe(profile, tr.Tip)
			if err != nil {
				return err
			}
			tx.AuthorizeIndependentReviewRecipe(r)
		}
		proof, err := domain.NewCheckProof(resolution, tr.Head, &base, r)
		if err != nil {
			return err
		}
		if err = tx.RecordCheckProof(ctx, proof); err != nil {
			return err
		}
		*target = proof.Digest
	}
	return tr.Validate()
}
