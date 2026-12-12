package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const hostCheckRetryInterval = 5 * time.Second

type HostCheckRequest struct {
	Host    domain.ExecutionHostID
	Project domain.ProjectID
}

type HostCheckTip struct {
	Project    domain.ProjectID
	Repository string
	BaseRef    string
	SHA        string
	Recipe     domain.Digest
	Commands   int
}

type HostCheckReport struct {
	Tip     func(HostCheckTip)
	Waiting func(reason string)
	Ended   func(engine.HostCheckCommand)
}

type HostCheckTally struct {
	Commands int
	Failed   int
}

type HostChecks struct {
	store     *store.Store
	authority engine.ProjectAuthoritySource
	tips      tipRecipeReader
	run       func(context.Context, engine.HostCheck) (int, error)
	daemonCtx context.Context
	cancel    context.CancelFunc

	mu     sync.Mutex
	served func() []domain.ProjectID
	closed bool
	wg     sync.WaitGroup
}

func composeHostChecks(
	parent context.Context, st *store.Store, execution ExecutionState, wiring *ClaudeComposition, workflow *engine.Engine,
) *HostChecks {
	if wiring == nil || workflow == nil || execution != ExecutionConfigured {
		return nil
	}
	checks := newHostChecks(parent, st, wiring.projectAuthority,
		tipRecipeReader{observeTip: wiring.observeRepositoryTip, fetchTip: wiring.fetchTip}, workflow.RunHostCheck)
	started := wiring.served.served()
	checks.serving(func() []domain.ProjectID {
		var projects []domain.ProjectID
		for _, project := range started {
			projects = append(projects, project.ProjectID)
		}
		return projects
	})
	return checks
}

func newHostChecks(
	parent context.Context, st *store.Store, authority engine.ProjectAuthoritySource, tips tipRecipeReader,
	run func(context.Context, engine.HostCheck) (int, error),
) *HostChecks {
	ctx, cancel := context.WithCancel(parent)
	return &HostChecks{store: st, authority: authority, tips: tips, run: run, daemonCtx: ctx, cancel: cancel}
}

func (h *HostChecks) serving(projects func() []domain.ProjectID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.served = projects
}

func (h *HostChecks) Begin(reqCtx context.Context) (context.Context, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil, errors.New("daemon is shutting down")
	}
	h.wg.Add(1)
	ctx, cancel := context.WithCancel(reqCtx)
	stop := context.AfterFunc(h.daemonCtx, cancel)
	return ctx, sync.OnceFunc(func() {
		stop()
		cancel()
		h.wg.Done()
	}), nil
}

func (h *HostChecks) Close(context.Context) error {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	h.cancel()
	h.wg.Wait()
	return nil
}

func (h *HostChecks) Run(
	ctx context.Context, request HostCheckRequest, report HostCheckReport,
) (_ HostCheckTally, err error) {
	authority, err := h.project(ctx, request.Project)
	if err != nil {
		return HostCheckTally{}, err
	}
	tip, err := h.tips.tip(ctx, authority)
	if err != nil {
		return HostCheckTally{}, fmt.Errorf("read the tip of %s %s: %w", authority.Repo, authority.BaseRef, err)
	}
	scratch, err := os.MkdirTemp("", "freesided-host-check-")
	if err != nil {
		return HostCheckTally{}, fmt.Errorf("create the host check's scratch: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	checkout := filepath.Join(scratch, "checkout")
	raw, err := h.tips.checkout(ctx, authority, tip, checkout)
	if err != nil {
		return HostCheckTally{}, fmt.Errorf("read the recipe at %s: %w", tip, err)
	}
	recipe, err := verify.ParseRecipe(raw)
	if err != nil {
		return HostCheckTally{}, fmt.Errorf("read the recipe at %s: %w", tip, err)
	}
	report.Tip(HostCheckTip{
		Project: authority.ProjectID, Repository: authority.Repo, BaseRef: authority.BaseRef,
		SHA: tip, Recipe: verify.RecipeDigest(raw), Commands: len(recipe.Commands),
	})
	failed, err := h.run(ctx, engine.HostCheck{
		Host: request.Host, Repository: authority.Repo, BaseRef: authority.BaseRef, Tip: tip,
		Commands: recipe.Commands, RetryEvery: hostCheckRetryInterval,
		Tree:    tipTrees(scratch, checkout, tip),
		Waiting: report.Waiting, Ended: report.Ended,
	})
	return HostCheckTally{Commands: len(recipe.Commands), Failed: failed}, err
}

func tipTrees(scratch, checkout, tip string) func(context.Context) (string, func() error, error) {
	return func(ctx context.Context) (string, func() error, error) {
		parent, err := os.MkdirTemp(scratch, "tree-")
		if err != nil {
			return "", nil, err
		}
		remove := func() error { return os.RemoveAll(parent) }
		tree := filepath.Join(parent, "tree")
		if err := verify.MaterializeCommit(ctx, "git", checkout, tip, tree); err != nil {
			return "", nil, errors.Join(err, remove())
		}
		return tree, remove, nil
	}
}

func (h *HostChecks) project(ctx context.Context, named domain.ProjectID) (engine.ProjectAuthority, error) {
	h.mu.Lock()
	served := h.served()
	h.mu.Unlock()
	project := named
	switch {
	case len(served) == 0:
		return engine.ProjectAuthority{}, errors.New("this daemon serves no project")
	case named == "" && len(served) > 1:
		return engine.ProjectAuthority{}, fmt.Errorf(
			"this daemon serves %d projects, so -project is required: %s", len(served), projectList(served))
	case named == "":
		project = served[0]
	case !slices.Contains(served, named):
		return engine.ProjectAuthority{}, fmt.Errorf(
			"project %q isn't one this daemon serves: %s", named, projectList(served))
	}
	var authority engine.ProjectAuthority
	if err := h.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		authority, err = h.authority(ctx, tx, project)
		return err
	}); err != nil {
		return engine.ProjectAuthority{}, fmt.Errorf("read project %q: %w", project, err)
	}
	if authority.RecipeBinding == nil && !authority.MovedToCordoned {
		return engine.ProjectAuthority{}, fmt.Errorf(
			"project %q doesn't verify its candidates as cordoned checks: it has no recipe binding and hasn't moved to cordoned mode",
			project)
	}
	return authority, nil
}

func projectList(projects []domain.ProjectID) string {
	names := make([]string, 0, len(projects))
	for _, project := range projects {
		names = append(names, string(project))
	}
	return strings.Join(names, ", ")
}
