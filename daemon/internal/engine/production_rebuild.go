package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	productionRebuildIntentKind = "production_rebuild_intent"
	productionRebuildImageKind  = "production_rebuild_image"
	productionRebuildVersion    = "1"
)

type ProjectImageBuilder interface {
	Build(context.Context, projectimage.Request) (domain.ProjectImage, error)
}

type ProjectImageRebuild struct {
	Builder      ProjectImageBuilder
	Inputs       projectimage.BuildInputs
	Timeout      time.Duration
	BuildLimit   int
	Memory       *DaemonMemory
	RecoverBuild func(context.Context, domain.InvocationID) error
	TurnHeld     func() (bool, error)

	gate         projectImageBuildGate
	wrapTurnBusy func(context.Context, projectimage.TurnBusy) context.Context
	laneMu       sync.Mutex
	laneUnproven map[domain.InvocationID]bool
}

func (r *ProjectImageRebuild) markLaneUnproven(id domain.InvocationID) {
	r.laneMu.Lock()
	defer r.laneMu.Unlock()
	if r.laneUnproven == nil {
		r.laneUnproven = make(map[domain.InvocationID]bool)
	}
	r.laneUnproven[id] = true
}

func (r *ProjectImageRebuild) MarkLeftLaneBuilds(ctx context.Context, st *store.Store) error {
	if r == nil {
		return nil
	}
	var open []domain.LaunchReservation
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		open, err = tx.ListOpenVerificationReservations(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("list verification reservations a lane build may have left: %w", err)
	}
	for _, reservation := range open {
		r.markLaneUnproven(reservation.InvocationID)
	}
	return nil
}

func (r *ProjectImageRebuild) laneBuildUnproven(id domain.InvocationID) bool {
	r.laneMu.Lock()
	defer r.laneMu.Unlock()
	return r.laneUnproven[id]
}

func (r *ProjectImageRebuild) proveLaneBuildGone(ctx context.Context, id domain.InvocationID) error {
	if r.RecoverBuild == nil {
		return fmt.Errorf("%w: no build recovery is composed", projectimage.ErrContainerAbsenceUnproven)
	}
	if err := r.RecoverBuild(projectimage.WithTurnBusy(ctx, laneTurnBusy), id); err != nil {
		return err
	}
	r.laneMu.Lock()
	defer r.laneMu.Unlock()
	delete(r.laneUnproven, id)
	return nil
}

func (r *ProjectImageRebuild) proveLaneBuildGoneOutsideGate(ctx context.Context, id domain.InvocationID) error {
	if !r.gate.tryAcquire(r.BuildLimit) {
		return ErrProjectImageBuilderBusy
	}
	defer r.gate.release()
	return r.proveLaneBuildGone(ctx, id)
}

const defaultProjectImageRebuildTimeout = time.Hour

func laneTurnBusy() (func(), error) { return nil, ErrProjectImageBuilderBusy }

func (r *ProjectImageRebuild) builderTurnFree() error {
	if r.TurnHeld == nil {
		return nil
	}
	held, err := r.TurnHeld()
	if err != nil {
		return fmt.Errorf("probe the image builder turn: %w", err)
	}
	if held {
		return ErrProjectImageBuilderBusy
	}
	return nil
}

var errBuildBoundExceeded = errors.New("the project-image build bound is exceeded")

type buildBound struct {
	mu        sync.Mutex
	timer     *time.Timer
	remaining time.Duration
	since     time.Time
	paused    bool
}

func startBuildBound(timeout time.Duration, cancel context.CancelCauseFunc) *buildBound {
	return &buildBound{
		timer:     time.AfterFunc(timeout, func() { cancel(errBuildBoundExceeded) }),
		remaining: timeout, since: time.Now(),
	}
}

func (b *buildBound) pause() (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.paused && b.timer.Stop() {
		b.paused = true
		b.remaining -= time.Since(b.since)
	}
	return b.resume, nil
}

func (b *buildBound) resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.paused {
		b.paused = false
		b.since = time.Now()
		b.timer.Reset(b.remaining)
	}
}

