package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	osexec "os/exec"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	followerRetryBackoff    = 5 * time.Minute
	followerRetryBackoffCap = time.Hour
)

const adapterProofRetries = 3

const baseInputsMemoBases = 8

const (
	baseFetchTimeout      = 5 * time.Minute
	baseFetchRetryBackoff = time.Minute
)

type baseInputsMemo struct {
	mu       sync.Mutex
	observe  observeBaseInputs
	inputs   map[baseInputsKey]domain.ProjectImageBaseInputs
	bases    map[int64][]string
	failures map[baseInputsKey]baseFetchFailure

	fetches keyedrun.Group[baseInputsKey]
	now     func() time.Time
	timeout time.Duration
	logger  *slog.Logger
	ctx     context.Context
	cancel  context.CancelFunc
}

type baseInputsKey struct {
	repositoryID int64
	baseSHA      string
	layout       domain.ProjectImageInputLayout
}

type observeBaseInputs func(
	ctx context.Context, repositoryID int64, baseSHA string, layout domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error)

func servedBaseInputs(
	cfg ClaudeDriverConfig,
	fetch func(ctx context.Context, repo, branch, baseSHA, dir string) (int64, error),
) observeBaseInputs {
	return func(
		ctx context.Context, repositoryID int64, baseSHA string, layout domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error) {
		repository, ok := cfg.servedRepository(repositoryID)
		if !ok {
			return domain.ProjectImageBaseInputs{}, fmt.Errorf("repository %d is not served: %w",
				repositoryID, exec.ErrInputUnavailable)
		}
		return ObserveCompositionBaseInputs(ctx, func(ctx context.Context, dir string) (int64, error) {
			return fetch(ctx, repository.Repo, repository.BaseRef, baseSHA, dir)
		}, repository.RepositoryID, baseSHA, layout)
	}
}

type baseFetchFailure struct {
	err     error
	retryAt time.Time
}

func newBaseInputsMemo(observe observeBaseInputs, logger *slog.Logger) *baseInputsMemo {
	ctx, cancel := context.WithCancel(context.Background())
	return &baseInputsMemo{
		observe: observe, inputs: map[baseInputsKey]domain.ProjectImageBaseInputs{},
		bases: map[int64][]string{}, failures: map[baseInputsKey]baseFetchFailure{},
		now: time.Now, timeout: baseFetchTimeout, logger: logger, ctx: ctx, cancel: cancel,
	}
}

func (m *baseInputsMemo) read(
	ctx context.Context, repositoryID int64, baseSHA string, layout domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error) {
	key := baseInputsKey{repositoryID: repositoryID, baseSHA: baseSHA, layout: layout}
	m.mu.Lock()
	inputs, ok := m.inputs[key]
	m.mu.Unlock()
	if ok {
		return inputs, nil
	}
	inputs, err := m.observe(ctx, repositoryID, baseSHA, layout)
	if err != nil {
		return domain.ProjectImageBaseInputs{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.storeLocked(key, inputs)
	return inputs, nil
}

func (m *baseInputsMemo) lookup(
	repositoryID int64, baseSHA string, layout domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error) {
	key := baseInputsKey{repositoryID: repositoryID, baseSHA: baseSHA, layout: layout}
	m.mu.Lock()
	defer m.mu.Unlock()
	if inputs, ok := m.inputs[key]; ok {
		return inputs, nil
	}
	if failure, ok := m.failures[key]; ok {
		if m.now().Before(failure.retryAt) {
			return domain.ProjectImageBaseInputs{}, failure.err
		}
		delete(m.failures, key)
	}
	if m.ctx.Err() == nil {
		m.fetches.Go(key, func() { m.fetch(key) })
	}
	return domain.ProjectImageBaseInputs{}, engine.ErrBaseInputsPending
}

func (m *baseInputsMemo) fetch(key baseInputsKey) {
	ctx, cancel := context.WithTimeout(m.ctx, m.timeout)
	defer cancel()
	inputs, err := m.observe(ctx, key.repositoryID, key.baseSHA, key.layout)
	if m.ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, publish.ErrRemoteMissingBase) {
			err = fmt.Errorf("fetch reached its deadline: %w (%s)", ctx.Err(), err.Error())
		}
		now := m.now()
		maps.DeleteFunc(m.failures, func(_ baseInputsKey, failure baseFetchFailure) bool {
			return !now.Before(failure.retryAt)
		})
		retryAt := now.Add(baseFetchRetryBackoff)
		m.failures[key] = baseFetchFailure{err: err, retryAt: retryAt}
		m.logger.Warn("fetching a run's base for image selection failed",
			"repository_id", key.repositoryID, "base", key.baseSHA, "layout", key.layout, "retry_at", retryAt, "error", err)
		return
	}
	delete(m.failures, key)
	m.storeLocked(key, inputs)
}

