package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ServedProject struct {
	ProjectID         domain.ProjectID
	Repo              string
	RepositoryID      int64
	BaseRef           string
	AgentImage        domain.ImageRef
	RecipeBinding     *domain.RecipeBinding
	SettingsRevisions *domain.SettingsRevisions
}

func (s RunSettings) servedProject() ServedProject {
	project := ServedProject{
		ProjectID: s.ProjectID, Repo: s.Project.Repository.Repo, RepositoryID: s.Project.Repository.RepositoryID,
		BaseRef: s.Project.Repository.BaseRef, SettingsRevisions: s.revisions(),
	}
	if s.Project.AgentImage != nil {
		project.AgentImage = *s.Project.AgentImage
	}
	if s.Project.RecipeBinding != nil {
		binding := *s.Project.RecipeBinding
		project.RecipeBinding = &binding
	}
	return project
}

func (p ServedProject) hasImage() bool { return p.RecipeBinding == nil }

func (c ClaudeDriverConfig) served() []ServedProject {
	if len(c.Served) != 0 {
		return c.Served
	}
	return []ServedProject{{
		ProjectID: c.ProjectID, Repo: c.Repo, RepositoryID: c.RepositoryID, BaseRef: c.BaseRef,
		AgentImage: c.AgentImage, RecipeBinding: c.RecipeBinding, SettingsRevisions: c.SettingsRevisions,
	}}
}

func (c ClaudeDriverConfig) serving(projects []ServedProject) ClaudeDriverConfig {
	first := projects[0]
	c.Served = projects
	c.ProjectID, c.Repo, c.RepositoryID, c.BaseRef = first.ProjectID, first.Repo, first.RepositoryID, first.BaseRef
	c.AgentImage, c.RecipeBinding, c.SettingsRevisions = first.AgentImage, first.RecipeBinding, first.SettingsRevisions
	return c
}

func (c ClaudeDriverConfig) servedRepositories() []ServedProject {
	var repositories []ServedProject
	seen := map[int64]bool{}
	for _, project := range c.served() {
		if !seen[project.RepositoryID] {
			seen[project.RepositoryID] = true
			repositories = append(repositories, project)
		}
	}
	return repositories
}

func (c ClaudeDriverConfig) servedRepository(repositoryID int64) (ServedProject, bool) {
	for _, project := range c.served() {
		if project.RepositoryID == repositoryID {
			return project, true
		}
	}
	return ServedProject{}, false
}

func (c ClaudeDriverConfig) servedRepositoryIDs() []int64 {
	var ids []int64
	for _, project := range c.servedRepositories() {
		ids = append(ids, project.RepositoryID)
	}
	return ids
}

func (c ClaudeDriverConfig) hasNoImageProject() bool {
	for _, project := range c.served() {
		if !project.hasImage() {
			return true
		}
	}
	return false
}

func (c ClaudeDriverConfig) hasImageProject() bool {
	for _, project := range c.served() {
		if project.hasImage() {
			return true
		}
	}
	return false
}

func (c ClaudeDriverConfig) imageServedRepositories() []ServedProject {
	var repositories []ServedProject
	for _, repository := range c.servedRepositories() {
		if repository.hasImage() {
			repositories = append(repositories, repository)
		}
	}
	return repositories
}

func (c ClaudeDriverConfig) noImageRepositoryIDs() map[int64]bool {
	ids := map[int64]bool{}
	for _, project := range c.served() {
		if !project.hasImage() {
			ids[project.RepositoryID] = true
		}
	}
	return ids
}

type repositorySet struct {
	mu  sync.Mutex
	ids map[int64]bool
}

func newRepositorySet(ids map[int64]bool) *repositorySet {
	return &repositorySet{ids: maps.Clone(ids)}
}

func (s *repositorySet) add(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids == nil {
		s.ids = map[int64]bool{}
	}
	s.ids[id] = true
}

func (s *repositorySet) has(id int64) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ids[id]
}

func (c ClaudeDriverConfig) defaultWardImage() domain.ImageRef {
	if c.AgentImage != "" {
		return c.AgentImage
	}
	for _, project := range c.served() {
		if project.AgentImage != "" {
			return project.AgentImage
		}
	}
	return c.AgentBaseImage
}

type wardUse struct {
	store     *store.Store
	authority engine.ProjectAuthoritySource
	logger    *slog.Logger

	off atomic.Bool

	mu         sync.Mutex
	everServed []ServedProject
}