func (b *buildBound) stop() { b.timer.Stop() }

func (r *ProjectImageRebuild) runBounded(
	ctx context.Context,
	busy projectimage.TurnBusy,
	fn func(context.Context) (domain.ProjectImage, error),
) (image domain.ProjectImage, timedOut bool, err error) {
	timeout := r.Timeout
	if timeout == 0 {
		timeout = defaultProjectImageRebuildTimeout
	}
	bounded, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	bound := startBuildBound(timeout, cancel)
	defer bound.stop()
	if busy == nil {
		busy = bound.pause
	}
	wrap := r.wrapTurnBusy
	if wrap == nil {
		wrap = projectimage.WithTurnBusy
	}
	image, err = fn(wrap(bounded, busy))
	if err == nil {
		return image, false, nil
	}
	if cause := ctx.Err(); cause != nil {
		return domain.ProjectImage{}, false, errors.Join(cause, containersUnproven(err))
	}
	if errors.Is(context.Cause(bounded), errBuildBoundExceeded) {
		return domain.ProjectImage{}, true, errors.Join(fmt.Errorf(
			"the build and its proofs did not finish within %s", timeout), containersUnproven(err))
	}
	return domain.ProjectImage{}, false, err
}

func (r *ProjectImageRebuild) build(
	ctx context.Context, request projectimage.Request, busy projectimage.TurnBusy,
) (image domain.ProjectImage, timedOut bool, err error) {
	return r.runBounded(ctx, busy, func(buildCtx context.Context) (domain.ProjectImage, error) {
		return r.Builder.Build(buildCtx, request)
	})
}

func (r *ProjectImageRebuild) inputsFor(
	ctx context.Context, st *store.Store, base domain.ImageRef,
) (projectimage.BuildInputs, error) {
	inputs := r.Inputs
	inputs.DNS = slices.Clone(r.Inputs.DNS)
	admitted := false
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		_, admitted, err = tx.FindAdmittedAgentBaseByImage(ctx, base)
		return err
	}); err != nil {
		return projectimage.BuildInputs{}, fmt.Errorf("read the admitted agent base for %s: %w", base, err)
	}
	if admitted {
		inputs.BaseBuildRef = projectimage.AgentBaseLocalTag(base)
	}
	return inputs, nil
}

func containersUnproven(err error) error {
	if errors.Is(err, projectimage.ErrContainerAbsenceUnproven) ||
		errors.Is(err, ward.ErrVerificationAbsenceUnproven) {
		return err
	}
	return nil
}

func (r *ProjectImageRebuild) reserveBuild(ctx context.Context, keys []domain.PolicyKey) (DaemonReservation, error) {
	if r.Memory == nil {
		return DaemonReservation{}, nil
	}
	size, err := BuildReservationSize(keys)
	if err != nil {
		return DaemonReservation{}, err
	}
	id, err := NewDaemonWorkID("image-build")
	if err != nil {
		return DaemonReservation{}, err
	}
	return r.Memory.Wait(ctx, DaemonWork{Kind: domain.ReservationImageBuild, ID: id, Size: size, VMs: 1})
}

func BuildReservationSize(keys []domain.PolicyKey) (runnerio.ContainerSize, error) {
	sizes, err := runnerio.ResolveLaunchSizes(keys, runnerio.LaunchBound{})
	if err != nil {
		return runnerio.ContainerSize{}, fmt.Errorf("resolve verification size: %w", err)
	}
	if projectimage.BuilderSize.MemoryMiB > sizes.Verification.MemoryMiB {
		return projectimage.BuilderSize, nil
	}
	return sizes.Verification, nil
}

func (r *ProjectImageRebuild) RecoverLeftBuilds(ctx context.Context) error {
	open, err := r.Memory.ListLeft(ctx)
	if err != nil {
		return err
	}
	for _, left := range open {
		if left.Kind != domain.ReservationImageBuild {
			continue
		}
		proof := errors.New("no build recovery is composed")
		if r.RecoverBuild != nil {
			proof = r.RecoverBuild(ctx, left.InvocationID)
		}
		if err := r.Memory.Recovered(left.InvocationID).Release(ctx, proof); err != nil {
			return err
		}
	}
	return nil
}

