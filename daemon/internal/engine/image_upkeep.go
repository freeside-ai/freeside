package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type ImageUpkeep struct {
	Store              *store.Store
	Rebuild            *ProjectImageRebuild
	RepositoryID       int64
	ReadTip            func(context.Context) (string, error)
	Checkout           func(ctx context.Context, tipSHA, dir string) (int64, error)
	NewRoom            func(domain.ProjectImage, runnerio.ContainerSize) (ProductionVerificationRoom, error)
	RecipeReadTimeout  time.Duration
	Policy             domain.ResolvedPolicy
	PreparationDigest  domain.Digest
	WorkDir            string
	Health             func(ctx context.Context, fault string) error
	Now                func() time.Time
	Logger             *slog.Logger
	AdoptionPending    func(context.Context, domain.ImageUpkeepRefusal) (domain.ItemID, bool, error)
	MaintenancePending func(context.Context, domain.ImageUpkeepRefusal) (domain.Digest, domain.TaskID, bool, error)
	SubmitMaintenance  func(context.Context, domain.ImageUpkeepRefusal) error
	Projects           []domain.ProjectID
	Blobs              signet.EvidenceBlobWriter
	Running            *RunningWork
	TipServed          func(tipSHA string)
	AgentBase          *AgentBaseUpkeep

	settledMu      sync.Mutex
	settled        *imageUpkeepOutcome
	baseFault      string
	baseFailed     *agentBaseFailure
	tipBaseVersion string
	pointerTurn    projectImageBuildGate
}

const imageUpkeepHarness = domain.HarnessClientClaudeCode

const ImageUpkeepScratchPrefix = "image-upkeep-"

type imageUpkeepOutcome struct {
	tipSHA    string
	current   bool
	advanced  *domain.ProjectImage
	refusal   *domain.ImageUpkeepRefusal
	hostFault string
}

func (o imageUpkeepOutcome) settled() bool {
	return o.current || o.advanced != nil ||
		(o.refusal != nil && o.refusal.Class != domain.ImageUpkeepRefusalHostFault)
}

func (u *ImageUpkeep) TipAdvanced(ctx context.Context, repositoryID int64, tipSHA string) error {
	if repositoryID != u.RepositoryID {
		return fmt.Errorf("image upkeep serves repository %d, not %d: %w",
			u.RepositoryID, repositoryID, domain.ErrRepositoryIdentityMismatch)
	}
	_, err := u.run(ctx, tipSHA, false)
	return err
}

func (u *ImageUpkeep) RunAll(ctx context.Context) error {
	return u.runAtTip(ctx, false)
}

func (u *ImageUpkeep) RunScheduled(ctx context.Context) error {
	return u.runAtTip(ctx, true)
}

func (u *ImageUpkeep) runAtTip(ctx context.Context, reuseVerdict bool) error {
	tipSHA, err := u.ReadTip(ctx)
	if err != nil {
		return fmt.Errorf("read default-branch tip for image upkeep: %w", err)
	}
	outcome, err := u.run(ctx, tipSHA, reuseVerdict)
	if err != nil || !outcome.settled() {
		return err
	}
	return u.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		observation, found, err := tx.GetRepositoryTipObservation(ctx, u.RepositoryID)
		if err != nil || !found {
			return err
		}
		observation.UpkeepTipSHA = outcome.tipSHA
		return tx.RecordRepositoryTipObservation(ctx, observation)
	})
}