func (m *baseInputsMemo) storeLocked(key baseInputsKey, inputs domain.ProjectImageBaseInputs) {
	bases := m.bases[key.repositoryID]
	if !slices.Contains(bases, key.baseSHA) {
		if len(bases) == baseInputsMemoBases {
			oldest := bases[0]
			bases = bases[1:]
			maps.DeleteFunc(m.inputs, func(k baseInputsKey, _ domain.ProjectImageBaseInputs) bool {
				return k.repositoryID == key.repositoryID && k.baseSHA == oldest
			})
		}
		m.bases[key.repositoryID] = append(bases, key.baseSHA)
	}
	m.inputs[key] = inputs
}

func (m *baseInputsMemo) Close(ctx context.Context) error {
	m.mu.Lock()
	m.cancel()
	m.mu.Unlock()
	done := make(chan struct{})
	go func() {
		m.fetches.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop the base fetches: %w", ctx.Err())
	}
}

type proofLedger interface {
	ProvenImages() []string
	TrackedImages() []string
}

type followerConfig struct {
	Ledger       proofLedger
	Prove        func(context.Context, domain.ImageRef) error
	Retire       func(context.Context, domain.ImageRef) error
	ProveAdapter func(context.Context, domain.ImageRef) error
	ProveHeld    func(context.Context) (ran bool, err error)
	AfterProof   func(context.Context)
	Ward         *wardUse
	Start        domain.ImageRef
	Now          func() time.Time
	Logger       *slog.Logger
}

type followerFailure struct {
	failures int
	retryAt  time.Time
}