func (r *ProjectImageRebuild) RunBuild(
	ctx context.Context,
	st *store.Store,
	running *RunningWork,
	build func(context.Context) (domain.ProjectImage, error),
) (_ domain.ProjectImage, err error) {
	if r == nil {
		return domain.ProjectImage{}, errors.New("project-image build is not configured on this daemon")
	}
	if st == nil || build == nil {
		return domain.ProjectImage{}, errors.New("project-image build: nil store or build function")
	}
	if err := r.gate.acquire(ctx, r.BuildLimit); err != nil {
		return domain.ProjectImage{}, err
	}
	err = r.RecoverLeftBuilds(ctx)
	r.gate.release()
	if err != nil {
		return domain.ProjectImage{}, err
	}
	reservation, err := r.reserveBuild(ctx, nil)
	if err != nil {
		return domain.ProjectImage{}, err
	}
	var absence error
	defer func() {
		err = errors.Join(err, reservation.Release(context.WithoutCancel(ctx), absence))
	}()
	if err := r.gate.acquire(ctx, r.BuildLimit); err != nil {
		return domain.ProjectImage{}, err
	}
	defer r.gate.release()
	end, err := running.BeginUnlessDraining(ctx, st, domain.RestartBlockerImageBuild, ReservationWork(reservation.ID()))
	if err != nil {
		return domain.ProjectImage{}, err
	}
	defer end()
	image, _, buildErr := r.runBounded(reservation.Context(ctx), nil, build)
	absence = containersUnproven(buildErr)
	return image, buildErr
}

var ErrLeftBuildNotFound = errors.New("reservation is not an open left image_build daemon reservation")

type LeftBuildRecovery struct {
	Released bool
	Busy     bool
	ProofErr error
}

func (r *ProjectImageRebuild) WithExclusiveBuildGate(fn func() error) error {
	if r == nil {
		return errors.New("no project-image build gate is composed")
	}
	limit := r.BuildLimit
	if !r.gate.tryAcquireAll(limit) {
		return ErrProjectImageBuilderBusy
	}
	defer r.gate.releaseAll(limit)
	return fn()
}

func (r *ProjectImageRebuild) RecoverLeftBuild(ctx context.Context, id domain.InvocationID) (LeftBuildRecovery, error) {
	if r == nil || r.Memory == nil {
		return LeftBuildRecovery{}, fmt.Errorf("recover build reservation %q: %w", id, ErrLeftBuildNotFound)
	}
	var outcome LeftBuildRecovery
	err := r.WithExclusiveBuildGate(func() error {
		open, err := r.Memory.ListLeft(ctx)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(open, func(left domain.LaunchReservation) bool {
			return left.InvocationID == id && left.Kind == domain.ReservationImageBuild
		}) {
			return fmt.Errorf("recover build reservation %q: %w", id, ErrLeftBuildNotFound)
		}
		proof := errors.New("no build recovery is composed")
		if r.RecoverBuild != nil {
			proof = r.RecoverBuild(projectimage.WithTurnBusy(ctx, laneTurnBusy), id)
		}
		if errors.Is(proof, ErrProjectImageBuilderBusy) {
			outcome = LeftBuildRecovery{Busy: true}
			return nil
		}
		if err := r.Memory.Recovered(id).Release(ctx, proof); err != nil {
			return err
		}
		if proof != nil {
			outcome = LeftBuildRecovery{ProofErr: proof}
			return nil
		}
		outcome = LeftBuildRecovery{Released: true}
		return nil
	})
	if errors.Is(err, ErrProjectImageBuilderBusy) {
		return LeftBuildRecovery{Busy: true}, nil
	}
	return outcome, err
}

type productionRebuildIntent struct {
	Version       string                     `json:"version"`
	RunID         domain.RunID               `json:"run_id"`
	VerifiedSHA   string                     `json:"verified_sha"`
	AdmittedImage domain.Digest              `json:"admitted_image"`
	Delta         projectimage.LockfileDelta `json:"delta"`
}

