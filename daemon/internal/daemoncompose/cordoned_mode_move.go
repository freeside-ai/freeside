package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type cordonedModeMoves struct {
	moves   projectLoopSet[*cordonedModeMove]
	newMove func(domain.ProjectID) *cordonedModeMove
}

type cordonedModeMove struct {
	store      *store.Store
	project    domain.ProjectID
	authority  engine.ProjectAuthoritySource
	classProof func(context.Context) error
	roles      func(context.Context) []string
	observeTip func(context.Context, engine.ProjectAuthority) (string, error)
	readRecipe func(ctx context.Context, authority engine.ProjectAuthority, tip string) ([]byte, error)
	now        func() time.Time
	logger     *slog.Logger

	recipeReadTip string
	recipeWait    string
}

const cordonedModeMoveInterval = projectReadinessRetryInterval

func (m *cordonedModeMoves) run(ctx context.Context) {
	m.moves.run(ctx, func(ctx context.Context, move *cordonedModeMove) { move.run(ctx) })
}

func (m *cordonedModeMoves) add(project domain.ProjectID) {
	m.moves.add(project, m.newMove(project))
}

func (m *cordonedModeMoves) remove(project domain.ProjectID) {
	m.moves.remove(project)
}

func (m *cordonedModeMove) run(ctx context.Context) {
	ticker := time.NewTicker(cordonedModeMoveInterval)
	defer ticker.Stop()
	for {
		if err := m.evaluate(ctx); err != nil && ctx.Err() == nil {
			m.logger.Warn("evaluate the project's move to cordoned mode", "project", m.project, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *cordonedModeMove) evaluate(ctx context.Context) error {
	var (
		authority engine.ProjectAuthority
		prior     domain.ProjectCordonedMode
		found     bool
	)
	err := m.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if authority, err = m.authority(ctx, tx, m.project); err != nil {
			return err
		}
		prior, found, err = tx.ProjectCordonedMode(ctx, m.project)
		return err
	})
	if settingsRefused(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("project %s cordoned mode: %w", m.project, err)
	}
	if prior.Moved() {
		return nil
	}
	hasImage := authority.RecipeBinding == nil
	mode, err := domain.ResolveExecutionMode(authority.ExecutionMode, nil, hasImage)
	if err != nil || mode != domain.ExecutionModeCordoned {
		return err
	}
	waits := m.waits(ctx, authority, hasImage)
	if len(waits) == 0 {
		movedAt := m.now().UTC()
		if err := m.record(ctx, domain.ProjectCordonedMode{ProjectID: m.project, MovedAt: &movedAt}); err != nil {
			return err
		}
		m.logger.Info("moved the project to cordoned mode", "project", m.project, "moved_at", movedAt)
		return nil
	}
	waitingOn := boundDetail(strings.Join(waits, "; "))
	if found && prior.WaitingOn == waitingOn {
		return nil
	}
	return m.record(ctx, domain.ProjectCordonedMode{ProjectID: m.project, WaitingOn: waitingOn})
}

func (m *cordonedModeMove) waits(ctx context.Context, authority engine.ProjectAuthority, hasImage bool) []string {
	var waits []string
	if err := m.classProof(ctx); err != nil {
		waits = append(waits, fmt.Sprintf("the %s class on the daemon's host: %v", domain.BackendCordonedHostProcess, err))
	}
	waits = append(waits, m.roles(ctx)...)
	if hasImage {
		if wait := m.recipeCheck(ctx, authority); wait != "" {
			waits = append(waits, wait)
		}
	}
	return waits
}

func (m *cordonedModeMove) recipeCheck(ctx context.Context, authority engine.ProjectAuthority) string {
	tip, err := m.observeTip(ctx, authority)
	if err != nil {
		return fmt.Sprintf("the tip of %s@%s can't be read: %v", authority.Repo, authority.BaseRef, err)
	}
	if m.recipeReadTip == tip {
		return m.recipeWait
	}
	raw, err := m.readRecipe(ctx, authority, tip)
	if err != nil {
		return fmt.Sprintf("the recipe at the tip of %s@%s can't be read: %v", authority.Repo, authority.BaseRef, err)
	}
	m.recipeReadTip, m.recipeWait = tip, recipeWait(authority, raw)
	return m.recipeWait
}

func recipeWait(authority engine.ProjectAuthority, raw []byte) string {
	recipe, err := verify.ParseRecipe(raw)
	if err != nil {
		return fmt.Sprintf("the recipe at the tip of %s@%s doesn't parse: %v",
			authority.Repo, authority.BaseRef, err)
	}
	return historyWait(recipe)
}

func historyWait(recipe verify.Recipe) string {
	for _, command := range recipe.Commands {
		if command.History {
			return fmt.Sprintf("the recipe's history command %q has no cordoned check yet (#4003)",
				strings.Join(command.Argv, " "))
		}
	}
	return ""
}

func (m *cordonedModeMove) record(ctx context.Context, mode domain.ProjectCordonedMode) error {
	if err := m.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordProjectCordonedMode(ctx, mode)
	}); err != nil {
		return fmt.Errorf("record project %s cordoned mode: %w", m.project, err)
	}
	return nil
}

type cordonedRoleCheck struct {
	store   *store.Store
	agents  engine.AgentSelection
	tree    agenttree.Tree
	prompts map[domain.RoleName]domain.Digest
	clis    cordonedReviewCLIs
	now     func() time.Time
}