type conformanceFollower struct {
	cfg followerConfig

	passMu sync.Mutex

	mu         sync.Mutex
	following  domain.ImageRef
	failed     map[domain.ImageRef]followerFailure
	selected   map[domain.ImageRef]struct{}
	latest     domain.ImageRef
	retries    int
	retryEpoch int
	retryImage bool

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newConformanceFollower(cfg followerConfig) *conformanceFollower {
	ctx, cancel := context.WithCancel(context.Background())
	return &conformanceFollower{
		cfg: cfg, failed: map[domain.ImageRef]followerFailure{}, selected: map[domain.ImageRef]struct{}{},
		latest: cfg.Start, ctx: ctx, cancel: cancel,
	}
}

func (f *conformanceFollower) noteSelected(image domain.ImageRef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.selected[image] = struct{}{}
	f.latest = image
}

var errImageNotProved = errors.Join(engine.ErrImageNotProved, domain.ErrAdmissionConfigurationMismatch)

func (f *conformanceFollower) use(image domain.ImageRef) error {
	f.noteSelected(image)
	if slices.Contains(f.cfg.Ledger.ProvenImages(), string(image)) {
		return nil
	}
	f.request(image)
	return fmt.Errorf("image %s has no published conformance proof: %w", image, errImageNotProved)
}

func (f *conformanceFollower) request(image domain.ImageRef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.following != "" || f.ctx.Err() != nil || f.cfg.Ward.isOff() {
		return
	}
	if !f.retryDueLocked(image) {
		return
	}
	f.following = image
	f.wg.Add(1)
	go f.pass(image)
}

func (f *conformanceFollower) pass(image domain.ImageRef) {
	defer f.wg.Done()
	defer func() {
		f.mu.Lock()
		f.following = ""
		f.mu.Unlock()
	}()
	f.passMu.Lock()
	defer f.passMu.Unlock()
	if f.cfg.Ward.isOff() || slices.Contains(f.cfg.Ledger.ProvenImages(), string(image)) {
		return
	}
	if f.failedFor(image) {
		f.cfg.Logger.Info("retrying conformance for the selected writer image", "image", image)
	} else {
		f.cfg.Logger.Info("running conformance for the selected writer image", "image", image)
	}
	err := f.cfg.Prove(f.ctx, image)
	switch {
	case adapterProofRetryable(err):
		if f.ctx.Err() == nil {
			f.clearFailure(image)
			f.cfg.Logger.Warn("conformance recorded for the selected writer image, but its adapter proof ran out its budget",
				"image", image, "error", err)
			f.endAdapterRetries()
			f.settleAdapterProofs(f.ctx, image, true, false)
		}
	case err != nil:
		if f.ctx.Err() == nil {
			retryAt := f.recordFailure(image)
			f.cfg.Logger.Warn("conformance for the selected writer image failed",
				"image", image, "retry_at", retryAt, "error", err)
		}
	default:
		f.clearFailure(image)
		f.cfg.Logger.Info("conformance recorded for the selected writer image", "image", image)
		f.endAdapterRetries()
		f.settleAdapterProofs(f.ctx, image, false, true)
	}
}

func (f *conformanceFollower) retryAdapterProof(image domain.ImageRef, imageProofPending bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctx.Err() != nil || f.cfg.ProveAdapter == nil {
		return
	}
	f.retryImage = imageProofPending
	f.retryEpoch++
	f.retries++
	if f.retries > adapterProofRetries {
		f.cfg.Logger.Warn("an adapter proof didn't finish on any retry; the writers it covers stay held "+
			"until the next scheduled conformance pass or a restart", "image", image, "retries", adapterProofRetries)
		return
	}
	wait := followerBackoff(f.retries)
	f.cfg.Logger.Warn("an adapter proof didn't finish; the daemon retries it after a backoff",
		"image", image, "retry", f.retries, "max_retries", adapterProofRetries, "wait", wait)
	f.wg.Add(1)
	go f.adapterRetry(image, f.retryEpoch, wait)
}

func (f *conformanceFollower) adapterRetry(image domain.ImageRef, epoch int, wait time.Duration) {
	defer f.wg.Done()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-f.ctx.Done():
		return
	}
	f.passMu.Lock()
	defer f.passMu.Unlock()
	f.mu.Lock()
	overtaken, retryImage := epoch != f.retryEpoch, f.retryImage
	f.mu.Unlock()
	if overtaken {
		return
	}
	if !retryImage || f.cfg.Ward.isOff() {
		f.settleAdapterProofs(f.ctx, image, false, false)
		return
	}
	if !slices.Contains(f.cfg.Ledger.ProvenImages(), string(image)) {
		f.cfg.Logger.Info("adapter proof retry skipped: its image has no published proof, so its next pass proves the adapter",
			"image", image)
		f.settleAdapterProofs(f.ctx, image, false, false)
		return
	}
	f.cfg.Logger.Info("retrying the adapter proof", "image", image)
	err := f.cfg.ProveAdapter(f.ctx, image)
	if f.ctx.Err() != nil {
		return
	}
	if err != nil && !adapterProofRetryable(err) {
		f.cfg.Logger.Warn("adapter proof retry failed; the writers it covers stay held until the next scheduled "+
			"conformance pass or a restart", "image", image, "error", err)
		f.settleAdapterProofs(f.ctx, image, false, false)
		return
	}
	f.settleAdapterProof(f.ctx, image, err)
}

func (f *conformanceFollower) settleAdapterProof(ctx context.Context, image domain.ImageRef, err error) {
	pending := adapterProofRetryable(err)
	f.settleAdapterProofs(ctx, image, pending, !pending)
}

func (f *conformanceFollower) settleAdapterProofs(
	ctx context.Context, image domain.ImageRef, imageProofPending, imageProofSettled bool,
) {
	heldPending, heldSettled := f.proveHeld(ctx)
	if imageProofPending || heldPending {
		f.retryAdapterProof(image, imageProofPending)
	} else {
		f.endAdapterRetries()
	}
	if (imageProofSettled || heldSettled) && f.cfg.AfterProof != nil {
		f.cfg.AfterProof(ctx)
	}
}

