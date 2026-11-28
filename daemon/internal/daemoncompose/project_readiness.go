package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// projectReadinessEvaluator evaluates one project's readiness to run
// unattended work (domain.ProjectReadiness) under the project's current
// settings, records it, and converges the project's card. A daemon holds one
// per project it evaluates (projectReadinessSet).
//
// It reads the project's repository, base ref, approved recipe, and settings
// revision through the project authority source (#3209) inside each call's
// read, so a settings repair is evaluated without a restart. The record is
// keyed by the composed instance revision and that project revision
// (settingsKey); a settings-file or flag composition keys it by nil.
//
// Its GitHub-side checks run only in its own loop (run), so no start,
// doctor pass, or dispatch waits on GitHub, and one project's stalled read
// never delays another project's evaluation (#3212). An observation is
// split so that no lock or store transaction waits on GitHub: it runs the
// three checks that read GitHub or the base tree (repository_base,
// publication_authority, writer_image) holding nothing, and commit then
// runs the two store-local checks, writes the record, and converges the
// card under the doctor's convergence lock. refresh re-runs only the
// store-local checks, on every doctor pass and before every unattended
// dispatch, and writes only when a result changed.
//
// The GitHub reads go through the daemon's own App authority: the ref read
// and base fetch use the publication token, so they send an installation
// token to GitHub. That is why this file is on the Tier A path list. The
// record it writes grants nothing; see gate.
type projectReadinessEvaluator struct {
	store   *store.Store
	project domain.ProjectID
	// composed is the settings revisions the daemon was composed from, nil
	// for a composition from a settings file or flags.
	composed *domain.SettingsRevisions
	// authority reads the project's current settings (projectAuthoritySource).
	authority                 engine.ProjectAuthoritySource
	agentImage                domain.ImageRef
	reviewConfigurationDigest domain.Digest
	github                    projectReadinessGitHub
	now                       func() time.Time

	// verifiedTip, verifiedFor, and lastObserved are touched only by the
	// evaluator's loop, its one observer, so they take no lock.
	//
	// verifiedTip is the last tip whose fetch carried verifiedFor's
	// repository id. A commit's repository cannot change, so a tip already
	// verified is not fetched again while the settings name that repository.
	verifiedTip string
	verifiedFor readinessRepository
	// lastObserved is when the last observation that committed started. An
	// observation whose reads or commit failed leaves it alone, so the next
	// tick tries again rather than waiting out the full interval.
	lastObserved time.Time
}

// readinessRepository is the repository and base branch a project's
// settings name, which the GitHub-side checks read.
type readinessRepository struct {
	repo         string
	repositoryID int64
	baseRef      string
}

// readinessInputs is what one call read of the project's current settings.
type readinessInputs struct {
	// key is the record's settings key (settingsKey).
	key            *domain.SettingsRevisions
	repository     readinessRepository
	approvedRecipe domain.Digest
}

// inputs reads the project's current settings in tx. A project whose
// settings grant its tasks nothing comes back joined with
// engine.ErrProjectSettingsRefused; nothing is evaluated for it, and its
// gate refuses.
func (e *projectReadinessEvaluator) inputs(ctx context.Context, tx *store.ReadTx) (readinessInputs, error) {
	authority, err := e.authority(ctx, tx, e.project)
	if err != nil {
		return readinessInputs{}, err
	}
	return readinessInputs{
		key: e.settingsKey(authority.SettingsRevision),
		repository: readinessRepository{
			repo: authority.Repo, repositoryID: authority.RepositoryID, baseRef: authority.BaseRef,
		},
		approvedRecipe: authority.ApprovedRecipe,
	}, nil
}

// settingsKey is the record's key for a project settings revision: nil for
// a composition from a settings file or flags, else the composed instance
// revision with project. The instance revision stays the composed one
// because no instance section the checks read is read live.
func (e *projectReadinessEvaluator) settingsKey(project int) *domain.SettingsRevisions {
	if e.composed == nil {
		return nil
	}
	return &domain.SettingsRevisions{Instance: e.composed.Instance, Project: project}
}

