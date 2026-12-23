package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	osexec "os/exec"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	followerRetryBackoff    = 5 * time.Minute
	followerRetryBackoffCap = time.Hour
)

const adapterProofRetries = 3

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