func newWardUse(
	st *store.Store, authority engine.ProjectAuthoritySource, served []ServedProject, logger *slog.Logger,
) *wardUse {
	return &wardUse{store: st, authority: authority, logger: logger, everServed: slices.Clone(served)}
}

func (w *wardUse) add(project ServedProject) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.everServed = append(w.everServed, project)
}

func (w *wardUse) startServes(served []ServedProject) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.everServed = slices.Clone(served)
}

func (w *wardUse) isOff() bool { return w != nil && w.off.Load() }

func (w *wardUse) writerClass() domain.RunnerBackendClass {
	if w.isOff() {
		return domain.BackendCordonedHostProcess
	}
	return domain.BackendFreshVMReadOnlyVolumeHandoff
}

func (w *wardUse) decideOff(ctx context.Context) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.off.Load() {
		return true
	}
	var needed bool
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		needed, err = wardNeeded(ctx, tx, w.authority, w.everServed)
		return err
	}); err != nil {
		w.logger.Warn("could not read whether every project moved to cordoned mode; the ward stays in use", "error", err)
		return false
	}
	if needed {
		return false
	}
	w.off.Store(true)
	w.logger.Info("no project uses the ward; its checks stay off until the daemon restarts")
	return true
}

func wardNeeded(
	ctx context.Context, tx *store.ReadTx, source engine.ProjectAuthoritySource, served []ServedProject,
) (bool, error) {
	for _, project := range served {
		if project.hasImage() {
			return true, nil
		}
		authority, err := source(ctx, tx, project.ProjectID)
		if err != nil {
			return true, fmt.Errorf("project %s: %w", project.ProjectID, err)
		}
		if authority.RecipeBinding == nil || !authority.MovedToCordoned {
			return true, nil
		}
	}
	return len(served) == 0, nil
}

func sameRepositoryCheckout(a, b ServedProject) bool {
	return a.Repo == b.Repo && a.BaseRef == b.BaseRef
}

func (c ClaudeDriverConfig) validateServed() error {
	if len(c.Served) == 0 {
		return nil
	}
	first := c.Served[0]
	if first.ProjectID != c.ProjectID || first.Repo != c.Repo || first.RepositoryID != c.RepositoryID ||
		first.BaseRef != c.BaseRef || first.AgentImage != c.AgentImage {
		return fmt.Errorf("the first served project %q is not the one the configuration names, %q", first.ProjectID, c.ProjectID)
	}
	projects := map[domain.ProjectID]bool{}
	repositories := map[int64]ServedProject{}
	for _, project := range c.Served {
		switch {
		case project.ProjectID == "" || projects[project.ProjectID]:
			return fmt.Errorf("served project %q is unnamed or listed twice", project.ProjectID)
		case project.RepositoryID <= 0 || publish.ValidateRepository(project.Repo) != nil:
			return fmt.Errorf("served project %q names no valid transport repository", project.ProjectID)
		case publish.ValidateBranchName(project.BaseRef) != nil:
			return fmt.Errorf("served project %q names no valid transport branch", project.ProjectID)
		case project.AgentImage != "" && project.RecipeBinding != nil:
			return fmt.Errorf("served project %q sets both an agent image and a recipe binding", project.ProjectID)
		}
		projects[project.ProjectID] = true
		if other, ok := repositories[project.RepositoryID]; ok {
			if !sameRepositoryCheckout(other, project) {
				return fmt.Errorf("repository %d is served as %s@%s by %q and %s@%s by %q; one repository has one name and one branch",
					project.RepositoryID, other.Repo, other.BaseRef, other.ProjectID, project.Repo, project.BaseRef, project.ProjectID)
			}
			if other.hasImage() != project.hasImage() {
				return fmt.Errorf("repository %d is served both with and without an agent image by %q and %q",
					project.RepositoryID, other.ProjectID, project.ProjectID)
			}
		}
		repositories[project.RepositoryID] = project
		if project.SettingsRevisions != nil {
			if err := project.SettingsRevisions.Validate(); err != nil {
				return fmt.Errorf("served project %q settings: %w", project.ProjectID, err)
			}
		}
	}
	return nil
}

type LeftOutProject struct {
	ProjectID  domain.ProjectID
	Cause, Fix string
	Err        error
	image      bool
}

func leftOutErrors(projects []LeftOutProject) error {
	errs := make([]error, 0, len(projects))
	for _, project := range projects {
		errs = append(errs, project.Err)
	}
	return errors.Join(errs...)
}