func (f *conformanceFollower) proveHeld(ctx context.Context) (pending, settled bool) {
	if f.cfg.ProveHeld == nil || ctx.Err() != nil {
		return false, false
	}
	ran, err := f.cfg.ProveHeld(ctx)
	switch {
	case adapterProofRetryable(err):
		return true, false
	case err != nil:
		f.cfg.Logger.Warn("the cordoned adapter proof failed; the cordoned launches it covers stay held until the next scheduled "+
			"conformance pass or a restart", "error", err)
	}
	return false, ran
}

func (f *conformanceFollower) afterHostProof() {
	f.passMu.Lock()
	defer f.passMu.Unlock()
	if f.ctx.Err() != nil {
		return
	}
	if pending, _ := f.proveHeld(f.ctx); pending {
		f.mu.Lock()
		image, imagePending := f.latest, f.retries > 0 && f.retryImage
		f.mu.Unlock()
		f.endAdapterRetries()
		f.retryAdapterProof(image, imagePending)
	}
	if f.cfg.AfterProof != nil {
		f.cfg.AfterProof(f.ctx)
	}
}

func (f *conformanceFollower) endAdapterRetries() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retries = 0
	f.retryEpoch++
}

func (f *conformanceFollower) failedFor(image domain.ImageRef) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.failed[image]
	return ok
}

func (f *conformanceFollower) recordFailure(image domain.ImageRef) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	failure := f.failed[image]
	failure.failures++
	failure.retryAt = f.cfg.Now().Add(followerBackoff(failure.failures))
	f.failed[image] = failure
	return failure.retryAt
}

func (f *conformanceFollower) clearFailure(image domain.ImageRef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.failed, image)
}

func followerBackoff(failures int) time.Duration {
	backoff := followerRetryBackoff
	for i := 1; i < failures && backoff < followerRetryBackoffCap; i++ {
		backoff *= 2
	}
	return min(backoff, followerRetryBackoffCap)
}

func (f *conformanceFollower) pendingFor(image domain.ImageRef) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.following == image
}

func (f *conformanceFollower) runScheduled(ctx context.Context) error {
	f.passMu.Lock()
	defer f.passMu.Unlock()
	if f.cfg.Ward.decideOff(ctx) {
		return f.runWithoutWard(ctx)
	}
	f.mu.Lock()
	keep, latest := f.selected, f.latest
	if latest != "" {
		keep[latest] = struct{}{}
	}
	f.selected = map[domain.ImageRef]struct{}{}
	f.mu.Unlock()

	proven := f.cfg.Ledger.ProvenImages()
	reprove := []domain.ImageRef{}
	if latest != "" && (slices.Contains(proven, string(latest)) || f.retryDue(latest)) {
		reprove = append(reprove, latest)
	}
	var (
		errs, failedPasses []error
		adapterRan         bool
		adapterImage       domain.ImageRef
		adapterErr         error
	)
	for _, tracked := range f.cfg.Ledger.TrackedImages() {
		image := domain.ImageRef(tracked)
		if _, ok := keep[image]; !ok {
			if err := f.cfg.Retire(ctx, image); err != nil {
				errs = append(errs, fmt.Errorf("retire image %s's proof: %w", image, err))
				continue
			}
			f.clearFailure(image)
			f.cfg.Logger.Info("retired the proof of a writer image no attempt selected", "image", image)
			continue
		}
		if image != latest && slices.Contains(proven, tracked) {
			reprove = append(reprove, image)
		}
	}
	for _, image := range reprove {
		err := f.reprove(ctx, image)
		switch {
		case adapterProofRetryable(err):
			f.cfg.Logger.Warn("scheduled conformance pass recorded the image, but an adapter proof didn't finish",
				"image", image, "error", err)
		case reservationRefusedForGood(err):
			continue
		case err != nil:
			failedPasses = append(failedPasses, fmt.Errorf("re-prove image %s: %w", image, err))
			continue
		}
		adapterRan, adapterImage, adapterErr = true, image, err
	}
	if adapterRan && ctx.Err() == nil {
		f.endAdapterRetries()
		f.settleAdapterProof(ctx, adapterImage, adapterErr)
	}
	if len(failedPasses) > 0 {
		if len(f.cfg.Ledger.ProvenImages()) == 0 {
			errs = append(errs, failedPasses...)
		} else {
			f.cfg.Logger.Warn("scheduled conformance pass failed; its configuration holds until a pass succeeds",
				"error", errors.Join(failedPasses...))
		}
	}
	return errors.Join(errs...)
}