type productionRebuildRecord struct {
	Version       string        `json:"version"`
	RunID         domain.RunID  `json:"run_id"`
	VerifiedSHA   string        `json:"verified_sha"`
	AdmittedImage domain.Digest `json:"admitted_image"`
	ProjectImage  domain.Digest `json:"project_image"`
}

func productionRebuildKey(kind string, runID domain.RunID, verifiedSHA string) string {
	return strings.ReplaceAll(kind, "_", "-") + "/" + string(runID) + "/" + verifiedSHA
}

type rebuildRefusal struct {
	clause projectimage.RebuildRefusal
	detail string
}

func (r rebuildRefusal) account() string {
	return fmt.Sprintf("%s. %s (%s)", r.clause, rebuildRefusalMeaning(r.clause), r.detail)
}

func rebuildRefusalMeaning(clause projectimage.RebuildRefusal) string {
	switch clause {
	case projectimage.RebuildRefusalUndeclaredAuthority:
		return "A changed dependency resolves from a registry host the project's policy does not declare."
	case projectimage.RebuildRefusalUnpinnedSource:
		return "A changed dependency is not a registry package declared by version and pinned by an https URL and a sha512 integrity value, or a required Go module that go.sum does not pin."
	case projectimage.RebuildRefusalRecipeChanged:
		return "The candidate changes the verification recipe along with its dependencies."
	case projectimage.RebuildRefusalLockfileInconsistent:
		return "The candidate's package-lock.json is not a readable npm lockfile that agrees with its package.json and holds what its packages depend on."
	case projectimage.RebuildRefusalUnsupportedInput:
		return "The candidate holds an npm input no project image supports, or changes one a rebuild cannot bound."
	case projectimage.RebuildRefusalNoRegistrySet:
		return "The run's policy declares no valid registry set to check the dependency change against."
	case projectimage.RebuildRefusalNotConfigured:
		return "The dependency change is within policy, but this daemon is not configured to rebuild project images."
	case projectimage.RebuildRefusalProofFailed:
		return "The dependency change is within policy, but the rebuilt image failed its dependency install or its proofs, or did not finish building in time."
	case projectimage.RebuildRefusalGoDependencyChanged:
		return "The candidate holds a Go input no project image supports, or a go.mod or go.sum no build can read."
	case projectimage.RebuildRefusalSwiftDependencyChanged:
		return "The candidate changes its Package.swift or Package.resolved, which no project-image rebuild bounds, or holds a Swift input no project image supports."
	}
	return "The project image could not be rebuilt for this candidate."
}

func boundedRebuildText(text string) string {
	const limit = 1000
	if len(text) > limit {
		text = strings.ToValidUTF8(text[:limit], "") + "..."
	}
	return strconv.Quote(text)
}

func rebuiltImageServes(
	image, admitted domain.ProjectImage, head domain.ProjectImageBaseInputs, preparation domain.Digest,
) error {
	if err := rebuiltImageKeepsAdmitted(image, admitted); err != nil {
		return err
	}
	if environment := image.Environment; environment == nil ||
		len(environment.ChangedManifests(head)) != 0 ||
		environment.PreparationDigest != preparation {
		return fmt.Errorf(
			"%w: image %s does not record the dependency manifests at %s, baked with this binary's toolchain and preparation sources",
			domain.ErrProjectImageIncompatible, image.ImageRef, head.CommitSHA)
	}
	return image.AdmissibleAt(head, preparation)
}

func rebuiltImageKeepsAdmitted(image, admitted domain.ProjectImage) error {
	if err := image.Validate(); err != nil {
		return err
	}
	if image.ID == admitted.ID || image.Repository != admitted.Repository ||
		image.RepositoryID != admitted.RepositoryID ||
		image.RecipeDigest != admitted.RecipeDigest ||
		image.BaseImageRef != admitted.BaseImageRef ||
		image.InputLayout() != admitted.InputLayout() ||
		!slices.Equal(image.PreparationCommand, []string{projectimage.PreparationPath}) {
		return fmt.Errorf("%w: image %s does not keep what admitted image %s binds",
			domain.ErrProjectImageIncompatible, image.ImageRef, admitted.ImageRef)
	}
	return nil
}