func (u *ImageUpkeep) run(ctx context.Context, tipSHA string, reuseVerdict bool) (imageUpkeepOutcome, error) {
	outcome, err := u.pass(ctx, tipSHA, reuseVerdict)
	if err != nil {
		return outcome, fmt.Errorf("image upkeep at %s: %w", tipSHA, err)
	}
	switch {
	case outcome.current:
		u.Logger.Info("image upkeep: admitted image is current", "tip", tipSHA)
	case outcome.advanced != nil:
		u.Logger.Info("image upkeep: advanced the admitted image",
			"tip", tipSHA, "image", outcome.advanced.ImageRef)
	case outcome.refusal != nil:
		u.Logger.Warn("image upkeep: recorded a refusal",
			"tip", tipSHA, "class", outcome.refusal.Class, "refusal", outcome.refusal.ID)
	default:
		return outcome, nil
	}
	if outcome.settled() {
		u.settledMu.Lock()
		u.settled = &outcome
		u.settledMu.Unlock()
		if err := u.withdrawAdoptions(ctx, outcome.refusal); err != nil {
			return outcome, err
		}
	}
	if u.TipServed != nil && (outcome.current || outcome.advanced != nil) {
		u.TipServed(outcome.tipSHA)
	}
	u.settledMu.Lock()
	baseFault := u.baseFault
	u.settledMu.Unlock()
	if err := u.Health(ctx, joinUpkeepFaults(baseFault, outcome.hostFault)); err != nil {
		return outcome, fmt.Errorf("converge image upkeep health: %w", err)
	}
	if refusal := outcome.refusal; refusal != nil && refusal.Class == domain.ImageUpkeepRefusalRepair &&
		u.SubmitMaintenance != nil {
		if err := u.SubmitMaintenance(ctx, *refusal); err != nil {
			return outcome, fmt.Errorf("submit the maintenance task for refusal %s: %w", refusal.ID, err)
		}
	}
	return outcome, nil
}

func (u *ImageUpkeep) PendingResolution(ctx context.Context) (*domain.ImageUpkeepHold, error) {
	u.settledMu.Lock()
	settled := u.settled
	u.settledMu.Unlock()
	rebuild := &domain.ImageUpkeepHold{Pending: domain.ImageUpkeepPendingRebuild}
	if settled == nil {
		return rebuild, nil
	}
	var (
		observation domain.RepositoryTipObservation
		found       bool
	)
	if err := u.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		observation, found, err = tx.GetRepositoryTipObservation(ctx, u.RepositoryID)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read repository tip observation: %w", err)
	}
	if found && observation.TipSHA != settled.tipSHA {
		return rebuild, nil
	}
	refusal := settled.refusal
	if refusal == nil {
		return nil, nil
	}
	refusalID := refusal.ID
	if u.AdoptionPending != nil {
		item, ok, err := u.AdoptionPending(ctx, *refusal)
		if err != nil {
			return nil, fmt.Errorf("find the adoption proposal for refusal %s: %w", refusalID, err)
		}
		if ok {
			return &domain.ImageUpkeepHold{
				Pending: domain.ImageUpkeepPendingAdoptionProposal, RefusalRecordID: &refusalID,
				ProposalItemID: &item,
			}, nil
		}
	}
	if u.MaintenancePending != nil {
		answered, task, ok, err := u.MaintenancePending(ctx, *refusal)
		if err != nil {
			return nil, fmt.Errorf("find the maintenance task for refusal %s: %w", refusalID, err)
		}
		if ok {
			return &domain.ImageUpkeepHold{
				Pending: domain.ImageUpkeepPendingMaintenanceTask, RefusalRecordID: &answered,
				MaintenanceTaskID: &task,
			}, nil
		}
	}
	return nil, nil
}