func (f *conformanceFollower) runWithoutWard(ctx context.Context) error {
	f.mu.Lock()
	f.selected, f.latest = map[domain.ImageRef]struct{}{}, ""
	f.failed = map[domain.ImageRef]followerFailure{}
	f.mu.Unlock()
	var errs []error
	for _, tracked := range f.cfg.Ledger.TrackedImages() {
		image := domain.ImageRef(tracked)
		if err := f.cfg.Retire(ctx, image); err != nil {
			errs = append(errs, fmt.Errorf("retire image %s's proof: %w", image, err))
			continue
		}
		f.cfg.Logger.Info("retired a writer image's proof: no project uses the ward", "image", image)
	}
	if ctx.Err() == nil {
		f.endAdapterRetries()
		f.settleAdapterProofs(ctx, "", false, true)
	}
	return errors.Join(errs...)
}

func (f *conformanceFollower) reprove(ctx context.Context, image domain.ImageRef) error {
	err := f.proveScheduled(ctx, image)
	if err == nil || adapterProofRetryable(err) || !runtimeCommandFailure(err) || ctx.Err() != nil {
		return err
	}
	f.cfg.Logger.Warn("scheduled conformance pass failed on a runtime command; retrying it once",
		"image", image, "retry_in", followerRetryBackoff, "error", err)
	timer := time.NewTimer(followerRetryBackoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return err
	case <-timer.C:
	}
	err = f.proveScheduled(ctx, image)
	if err != nil && !adapterProofRetryable(err) && runtimeCommandFailure(err) {
		return &reproveRuntimeFailure{err: err}
	}
	return err
}

func (f *conformanceFollower) proveScheduled(ctx context.Context, image domain.ImageRef) error {
	err := f.cfg.Prove(ctx, image)
	if err == nil || adapterProofRetryable(err) {
		f.clearFailure(image)
		return err
	}
	if reservationRefusedForGood(err) {
		f.cfg.Logger.Warn("scheduled conformance pass skipped: the memory budget can never grant it",
			"image", image, "error", err)
		return err
	}
	if ctx.Err() == nil {
		f.recordFailure(image)
	}
	return err
}

func runtimeCommandFailure(err error) bool {
	switch e := err.(type) { //nolint:errorlint // walks the tree itself so every cause must be an exit
	case *osexec.ExitError:
		return true
	case interface{ Unwrap() []error }:
		causes := e.Unwrap()
		if len(causes) == 0 {
			return false
		}
		for _, cause := range causes {
			if !runtimeCommandFailure(cause) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		cause := e.Unwrap()
		return cause != nil && runtimeCommandFailure(cause)
	}
	return false
}

type reproveRuntimeFailure struct {
	err error
}

func (e *reproveRuntimeFailure) Error() string { return e.err.Error() }

func (e *reproveRuntimeFailure) Unwrap() error { return e.err }

func (f *conformanceFollower) retryDue(image domain.ImageRef) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.retryDueLocked(image)
}

func (f *conformanceFollower) retryDueLocked(image domain.ImageRef) bool {
	failure, ok := f.failed[image]
	return !ok || !f.cfg.Now().Before(failure.retryAt)
}

func (f *conformanceFollower) Close(ctx context.Context) error {
	f.mu.Lock()
	f.cancel()
	f.mu.Unlock()
	done := make(chan struct{})
	go func() {
		f.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop the conformance follower: %w", ctx.Err())
	}
}

type provenImages interface {
	ProvenImages() []string
}

type claudeImageSelector struct {
	store        *store.Store
	backend      provenImages
	base         *baseInputsMemo
	follower     *conformanceFollower
	agentBase    domain.ImageRef
	noImageRepos *repositorySet

	pendingMu sync.Mutex
	pending   func(context.Context, int64) (*domain.ImageUpkeepHold, error)
}

func (s *claudeImageSelector) bindImageUpkeep(pending func(context.Context, int64) (*domain.ImageUpkeepHold, error)) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.pending = pending
}

