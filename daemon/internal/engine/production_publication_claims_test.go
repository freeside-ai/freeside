package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

type productionPublicationClaimsReviewSource struct {
	exec.ReviewSource
}

func TestClosedPublicationBackoffStopsDoublingAtThirtyTwoIntervals(t *testing.T) {
	t.Parallel()
	interval := 30 * time.Second
	if got := closedPublicationRetryDelay(interval, 6); got != 32*interval {
		t.Fatalf("delay at the sixth failure = %s, want %s", got, 32*interval)
	}
	if got := closedPublicationRetryDelay(interval, 100); got != 16*time.Minute {
		t.Fatalf("delay after many failures = %s, want the 16 minute cap", got)
	}
}

func TestProductionPublicationRefusesPartialShadowReviewConfiguration(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, false, 4)
	base := func() ProductionPublicationConfig {
		return ProductionPublicationConfig{
			WorkDir: t.TempDir(), VerifyScratchDir: t.TempDir(), Transport: fakeTransport{},
			Publisher: &publish.Publisher{}, Artifacts: fakeArtifacts{}, HoldOnly: true,
			NewRoom: func(domain.ProjectImage, ward.ContainerSize) (ProductionVerificationRoom, error) {
				return nil, errors.New("unused")
			},
			ReviewRecovery: func(context.Context) error { return nil },
		}
	}
	failure := func(domain.RunID, int, domain.ReviewFailureClass, error) {}
	complete := func() ProductionPublicationConfig {
		cfg := base()
		cfg.ShadowReviewSource = productionPublicationClaimsReviewSource{}
		cfg.ShadowReviewConfigurationDigest = agentTestDigest("5")
		cfg.ShadowReviewDefaultRate = 0.5
		cfg.ShadowReviewFailure = failure
		return cfg
	}
	if _, err := newProductionPublicationWorkflow(f.store, f.signet, complete()); err != nil {
		t.Fatalf("complete shadow configuration: %v", err)
	}
	for name, mutate := range map[string]func(*ProductionPublicationConfig){
		"source without a digest":       func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewConfigurationDigest = "" },
		"source with a rate above one":  func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewDefaultRate = 1.5 },
		"source without a failure sink": func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewFailure = nil },
	} {
		cfg := complete()
		mutate(&cfg)
		if _, err := newProductionPublicationWorkflow(f.store, f.signet, cfg); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for name, mutate := range map[string]func(*ProductionPublicationConfig){
		"digest without a source":       func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewConfigurationDigest = agentTestDigest("5") },
		"rate without a source":         func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewDefaultRate = 0.5 },
		"failure sink without a source": func(cfg *ProductionPublicationConfig) { cfg.ShadowReviewFailure = failure },
	} {
		cfg := base()
		mutate(&cfg)
		if _, err := newProductionPublicationWorkflow(f.store, f.signet, cfg); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestProjectRepositoryRefusalHoldsUnderTheRetryableEnvironment(t *testing.T) {
	t.Parallel()
	base := domain.BaseRevision{Repo: "owner/repo", RepositoryID: 42, BaseRef: "main"}
	w := &productionPublicationWorkflow{projectAuthority: projectsByID(map[domain.ProjectID]ProjectAuthority{
		"same":  {ProjectID: "same", Repo: "owner/repo", RepositoryID: 42, BaseRef: "main"},
		"moved": {ProjectID: "moved", Repo: "owner/repo", RepositoryID: 42, BaseRef: "release"},
	})}
	ctx := context.Background()
	if err := w.requireProjectRepository(ctx, nil, domain.Run{ID: "run-same", ProjectID: "same"}, base); err != nil {
		t.Fatalf("own repository = %v, want accepted", err)
	}
	refused := w.requireProjectRepository(ctx, nil, domain.Run{ID: "run-refused", ProjectID: "unknown"}, base)
	if !errors.Is(refused, ErrProjectSettingsRefused) || !productionPublicationRetryableFailure(refused) {
		t.Fatalf("refused project settings = %v, want a retryable refusal", refused)
	}
	moved := w.requireProjectRepository(ctx, nil, domain.Run{ID: "run-moved", ProjectID: "moved"}, base)
	if !errors.Is(moved, domain.ErrRepositoryIdentityMismatch) || !productionPublicationRetryableFailure(moved) {
		t.Fatalf("edited project repository = %v, want a retryable identity mismatch", moved)
	}
}

func TestProductionReplayPathsRequireTheAdmissionsPolicyAndAnExplicitBoundary(t *testing.T) {
	t.Parallel()
	runID := domain.RunID("run-replay-paths")
	policy := func(t *testing.T, keys ...domain.PolicyKey) domain.ResolvedPolicy {
		t.Helper()
		resolved, err := domain.NewResolvedPolicy(runID, keys)
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	provenance := domain.KeyProvenance{Source: domain.ProvenanceOverride, Digest: "sha256:policy-source"}
	paths := func(value string) domain.PolicyKey {
		return domain.PolicyKey{Key: "paths", Value: value, Provenance: provenance}
	}
	bind := func(resolved domain.ResolvedPolicy) productionBinding {
		return productionBinding{
			run:            domain.Run{ID: runID},
			admission:      domain.ExecutionAdmission{PolicyDigest: resolved.Digest},
			resolvedPolicy: resolved,
		}
	}
	bounded := policy(t, paths("daemon/**, docs/plan.md"))
	got, err := productionReplayAllowedPaths(bind(bounded))
	if err != nil || !slices.Equal(got, []string{"daemon/**", "docs/plan.md"}) {
		t.Fatalf("bounded policy = %v, %v", got, err)
	}
	foreignRun := bind(bounded)
	foreignRun.run.ID = "run-other"
	if _, err := productionReplayAllowedPaths(foreignRun); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("policy of another run = %v, want a parent-key mismatch", err)
	}
	foreignDigest := bind(bounded)
	foreignDigest.admission.PolicyDigest = agentTestDigest("6")
	if _, err := productionReplayAllowedPaths(foreignDigest); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("policy the admission did not pin = %v, want a parent-key mismatch", err)
	}
	for name, resolved := range map[string]domain.ResolvedPolicy{
		"no paths key":   policy(t, domain.PolicyKey{Key: "budget", Value: "1", Provenance: provenance}),
		"wildcard first": policy(t, paths("**/x.go")),
	} {
		if _, err := productionReplayAllowedPaths(bind(resolved)); !errors.Is(err, domain.ErrPathBoundaryMismatch) {
			t.Errorf("%s = %v, want a path-boundary mismatch", name, err)
		}
	}
}

func TestAdmittedProfileUnreadableDefersOnlyAnUnreadableRow(t *testing.T) {
	t.Parallel()
	deferred, readErr := admittedProfileUnreadable(fmt.Errorf("load profile: %w", store.ErrTrustProfileUnreadable))
	if readErr != nil || !errors.Is(deferred, errAdmittedTrustProfileUnreadable) {
		t.Fatalf("unreadable row = %v, %v; want the deferred binding error", deferred, readErr)
	}
	for _, cause := range []error{store.ErrNotFound, errors.New("scan fault")} {
		deferred, readErr := admittedProfileUnreadable(cause)
		if deferred != nil || !errors.Is(readErr, cause) {
			t.Errorf("%v = %v, %v; want the read's own error", cause, deferred, readErr)
		}
	}
}