func (u *ImageUpkeep) pass(ctx context.Context, tipSHA string, reuseVerdict bool) (imageUpkeepOutcome, error) {
	pointer, image, found, err := u.readPointer(ctx)
	if err != nil {
		return imageUpkeepOutcome{}, err
	}
	if !found {
		u.Logger.Info("image upkeep: no admitted image to keep yet", "repository_id", u.RepositoryID)
		return imageUpkeepOutcome{}, nil
	}
	if reuseVerdict {
		recorded, found, err := u.settledRefusal(ctx, image.ID, tipSHA)
		if err != nil || found {
			return imageUpkeepOutcome{tipSHA: tipSHA, refusal: &recorded}, err
		}
	}
	scratch, err := os.MkdirTemp(u.WorkDir, ImageUpkeepScratchPrefix)
	if err != nil {
		return imageUpkeepOutcome{}, fmt.Errorf("create upkeep scratch: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort cleanup of pass-owned scratch
	dir := filepath.Join(scratch, "checkout")
	repositoryID, err := u.Checkout(ctx, tipSHA, dir)
	if err != nil {
		return imageUpkeepOutcome{}, fmt.Errorf("fetch default-branch tip: %w", err)
	}
	if repositoryID != u.RepositoryID {
		return imageUpkeepOutcome{}, fmt.Errorf(
			"fetched tip carries repository id %d, not the configured %d: %w",
			repositoryID, u.RepositoryID, domain.ErrRepositoryIdentityMismatch)
	}
	base, baseFault, err := u.keepAgentBase(ctx, dir, tipSHA, image)
	if err != nil {
		return imageUpkeepOutcome{}, err
	}
	u.settledMu.Lock()
	u.baseFault = baseFault
	u.settledMu.Unlock()
	if u.current(ctx, dir, image, tipSHA, base) {
		return imageUpkeepOutcome{tipSHA: tipSHA, current: true}, nil
	}
	adoptedHosts, err := adoptedRegistryHosts(ctx, u.Store, u.RepositoryID)
	if err != nil {
		return imageUpkeepOutcome{}, err
	}
	adoptedSwift, err := adoptedSwiftManifests(ctx, u.Store, u.RepositoryID)
	if err != nil {
		return imageUpkeepOutcome{}, err
	}
	decision, err := projectimage.EvaluateUpkeep(
		ctx, "git", dir, image, tipSHA, u.Policy, adoptedHosts, adoptedSwift)
	if err != nil {
		if ctx.Err() != nil {
			return imageUpkeepOutcome{}, err
		}
		return u.refuse(ctx, image, tipSHA, domain.ImageUpkeepRefusalHostFault, nil,
			"the admitted image could not be measured against the tip: "+boundedRebuildText(err.Error()))
	}
	adopted, err := u.adoptedRecipe(ctx, decision)
	if err != nil {
		return imageUpkeepOutcome{}, err
	}
	if decision.Refusal != "" && adopted == nil {
		class, err := projectimage.ClassifyUpkeepFindings(decision.Findings)
		if err != nil {
			return imageUpkeepOutcome{}, err
		}
		outcome, err := u.refuse(ctx, image, tipSHA, class, decision.Findings, "")
		if err != nil || !adoptionMayAnswer(class) {
			return outcome, err
		}
		return outcome, u.proposeAdoption(ctx, dir, image, *outcome.refusal)
	}
	target, found, err := u.recordedServing(ctx, dir, keeps(image, adopted, base), decision.Head)
	if err != nil {
		return imageUpkeepOutcome{}, err
	}
	if !found {
		if u.Rebuild == nil {
			const detail = "start the daemon with -base-build-ref to let it rebuild project images"
			return u.refuse(ctx, image, tipSHA, domain.ImageUpkeepRefusalHostFault,
				[]domain.ImageUpkeepClauseFinding{{Clause: projectimage.RebuildRefusalNotConfigured, Detail: detail}},
				"this daemon is not configured to rebuild project images: "+detail)
		}
		built, outcome, err := u.rebuild(ctx, pointer, image, dir, tipSHA, decision.Head, adopted, base)
		if err != nil || built == nil {
			return outcome, err
		}
		target = *built
	}
	return u.advance(ctx, pointer, target, tipSHA)
}

func (u *ImageUpkeep) readPointer(
	ctx context.Context,
) (pointer domain.AdmittedImagePointer, image domain.ProjectImage, found bool, err error) {
	err = u.Store.Read(ctx, func(tx *store.ReadTx) error {
		pointer, image, found, err = tx.GetAdmittedImagePointer(ctx, u.RepositoryID, imageUpkeepHarness)
		return err
	})
	if err != nil {
		return domain.AdmittedImagePointer{}, domain.ProjectImage{}, false,
			fmt.Errorf("read admitted image pointer: %w", err)
	}
	return pointer, image, found, nil
}

func (u *ImageUpkeep) current(
	ctx context.Context, dir string, image domain.ProjectImage, tipSHA string, base *domain.AdmittedAgentBase,
) bool {
	if image.Environment == nil || image.Environment.PreparationDigest != u.PreparationDigest {
		return false
	}
	if base != nil && image.BaseImageRef != base.ImageRef {
		return false
	}
	tip, err := projectimage.ObserveBaseInputs(ctx, "git", dir, tipSHA, image.InputLayout())
	return err == nil && image.AdmissibleAt(tip, u.PreparationDigest) == nil
}

func (u *ImageUpkeep) recordedServing(
	ctx context.Context, dir string, pointed domain.ProjectImage, tip domain.ProjectImageBaseInputs,
) (domain.ProjectImage, bool, error) {
	var images []domain.ProjectImage
	if err := u.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		images, err = tx.ListProjectImages(ctx, u.RepositoryID)
		return err
	}); err != nil {
		return domain.ProjectImage{}, false, err
	}
	for _, image := range images {
		if rebuiltImageServes(image, pointed, tip, u.PreparationDigest) != nil {
			continue
		}
		if _, err := projectimage.ObserveBaseInputs(
			ctx, "git", dir, image.CommitSHA, image.InputLayout(),
		); err == nil {
			return image, true, nil
		}
	}
	return domain.ProjectImage{}, false, nil
}