// settingsRefused reports whether err is the authority source's refusal of
// the project's settings.
func settingsRefused(err error) bool {
	return errors.Is(err, engine.ErrProjectSettingsRefused)
}

// projectReadinessRetryInterval is how often a project's loop re-observes a
// project whose record holds a GitHub-side check that did not pass, so a
// start that could not reach GitHub, or a repair made outside the daemon,
// is not held until the next full observation, which runs once per doctor
// interval.
const projectReadinessRetryInterval = time.Minute

// projectReadinessGitHub is what the GitHub-side checks read.
type projectReadinessGitHub struct {
	// observeTip reads the base branch's tip through the publish reconciler.
	observeTip func(ctx context.Context, repo, branch string) (string, error)
	// fetchTip fetches repo's branch at a tip and returns the repository id
	// the checkout carries.
	fetchTip func(ctx context.Context, repo, branch, tipSHA, dir string) (int64, error)
	// appBotIdentity resolves the App bot on the publication token. Minting
	// that token selects the one registered App whose installation grants
	// the repository and refuses none or several (publish's installation
	// resolver), so a resolution is the publication-authority check.
	appBotIdentity appBotIdentitySource
	// baseInputs reads what a base commit of repository holds for an image
	// input layout.
	baseInputs func(
		ctx context.Context, repository readinessRepository, baseSHA string, layout domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error)
}

// projectReadinessObservation is what observe saw: the three GitHub-side
// results, in check order, under the settings key it read them for.
type projectReadinessObservation struct {
	key     *domain.SettingsRevisions
	results []domain.ProjectReadinessResult
}

// checkOutcome is one check's result before it is stamped: unavailable is
// a check GitHub could not answer, which keeps an earlier pass.
type checkOutcome struct {
	status domain.ProjectReadinessStatus
	detail string
}

func passed() checkOutcome { return checkOutcome{status: domain.ProjectReadinessPassed} }

func failed(format string, args ...any) checkOutcome {
	return checkOutcome{status: domain.ProjectReadinessFailed, detail: boundDetail(fmt.Sprintf(format, args...))}
}

func unavailable(format string, args ...any) checkOutcome {
	return checkOutcome{status: domain.ProjectReadinessUnavailable, detail: boundDetail(fmt.Sprintf(format, args...))}
}