func (b productionBinding) verificationImage() domain.ProjectImage {
	if b.rebuilt != nil {
		return *b.rebuilt
	}
	return b.image
}

func (w *productionPublicationWorkflow) resolveVerificationImage(
	ctx context.Context, binding *productionBinding, verifiedSHA string,
) error {
	binding.rebuilt = nil
	if binding.recipeBinding != nil {
		return nil
	}
	key := productionRebuildKey(productionRebuildImageKind, binding.run.ID, verifiedSHA)
	var rebuilt domain.ProjectImage
	found := false
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var record productionRebuildRecord
		if entry.Kind != productionRebuildImageKind {
			return domain.ErrParentKeyMismatch
		}
		if err := strictjson.Decode(
			entry.Payload, &record, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
		); err != nil {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		if record != (productionRebuildRecord{
			Version: productionRebuildVersion, RunID: binding.run.ID, VerifiedSHA: verifiedSHA,
			AdmittedImage: binding.image.ID, ProjectImage: record.ProjectImage,
		}) {
			return domain.ErrParentKeyMismatch
		}
		rebuilt, err = tx.GetProjectImage(ctx, record.ProjectImage)
		if errors.Is(err, store.ErrNotFound) {
			return errors.Join(err, domain.ErrParentKeyMismatch)
		}
		found = err == nil
		return err
	})
	if err != nil {
		return fmt.Errorf("load rebuilt project-image binding for %s: %w", verifiedSHA, err)
	}
	if !found {
		return nil
	}
	if err := rebuiltImageKeepsAdmitted(rebuilt, binding.image); err != nil {
		return fmt.Errorf("rebuilt project-image binding for %s names %s, which does not keep what the admitted image binds: %w",
			verifiedSHA, rebuilt.ImageRef, domain.ErrParentKeyMismatch)
	}
	binding.rebuilt = &rebuilt
	return nil
}

func (w *productionPublicationWorkflow) bindVerificationImage(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkoutDir, baseSHA, verifiedSHA string,
) (productionBinding, *rebuildRefusal, error) {
	adoptedHosts, err := adoptedRegistryHosts(ctx, w.store, binding.image.RepositoryID)
	if err != nil {
		return productionBinding{}, nil, err
	}
	decision, err := projectimage.EvaluateRebuild(
		ctx, "git", checkoutDir, binding.image, baseSHA, verifiedSHA, binding.resolvedPolicy, adoptedHosts)
	if err != nil {
		return productionBinding{}, nil, err
	}
	if !decision.Needed {
		if binding.rebuilt != nil {
			return productionBinding{}, nil, fmt.Errorf(
				"run is bound to a rebuilt project image for %s, whose manifests the admitted image already serves: %w",
				verifiedSHA, domain.ErrParentKeyMismatch)
		}
		return binding, nil, nil
	}
	return w.bindRebuiltImage(ctx, task, binding, checkoutDir, verifiedSHA, decision)
}

func (w *productionPublicationWorkflow) bindRepairVerificationImage(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkoutDir, verifiedSHA string,
) (productionBinding, *rebuildRefusal, error) {
	adoptedHosts, err := adoptedRegistryHosts(ctx, w.store, binding.image.RepositoryID)
	if err != nil {
		return productionBinding{}, nil, err
	}
	decision, err := projectimage.EvaluateUpkeep(
		ctx, "git", checkoutDir, binding.image, verifiedSHA, binding.resolvedPolicy, adoptedHosts, nil)
	if err != nil {
		return productionBinding{}, nil, err
	}
	return w.bindRebuiltImage(ctx, task, binding, checkoutDir, verifiedSHA, decision)
}

func (w *productionPublicationWorkflow) repairVerification(
	ctx context.Context, binding productionBinding, baseSHA string,
) (bool, error) {
	refusal, err := readRepairTaskRefusal(ctx, w.store, binding.run)
	if err != nil || refusal == nil {
		return false, err
	}
	return refusal.TipSHA == baseSHA && refusal.MeasuredFromImageID == binding.image.ID, nil
}

