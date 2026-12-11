package ward

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
)

type codexReviewLifecycleConfig struct {
	EgressDialContext  dialContextFunc
	EgressProxyTimeout time.Duration
	ExportRoot         string
	ScratchParent      string
	HandoffTimeout     time.Duration
	InputBlobs         InputBlobSource
	SeedReadyDir       string
	SeedStageDir       string
	SeedTimeout        time.Duration
	TeardownTimeout    time.Duration
	Logger             *slog.Logger
	ReleaseRuntime     RuntimeResourceReleaser
}

func newCodexReviewLifecycleConfig(cfg Config) codexReviewLifecycleConfig {
	return codexReviewLifecycleConfig{
		EgressDialContext:  cfg.EgressDialContext,
		EgressProxyTimeout: cfg.EgressProxyTimeout,
		ExportRoot:         cfg.ExportRoot,
		ScratchParent:      cfg.ScratchParent,
		HandoffTimeout:     cfg.HandoffTimeout,
		InputBlobs:         cfg.InputBlobs,
		SeedReadyDir:       cfg.SeedReadyDir,
		SeedStageDir:       cfg.SeedStageDir,
		SeedTimeout:        cfg.SeedTimeout,
		TeardownTimeout:    cfg.TeardownTimeout,
		Logger:             cfg.Logger,
		ReleaseRuntime:     cfg.ReleaseRuntimeResources,
	}
}

func (c codexReviewLifecycleConfig) seedConfig() Config {
	return Config{
		SeedReadyDir: c.SeedReadyDir,
		SeedStageDir: c.SeedStageDir,
		SeedTimeout:  c.SeedTimeout,
	}
}

type CodexReviewLifecycle struct {
	runtimeOps
	cfg                       codexReviewLifecycleConfig
	authorizeRuntimeResources RuntimeResourceAuthorizer

	provider reviewProvider

	codexReviewMu   sync.Mutex
	codexReviewRuns map[string]chan struct{}
}

func NewCodexReviewLifecycle(
	rt Runtime, cfg Config, authorizeRuntimeResources RuntimeResourceAuthorizer,
) (*CodexReviewLifecycle, error) {
	return newReviewLifecycle(codexReviewProvider{}, rt, cfg, authorizeRuntimeResources)
}

func newReviewLifecycle(
	provider reviewProvider, rt Runtime, cfg Config, authorizeRuntimeResources RuntimeResourceAuthorizer,
) (*CodexReviewLifecycle, error) {
	if rt == nil {
		return nil, fmt.Errorf("%w: Runtime is required", ErrInvalidConfig)
	}
	var err error
	cfg, err = prepareConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &CodexReviewLifecycle{
		runtimeOps:                newRuntimeOps(rt, cfg),
		cfg:                       newCodexReviewLifecycleConfig(cfg),
		authorizeRuntimeResources: authorizeRuntimeResources,
		provider:                  provider,
		codexReviewRuns:           map[string]chan struct{}{},
	}, nil
}

func (l *CodexReviewLifecycle) valid() bool {
	return l != nil && l.rt != nil && l.codexReviewRuns != nil
}

func (l *CodexReviewLifecycle) reviewProvider() reviewProvider {
	if l.provider != nil {
		return l.provider
	}
	return codexReviewProvider{}
}

func (l *CodexReviewLifecycle) authorizeRuntime(
	ctx context.Context, resources RuntimeResourceNames,
) error {
	if l.authorizeRuntimeResources == nil {
		return nil
	}
	resources.Containers = slices.Clone(resources.Containers)
	resources.Volumes = slices.Clone(resources.Volumes)
	resources.Networks = slices.Clone(resources.Networks)
	return l.authorizeRuntimeResources(ctx, resources)
}

func (l *CodexReviewLifecycle) teardown(
	ctx context.Context, names handoffNames, st *runState,
) error {
	return l.runtimeOps.teardown(ctx, names, st, runtimeTeardownHooks{})
}

func (l *CodexReviewLifecycle) seedWorkspace(
	ctx context.Context, hs HandoffSpec, names handoffNames, st *runState,
) error {
	hooks := runtimeSeedHooks{}
	if l.reviewProvider().sourceLabel() == (codexReviewProvider{}).sourceLabel() {
		hooks.seederCommand = codexReviewSeederCommand
	}
	return l.runtimeOps.seedWorkspace(ctx, hs, names, st, hooks)
}

func (l *CodexReviewLifecycle) observeSeededBase(
	ctx context.Context, hs HandoffSpec, names handoffNames, st *runState,
) (string, error) {
	return l.runtimeOps.observeSeededBase(ctx, hs, names, st, runtimeSeedHooks{})
}
