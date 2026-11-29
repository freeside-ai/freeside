package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// ServedProject is one project a composition serves: the values its loops,
// image selection, readiness, and repository binding read, which differ from
// project to project. Everything else in a ClaudeDriverConfig is the
// instance's. A gate that grants a task something reads the project's
// current settings instead (StoredProjectAuthority), never this start-time
// copy.
type ServedProject struct {
	ProjectID    domain.ProjectID
	Repo         string
	RepositoryID int64
	BaseRef      string
	AgentImage   domain.ImageRef
	// SettingsRevisions are the stored revisions the project was composed
	// from, nil for a settings file or flags.
	SettingsRevisions *domain.SettingsRevisions
}

// servedProject is the project these settings describe.
func (s RunSettings) servedProject() ServedProject {
	project := ServedProject{
		ProjectID: s.ProjectID, Repo: s.Project.Repository.Repo, RepositoryID: s.Project.Repository.RepositoryID,
		BaseRef: s.Project.Repository.BaseRef, SettingsRevisions: s.revisions(),
	}
	if s.Project.AgentImage != nil {
		project.AgentImage = *s.Project.AgentImage
	}
	return project
}

// served lists the projects this configuration serves, never empty. A
// stored start lists them in Served; a configuration from a settings file or
// flags serves the one project its own fields name.
func (c ClaudeDriverConfig) served() []ServedProject {
	if len(c.Served) != 0 {
		return c.Served
	}
	return []ServedProject{{
		ProjectID: c.ProjectID, Repo: c.Repo, RepositoryID: c.RepositoryID, BaseRef: c.BaseRef,
		AgentImage: c.AgentImage, SettingsRevisions: c.SettingsRevisions,
	}}
}

// serving returns c serving projects, which is not empty. c's own project
// fields follow the first one, so the parts that need any one served
// project's value (model discovery's probe image, ward's default image) read
// one that is served. The fields it leaves alone (AllowedPaths, ApprovedRecipe,
// HandBackLabel, WriterClass) reach no gate here: only fixedProjectAuthority
// reads them, for a composition from flags or a settings file, which serves
// one project.
func (c ClaudeDriverConfig) serving(projects []ServedProject) ClaudeDriverConfig {
	first := projects[0]
	c.Served = projects
	c.ProjectID, c.Repo, c.RepositoryID, c.BaseRef = first.ProjectID, first.Repo, first.RepositoryID, first.BaseRef
	c.AgentImage, c.SettingsRevisions = first.AgentImage, first.SettingsRevisions
	return c
}

// servedRepositories lists the served repositories, each as its first
// project in serving order. Two served projects on one repository name the
// same branch (validateServed).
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

// servedRepository is the served repository repositoryID names.
func (c ClaudeDriverConfig) servedRepository(repositoryID int64) (ServedProject, bool) {
	for _, project := range c.served() {
		if project.RepositoryID == repositoryID {
			return project, true
		}
	}
	return ServedProject{}, false
}

// servedRepositoryIDs lists the served repositories' IDs.
func (c ClaudeDriverConfig) servedRepositoryIDs() []int64 {
	var ids []int64
	for _, project := range c.servedRepositories() {
		ids = append(ids, project.RepositoryID)
	}
	return ids
}

// sameRepositoryCheckout reports whether two projects name their repository
// and its branch the same way, as two projects on one repository must.
func sameRepositoryCheckout(a, b ServedProject) bool {
	return a.Repo == b.Repo && a.BaseRef == b.BaseRef
}

// validateServed holds a served list to the rules the configuration's own
// project fields meet, and to one name and branch per repository, which the
// repository's loops, its tip watch, and its base fetches all read. The
// list's first project must be the one the configuration's own fields name.
// A project with no agent image is served only alone, under the
// configuration's own recipe binding (ErrNoImageServedBeside).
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
		case project.AgentImage == "" && (c.RecipeBinding == nil || len(c.Served) != 1):
			return fmt.Errorf("served project %q has no agent image: %w", project.ProjectID, ErrNoImageServedBeside)
		case project.RepositoryID <= 0 || publish.ValidateRepository(project.Repo) != nil:
			return fmt.Errorf("served project %q names no valid transport repository", project.ProjectID)
		case publish.ValidateBranchName(project.BaseRef) != nil:
			return fmt.Errorf("served project %q names no valid transport branch", project.ProjectID)
		}
		projects[project.ProjectID] = true
		if other, ok := repositories[project.RepositoryID]; ok && !sameRepositoryCheckout(other, project) {
			return fmt.Errorf("repository %d is served as %s@%s by %q and %s@%s by %q; one repository has one name and one branch",
				project.RepositoryID, other.Repo, other.BaseRef, other.ProjectID, project.Repo, project.BaseRef, project.ProjectID)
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

// LeftOutProject is an enabled project a start does not serve: the cause and
// the operator's fix its card names (convergeLeftOutProjects), and the error
// the start fails with when no project is left to serve.
type LeftOutProject struct {
	ProjectID  domain.ProjectID
	Cause, Fix string
	Err        error
}

// leftOutErrors is why a start serves no project: every project's error.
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

func leftOutForNoImage(project domain.ProjectID) LeftOutProject {
	named := &HostCheckError{
		Check: "project_image",
		Evidence: fmt.Sprintf("project %q binds its recipe with recipe_binding and has no agent_image, "+
			"and a project with no project image is served only alone, while other projects are enabled", project),
		Fix: "disable the other projects, or set this project's image with freesided settings set " +
			"-section agent_image after clearing recipe_binding",
		Err: ErrNoImageServedBeside,
	}
	return LeftOutProject{ProjectID: project, Err: named, Cause: named.Evidence, Fix: named.Fix}
}

func leftOutForRepository(project, first ServedProject) LeftOutProject {
	cause := fmt.Sprintf("project %s already serves repository %d as %s at %s, and this project names it %s at %s",
		first.ProjectID, first.RepositoryID, first.Repo, first.BaseRef, project.Repo, project.BaseRef)
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: errors.New(cause), Cause: cause,
		Fix: fmt.Sprintf("give both projects one repository name and branch with freesided settings set -project %s "+
			"-section repository, or turn one of them off", project.ProjectID),
	}
}

