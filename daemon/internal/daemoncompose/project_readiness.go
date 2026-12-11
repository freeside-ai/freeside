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

type projectReadinessEvaluator struct {
	store                     *store.Store
	project                   domain.ProjectID
	composed                  *domain.SettingsRevisions
	authority                 engine.ProjectAuthoritySource
	agentImage                domain.ImageRef
	reviewConfigurationDigest domain.Digest
	github                    projectReadinessGitHub
	now                       func() time.Time

	verifiedTip  string
	verifiedFor  readinessRepository
	lastObserved time.Time
}

type readinessRepository struct {
	repo         string
	repositoryID int64
	baseRef      string
}

type readinessInputs struct {
	key            *domain.SettingsRevisions
	repository     readinessRepository
	approvedRecipe domain.Digest
}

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

func (e *projectReadinessEvaluator) settingsKey(project int) *domain.SettingsRevisions {
	if e.composed == nil {
		return nil
	}
	return &domain.SettingsRevisions{Instance: e.composed.Instance, Project: project}
}

func settingsRefused(err error) bool {
	return errors.Is(err, engine.ErrProjectSettingsRefused)
}

const projectReadinessRetryInterval = time.Minute

type projectReadinessGitHub struct {
	observeTip     func(ctx context.Context, repo, branch string) (string, error)
	fetchTip       func(ctx context.Context, repo, branch, tipSHA, dir string) (int64, error)
	appBotIdentity appBotIdentitySource
	baseInputs     func(
		ctx context.Context, repository readinessRepository, baseSHA string, layout domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error)
}

type projectReadinessObservation struct {
	key     *domain.SettingsRevisions
	results []domain.ProjectReadinessResult
}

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

func remoteNotPassed(readiness domain.ProjectReadiness) bool {
	for _, result := range readiness.Results {
		if !result.Check.StoreLocal() && result.Status != domain.ProjectReadinessPassed {
			return true
		}
	}
	return false
}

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

func (e *projectReadinessEvaluator) commit(
	ctx context.Context, observation projectReadinessObservation, doctor operations.Doctor,
) (domain.ProjectReadiness, error) {
	return e.converge(ctx, &observation, doctor)
}

func (e *projectReadinessEvaluator) refresh(ctx context.Context, doctor operations.Doctor) error {
	_, err := e.converge(ctx, nil, doctor)
	return err
}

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

type projectReadinessSet struct {
	evaluators   projectLoopSet[*projectReadinessEvaluator]
	newEvaluator func(ServedProject) *projectReadinessEvaluator
}

func (s *projectReadinessSet) gate(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) error {
	if e, ok := s.evaluators.get(project); ok {
		return e.gate(ctx, tx)
	}
	return &domain.ProjectNotReadyError{ProjectID: project, Reason: fmt.Sprintf(
		"this daemon evaluates readiness only for %v", s.projects())}
}

func (s *projectReadinessSet) projects() []domain.ProjectID {
	return s.evaluators.projects()
}

func (s *projectReadinessSet) add(project ServedProject) {
	s.evaluators.add(project.ProjectID, s.newEvaluator(project))
}

func (s *projectReadinessSet) remove(project domain.ProjectID) {
	s.evaluators.remove(project)
}

func (s *projectReadinessSet) run(
	ctx context.Context, fullInterval time.Duration, lock sync.Locker, doctor operations.Doctor, logger *slog.Logger,
) {
	s.evaluators.run(ctx, func(ctx context.Context, e *projectReadinessEvaluator) {
		e.run(ctx, fullInterval, lock, doctor, logger)
	})
}

func (s *projectReadinessSet) refresh(ctx context.Context, doctor operations.Doctor) error {
	var err error
	for _, e := range s.evaluators.list() {
		err = errors.Join(err, e.refresh(ctx, doctor))
	}
	return err
}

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

func (e *projectReadinessEvaluator) publicationAuthority(ctx context.Context, repo string) checkOutcome {
	if _, err := e.github.appBotIdentity.Resolve(ctx, repo); err != nil {
		return githubOutcome(err, "resolve the publication authority for %s", repo)
	}
	return passed()
}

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

func githubOutcome(err error, format string, args ...any) checkOutcome {
	what := fmt.Sprintf(format, args...)
	if githubUnreachable(err) {
		return unavailable("%s: %v", what, err)
	}
	return failed("%s: %v", what, err)
}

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

const maxReadinessDetail = 1000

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
