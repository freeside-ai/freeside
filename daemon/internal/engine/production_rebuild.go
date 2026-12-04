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
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// The policy-gated rebuild (plan §5.7) keeps two engine-private, write-once
// inbox rows per run and verified commit. The intent row is durable before a
// build starts, so a restart knows a build may have published. The image row
// is the run's binding to the image that verifies that commit: the binding
// loaders read it, and nothing else decides which image a checkpoint names.
const (
	productionRebuildIntentKind = "production_rebuild_intent"
	productionRebuildImageKind  = "production_rebuild_image"
	productionRebuildVersion    = "1"
)

// ProjectImageBuilder is the part of *projectimage.Builder a rebuild uses.
type ProjectImageBuilder interface {
	Build(context.Context, projectimage.Request) (domain.ProjectImage, error)
}

// ProjectImageRebuild lets the publication lane rebuild a project image for a
// candidate whose dependency change stays within the project's policy, and
// lets image upkeep rebuild one at the default-branch tip. The builder must
// record what it builds in the store both read. Share one value per daemon:
// its gate is what bounds how many builds run at once.
type ProjectImageRebuild struct {
	Builder ProjectImageBuilder
	Inputs  projectimage.BuildInputs
	// Timeout bounds one build with its proofs, leaving out the time it
	// waits for the builder VM's turn another build holds. Zero means
	// defaultProjectImageRebuildTimeout.
	Timeout time.Duration
	// BuildLimit is the most builds, upkeep's and the lane's together, that
	// run at once (the image_builds instance setting). Zero means one. The
	// builder VM is still one per host: each build takes its turn on it
	// (projectimage), so a stop never ends another build's builder.
	BuildLimit int
	// Memory reserves image upkeep's builds (plan §5.4). The lane's build
	// runs under its task's verification reservation instead. Nil reserves
	// nothing.
	Memory *DaemonMemory
	// RecoverBuild proves gone what a build under the reservation left when
	// its process ended (projectimage.RecoverBuild). A build reservation an
	// earlier process left open is released only on its proof. Nil proves
	// nothing, so such a reservation stays held.
	RecoverBuild func(context.Context, domain.InvocationID) error

	gate projectImageBuildGate
	// wrapTurnBusy wraps a bounded build context with its TurnBusy pause
	// callback. Nil uses projectimage.WithTurnBusy; tests override it to drive
	// bound.pause inside a synctest bubble without touching host lease files.
	wrapTurnBusy func(context.Context, projectimage.TurnBusy) context.Context
	// laneUnproven names the verification reservations a lane build kept
	// because it could not prove a container it started gone. Ward's
	// verification proof covers neither the builder VM nor the build's
	// probes, so a later release of one proves them gone first
	// (proveLaneBuildGone).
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

// MarkLeftLaneBuilds marks every verification reservation st holds open at a
// start as one a lane build may have run under. A build an earlier process
// ran there left no mark when the process ended, and ward's proof covers
// neither the builder VM nor the build's probes, so the release of such a
// reservation proves them gone first. A start calls it before the lane runs.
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

// proveLaneBuildGone proves gone what a lane build under the verification
// reservation id may have left: it stops the builder VM and proves it
// stopped, and deletes the build's probes, which carry id's label
// (RecoverBuild). The caller holds a build slot. The stop runs under the
// builder VM's turn, so it never ends another build's builder, and the lane
// never waits for that turn: one another build holds fails the proof with
// ErrProjectImageBuilderBusy, for a later try. An error wraps
// projectimage.ErrContainerAbsenceUnproven.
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

// proveLaneBuildGoneOutsideGate is proveLaneBuildGone for a caller that does
// not hold a build slot. It takes one, so the proof counts as build work;
// with none free it returns ErrProjectImageBuilderBusy, and the reservation
// stays held for a later try.
func (r *ProjectImageRebuild) proveLaneBuildGoneOutsideGate(ctx context.Context, id domain.InvocationID) error {
	if !r.gate.tryAcquire(r.BuildLimit) {
		return ErrProjectImageBuilderBusy
	}
	defer r.gate.release()
	return r.proveLaneBuildGone(ctx, id)
}

// defaultProjectImageRebuildTimeout is far above an install and three proof
// runs of a project whose verification the same lane already bounds.
const defaultProjectImageRebuildTimeout = time.Hour

// laneTurnBusy is the lane's answer to a builder VM turn another build
// holds: give up, so the task stays queued, because the lane never waits on
// another build.
func laneTurnBusy() (func(), error) { return nil, ErrProjectImageBuilderBusy }

// errBuildBoundExceeded is the cause a build's bound cancels it with.
var errBuildBoundExceeded = errors.New("the project-image build bound is exceeded")

// buildBound cancels a build once its own work has run for the timeout. A
// wait for the builder VM's turn pauses it, so a build that waited behind
// another's never spends its bound there and is refused for it.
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

// pause is a projectimage.TurnBusy that waits: it stops the bound's clock
// until the returned resume. A bound that already fired stays fired.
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

// runBounded runs fn under the rebuild's time bound: r.Timeout, or
// defaultProjectImageRebuildTimeout when zero. A wait for the builder VM's
// turn is not the build's work: busy answers a turn another build holds
// (projectimage.TurnBusy), and nil waits with the bound paused.
//
// timedOut reports that the bound ended the build. A build the caller's own
// context ended is not one: err is then that context's error. Either way the
// error keeps an unproven cleanup's mark, so the reservation the build ran
// under stays held.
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
	// A cancelled pass fails whatever the build was doing, a proof included,
	// so nothing the builder reports about it is a verdict on the candidate.
	// Either way the error keeps an unproven cleanup's mark, so the
	// reservation the build ran under stays held.
	if cause := ctx.Err(); cause != nil {
		return domain.ProjectImage{}, false, errors.Join(cause, containersUnproven(err))
	}
	if errors.Is(context.Cause(bounded), errBuildBoundExceeded) {
		return domain.ProjectImage{}, true, errors.Join(fmt.Errorf(
			"the build and its proofs did not finish within %s", timeout), containersUnproven(err))
	}
	return domain.ProjectImage{}, false, err
}