func (w *productionPublicationWorkflow) bindRebuiltImage(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkoutDir, verifiedSHA string,
	decision projectimage.RebuildDecision,
) (productionBinding, *rebuildRefusal, error) {
	if decision.Refusal != "" {
		return binding, &rebuildRefusal{clause: decision.Refusal, detail: decision.Detail}, nil
	}
	if binding.rebuilt != nil {
		if err := rebuiltImageServes(
			*binding.rebuilt, binding.image, decision.Head, w.preparationDigest,
		); err != nil {
			return productionBinding{}, nil, fmt.Errorf("rebuilt project image bound to %s: %w", verifiedSHA, err)
		}
		return binding, nil, nil
	}
	if w.rebuild == nil {
		return binding, &rebuildRefusal{
			clause: projectimage.RebuildRefusalNotConfigured,
			detail: "start the daemon with -base-build-ref to let it rebuild, or rebuild the project image and rerun",
		}, nil
	}
	if err := w.recordRebuildRow(ctx, productionRebuildIntentKind, binding.run.ID, verifiedSHA,
		productionRebuildIntent{
			Version: productionRebuildVersion, RunID: binding.run.ID, VerifiedSHA: verifiedSHA,
			AdmittedImage: binding.image.ID, Delta: decision.Delta,
		}); err != nil {
		return productionBinding{}, nil, err
	}
	rebuilt, found, err := w.recordedRebuild(ctx, binding.image, decision.Head)
	if err != nil {
		return productionBinding{}, nil, err
	}
	if !found {
		var refusal *rebuildRefusal
		rebuilt, refusal, err = w.rebuildUnderGate(ctx, task, binding, checkoutDir, verifiedSHA, decision.Head)
		if err != nil || refusal != nil {
			return binding, refusal, err
		}
	}
	if err := w.recordRebuildRow(ctx, productionRebuildImageKind, binding.run.ID, verifiedSHA,
		productionRebuildRecord{
			Version: productionRebuildVersion, RunID: binding.run.ID, VerifiedSHA: verifiedSHA,
			AdmittedImage: binding.image.ID, ProjectImage: rebuilt.ID,
		}); err != nil {
		return productionBinding{}, nil, err
	}
	binding.rebuilt = &rebuilt
	return binding, nil, nil
}

func (w *productionPublicationWorkflow) recordRebuildRow(
	ctx context.Context, kind string, runID domain.RunID, verifiedSHA string, row any,
) error {
	payload, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return w.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		entry, _, err := tx.RecordInbox(ctx, productionRebuildKey(kind, runID, verifiedSHA), kind, payload)
		if err != nil {
			return err
		}
		if entry.Kind != kind || !bytes.Equal(entry.Payload, payload) {
			return fmt.Errorf("project-image rebuild row %s disagrees with stored row: %w",
				kind, domain.ErrImmutableTransition)
		}
		return nil
	})
}

func (w *productionPublicationWorkflow) recordedRebuild(
	ctx context.Context, admitted domain.ProjectImage, head domain.ProjectImageBaseInputs,
) (domain.ProjectImage, bool, error) {
	var images []domain.ProjectImage
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		images, err = tx.ListProjectImages(ctx, admitted.RepositoryID)
		return err
	}); err != nil {
		return domain.ProjectImage{}, false, err
	}
	for _, image := range images {
		if rebuiltImageServes(image, admitted, head, w.preparationDigest) == nil {
			return image, true, nil
		}
	}
	return domain.ProjectImage{}, false, nil
}