type cordonedReviewCLIs struct{ codex, antigravity bool }

func (c cordonedRoleCheck) waits(ctx context.Context) []string {
	var waits []string
	for _, role := range []domain.RoleName{domain.RoleSpecifier, domain.RoleImplementer, domain.RoleRemediator} {
		_, err := c.agents.CheckRole(ctx, c.store, role, domain.BackendCordonedHostProcess, c.prompts[role], c.now())
		if err != nil {
			waits = append(waits, fmt.Sprintf("the %s's cordoned launch: %v", role, err))
		}
	}
	if err := c.reviewer(ctx); err != nil {
		waits = append(waits, fmt.Sprintf("the %s's cordoned launch: %v", domain.RoleReviewer, err))
	}
	return waits
}

func (c cordonedRoleCheck) reviewer(ctx context.Context) error {
	provider, err := ReviewProviderFor(ctx, c.store, c.tree, domain.RoleReviewer)
	if err != nil {
		return err
	}
	if err := reviewerHasCordonedLaunch(provider, c.clis); err != nil {
		return err
	}
	agent, err := composableReviewAgent(CheckReviewRoleAgent(
		ctx, c.store, c.tree, ReviewRole(domain.RoleReviewer, provider, nil), c.now()))
	if err != nil {
		return err
	}
	return engine.CheckCordonedReviewCoverage(ctx, c.store, agent)
}

func reviewerHasCordonedLaunch(provider reviewjournal.RoutedReviewProvider, clis cordonedReviewCLIs) error {
	switch provider.Vendor {
	case domain.AgentVendorClaude:
		return nil
	case domain.AgentVendorCodex:
		if clis.codex {
			return nil
		}
		return fmt.Errorf("the reviewer line runs harness client %s: %w", provider.HarnessClient, errNoCordonedCodexCLI)
	case domain.AgentVendorAntigravity:
		if clis.antigravity {
			return nil
		}
		return fmt.Errorf("the reviewer line runs harness client %s: %w", provider.HarnessClient, errNoCordonedAntigravityCLI)
	}
	return fmt.Errorf("the reviewer line runs harness client %s, which has no cordoned review launch",
		provider.HarnessClient)
}

type tipRecipeReader struct {
	observeTip func(ctx context.Context, repo, branch string) (string, error)
	fetchTip   func(ctx context.Context, repo, branch, tipSHA, dir string) (int64, error)
}

func (r tipRecipeReader) tip(ctx context.Context, authority engine.ProjectAuthority) (string, error) {
	return r.observeTip(ctx, authority.Repo, authority.BaseRef)
}

func (r tipRecipeReader) read(ctx context.Context, authority engine.ProjectAuthority, tip string) ([]byte, error) {
	scratch, err := os.MkdirTemp("", "freesided-cordoned-mode-")
	if err != nil {
		return nil, fmt.Errorf("create fetch scratch: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort cleanup of an evaluator-owned checkout
	return r.checkout(ctx, authority, tip, filepath.Join(scratch, "checkout"))
}

func (r tipRecipeReader) checkout(
	ctx context.Context, authority engine.ProjectAuthority, tip, dir string,
) ([]byte, error) {
	fetched, err := r.fetchTip(ctx, authority.Repo, authority.BaseRef, tip, dir)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", tip, err)
	}
	if fetched != authority.RepositoryID {
		return nil, fmt.Errorf("%s carries repository id %d, the settings name %d",
			authority.Repo, fetched, authority.RepositoryID)
	}
	return verify.ReadRecipeAtCommit(ctx, "git", dir, tip)
}

func composeCordonedModeMoves(
	st *store.Store, wiring *ClaudeComposition, classProof func(context.Context) error, logger *slog.Logger,
) *cordonedModeMoves {
	served := wiring.served
	if served.SettingsRevisions == nil {
		return nil
	}
	utcNow := func() time.Time { return time.Now().UTC() }
	roles := cordonedRoleCheck{
		store: st, agents: *wiring.env.Agents, tree: wiring.env.Agents.Tree,
		prompts: map[domain.RoleName]domain.Digest{
			domain.RoleSpecifier:   wiring.specificationPromptPackage,
			domain.RoleImplementer: wiring.env.PromptPackageDigest,
			domain.RoleRemediator:  wiring.remediationPromptPackage,
		},
		now: utcNow,
	}
	if wiring.cordon != nil {
		roles.clis = cordonedReviewCLIs{
			codex: wiring.cordon.Backend.HasCodexCLI(), antigravity: wiring.cordon.Backend.HasAntigravityCLI(),
		}
	}
	recipes := tipRecipeReader{observeTip: wiring.observeRepositoryTip, fetchTip: wiring.fetchTip}
	moves := &cordonedModeMoves{newMove: func(project domain.ProjectID) *cordonedModeMove {
		return &cordonedModeMove{
			store: st, project: project, authority: wiring.projectAuthority,
			classProof: classProof, roles: roles.waits, observeTip: recipes.tip, readRecipe: recipes.read,
			now: utcNow, logger: logger.With("subsystem", "cordoned_mode_move"),
		}
	}}
	for _, project := range served.served() {
		moves.add(project.ProjectID)
	}
	return moves
}