// build runs one build under the rebuild's time bound. The builder's proofs
// run the candidate's own verification commands with no bound of their own,
// and a build holds a build slot and its task's run, so an unbounded build
// would let one candidate stop every other rebuild and image upkeep for good.
//
// The bound ends the build's work. The builder then cleans up under a context
// it detaches from this one, so a container runtime that stalls there is not
// bounded here (#1806).
func (r *ProjectImageRebuild) build(
	ctx context.Context, request projectimage.Request, busy projectimage.TurnBusy,
) (image domain.ProjectImage, timedOut bool, err error) {
	return r.runBounded(ctx, busy, func(buildCtx context.Context) (domain.ProjectImage, error) {
		return r.Builder.Build(buildCtx, request)
	})
}

// inputsFor returns the build inputs for an image FROM base: the
// operator's, except that a base the daemon admitted (plan §5.7, Agent-base
// upkeep) is resolved through its own local tag, since the operator's
// BaseBuildRef names the base the operator built. Which base an image
// builds FROM is still the image's; this picks only the tag the builder
// checks against it.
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

// containersUnproven returns err when it says a container the work started
// may still run, and nil otherwise: the proof a reservation's release takes.
func containersUnproven(err error) error {
	if errors.Is(err, projectimage.ErrContainerAbsenceUnproven) ||
		errors.Is(err, ward.ErrVerificationAbsenceUnproven) {
		return err
	}
	return nil
}

// reserveBuild reserves memory for one image upkeep build, waiting in the
// memory order (DaemonMemory.Wait). Upkeep holds only a build slot, which
// no release waits on: the lane only tries the gate. The build runs one VM
// at a time, the recipe-read room at the verification size, then the
// builder VM, then each probe, so it reserves the larger size once. That
// holds at any build limit: each build keeps its own reservation, and only
// the build holding the builder VM's turn runs the builder, so concurrent
// builds' VMs never exceed their reservations together.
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

// BuildReservationSize is the one VM an upkeep build under a project's
// policy keys reserves: the larger of the verification size its recipe read
// runs at and the builder's.
func BuildReservationSize(keys []domain.PolicyKey) (ward.ContainerSize, error) {
	sizes, err := ward.ResolveLaunchSizes(keys, ward.LaunchBound{})
	if err != nil {
		return ward.ContainerSize{}, fmt.Errorf("resolve verification size: %w", err)
	}
	if projectimage.BuilderSize.MemoryMiB > sizes.Verification.MemoryMiB {
		return projectimage.BuilderSize, nil
	}
	return sizes.Verification, nil
}

// RecoverLeftBuilds releases each build reservation left open
// (DaemonMemory.ListLeft), by an earlier process or by a build that could not
// prove its containers gone, once RecoverBuild proves them gone, and keeps
// one it cannot prove, logged, raising a daemon_memory_held item. A start
// runs it before upkeep can build, and upkeep runs it holding a build slot
// before it reserves. Its builder stop waits for the builder VM's turn, so it
// never ends a build running beside it; once it holds the turn, the
// recovery's runtime commands run under projectimage.RecoverBuild's bound,
// and one the bound ends is kept unproven. A build that holds its
// reservation is never listed left. A reservation the lane's builds run under
// is a verification reservation and never one of these.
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