// run keeps the project's GitHub-side checks current until ctx ends. It
// observes once when it starts, then on every projectReadinessRetryInterval
// tick that observeIfDue finds an observation due, and commits each one
// under lock with doctor. A failed observation or commit is logged, and the
// next tick tries again.
func (e *projectReadinessEvaluator) run(
	ctx context.Context, fullInterval time.Duration, lock sync.Locker, doctor operations.Doctor, logger *slog.Logger,
) {
	ticker := time.NewTicker(projectReadinessRetryInterval)
	defer ticker.Stop()
	for {
		if err := e.observeIfDue(ctx, fullInterval, lock, doctor); err != nil && ctx.Err() == nil {
			logger.Warn("project readiness observation failed", "project", e.project, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// observeIfDue observes the GitHub-side checks and commits the observation
// when one is due: none has run since the daemon started, fullInterval has
// passed since the last, or the record under the project's current settings
// is missing or holds a GitHub-side check that did not pass. A failed check
// is retried as well as an unavailable one, so a repair outside the daemon
// (an App reinstalled, an image rebuilt) concludes the card within the retry
// interval instead of at the next full observation. A project whose
// settings the authority source refuses is not observed. The reads hold no
// lock; only the commit takes lock.
func (e *projectReadinessEvaluator) observeIfDue(
	ctx context.Context, fullInterval time.Duration, lock sync.Locker, doctor operations.Doctor,
) error {
	in, prior, found, err := e.readPrior(ctx)
	if settingsRefused(err) {
		return nil
	}
	if err != nil {
		return err
	}
	due := e.lastObserved.IsZero() || e.now().Sub(e.lastObserved) >= fullInterval ||
		!found || remoteNotPassed(prior)
	if !due {
		return nil
	}
	started := e.now()
	observation, err := e.observeChecks(ctx, in, prior, found)
	if err != nil {
		return err
	}
	lock.Lock()
	defer lock.Unlock()
	if _, err := e.commit(ctx, observation, doctor); err != nil {
		return err
	}
	e.lastObserved = started
	return nil
}

// readPrior reads the project's current settings and the record under their
// key in one read.
func (e *projectReadinessEvaluator) readPrior(
	ctx context.Context,
) (in readinessInputs, prior domain.ProjectReadiness, found bool, err error) {
	err = e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if in, err = e.inputs(ctx, tx); err != nil {
			return err
		}
		prior, found, err = e.readIn(ctx, tx, in.key)
		return err
	})
	if err != nil {
		return readinessInputs{}, domain.ProjectReadiness{}, false, fmt.Errorf("project %s readiness: %w", e.project, err)
	}
	return in, prior, found, nil
}

// remoteNotPassed reports whether a GitHub-side check in the record did
// not pass.
func remoteNotPassed(readiness domain.ProjectReadiness) bool {
	for _, result := range readiness.Results {
		if !result.Check.StoreLocal() && result.Status != domain.ProjectReadinessPassed {
			return true
		}
	}
	return false
}

// observeChecks runs the three GitHub-side checks for in. A check GitHub
// could not answer keeps an earlier pass in prior.
func (e *projectReadinessEvaluator) observeChecks(
	ctx context.Context, in readinessInputs, prior domain.ProjectReadiness, found bool,
) (projectReadinessObservation, error) {
	now := e.now().UTC()
	if in.repository != e.verifiedFor {
		e.verifiedTip, e.verifiedFor = "", in.repository
	}
	tip, base := e.repositoryBase(ctx, in.repository)
	authority := e.publicationAuthority(ctx, in.repository.repo)
	image, err := e.writerImage(ctx, in, tip)
	if err != nil {
		return projectReadinessObservation{}, err
	}
	stamp := func(check domain.ProjectReadinessCheck, outcome checkOutcome) domain.ProjectReadinessResult {
		if outcome.status == domain.ProjectReadinessUnavailable && found {
			if earlier, ok := prior.Result(check); ok && earlier.Status == domain.ProjectReadinessPassed {
				return earlier
			}
		}
		return domain.ProjectReadinessResult{Check: check, Status: outcome.status, Detail: outcome.detail, CheckedAt: now}
	}
	return projectReadinessObservation{key: in.key, results: []domain.ProjectReadinessResult{
		stamp(domain.ProjectReadinessRepositoryBase, base),
		stamp(domain.ProjectReadinessPublicationAuthority, authority),
		stamp(domain.ProjectReadinessWriterImage, image),
	}}, nil
}

// commit runs the store-local checks, writes the record observation
// completes, and converges the card. The caller holds the doctor's
// convergence lock. An observation read under settings the project has
// since left is not written: the record under the current settings is
// refreshed instead, and the next observation evaluates them. A project
// whose settings are refused writes nothing and returns the zero record.
func (e *projectReadinessEvaluator) commit(
	ctx context.Context, observation projectReadinessObservation, doctor operations.Doctor,
) (domain.ProjectReadiness, error) {
	return e.converge(ctx, &observation, doctor)
}

// refresh re-runs the store-local checks against the stored record and keeps
// its other results. It writes and converges only when a result changed. With
// no record yet (nothing observed under these settings) it writes nothing:
// the gate already refuses the project as not yet evaluated, and a record
// here would only file a card naming every GitHub-side check unavailable
// moments before the loop's first observation. The caller holds the doctor's
// convergence lock.
func (e *projectReadinessEvaluator) refresh(ctx context.Context, doctor operations.Doctor) error {
	_, err := e.converge(ctx, nil, doctor)
	return err
}

// converge is commit with an observation and refresh without one.
func (e *projectReadinessEvaluator) converge(
	ctx context.Context, observation *projectReadinessObservation, doctor operations.Doctor,
) (domain.ProjectReadiness, error) {
	now := e.now().UTC()
	var (
		in    readinessInputs
		prior domain.ProjectReadiness
		found bool
		local []domain.ProjectReadinessResult
	)
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if in, err = e.inputs(ctx, tx); err != nil {
			return err
		}
		if prior, found, err = e.readIn(ctx, tx, in.key); err != nil {
			return err
		}
		local, err = projectReadinessLocalResults(
			ctx, tx, in.repository.repo, in.repository.repositoryID, e.reviewConfigurationDigest, now)
		return err
	})
	if settingsRefused(err) {
		return domain.ProjectReadiness{}, nil
	}
	if err != nil {
		return domain.ProjectReadiness{}, fmt.Errorf("project %s readiness: %w", e.project, err)
	}
	observed := observation != nil && domain.SameSettings(observation.key, in.key)
	if !observed && !found {
		return domain.ProjectReadiness{}, nil
	}
	var remote []domain.ProjectReadinessResult
	if observed {
		remote = observation.results
	} else {
		remote = keptRemoteResults(prior, found, now)
	}
	readiness := e.record(in.key, local, remote, now)
	if !observed && found && sameOutcomes(prior, readiness) {
		return prior, nil
	}
	if err := e.write(ctx, readiness); err != nil {
		return domain.ProjectReadiness{}, err
	}
	return readiness, doctor.ConvergeProjectReadiness(ctx, readiness)
}