func leftOutForSettings(project domain.ProjectID, err error) LeftOutProject {
	out := LeftOutProject{
		ProjectID: project, Err: err, Cause: err.Error(),
		Fix: fmt.Sprintf("fix the section with freesided settings set -project %s", project),
	}
	if errors.Is(err, store.ErrProjectRepositoryMismatch) {
		out.Fix = fmt.Sprintf("set the repository it was onboarded with, using freesided settings set -project %s "+
			"-section repository", project)
	}
	return out
}

func leftOutForRecipeSource(project, first ServedProject) LeftOutProject {
	cause := fmt.Sprintf("project %s already serves repository %d with a different image configuration than %s; "+
		"one repository cannot be served both with and without an agent image",
		first.ProjectID, first.RepositoryID, project.ProjectID)
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: errors.New(cause), Cause: cause, image: project.hasImage(),
		Fix: fmt.Sprintf("give both projects on repository %d the same image mode with freesided settings set -project %s, "+
			"or turn one of them off", first.RepositoryID, project.ProjectID),
	}
}

func leftOutForRepository(project, first ServedProject) LeftOutProject {
	cause := fmt.Sprintf("project %s already serves repository %d as %s at %s, and this project names it %s at %s",
		first.ProjectID, first.RepositoryID, first.Repo, first.BaseRef, project.Repo, project.BaseRef)
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: errors.New(cause), Cause: cause, image: project.hasImage(),
		Fix: fmt.Sprintf("give both projects one repository name and branch with freesided settings set -project %s "+
			"-section repository, or turn one of them off", project.ProjectID),
	}
}

func leftOutForImage(project ServedProject, err error) LeftOutProject {
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: err, image: project.hasImage(),
		Cause: fmt.Sprintf("its project image can't run: %v", err),
		Fix: fmt.Sprintf("build and record the image for %s, then set it with freesided settings set -project %s "+
			"-section agent_image", project.Repo, project.ProjectID),
	}
}

func leftOutForPointer(project ServedProject, recorded string) LeftOutProject {
	err := fmt.Errorf("admitted image repository %q disagrees with configured %q: %w",
		recorded, project.Repo, domain.ErrRepositoryIdentityMismatch)
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: err, image: project.hasImage(),
		Cause: fmt.Sprintf("the image admitted for repository %d was recorded for %s, and this project names it %s",
			project.RepositoryID, recorded, project.Repo),
		Fix: fmt.Sprintf("set the repository name it was recorded under, using freesided settings set -project %s "+
			"-section repository, with an agent_image recorded for that name", project.ProjectID),
	}
}

func leftOutForBinding(project ServedProject, err error) LeftOutProject {
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: err, image: project.hasImage(),
		Cause: fmt.Sprintf("it is bound to another repository: %v", err),
		Fix: fmt.Sprintf("set the repository it was onboarded with, using freesided settings set -project %s "+
			"-section repository", project.ProjectID),
	}
}

func leftOutForBase(project ServedProject, err error) LeftOutProject {
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: err, image: project.hasImage(),
		Cause: fmt.Sprintf("the base of %s@%s can't be read: %v", project.Repo, project.BaseRef, err),
		Fix: fmt.Sprintf("check that the GitHub App is installed on %s, that %s exists there, and that GitHub is "+
			"reachable", project.Repo, project.BaseRef),
	}
}

type startedProjects struct {
	cfg         ClaudeDriverConfig
	preparation []string
	images      map[domain.ProjectID]domain.ProjectImage
	tips        map[int64]domain.BaseRevision
	leftOut     []LeftOutProject
}

func (s startedProjects) without(leftOut []LeftOutProject) startedProjects {
	if len(leftOut) == 0 {
		return s
	}
	kept := slices.DeleteFunc(slices.Clone(s.cfg.served()), func(project ServedProject) bool {
		return slices.ContainsFunc(leftOut, func(out LeftOutProject) bool { return out.ProjectID == project.ProjectID })
	})
	if len(kept) != 0 {
		s.cfg = s.cfg.serving(kept)
	}
	s.leftOut = append(slices.Clone(s.leftOut), leftOut...)
	return s
}

func (s startedProjects) seeds() map[int64]domain.ImageRef {
	seeds := map[int64]domain.ImageRef{}
	for _, repository := range s.cfg.imageServedRepositories() {
		seeds[repository.RepositoryID] = s.images[repository.ProjectID].ImageRef
	}
	return seeds
}