// RunBuild runs build under the daemon's shared image-build gate, memory
// reservation, image_build running-work count, and build time bound, in the
// same order image upkeep uses: take a build slot to recover left build
// reservations, reserve memory without holding a slot, retake a build slot,
// re-check that new work is open (BeginUnlessDraining), and then invoke build
// with the reservation and build bound on its context. The bound starts only
// once the slot and reservation are held, uses r.Timeout (defaulting to
// defaultProjectImageRebuildTimeout), and pauses while waiting for the builder
// VM's turn (projectimage.WithTurnBusy). Any refusal fails closed before build
// runs, and an unproven-container error from build (including after a timeout
// or cancellation) keeps its memory reservation held for a later
// RecoverLeftBuilds.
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
	// Reserve holding no gate: the proof that releases a lane build's kept
	// verification reservation takes the gate, so waiting under it could wait
	// on memory only that proof frees.
	reservation, err := r.reserveBuild(ctx, nil)
	if err != nil {
		return domain.ProjectImage{}, err
	}
	var absence error
	defer func() {
		// The builder proves its containers gone uncanceled, so a failed
		// proof is conclusive. Release reads a canceled context as a proof
		// cut short, and the caller may cancel while the daemon runs on.
		err = errors.Join(err, reservation.Release(context.WithoutCancel(ctx), absence))
	}()
	if err := r.gate.acquire(ctx, r.BuildLimit); err != nil {
		return domain.ProjectImage{}, err
	}
	defer r.gate.release()
	end, err := running.BeginUnlessDraining(ctx, st, domain.RestartBlockerImageBuild)
	if err != nil {
		return domain.ProjectImage{}, err
	}
	defer end()
	image, _, buildErr := r.runBounded(reservation.Context(ctx), nil, build)
	absence = containersUnproven(buildErr)
	return image, buildErr
}

// ErrLeftBuildNotFound refuses RecoverLeftBuild for an id that is not an open
// image_build daemon reservation that no work of this process holds.
var ErrLeftBuildNotFound = errors.New("reservation is not an open left image_build daemon reservation")

// LeftBuildRecovery is the outcome of RecoverLeftBuild for one build
// reservation. Exactly one of Released, Busy, or ProofErr != nil holds when
// RecoverLeftBuild returns a nil error.
type LeftBuildRecovery struct {
	Released bool
	Busy     bool
	ProofErr error
}

// WithExclusiveBuildGate runs fn holding every slot of the build gate
// exclusively, so no build runs beside it, returns an error without running
// fn when no build gate is composed, and returns ErrProjectImageBuilderBusy
// without waiting when any slot is held or a build waits for one.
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

// RecoverLeftBuild re-proves one left image_build daemon reservation under an
// exclusive hold of the build gate and releases it when RecoverBuild passes.
//
// Tier A check: before calling RecoverBuild (which stops the host's image
// builder VM and force-deletes every container carrying id's reservation
// label), this method holds every slot of the build gate exclusively without
// waiting and re-reads Memory.ListLeft under that hold, refusing with
// ErrLeftBuildNotFound any id not listed there as an open daemon reservation
// of kind image_build that no work of this process holds.
//
// RecoverBuild runs with laneTurnBusy, so a host builder turn held by another
// build reports Busy at once without calling Release or filing an alert. A
// failed proof keeps the reservation through Release and returns the proof
// error in ProofErr. A non-nil returned error is either ErrLeftBuildNotFound
// or a store error.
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

// rebuildRefusal is a gate or build verdict that keeps a candidate on the
// fail-loud path. Each verification path decides what the refusal ends.
type rebuildRefusal struct {
	clause projectimage.RebuildRefusal
	detail string
}

// account is the refusal as a person reads it: the clause token, what the
// clause means, and what failed it. Detail can quote candidate-written text,
// which the gate already bounded and quoted.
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

// boundedRebuildText bounds and quotes text a build produced. A builder error
// can carry megabytes of command output written by the candidate's own tree.
func boundedRebuildText(text string) string {
	const limit = 1000
	if len(text) > limit {
		text = strings.ToValidUTF8(text[:limit], "") + "..."
	}
	return strconv.Quote(text)
}