// keptRemoteResults is the stored record's GitHub-side results, each
// unavailable when there is no record.
func keptRemoteResults(prior domain.ProjectReadiness, found bool, now time.Time) []domain.ProjectReadinessResult {
	remote := make([]domain.ProjectReadinessResult, 0, len(domain.AllProjectReadinessChecks))
	for _, check := range domain.AllProjectReadinessChecks {
		if check.StoreLocal() {
			continue
		}
		if result, ok := prior.Result(check); found && ok {
			remote = append(remote, result)
			continue
		}
		remote = append(remote, domain.ProjectReadinessResult{
			Check: check, Status: domain.ProjectReadinessUnavailable,
			Detail: "not yet evaluated under these settings", CheckedAt: now,
		})
	}
	return remote
}

// record assembles local and remote results in check order under key.
func (e *projectReadinessEvaluator) record(
	key *domain.SettingsRevisions, local, remote []domain.ProjectReadinessResult, now time.Time,
) domain.ProjectReadiness {
	byCheck := make(map[domain.ProjectReadinessCheck]domain.ProjectReadinessResult, len(local)+len(remote))
	for _, result := range append(append([]domain.ProjectReadinessResult{}, local...), remote...) {
		byCheck[result.Check] = result
	}
	results := make([]domain.ProjectReadinessResult, 0, len(domain.AllProjectReadinessChecks))
	for _, check := range domain.AllProjectReadinessChecks {
		results = append(results, byCheck[check])
	}
	return domain.ProjectReadiness{
		ProjectID: e.project, Settings: key, Results: results, EvaluatedAt: now,
	}
}

// sameOutcomes reports whether two records hold the same status and detail
// for every check; the times are not compared.
func sameOutcomes(a, b domain.ProjectReadiness) bool {
	if len(a.Results) != len(b.Results) {
		return false
	}
	for i := range a.Results {
		if a.Results[i].Check != b.Results[i].Check || a.Results[i].Status != b.Results[i].Status ||
			a.Results[i].Detail != b.Results[i].Detail {
			return false
		}
	}
	return true
}

func (e *projectReadinessEvaluator) readIn(
	ctx context.Context, tx *store.ReadTx, key *domain.SettingsRevisions,
) (domain.ProjectReadiness, bool, error) {
	readiness, err := tx.ProjectReadiness(ctx, e.project, key)
	if errors.Is(err, store.ErrNotFound) {
		return domain.ProjectReadiness{}, false, nil
	}
	if err != nil {
		return domain.ProjectReadiness{}, false, err
	}
	return readiness, true, nil
}

func (e *projectReadinessEvaluator) write(ctx context.Context, readiness domain.ProjectReadiness) error {
	if err := e.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordProjectReadiness(ctx, readiness)
	}); err != nil {
		return fmt.Errorf("record project %s readiness: %w", e.project, err)
	}
	return nil
}

