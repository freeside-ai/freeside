package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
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