func (w *productionPublicationWorkflow) rebuildUnderGate(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkoutDir, verifiedSHA string,
	head domain.ProjectImageBaseInputs,
) (domain.ProjectImage, *rebuildRefusal, error) {
	if !w.rebuild.gate.tryAcquire(w.rebuild.BuildLimit) {
		return domain.ProjectImage{}, nil, fmt.Errorf("rebuild project image at %s: %w",
			verifiedSHA, productionPublicationRetryableError(ErrProjectImageBuilderBusy))
	}
	defer w.rebuild.gate.release()
	end, err := w.running.BeginUnlessDraining(ctx, w.store, domain.RestartBlockerImageBuild, RunWork(task.RunID))
	if store.NewWorkClosed(err) {
		if w.logger != nil {
			w.logger.Info("publication rebuild held while an update drain or an execution pause is in force", "verified_sha", verifiedSHA)
		}
		return domain.ProjectImage{}, nil, fmt.Errorf("rebuild project image at %s: %w",
			verifiedSHA, productionPublicationRetryableError(err))
	}
	if err != nil {
		return domain.ProjectImage{}, nil, err
	}
	defer end()
	rebuilt, found, err := w.recordedRebuild(ctx, binding.image, head)
	if err != nil || found {
		return rebuilt, nil, err
	}
	return w.rebuildProjectImage(ctx, task, binding, checkoutDir, verifiedSHA, head)
}

func (w *productionPublicationWorkflow) rebuildProjectImage(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkoutDir, verifiedSHA string,
	head domain.ProjectImageBaseInputs,
) (_ domain.ProjectImage, _ *rebuildRefusal, err error) {
	refuse := func(err error) (domain.ProjectImage, *rebuildRefusal, error) {
		return domain.ProjectImage{}, &rebuildRefusal{
			clause: projectimage.RebuildRefusalProofFailed, detail: boundedRebuildText(err.Error()),
		}, nil
	}
	if err := w.rebuild.builderTurnFree(); err != nil {
		return domain.ProjectImage{}, nil, fmt.Errorf("rebuild project image at %s: %w",
			verifiedSHA, productionPublicationRetryableError(err))
	}
	end, err := w.reserveVerification(ctx, task, binding)
	if err != nil {
		return domain.ProjectImage{}, nil, err
	}
	reserved := ward.WithLaunchReservation(ctx, task.verificationInvocationID())
	var roomErr error
	defer func() {
		if !errors.Is(roomErr, projectimage.ErrContainerAbsenceUnproven) &&
			w.rebuild.laneBuildUnproven(task.verificationInvocationID()) {
			roomErr = errors.Join(roomErr,
				w.rebuild.proveLaneBuildGone(context.WithoutCancel(ctx), task.verificationInvocationID()))
		}
		if releaseErr := w.releaseVerification(ctx, task, binding.run, roomErr); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
		end()
	}()
	_, recipe, err := w.roomAndRecipe(reserved, task, binding, binding.image)
	if err != nil {
		roomErr = err
		return domain.ProjectImage{}, nil, err
	}
	inputs, err := w.rebuild.inputsFor(ctx, w.store, binding.image.BaseImageRef)
	if err != nil {
		return domain.ProjectImage{}, nil, err
	}
	request, err := projectimage.RebuildRequest(binding.image, verifiedSHA, checkoutDir, recipe, inputs)
	if err != nil {
		return refuse(err)
	}
	built, timedOut, err := w.rebuild.build(reserved, request, laneTurnBusy)
	roomErr = err
	if timedOut || errors.Is(err, projectimage.ErrProofFailed) ||
		errors.Is(err, projectimage.ErrInstallFailed) || errors.Is(err, projectimage.ErrInvalidRequest) {
		return refuse(err)
	}
	if err != nil {
		return domain.ProjectImage{}, nil, fmt.Errorf("rebuild project image at %s: %w",
			verifiedSHA, productionPublicationRetryableError(err))
	}
	var recorded domain.ProjectImage
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		recorded, err = tx.GetProjectImage(ctx, built.ID)
		return err
	}); err != nil {
		return domain.ProjectImage{}, nil, fmt.Errorf("load rebuilt project image at %s: %w", verifiedSHA, err)
	}
	if recorded.CommitSHA != verifiedSHA {
		return domain.ProjectImage{}, nil, fmt.Errorf(
			"rebuilt project image was built at %s, not %s: %w",
			recorded.CommitSHA, verifiedSHA, domain.ErrParentKeyMismatch)
	}
	if err := rebuiltImageServes(recorded, binding.image, head, w.preparationDigest); err != nil {
		return domain.ProjectImage{}, nil, fmt.Errorf("rebuilt project image at %s: %w",
			verifiedSHA, errors.Join(domain.ErrParentKeyMismatch, err))
	}
	return recorded, nil, nil
}