// gate decides whether new work for the evaluator's project may start, in
// the caller's transaction (projectReadinessSet.gate), and re-checks there:
//
//   - the project's current settings, through the authority source, so a
//     project whose settings grant its tasks nothing refuses and a record
//     under settings the project has since left is never read;
//   - that a record for the project under those settings exists and
//     decodes, the store validating it, and is keyed to that project and
//     those settings;
//   - that every GitHub-side check in it passed; and
//   - the two store-local checks, trust_profile and review_configuration,
//     re-run against the current store in place of the record's, so a
//     profile change since the last refresh decides at once.
//
// It fails closed: a refused settings record and a missing, unreadable, or
// mis-keyed readiness record refuse. A refusal is a
// *domain.ProjectNotReadyError naming what did not pass; a store failure is
// returned as is. The record grants nothing on its own: admission, import,
// verification, and publication keep every check they run.
func (e *projectReadinessEvaluator) gate(ctx context.Context, tx *store.ReadTx) error {
	project := e.project
	refuse := func(format string, args ...any) error {
		return &domain.ProjectNotReadyError{ProjectID: project, Reason: fmt.Sprintf(format, args...)}
	}
	in, err := e.inputs(ctx, tx)
	if settingsRefused(err) {
		return refuse("%v", err)
	}
	if err != nil {
		return fmt.Errorf("project %s readiness: %w", project, err)
	}
	readiness, err := tx.ProjectReadiness(ctx, project, in.key)
	if errors.Is(err, store.ErrNotFound) {
		return refuse("readiness is not yet evaluated under these settings")
	}
	if err != nil {
		return refuse("readiness record is unreadable: %v", err)
	}
	if readiness.ProjectID != project || !domain.SameSettings(readiness.Settings, in.key) {
		return refuse("readiness record is keyed to another project or settings")
	}
	local, err := projectReadinessLocalResults(
		ctx, tx, in.repository.repo, in.repository.repositoryID, e.reviewConfigurationDigest, e.now().UTC())
	if err != nil {
		return fmt.Errorf("project %s readiness: %w", project, err)
	}
	current := domain.ProjectReadiness{ProjectID: project, Settings: in.key}
	for _, result := range readiness.Results {
		if result.Check.StoreLocal() {
			continue
		}
		current.Results = append(current.Results, result)
	}
	current.Results = append(current.Results, local...)
	if notPassed := current.NotPassed(); len(notPassed) > 0 {
		return &domain.ProjectNotReadyError{ProjectID: project, NotPassed: notPassed}
	}
	return nil
}

// projectReadinessSet is the evaluators of every project this daemon
// evaluates, in project order. A start composes one project's until #3213
// lifts the refusal of a second enabled project; each evaluator holds only
// its own project's inputs and record, so one project's broken readiness
// never refuses another's work.
type projectReadinessSet struct {
	evaluators []*projectReadinessEvaluator
}

// gate is the daemon's engine.ProjectReadinessGate (#3205): it runs the
// project's evaluator's gate, and refuses a project the daemon evaluates no
// readiness for, so a record a daemon composed for another project left
// behind is never read as this one's.
func (s *projectReadinessSet) gate(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) error {
	for _, e := range s.evaluators {
		if e.project == project {
			return e.gate(ctx, tx)
		}
	}
	return &domain.ProjectNotReadyError{ProjectID: project, Reason: fmt.Sprintf(
		"this daemon evaluates readiness only for %v", s.projects())}
}

// projects is the evaluated projects, in order.
func (s *projectReadinessSet) projects() []domain.ProjectID {
	projects := make([]domain.ProjectID, 0, len(s.evaluators))
	for _, e := range s.evaluators {
		projects = append(projects, e.project)
	}
	return projects
}

// run runs each project's loop until ctx ends, so one project's stalled
// GitHub read never delays another's observation (#3212).
func (s *projectReadinessSet) run(
	ctx context.Context, fullInterval time.Duration, lock sync.Locker, doctor operations.Doctor, logger *slog.Logger,
) {
	var wg sync.WaitGroup
	for _, e := range s.evaluators {
		wg.Go(func() { e.run(ctx, fullInterval, lock, doctor, logger) })
	}
	wg.Wait()
}