func prepareServedProjects(ctx context.Context, st *store.Store, cfg ClaudeDriverConfig) (startedProjects, error) {
	started := startedProjects{cfg: cfg, images: map[domain.ProjectID]domain.ProjectImage{}}
	if cfg.OperatingMode != domain.ModeUnattended || !cfg.hasImageProject() {
		return started, nil
	}
	var refused []LeftOutProject
	for _, project := range cfg.served() {
		if len(cfg.Served) != 0 && !project.hasImage() {
			continue
		}
		var (
			image domain.ProjectImage
			found bool
		)
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			image, found, err = tx.GetProjectImageByRef(ctx, project.AgentImage)
			return err
		}); err != nil {
			return startedProjects{}, fmt.Errorf("resolve project image: %w", err)
		}
		preparation, err := projectimage.ResolvePreparation(image, found, project.AgentImage, project.Repo, project.RepositoryID)
		if err != nil {
			refused = append(refused, leftOutForImage(project, err))
			continue
		}
		started.preparation, started.images[project.ProjectID] = preparation, image
	}
	if len(refused) == len(cfg.served()) {
		return startedProjects{}, leftOutErrors(refused)
	}
	return started.without(refused), nil
}

func startServedProjects(
	ctx context.Context, st *store.Store, started startedProjects,
	observe func(ctx context.Context, repo, branch string) (string, error), now time.Time, logger *slog.Logger,
) (startedProjects, error) {
	started.tips = map[int64]domain.BaseRevision{}
	unread := map[int64]error{}
	var refused []LeftOutProject
	for _, project := range started.cfg.served() {
		if err := bindStartupProject(ctx, st, project); err != nil {
			if !errors.Is(err, store.ErrImmutableConflict) {
				return startedProjects{}, err
			}
			refused = append(refused, leftOutForBinding(project, err))
			continue
		}
		_, read := started.tips[project.RepositoryID]
		if err := unread[project.RepositoryID]; err == nil && !read {
			tip, err := startupRepositoryTip(ctx, st, project, observe, now, logger)
			switch {
			case err == nil:
				started.tips[project.RepositoryID] = tip
			case ctx.Err() == nil && unreadableTip(err):
				unread[project.RepositoryID] = err
			default:
				return startedProjects{}, err
			}
		}
		if err := unread[project.RepositoryID]; err != nil {
			refused = append(refused, leftOutForBase(project, err))
			continue
		}
		if image, ok := started.images[project.ProjectID]; ok {
			if err := seedAdmittedImagePointer(ctx, st, image, now, logger); err != nil {
				return startedProjects{}, err
			}
		}
	}
	if len(refused) == len(started.cfg.served()) {
		return startedProjects{}, leftOutErrors(refused)
	}
	return started.without(refused), nil
}

func unreadableTip(err error) bool {
	return errors.Is(err, exec.ErrInputUnavailable) || errors.Is(err, domain.ErrRepositoryIdentityMismatch)
}

func composeProjectReadiness(
	st *store.Store, cfg ClaudeDriverConfig, reviewConfigurationDigest domain.Digest,
	github projectReadinessGitHub, now func() time.Time,
) *projectReadinessSet {
	authority := projectAuthoritySource(cfg)
	set := &projectReadinessSet{newEvaluator: func(project ServedProject) *projectReadinessEvaluator {
		return &projectReadinessEvaluator{
			store: st, project: project.ProjectID, composed: project.SettingsRevisions,
			authority: authority, agentImage: project.AgentImage,
			reviewConfigurationDigest: reviewConfigurationDigest, github: github, now: now,
		}
	}}
	for _, project := range cfg.served() {
		set.add(project)
	}
	return set
}

func readinessBaseInputs(
	cfg ClaudeDriverConfig, memo *baseInputsMemo,
	fetch func(ctx context.Context, repo, branch, baseSHA, dir string) (int64, error),
) func(context.Context, readinessRepository, string, domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error) {
	return func(
		ctx context.Context, repository readinessRepository, baseSHA string, layout domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error) {
		served, ok := cfg.servedRepository(repository.repositoryID)
		if ok && served.Repo == repository.repo && served.BaseRef == repository.baseRef {
			return memo.read(ctx, repository.repositoryID, baseSHA, layout)
		}
		ctx, cancel := context.WithTimeout(ctx, baseFetchTimeout)
		defer cancel()
		return ObserveCompositionBaseInputs(ctx, func(ctx context.Context, dir string) (int64, error) {
			return fetch(ctx, repository.repo, repository.baseRef, baseSHA, dir)
		}, repository.repositoryID, baseSHA, layout)
	}
}