func (u *ImageUpkeep) rebuild(
	ctx context.Context,
	pointer domain.AdmittedImagePointer,
	image domain.ProjectImage,
	dir, tipSHA string,
	tip domain.ProjectImageBaseInputs,
	adopted *domain.Digest,
	base *domain.AdmittedAgentBase,
) (*domain.ProjectImage, imageUpkeepOutcome, error) {
	if err := u.pointerTurn.acquire(ctx, 1); err != nil {
		return nil, imageUpkeepOutcome{}, err
	}
	defer u.pointerTurn.release()
	if err := u.Rebuild.gate.acquire(ctx, u.Rebuild.BuildLimit); err != nil {
		return nil, imageUpkeepOutcome{}, err
	}
	err := u.Rebuild.RecoverLeftBuilds(ctx)
	u.Rebuild.gate.release()
	if err != nil {
		return nil, imageUpkeepOutcome{}, err
	}
	reservation, err := u.Rebuild.reserveBuild(ctx, u.Policy.Keys)
	if err != nil {
		return nil, imageUpkeepOutcome{}, err
	}
	var absence error
	defer func() {
		if err := reservation.Release(ctx, absence); err != nil {
			u.Logger.Error("image upkeep: release the build's memory reservation", "reservation", reservation.ID(), "error", err)
		}
	}()
	if err := u.Rebuild.gate.acquire(ctx, u.Rebuild.BuildLimit); err != nil {
		return nil, imageUpkeepOutcome{}, err
	}
	defer u.Rebuild.gate.release()
	end, err := u.Running.BeginUnlessDraining(ctx, u.Store, domain.RestartBlockerImageBuild, ReservationWork(reservation.ID()))
	if store.NewWorkClosed(err) {
		u.Logger.Info("image upkeep: skipped the rebuild while an update drain or an execution pause is in force", "tip", tipSHA)
		return nil, imageUpkeepOutcome{}, nil
	}
	if err != nil {
		return nil, imageUpkeepOutcome{}, err
	}
	defer end()
	again, _, found, err := u.readPointer(ctx)
	if err != nil || !found || again.ImageID != pointer.ImageID {
		return nil, imageUpkeepOutcome{}, err
	}
	want := keeps(image, adopted, base)
	if recorded, found, err := u.recordedServing(ctx, dir, want, tip); err != nil || found {
		return &recorded, imageUpkeepOutcome{}, err
	}
	ctx = reservation.Context(ctx)
	refuse := func(class domain.ImageUpkeepRefusalClass, cause error) (*domain.ProjectImage, imageUpkeepOutcome, error) {
		var findings []domain.ImageUpkeepClauseFinding
		fault := ""
		if class == domain.ImageUpkeepRefusalHostFault {
			fault = "the project image could not be rebuilt at the tip: " + boundedRebuildText(cause.Error())
		} else {
			findings = []domain.ImageUpkeepClauseFinding{{
				Clause: projectimage.RebuildRefusalProofFailed, Detail: boundedRebuildText(cause.Error()),
			}}
		}
		outcome, err := u.refuse(ctx, image, tipSHA, class, findings, fault)
		return nil, outcome, err
	}
	inputs, err := u.Rebuild.inputsFor(ctx, u.Store, want.BaseImageRef)
	if err != nil {
		return nil, imageUpkeepOutcome{}, err
	}
	var request projectimage.Request
	if adopted != nil {
		request, err = projectimage.AdoptedRecipeRequest(
			ctx, "git", keeps(image, nil, base), tipSHA, dir, *adopted, inputs)
	} else {
		var recipe []byte
		recipe, err = u.readRecipe(ctx, image)
		absence = containersUnproven(err)
		if errors.Is(err, errImageUpkeepHostFault) {
			return refuse(domain.ImageUpkeepRefusalHostFault, err)
		}
		if err != nil {
			return nil, imageUpkeepOutcome{}, err
		}
		request, err = projectimage.RebuildRequest(keeps(image, nil, base), tipSHA, dir, recipe, inputs)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, imageUpkeepOutcome{}, err
		}
		return refuse(projectimage.ClassifyUpkeepBuildFailure(err), err)
	}
	built, timedOut, err := u.Rebuild.build(ctx, request, nil)
	absence = containersUnproven(err)
	if timedOut {
		return refuse(domain.ImageUpkeepRefusalHostFault, err)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, imageUpkeepOutcome{}, err
		}
		if errors.Is(err, domain.ErrMachineCapacity) {
			u.Logger.Info("image upkeep: skipped the rebuild until memory frees", "tip", tipSHA, "error", err)
			return nil, imageUpkeepOutcome{}, nil
		}
		return refuse(projectimage.ClassifyUpkeepBuildFailure(err), err)
	}
	var recorded domain.ProjectImage
	if err := u.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		recorded, err = tx.GetProjectImage(ctx, built.ID)
		return err
	}); err != nil {
		return nil, imageUpkeepOutcome{}, fmt.Errorf("load rebuilt project image at %s: %w", tipSHA, err)
	}
	if recorded.CommitSHA != tipSHA {
		return refuse(domain.ImageUpkeepRefusalHostFault, fmt.Errorf(
			"rebuilt project image was built at %s, not %s: %w",
			recorded.CommitSHA, tipSHA, domain.ErrParentKeyMismatch))
	}
	if err := rebuiltImageServes(recorded, want, tip, u.PreparationDigest); err != nil {
		return refuse(domain.ImageUpkeepRefusalHostFault, fmt.Errorf("rebuilt project image at %s: %w",
			tipSHA, errors.Join(domain.ErrParentKeyMismatch, err)))
	}
	return &recorded, imageUpkeepOutcome{}, nil
}