// refresh refreshes each project's store-local checks. One project's
// failure does not keep another's from refreshing. The caller holds the
// doctor's convergence lock.
func (s *projectReadinessSet) refresh(ctx context.Context, doctor operations.Doctor) error {
	var err error
	for _, e := range s.evaluators {
		err = errors.Join(err, e.refresh(ctx, doctor))
	}
	return err
}

// projectReadinessLocalResults runs the two store-local checks in tx:
// trust_profile under the rule every unattended admission is gated by
// (store.ReadTx.TrustedProfile), and review_configuration, whether that
// profile approves the review configuration this daemon runs, as admission
// and Doctor.ConvergeReviewConfiguration compare them. A store error that
// is not the rule's refusal is returned, not recorded.
func projectReadinessLocalResults(
	ctx context.Context, tx *store.ReadTx, repo string, repositoryID int64, reviewDigest domain.Digest, now time.Time,
) ([]domain.ProjectReadinessResult, error) {
	stamp := func(check domain.ProjectReadinessCheck, outcome checkOutcome) domain.ProjectReadinessResult {
		return domain.ProjectReadinessResult{Check: check, Status: outcome.status, Detail: outcome.detail, CheckedAt: now}
	}
	profile, err := tx.TrustedProfile(ctx, repo, repositoryID)
	switch {
	case errors.Is(err, store.ErrRepositoryUntrusted), errors.Is(err, domain.ErrRepositoryIdentityMismatch):
		return []domain.ProjectReadinessResult{
			stamp(domain.ProjectReadinessTrustProfile, failed("%v", err)),
			stamp(domain.ProjectReadinessReviewConfiguration, failed("no trusted profile to approve it")),
		}, nil
	case err != nil:
		return nil, err
	}
	review := passed()
	if profile.Review.ConfigDigest != reviewDigest {
		review = failed("trust profile %s approves review configuration %s; the daemon runs %s",
			profile.ProfileDigest, profile.Review.ConfigDigest, reviewDigest)
	}
	return []domain.ProjectReadinessResult{
		stamp(domain.ProjectReadinessTrustProfile, passed()),
		stamp(domain.ProjectReadinessReviewConfiguration, review),
	}, nil
}