func leftOutForNoImageStart(project ServedProject) LeftOutProject {
	cause := fmt.Sprintf("this daemon started serving no project without a project image, so it hasn't checked "+
		"the agent base image %s runs on", project.ProjectID)
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: errors.New(cause), Cause: cause,
		Fix: "keep the project enabled",
	}
}

const liveServedProjectsInterval = projectReadinessRetryInterval

type liveServedProjects struct {
	store            *store.Store
	instanceRevision int
	noImageAtStart   bool
	imageProjects    map[domain.ProjectID]bool
	imageRepos       map[int64]ServedProject
	startLeftOut     []LeftOutProject
	readiness        *projectReadinessSet
	moves            *cordonedModeMoves
	noImageRepos     *repositorySet
	ward             *wardUse
	observeTip       func(ctx context.Context, repo, branch string) (string, error)
	lock             sync.Locker
	now              func() time.Time
	logger           *slog.Logger

	mu                  sync.Mutex
	served              map[domain.ProjectID]ServedProject
	addServedRepository func(int64)
}

func newLiveServedProjects(
	st *store.Store, cfg ClaudeDriverConfig, startLeftOut []LeftOutProject, readiness *projectReadinessSet,
	moves *cordonedModeMoves, noImageRepos *repositorySet, ward *wardUse,
	observeTip func(ctx context.Context, repo, branch string) (string, error),
	lock sync.Locker, now func() time.Time, logger *slog.Logger,
) *liveServedProjects {
	live := &liveServedProjects{
		store: st, instanceRevision: cfg.SettingsRevisions.Instance, startLeftOut: slices.Clone(startLeftOut),
		imageProjects: map[domain.ProjectID]bool{}, imageRepos: map[int64]ServedProject{},
		readiness: readiness, moves: moves, noImageRepos: noImageRepos, ward: ward, observeTip: observeTip,
		lock: lock, now: now, logger: logger, served: map[domain.ProjectID]ServedProject{},
	}
	for _, project := range cfg.served() {
		if project.hasImage() {
			live.imageProjects[project.ProjectID] = true
			if _, ok := live.imageRepos[project.RepositoryID]; !ok {
				live.imageRepos[project.RepositoryID] = project
			}
			continue
		}
		live.noImageAtStart = true
		live.served[project.ProjectID] = project
	}
	return live
}

func (l *liveServedProjects) servingRepositories(add func(int64)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.addServedRepository = add
}

func (l *liveServedProjects) projects() []domain.ProjectID {
	l.mu.Lock()
	defer l.mu.Unlock()
	serving := maps.Clone(l.imageProjects)
	for id := range l.served {
		serving[id] = true
	}
	return slices.Sorted(maps.Keys(serving))
}

func (l *liveServedProjects) watches() []repositoryTipWatch {
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := map[int64]bool{}
	var watches []repositoryTipWatch
	for _, id := range slices.Sorted(maps.Keys(l.served)) {
		project := l.served[id]
		if seen[project.RepositoryID] {
			continue
		}
		seen[project.RepositoryID] = true
		watches = append(watches, repositoryTipWatch{
			Repo: project.Repo, RepositoryID: project.RepositoryID, Branch: project.BaseRef,
		})
	}
	return watches
}