func (u *ImageUpkeep) adoptedRecipe(
	ctx context.Context, decision projectimage.RebuildDecision,
) (*domain.Digest, error) {
	if len(decision.Findings) != 1 || decision.Findings[0].Clause != domain.RebuildRefusalRecipeChanged ||
		decision.Head.RecipeDigest == "" {
		return nil, nil
	}
	digest := decision.Head.RecipeDigest
	adopted := false
	if err := u.Store.Read(ctx, func(tx *store.ReadTx) error {
		adoptions, err := tx.ListImagePolicyAdoptions(ctx, u.RepositoryID)
		for _, adoption := range adoptions {
			adopted = adopted || (adoption.RecipeDigest != nil && *adoption.RecipeDigest == digest)
		}
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the repository's adopted recipes: %w", err)
	}
	if !adopted {
		return nil, nil
	}
	return &digest, nil
}

func keeps(image domain.ProjectImage, adopted *domain.Digest, base *domain.AdmittedAgentBase) domain.ProjectImage {
	if adopted != nil {
		image.RecipeDigest = *adopted
	}
	if base != nil {
		image.BaseImageRef = base.ImageRef
	}
	return image
}

var errImageUpkeepHostFault = errors.New("the image-upkeep host failed")

func (u *ImageUpkeep) readRecipe(ctx context.Context, image domain.ProjectImage) ([]byte, error) {
	sizes, err := runnerio.ResolveLaunchSizes(u.Policy.Keys, runnerio.LaunchBound{})
	if err != nil {
		return nil, fmt.Errorf("resolve verification size: %w", err)
	}
	room, err := u.NewRoom(image, sizes.Verification)
	if err != nil {
		return nil, fmt.Errorf("construct networkless verification room: %w",
			errors.Join(errImageUpkeepHostFault, err))
	}
	timeout := u.RecipeReadTimeout
	if timeout == 0 {
		timeout = defaultProductionRecipeReadTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	recipe, err := room.ReadRecipe(readCtx)
	cancel()
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return nil, errors.Join(cause, containersUnproven(err))
		}
		return nil, fmt.Errorf("load project-image verification recipe: %w",
			errors.Join(errImageUpkeepHostFault, err))
	}
	if len(recipe) > verify.DefaultMaxRecipeBytes {
		return nil, fmt.Errorf("project-image verification recipe exceeds the %d-byte cap: %w",
			verify.DefaultMaxRecipeBytes, errImageUpkeepHostFault)
	}
	if got := verify.RecipeDigest(recipe); got != image.RecipeDigest {
		return nil, fmt.Errorf("project-image verification recipe digest %s, want %s: %w",
			got, image.RecipeDigest, errors.Join(errImageUpkeepHostFault, domain.ErrParentKeyMismatch))
	}
	return recipe, nil
}