func refusedRebuildVerification(
	task productionPublicationTask,
	binding productionBinding,
	headSHA string,
	refusal rebuildRefusal,
	approvedRecipes map[domain.Digest]bool,
) (verify.Result, error) {
	content := fmt.Sprintf(
		"%s\n\n"+
			"Freeside did not verify candidate %s. Its dependency manifests differ from the ones project image %s was built with, and Freeside rebuilds an image without a person only for a change inside the project's policy. No verification command ran.\n",
		rebuildRefusedLine(refusal), headSHA, binding.image.ImageRef)
	recipe, err := binding.boundRecipe()
	if err != nil {
		return verify.Result{}, err
	}
	evidence, err := daemonVerificationEvidence(task.verificationInvocationID(), headSHA, recipe,
		content, binding.export.RecordedAt, approvedRecipes)
	if err != nil {
		return verify.Result{}, err
	}
	return verify.Result{
		HeadSHA: headSHA, RecipeDigest: recipe, Outcome: verify.OutcomeFailed,
		Evidence: []verify.Evidence{evidence},
	}, nil
}

func rebuildRefusedLine(refusal rebuildRefusal) string {
	return "Project image rebuild refused: " + refusal.account()
}

func daemonVerificationEvidence(
	invocation domain.InvocationID,
	headSHA string,
	recipe domain.Digest,
	content string,
	createdAt time.Time,
	approvedRecipes map[domain.Digest]bool,
) (verify.Evidence, error) {
	body := []byte(content)
	digest := domain.Digest(contentaddr.Sum(body))
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID:     domain.ArtifactID(string(domain.ArtifactKindEvidence) + ":" + string(invocation) + ":" + string(digest)),
		Type:   domain.ArtifactKindEvidence,
		Digest: digest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerDaemon, ProducerInvocationID: invocation,
			HeadBinding: domain.HeadBound, SourceHeadSHA: headSHA,
			VerificationRecipeDigest: &recipe, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaTextPlain, SizeBytes: int64(len(body)),
			CreatedAt: createdAt,
			Source:    domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
		},
	}, approvedRecipes)
	if err != nil {
		return verify.Evidence{}, err
	}
	return verify.Evidence{Artifact: artifact, Content: body}, nil
}

type reentryRebuildRefusal struct {
	refusal rebuildRefusal
}

func (e *reentryRebuildRefusal) Error() string {
	return "project image rebuild refused: " + string(e.refusal.clause)
}

func reentryRebuildRefusedReason(
	task productionPublicationTask, baseSHA string, err error,
) (string, bool) {
	var refused *reentryRebuildRefusal
	if !errors.As(err, &refused) {
		return "", false
	}
	return fmt.Sprintf(
		"Readiness re-entry stopped because pull request head %s changes its dependency manifests against base %s and Freeside could not rebuild the project image for it: %s No verification ran. Rerun the work once the change is within the project's policy, or rebuild the project image.",
		task.HeadSHA, baseSHA, refused.refusal.account()), true
}

func adoptedSwiftManifests(
	ctx context.Context, st *store.Store, repositoryID int64,
) ([]domain.SwiftManifestAdoption, error) {
	var manifests []domain.SwiftManifestAdoption
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		manifests, err = tx.AdoptedSwiftManifests(ctx, repositoryID)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read adopted Swift manifests: %w", err)
	}
	return manifests, nil
}

func adoptedRegistryHosts(ctx context.Context, st *store.Store, repositoryID int64) ([]string, error) {
	var hosts []string
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		hosts, err = tx.AdoptedRegistryHosts(ctx, repositoryID)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read adopted registry hosts: %w", err)
	}
	return hosts, nil
}