// repositoryBase checks that the base branch resolves on GitHub and that
// the repository at the configured name is the one the settings name, by
// the repository id a fetch of the tip carries, the rule the offline
// preflight applies. It returns the tip it read, empty when it read none.
func (e *projectReadinessEvaluator) repositoryBase(ctx context.Context, r readinessRepository) (string, checkOutcome) {
	tip, err := e.github.observeTip(ctx, r.repo, r.baseRef)
	if err != nil {
		return "", githubOutcome(err, "read the tip of %s@%s", r.repo, r.baseRef)
	}
	if tip == e.verifiedTip {
		return tip, passed()
	}
	scratch, err := os.MkdirTemp("", "freesided-project-readiness-")
	if err != nil {
		return tip, unavailable("create fetch scratch: %v", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort cleanup of an evaluator-owned checkout
	fetched, err := e.github.fetchTip(ctx, r.repo, r.baseRef, tip, filepath.Join(scratch, "checkout"))
	if err != nil {
		return tip, githubOutcome(err, "fetch %s@%s at %s", r.repo, r.baseRef, tip)
	}
	if fetched != r.repositoryID {
		return tip, failed("%s carries repository id %d, the settings name %d", r.repo, fetched, r.repositoryID)
	}
	e.verifiedTip = tip
	return tip, passed()
}

// publicationAuthority checks that exactly one registered App holds
// installation authority over the repository, by resolving its bot on the
// publication token (projectReadinessGitHub.appBotIdentity).
func (e *projectReadinessEvaluator) publicationAuthority(ctx context.Context, repo string) checkOutcome {
	if _, err := e.github.appBotIdentity.Resolve(ctx, repo); err != nil {
		return githubOutcome(err, "resolve the publication authority for %s", repo)
	}
	return passed()
}

// writerImage runs CheckWriterImage at tip, the tip repositoryBase read, or
// the stored tip when it read none. A base it cannot read, or no tip at all,
// is unavailable; any other refusal is failed. No image serving the base is
// a pass: attempts hold on that under image_upkeep_pending. A project with no
// project image passes and reads none: its writers run no image, and the
// images an earlier onboarding recorded aren't its own.
func (e *projectReadinessEvaluator) writerImage(ctx context.Context, in readinessInputs, tip string) (checkOutcome, error) {
	if e.agentImage == "" {
		return passed(), nil
	}
	r := in.repository
	var check WriterImageCheck
	var stored domain.RepositoryTipObservation
	var storedFound bool
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if check.Seed, check.SeedFound, err = tx.GetProjectImageByRef(ctx, e.agentImage); err != nil {
			return err
		}
		if _, check.Pointer, check.PointerFound, err = tx.GetAdmittedImagePointer(
			ctx, r.repositoryID, domain.HarnessClientClaudeCode); err != nil {
			return err
		}
		if check.Images, err = tx.ListProjectImages(ctx, r.repositoryID); err != nil {
			return err
		}
		stored, storedFound, err = tx.GetRepositoryTipObservation(ctx, r.repositoryID)
		return err
	}); err != nil {
		return checkOutcome{}, fmt.Errorf("project %s readiness: read images: %w", e.project, err)
	}
	if tip == "" && storedFound && stored.Repository == r.repo && stored.Branch == r.baseRef {
		tip = stored.TipSHA
	}
	if tip == "" {
		return unavailable("no observed tip of %s@%s", r.repo, r.baseRef), nil
	}
	check.AgentImage, check.Repo, check.RepositoryID, check.BaseSHA, check.ApprovedRecipe =
		e.agentImage, r.repo, r.repositoryID, tip, in.approvedRecipe
	check.BaseInputs = func(layout domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error) {
		return e.github.baseInputs(ctx, r, tip, layout)
	}
	if _, _, err := CheckWriterImage(check); err != nil {
		if errors.Is(err, exec.ErrInputUnavailable) {
			return unavailable("read the base at %s: %v", tip, err), nil
		}
		return failed("%v", err), nil
	}
	return passed(), nil
}

// githubOutcome classifies a GitHub-side error: one that never reached an
// answer (githubUnreachable) is unavailable, any other is GitHub saying the
// authority or base is wrong, so failed.
func githubOutcome(err error, format string, args ...any) checkOutcome {
	what := fmt.Sprintf(format, args...)
	if githubUnreachable(err) {
		return unavailable("%s: %v", what, err)
	}
	return failed("%s: %v", what, err)
}

// githubUnreachable reports whether err means GitHub gave no answer: a
// transport or timeout failure, a server error or rate limit, the
// installation janitor not yet covering the registration, or a git fetch
// refused for any reason but authentication. Anything else, a 404 or a
// refused authority, is an answer.
func githubUnreachable(err error) bool {
	var apiErr *publish.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status >= http.StatusInternalServerError || apiErr.Status == http.StatusTooManyRequests
	}
	var gitErr *publish.TransportGitError
	if errors.As(err, &gitErr) {
		return gitErr.Refusal != publish.RefusalAuth
	}
	var urlErr *url.Error
	var netErr net.Error
	return errors.As(err, &urlErr) || errors.As(err, &netErr) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, publish.ErrJanitorInactive) || errors.Is(err, publish.ErrJanitorMintHeld) ||
		errors.Is(err, exec.ErrInputUnavailable)
}

// maxReadinessDetail keeps a detail inside the record's bound with room for
// the ellipsis.
const maxReadinessDetail = 1000

// boundDetail cuts a detail to the record's bound on a rune boundary.
func boundDetail(detail string) string {
	if len(detail) <= maxReadinessDetail {
		return detail
	}
	cut := maxReadinessDetail
	for cut > 0 && !utf8.RuneStart(detail[cut]) {
		cut--
	}
	return detail[:cut] + "..."
}