// rebuiltImageServes is the trust gate every image other than the admitted
// one passes before it verifies a candidate, whether a build just returned
// it, a restart found it recorded, or a binding row named it. The row and the
// record are decoded state, so nothing they say about the image is taken on
// trust: the image must keep what the admitted image binds
// (rebuiltImageKeepsAdmitted), record the environment the commit it will
// verify holds, and be admissible there.
//
// The environment is compared here and not left to AdmissibleAt, which takes
// an image at its own build commit from the record alone. A rebuilt image is
// built at the commit it verifies, so that rule would compare nothing: not
// the manifests the record says it baked, and not the preparation sources,
// which follow the running binary and so change under a recorded image.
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

// rebuiltImageKeepsAdmitted is the part of the gate that needs no checkout:
// the image must be another image of the admitted image's repository that
// keeps its recipe, its base image, its input layout, and the fixed
// preparation helper the room runs as its first command.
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

// verificationImage is the image whose room verifies the candidate and that
// the checkpoint names.
func (b productionBinding) verificationImage() domain.ProjectImage {
	if b.rebuilt != nil {
		return *b.rebuilt
	}
	return b.image
}

// resolveVerificationImage sets the image that verifies verifiedSHA for this
// run: the rebuilt image a binding row names, the admitted image otherwise.
// The image a row names is held here to everything the admitted image binds,
// and to the commit's own inputs where the checkout is at hand
// (bindVerificationImage). A row that fails here contradicts the gate that
// wrote it, so it is a fault and never a stop a person is asked to act on.
func (w *productionPublicationWorkflow) resolveVerificationImage(
	ctx context.Context, binding *productionBinding, verifiedSHA string,
) error {
	binding.rebuilt = nil
	// A run with no project image has no admitted image to rebuild, so no
	// rebuild row can name one.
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
		// Not the incompatibility a re-entry stops its cycle on: that one is
		// an image the running daemon can no longer admit, and this is a row
		// naming an image the gate could never have bound.
		return fmt.Errorf("rebuilt project-image binding for %s names %s, which does not keep what the admitted image binds: %w",
			verifiedSHA, rebuilt.ImageRef, domain.ErrParentKeyMismatch)
	}
	binding.rebuilt = &rebuilt
	return nil
}

// bindVerificationImage applies the policy-gated rebuild to one verification
// immediately before its room is built, and returns the binding whose
// verification image the room and the checkpoint use.
//
// A candidate that keeps the dependency manifests the admitted image baked
// takes no gate: the binding comes back unchanged. A candidate that changes
// them either stays within the project's policy, and is verified in an image
// rebuilt at verifiedSHA from the daemon's own checkout, or is refused. A
// refusal is returned as a value, never as an error, and no room is built for
// it. An error is a fault: reading the checkout or the store, a builder
// failure that is not a proof failure (retryable), or state that contradicts
// the durable binding.
//
// The caller has proved checkoutDir is the run's repository and that the
// admitted image serves baseSHA.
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

// bindRepairVerificationImage is bindVerificationImage for a maintenance
// task at its refusal's tip, whose admitted image is the one the refusal was
// measured from and so may not serve the base. The refusal record stands in
// for the image serving the base: the gate is upkeep's
// (projectimage.EvaluateUpkeep), measured from the image's own build commit,
// and it always applies, so the candidate is verified only in a rebuilt image
// that serves verifiedSHA, never in the admitted image. A gate refusal and a
// failed build are refusals like any other.
//
// The caller has proved checkoutDir is the run's repository and that the run
// qualifies (repairVerification). The checkout holds the image's build
// commit, an ancestor of the refused tip on the base branch.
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
		ctx, "git", checkoutDir, binding.image, verifiedSHA, binding.resolvedPolicy, adoptedHosts)
	if err != nil {
		return productionBinding{}, nil, err
	}
	return w.bindRebuiltImage(ctx, task, binding, checkoutDir, verifiedSHA, decision)
}

// repairVerification reports whether a verification at baseSHA takes the
// maintenance task's exception: the run is a repair task's
// (repairTaskRefusal), baseSHA is its refusal's tip, and the admitted image
// is the one the refusal was measured from. Any other run, base, or image
// takes the ordinary checks.
func (w *productionPublicationWorkflow) repairVerification(
	ctx context.Context, binding productionBinding, baseSHA string,
) (bool, error) {
	refusal, err := readRepairTaskRefusal(ctx, w.store, binding.run)
	if err != nil || refusal == nil {
		return false, err
	}
	return refusal.TipSHA == baseSHA && refusal.MeasuredFromImageID == binding.image.ID, nil
}