func (s *claudeImageSelector) selectImage(
	ctx context.Context, _ domain.InvocationID, base domain.BaseRevision, repair *domain.ImageUpkeepRefusal,
) (domain.ImageRef, error) {
	proven := s.backend.ProvenImages()
	if s.noImageRepos.has(base.RepositoryID) {
		return s.proveOrWait(s.agentBase, proven)
	}
	var (
		selected domain.ProjectImage
		found    bool
		err      error
	)
	if repair != nil {
		selected, found, err = s.repairImage(ctx, base, *repair)
		if err != nil {
			return "", err
		}
		if !found {
			return "", fmt.Errorf("admitted image pointer no longer names image %s, which refusal %s was measured from: %w",
				repair.MeasuredFromImageID, repair.ID, engine.ErrProjectImageUnserved)
		}
	} else {
		selected, found, err = selectRecordedImage(ctx, s.store, base.Repo, base.RepositoryID, base,
			imageRefs(proven), s.base)
		if err != nil {
			return "", err
		}
	}
	if !found {
		s.pendingMu.Lock()
		pending := s.pending
		s.pendingMu.Unlock()
		if pending == nil {
			return "", engine.ErrProjectImageUnserved
		}
		hold, err := pending(ctx, base.RepositoryID)
		if err != nil {
			return "", fmt.Errorf("read image upkeep's pending resolution: %w", err)
		}
		if hold == nil {
			return "", engine.ErrProjectImageUnserved
		}
		return "", &engine.ImageUpkeepPendingError{Hold: *hold}
	}
	return s.proveOrWait(selected.ImageRef, proven)
}

func (s *claudeImageSelector) proveOrWait(image domain.ImageRef, proven []string) (domain.ImageRef, error) {
	s.follower.noteSelected(image)
	switch {
	case slices.Contains(proven, string(image)):
		return image, nil
	case s.follower.pendingFor(image):
		return "", fmt.Errorf("image %s waits on its conformance pass: %w", image, errImageNotProved)
	case s.follower.failedFor(image):
		s.follower.request(image)
		return "", fmt.Errorf("image %s has no published conformance proof: %w", image, errImageNotProved)
	default:
		s.follower.request(image)
		return "", fmt.Errorf("image %s waits on its conformance pass: %w", image, errImageNotProved)
	}
}

func imageRefs(images []string) []domain.ImageRef {
	refs := make([]domain.ImageRef, len(images))
	for i, image := range images {
		refs[i] = domain.ImageRef(image)
	}
	return refs
}

func (s *claudeImageSelector) repairImage(
	ctx context.Context, base domain.BaseRevision, refusal domain.ImageUpkeepRefusal,
) (domain.ProjectImage, bool, error) {
	var (
		pointed domain.ProjectImage
		found   bool
	)
	if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		_, pointed, found, err = tx.GetAdmittedImagePointer(ctx, base.RepositoryID, domain.HarnessClientClaudeCode)
		return err
	}); err != nil {
		return domain.ProjectImage{}, false, fmt.Errorf("read admitted image pointer: %w", err)
	}
	if !found || pointed.ID != refusal.MeasuredFromImageID {
		return domain.ProjectImage{}, false, nil
	}
	if pointed.Repository != base.Repo {
		return domain.ProjectImage{}, false, fmt.Errorf(
			"admitted image repository %q disagrees with the run's %q: %w",
			pointed.Repository, base.Repo, domain.ErrRepositoryIdentityMismatch)
	}
	return pointed, true, nil
}

func selectRecordedImage(
	ctx context.Context, st *store.Store, repo string, repositoryID int64, runBase domain.BaseRevision,
	proved []domain.ImageRef, base *baseInputsMemo,
) (domain.ProjectImage, bool, error) {
	var (
		pointed domain.ProjectImage
		images  []domain.ProjectImage
		found   bool
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		_, pointed, found, err = tx.GetAdmittedImagePointer(ctx, repositoryID, domain.HarnessClientClaudeCode)
		if err != nil || !found {
			return err
		}
		images, err = tx.ListProjectImages(ctx, repositoryID)
		return err
	}); err != nil {
		return domain.ProjectImage{}, false, fmt.Errorf("read admitted images: %w", err)
	}
	if !found {
		return domain.ProjectImage{}, false, nil
	}
	return SelectAmongRecordedImages(pointed, images, repo, runBase.BaseSHA, proved,
		func(layout domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error) {
			inputs, err := base.lookup(repositoryID, runBase.BaseSHA, layout)
			if errors.Is(err, publish.ErrRemoteMissingBase) {
				return domain.ProjectImageBaseInputs{}, fmt.Errorf("base %s is no longer on %s: %w",
					runBase.BaseSHA, runBase.BaseRef, engine.ErrRunBaseLeftBranch)
			}
			return inputs, err
		})
}