func leftOutForImage(project ServedProject, err error) LeftOutProject {
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: err,
		Cause: fmt.Sprintf("its project image can't run: %v", err),
		Fix: fmt.Sprintf("build and record the image for %s, then set it with freesided settings set -project %s "+
			"-section agent_image", project.Repo, project.ProjectID),
	}
}

func leftOutForPointer(project ServedProject, recorded string) LeftOutProject {
	err := fmt.Errorf("admitted image repository %q disagrees with configured %q: %w",
		recorded, project.Repo, domain.ErrRepositoryIdentityMismatch)
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: err,
		Cause: fmt.Sprintf("the image admitted for repository %d was recorded for %s, and this project names it %s",
			project.RepositoryID, recorded, project.Repo),
		Fix: fmt.Sprintf("set the repository name it was recorded under, using freesided settings set -project %s "+
			"-section repository, with an agent_image recorded for that name", project.ProjectID),
	}
}

func leftOutForBinding(project ServedProject, err error) LeftOutProject {
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: err,
		Cause: fmt.Sprintf("it is bound to another repository: %v", err),
		Fix: fmt.Sprintf("set the repository it was onboarded with, using freesided settings set -project %s "+
			"-section repository", project.ProjectID),
	}
}

func leftOutForBase(project ServedProject, err error) LeftOutProject {
	return LeftOutProject{
		ProjectID: project.ProjectID, Err: err,
		Cause: fmt.Sprintf("the base of %s@%s can't be read: %v", project.Repo, project.BaseRef, err),
		Fix: fmt.Sprintf("check that the GitHub App is installed on %s, that %s exists there, and that GitHub is "+
			"reachable", project.Repo, project.BaseRef),
	}
}

// startedProjects is what a start's per-project checks have left: cfg serves
// the projects that passed, and leftOut names the others.
type startedProjects struct {
	cfg ClaudeDriverConfig
	// preparation is the workspace hydration every served image runs. It is
	// one value because ResolvePreparation accepts only the fixed
	// projectimage.PreparationPath.
	preparation []string
	// images holds each served project's recorded image, unattended only.
	images  map[domain.ProjectID]domain.ProjectImage
	tips    map[int64]domain.BaseRevision
	leftOut []LeftOutProject
}

// without drops the projects left out from what the start serves.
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

// seeds is the image each served repository's pointer was seeded from: its
// first project's.
func (s startedProjects) seeds() map[int64]domain.ImageRef {
	seeds := map[int64]domain.ImageRef{}
	for _, repository := range s.cfg.servedRepositories() {
		seeds[repository.RepositoryID] = s.images[repository.ProjectID].ImageRef
	}
	return seeds
}

// prepareServedProjects checks each served project's image record
// (projectimage.ResolvePreparation) and leaves out a project whose record
// refuses it. A start with no project left fails. An attended start runs no
// project image and checks none. Neither does a project with no image: its
// launches carry no preparation, so the agent's own turn installs what it
// needs (plan §5.7).
func prepareServedProjects(ctx context.Context, st *store.Store, cfg ClaudeDriverConfig) (startedProjects, error) {
	started := startedProjects{cfg: cfg, images: map[domain.ProjectID]domain.ProjectImage{}}
	if cfg.OperatingMode != domain.ModeUnattended || cfg.noProjectImage() {
		return started, nil
	}
	var refused []LeftOutProject
	for _, project := range cfg.served() {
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
	if len(started.images) == 0 {
		return startedProjects{}, leftOutErrors(refused)
	}
	return started.without(refused), nil
}

// startServedProjects binds each prepared project to its repository
// (bindStartupProject), stores the repository's tip (startupRepositoryTip),
// and seeds its admitted-image pointer (seedAdmittedImagePointer). It leaves
// out a project bound to another repository or whose base it can't read, and
// a start with no project left fails. Any other failure is the store's or
// the context's, not one project's, and fails the start.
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

// unreadableTip reports whether a startup tip's error is about the
// repository: GitHub did not answer and the store holds no tip of that
// repository and branch to start at.
func unreadableTip(err error) bool {
	return errors.Is(err, exec.ErrInputUnavailable) || errors.Is(err, domain.ErrRepositoryIdentityMismatch)
}

// composeProjectReadiness composes one evaluator per served project, each
// reading its own settings, image, and repository. A project the start left
// out has none, so the set's gate refuses its tasks.
func composeProjectReadiness(
	st *store.Store, cfg ClaudeDriverConfig, reviewConfigurationDigest domain.Digest,
	github projectReadinessGitHub, now func() time.Time,
) *projectReadinessSet {
	set := &projectReadinessSet{}
	for _, project := range cfg.served() {
		set.evaluators = append(set.evaluators, &projectReadinessEvaluator{
			store: st, project: project.ProjectID, composed: project.SettingsRevisions,
			authority: projectAuthoritySource(cfg), agentImage: project.AgentImage,
			reviewConfigurationDigest: reviewConfigurationDigest, github: github, now: now,
		})
	}
	return set
}

// readinessBaseInputs reads a project's base inputs for its readiness: from
// the memo image selection shares for a served repository, and directly for
// a repository or branch a settings edit has named since the start, where
// readiness may wait on the fetch.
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