func (l *liveServedProjects) run(ctx context.Context) {
	ticker := time.NewTicker(liveServedProjectsInterval)
	defer ticker.Stop()
	for {
		if err := l.pass(ctx); err != nil && ctx.Err() == nil {
			l.logger.Warn("served projects pass failed; the projects served before it stay served", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (l *liveServedProjects) pass(ctx context.Context) error {
	var switches storedSwitches
	if err := l.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		switches, err = readSwitchesIn(ctx, tx, l.logger)
		return err
	}); err != nil {
		return fmt.Errorf("read the project switches: %w", err)
	}
	projects, leftOut, err := loadEnabledProjects(ctx, l.store, switches.enabled)
	if err != nil {
		return err
	}
	decided := map[domain.ProjectID]bool{}
	imageNow := map[domain.ProjectID]bool{}
	var cards []LeftOutProject
	for _, out := range slices.Concat(switches.refused, leftOut) {
		if out.image || l.imageProjects[out.ProjectID] {
			imageNow[out.ProjectID] = out.image
			continue
		}
		decided[out.ProjectID] = true
		cards = append(cards, out)
	}
	var wanted []ServedProject
	for _, settings := range projects {
		project := settings.servedProject()
		if project.hasImage() || l.imageProjects[project.ProjectID] {
			imageNow[project.ProjectID] = project.hasImage()
			continue
		}
		decided[project.ProjectID] = true
		if out, refused := l.refusal(project); refused {
			cards = append(cards, out)
			continue
		}
		wanted = append(wanted, project)
	}
	l.mu.Lock()
	current := maps.Clone(l.served)
	l.mu.Unlock()
	var failures []error
	kept := map[domain.ProjectID]bool{}
	for id := range current {
		kept[id] = imageNow[id]
	}
	for _, project := range wanted {
		prior, served := current[project.ProjectID]
		if served && samePlace(prior, project) {
			kept[project.ProjectID] = true
			continue
		}
		out, err := l.serve(ctx, project)
		switch {
		case err != nil:
			failures = append(failures, err)
			kept[project.ProjectID] = served
		case out != nil:
			cards = append(cards, *out)
		default:
			kept[project.ProjectID] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(current)) {
		if !kept[id] {
			l.drop(id)
		}
	}
	if len(failures) != 0 {
		return errors.Join(failures...)
	}
	cards = append(l.standingStartCards(decided, switches.enabled), cards...)
	l.lock.Lock()
	defer l.lock.Unlock()
	return convergeLeftOutProjects(ctx, l.store, ExecutionConfigured, cards, l.now)
}

func samePlace(a, b ServedProject) bool {
	return a.RepositoryID == b.RepositoryID && sameRepositoryCheckout(a, b)
}

func (l *liveServedProjects) refusal(project ServedProject) (LeftOutProject, bool) {
	if !l.noImageAtStart {
		return leftOutForNoImageStart(project), true
	}
	if first, ok := l.imageRepos[project.RepositoryID]; ok {
		return leftOutForRecipeSource(project, first), true
	}
	return LeftOutProject{}, false
}

func (l *liveServedProjects) serve(ctx context.Context, project ServedProject) (*LeftOutProject, error) {
	l.mu.Lock()
	addServedRepository := l.addServedRepository
	l.mu.Unlock()
	if addServedRepository != nil {
		addServedRepository(project.RepositoryID)
	}
	l.noImageRepos.add(project.RepositoryID)
	if err := bindStartupProject(ctx, l.store, project); err != nil {
		if !errors.Is(err, store.ErrImmutableConflict) {
			return nil, err
		}
		out := leftOutForBinding(project, err)
		return &out, nil
	}
	if _, err := startupRepositoryTip(ctx, l.store, project, l.observeTip, l.now().UTC(), l.logger); err != nil {
		if ctx.Err() != nil || !unreadableTip(err) {
			return nil, err
		}
		l.logger.Warn("could not read the project's base", "project", project.ProjectID, "error", err)
		out := leftOutForBase(project, err)
		out.Cause = fmt.Sprintf("the base of %s@%s can't be read", project.Repo, project.BaseRef)
		return &out, nil
	}
	project.SettingsRevisions = &domain.SettingsRevisions{
		Instance: l.instanceRevision, Project: project.SettingsRevisions.Project,
	}
	l.ward.add(project)
	l.mu.Lock()
	l.served[project.ProjectID] = project
	l.mu.Unlock()
	l.readiness.add(project)
	if l.moves != nil {
		l.moves.add(project.ProjectID)
	}
	l.logger.Info("serving the project", "project", project.ProjectID, "repo", project.Repo, "branch", project.BaseRef)
	return nil, nil
}

func (l *liveServedProjects) drop(project domain.ProjectID) {
	l.mu.Lock()
	delete(l.served, project)
	l.mu.Unlock()
	l.readiness.remove(project)
	if l.moves != nil {
		l.moves.remove(project)
	}
	l.logger.Info("stopped serving the project", "project", project)
}

func (l *liveServedProjects) standingStartCards(
	decided map[domain.ProjectID]bool, enabled []domain.ProjectID,
) []LeftOutProject {
	var standing []LeftOutProject
	for _, out := range l.startLeftOut {
		if decided[out.ProjectID] || (!out.image && !slices.Contains(enabled, out.ProjectID)) {
			continue
		}
		standing = append(standing, out)
	}
	return standing
}