func SelectAmongRecordedImages(
	pointed domain.ProjectImage, images []domain.ProjectImage, repo, baseSHA string, proved []domain.ImageRef,
	baseInputs func(domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error),
) (domain.ProjectImage, bool, error) {
	if pointed.Repository != repo {
		return domain.ProjectImage{}, false, fmt.Errorf(
			"admitted image repository %q disagrees with configured %q: %w",
			pointed.Repository, repo, domain.ErrRepositoryIdentityMismatch)
	}
	selected, found, err := engine.SelectProjectImage(engine.ProjectImageSelection{
		Proved: proved, Pointed: pointed, Images: images, BaseSHA: baseSHA,
		BaseInputs: baseInputs, Preparation: projectimage.PreparationDigest(),
	})
	if errors.Is(err, engine.ErrBaseInputsPending) || errors.Is(err, engine.ErrRunBaseLeftBranch) {
		return domain.ProjectImage{}, false, fmt.Errorf("select project image: %w", err)
	}
	if err != nil {
		return domain.ProjectImage{}, false, fmt.Errorf("select project image: %w",
			errors.Join(exec.ErrInputUnavailable, err))
	}
	return selected, found, nil
}

type WriterImageCheck struct {
	Seed           domain.ProjectImage
	SeedFound      bool
	AgentImage     domain.ImageRef
	Pointer        domain.ProjectImage
	PointerFound   bool
	Images         []domain.ProjectImage
	Repo           string
	RepositoryID   int64
	BaseSHA        string
	ApprovedRecipe domain.Digest
	BaseInputs     func(domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error)
}

func CheckWriterImage(in WriterImageCheck) (image domain.ProjectImage, serves bool, err error) {
	if _, err := projectimage.ResolvePreparation(in.Seed, in.SeedFound, in.AgentImage,
		in.Repo, in.RepositoryID); err != nil {
		return domain.ProjectImage{}, false, err
	}
	pointed := in.Seed
	if in.PointerFound {
		pointed = in.Pointer
	}
	selected, serves, err := SelectAmongRecordedImages(pointed, in.Images, in.Repo, in.BaseSHA, nil, in.BaseInputs)
	if err != nil {
		return domain.ProjectImage{}, false, err
	}
	image = pointed
	if serves {
		image = selected
	}
	if image.RecipeDigest != in.ApprovedRecipe {
		return domain.ProjectImage{}, false, fmt.Errorf("project-image recipe %s disagrees with approved recipe %s: %w",
			image.RecipeDigest, in.ApprovedRecipe, projectimage.ErrComposition)
	}
	return image, serves, nil
}

type proofRestorer interface {
	ConfigurationDigestFor(image string) domain.Digest
	RestoreConformance(image string, record domain.BackendConformance) error
}

func restoreRecordedProofs(
	ctx context.Context, st *store.Store, backend proofRestorer, images []domain.ImageRef,
) ([]domain.ImageRef, error) {
	var restored []domain.ImageRef
	for _, image := range images {
		if slices.Contains(restored, image) {
			continue
		}
		var (
			record domain.BackendConformance
			found  bool
		)
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			record, found, err = tx.LatestConfigurationConformance(ctx, domain.DaemonHostID,
				domain.BackendFreshVMReadOnlyVolumeHandoff, backend.ConfigurationDigestFor(string(image)))
			return err
		}); err != nil {
			return nil, fmt.Errorf("read image %s's conformance: %w", image, err)
		}
		if !found || record.Outcome != domain.ConformancePassed {
			continue
		}
		if err := backend.RestoreConformance(string(image), record); err != nil {
			return nil, fmt.Errorf("restore image %s's conformance: %w", image, err)
		}
		restored = append(restored, image)
	}
	return restored, nil
}