// bindRebuiltImage binds the image a gate decision that needs a rebuild
// verifies verifiedSHA in: the refusal when the gate refused, the image
// the run is already bound to, a recorded image serving the head, or one
// built now under the shared gate.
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
		// A binding outlives the pass that wrote it, and the preparation
		// sources an image must record follow the running binary.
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
	// A build that finished before a restart already recorded its image, and
	// an earlier candidate of this repository may have built this environment.
	// Either is used as it stands; building again would record a second image
	// for one environment.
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

// recordRebuildRow writes one of the two rebuild rows and requires the stored
// row to be exactly this one. Both rows are functions of the run, the
// verified commit, and durable state, so a differing row is a contradiction.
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

// recordedRebuild finds a recorded image of the admitted image's repository
// that already serves head. The first recorded one wins, so every pass and
// every run picks the same image.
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

// rebuildUnderGate builds only when a build slot is free, and looks again
// under it for an image another build recorded since the first look. A busy
// builder, every slot held or the builder VM's turn another build's, is
// retryable: the lane moves on to other work.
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
	// An update drain or an execution pause holds the build like a busy
	// builder, as a retryable wait the task records as a hold (issue #3104).
	end, err := w.running.BeginUnlessDraining(ctx, w.store, domain.RestartBlockerImageBuild)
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

// rebuildProjectImage builds the admitted image again at verifiedSHA from the
// daemon's checkout and returns the image the store recorded. The recipe is
// the admitted image's own, read out of it: a rebuild changes dependencies,
// never what verification runs.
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
	// The recipe read, the build, and its probes run one VM at a time, none
	// larger than the verification size, so they run under the task's
	// verification reservation, under the same invocation, and release it
	// once every container they started is proved gone. The builder VM runs
	// at projectimage.BuilderSize, the verification default, and policy may
	// raise the verification size but never lower it, so the reservation
	// covers the builder at any build limit. A build refused for memory
	// waits under the task's machine_capacity hold as its verification job
	// does, in the task's place in the order.
	end, err := w.reserveVerification(ctx, task, binding)
	if err != nil {
		return domain.ProjectImage{}, nil, err
	}
	reserved := ward.WithLaunchReservation(ctx, task.verificationInvocationID())
	var roomErr error
	defer func() {
		// A build an earlier pass of this task could not prove gone left its
		// mark; this pass holds a build slot, so it proves those containers
		// gone here before the release.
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
		// The builder names a verdict only on positive evidence: a proof that
		// ran and failed, or an install failure only the candidate's manifests
		// cause. Anything else (the registry, the proxy, the container runtime,
		// a drifted base tag, an install failure it doesn't recognize, a
		// cancelled pass) keeps the task queued, and the next pass builds again.
		return domain.ProjectImage{}, nil, fmt.Errorf("rebuild project image at %s: %w",
			verifiedSHA, productionPublicationRetryableError(err))
	}
	// The builder's return is not the record: read back what the store holds
	// under the returned identity, and gate that.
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

// refusedRebuildVerification is the verification account of a candidate the
// rebuild gate refused: failed, with one daemon-produced evidence artifact
// that names the clause, and no room built. It takes the place of a room's
// result so the refusal blocks publication as any failed verification does.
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
	recipe := binding.boundRecipe()
	// The stable per-verification time a room's evidence carries, so a
	// replayed refusal converges on the same artifact.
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

// rebuildRefusedLine is the first line of the evidence a rebuild refusal
// shows, on a first publication and at a handoff alike, so a reader finds the
// clause in the same place.
func rebuildRefusedLine(refusal rebuildRefusal) string {
	return "Project image rebuild refused: " + refusal.account()
}

// daemonVerificationEvidence is one plain-text evidence artifact the daemon
// writes in place of a verifier's, under invocation and bound to headSHA.
// createdAt must be stable for the verification it stands in for: the
// artifact is content-addressed and write-once, so a replay must reproduce
// it.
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

// reentryRebuildRefusal carries a refused gate out of a re-entry's
// verification. A re-entry records no failed checkpoint without a verifier
// report, so its refusal ends the cycle with the clause in the reason.
type reentryRebuildRefusal struct {
	refusal rebuildRefusal
}

func (e *reentryRebuildRefusal) Error() string {
	return "project image rebuild refused: " + string(e.refusal.clause)
}

// reentryRebuildRefusedReason reports a refused rebuild gate with the reason
// the cycle stops on.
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

// adoptedRegistryHosts reads the registry hosts the repository's approved
// image-policy adoption cards added, which join its declared registry set at
// the rebuild gate (domain.EffectiveRegistrySet).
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