func (u *ImageUpkeep) settledRefusal(
	ctx context.Context, imageID domain.Digest, tipSHA string,
) (domain.ImageUpkeepRefusal, bool, error) {
	var (
		refusals  []domain.ImageUpkeepRefusal
		adoptions []domain.ImagePolicyAdoption
	)
	if err := u.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if refusals, err = tx.ListImageUpkeepRefusals(ctx, u.RepositoryID); err != nil {
			return err
		}
		adoptions, err = tx.ListImagePolicyAdoptions(ctx, u.RepositoryID)
		return err
	}); err != nil {
		return domain.ImageUpkeepRefusal{}, false, fmt.Errorf("list image upkeep refusals: %w", err)
	}
	for _, refusal := range refusals {
		answered := slices.ContainsFunc(adoptions, func(adoption domain.ImagePolicyAdoption) bool {
			return adoption.RefusalRecordID == refusal.ID
		})
		if refusal.MeasuredFromImageID == imageID && refusal.TipSHA == tipSHA &&
			refusal.Class != domain.ImageUpkeepRefusalHostFault && !answered {
			return refusal, true, nil
		}
	}
	return domain.ImageUpkeepRefusal{}, false, nil
}

func (u *ImageUpkeep) refuse(
	ctx context.Context,
	image domain.ProjectImage,
	tipSHA string,
	class domain.ImageUpkeepRefusalClass,
	findings []domain.ImageUpkeepClauseFinding,
	hostFault string,
) (imageUpkeepOutcome, error) {
	refusal, err := domain.NewImageUpkeepRefusal(domain.ImageUpkeepRefusalInput{
		RepositoryID: u.RepositoryID, Repository: image.Repository, Harness: imageUpkeepHarness,
		TipSHA: tipSHA, MeasuredFromImageID: image.ID, Class: class, Findings: findings,
		RecordedAt: u.Now().UTC(),
	})
	if err != nil {
		return imageUpkeepOutcome{}, err
	}
	if err := u.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		refusal, err = tx.RecordImageUpkeepRefusal(ctx, refusal)
		return err
	}); err != nil {
		return imageUpkeepOutcome{}, err
	}
	return imageUpkeepOutcome{tipSHA: tipSHA, refusal: &refusal, hostFault: hostFault}, nil
}

func (u *ImageUpkeep) advance(
	ctx context.Context, pointer domain.AdmittedImagePointer, target domain.ProjectImage, tipSHA string,
) (imageUpkeepOutcome, error) {
	moved := false
	if err := u.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		again, _, found, err := tx.GetAdmittedImagePointer(ctx, u.RepositoryID, imageUpkeepHarness)
		if err != nil {
			return err
		}
		if !found || again.ImageID != pointer.ImageID {
			moved = true
			return nil
		}
		return tx.AdvanceAdmittedImagePointer(ctx, domain.AdmittedImagePointer{
			RepositoryID: u.RepositoryID, Repository: target.Repository, Harness: imageUpkeepHarness,
			ImageID: target.ID, ImageRef: target.ImageRef, AdvancedAt: u.Now().UTC(),
		})
	}); err != nil {
		return imageUpkeepOutcome{}, fmt.Errorf("advance admitted image pointer: %w", err)
	}
	if moved {
		return imageUpkeepOutcome{}, nil
	}
	return imageUpkeepOutcome{tipSHA: tipSHA, advanced: &target}, nil
}
