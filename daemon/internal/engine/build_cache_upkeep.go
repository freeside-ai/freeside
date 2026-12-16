package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const buildCacheFailureOutputBytes = 8 << 10

type BuildCacheUpkeep struct {
	Image            *ImageUpkeep
	Caches           *buildcache.Store
	ScratchDir       string
	ApprovedRecipes  map[domain.Digest]bool
	Projects         []domain.ProjectID
	ProjectAuthority ProjectAuthoritySource
	Memory           *DaemonMemory
	CommandTimeout   time.Duration

	tried buildcache.Binding
}

func (b *BuildCacheUpkeep) Build(ctx context.Context, tipSHA string) error {
	wanted, err := b.wanted(ctx, tipSHA)
	if err != nil || !wanted {
		return err
	}
	if err := b.recoverLeft(ctx); err != nil {
		return err
	}
	reservation, err := b.reserve(ctx)
	if errors.Is(err, domain.ErrMachineCapacity) {
		b.Image.Logger.Info("build cache: skipped the build while the memory budget has no room for it",
			"tip", tipSHA, "error", err)
		return nil
	}
	if err != nil {
		return err
	}
	var absence error
	defer func() {
		if err := reservation.Release(ctx, absence); err != nil {
			b.Image.Logger.Error("build cache: release the build's memory reservation",
				"reservation", reservation.ID(), "error", err)
		}
	}()
	end, err := b.Image.Running.BeginUnlessDraining(ctx, b.Image.Store, domain.RestartBlockerImageBuild, ReservationWork(reservation.ID()))
	if store.NewWorkClosed(err) {
		b.Image.Logger.Info("build cache: skipped the build while an update drain or an execution pause is in force",
			"tip", tipSHA)
		return nil
	}
	if err != nil {
		return err
	}
	defer end()
	record, err := b.build(reservation.Context(ctx), tipSHA)
	absence = containersUnproven(err)
	if ctx.Err() != nil {
		return err
	}
	switch {
	case errors.Is(err, errBuildCacheUnserved):
		b.Image.Logger.Info("build cache: the admitted image does not serve the tip", "tip", tipSHA)
		return nil
	case errors.Is(err, buildcache.ErrEmptyCache):
		b.Image.Logger.Info("build cache: the recipe left no build cache to store", "tip", tipSHA)
		return nil
	case err != nil:
		return fmt.Errorf("build the build cache of %s: %w", tipSHA, err)
	}
	b.Image.Logger.Info("build cache: stored",
		"tip", tipSHA, "build_cache", string(record.Digest), "bytes", record.ArchiveBytes)
	return b.Caches.Prune(b.Image.RepositoryID, buildcache.Retain)
}

var errBuildCacheUnserved = errors.New("the admitted image does not serve the tip")

func (b *BuildCacheUpkeep) wanted(ctx context.Context, tipSHA string) (bool, error) {
	_, image, found, err := b.Image.readPointer(ctx)
	if err != nil || !found || image.Environment == nil {
		return false, err
	}
	binding, err := buildcache.BindingFor(image, tipSHA)
	if err != nil {
		return false, err
	}
	stored, err := b.Caches.List(b.Image.RepositoryID)
	if err != nil {
		return false, err
	}
	return binding != b.tried && !slices.ContainsFunc(stored, func(record buildcache.Record) bool {
		return record.Binding == binding
	}), nil
}

func (b *BuildCacheUpkeep) recoverLeft(ctx context.Context) error {
	rebuild := b.Image.Rebuild
	if rebuild == nil || b.Memory == nil {
		return nil
	}
	if err := rebuild.gate.acquire(ctx, rebuild.BuildLimit); err != nil {
		return err
	}
	defer rebuild.gate.release()
	return rebuild.RecoverLeftBuilds(ctx)
}

func (b *BuildCacheUpkeep) reserve(ctx context.Context) (DaemonReservation, error) {
	if b.Memory == nil {
		return DaemonReservation{}, nil
	}
	size, err := b.roomSize()
	if err != nil {
		return DaemonReservation{}, err
	}
	id, err := NewDaemonWorkID("build-cache")
	if err != nil {
		return DaemonReservation{}, err
	}
	return b.Memory.TryReserve(ctx, DaemonWork{Kind: domain.ReservationImageBuild, ID: id, Size: size, VMs: 1})
}

func (b *BuildCacheUpkeep) roomSize() (runnerio.ContainerSize, error) {
	sizes, err := runnerio.ResolveLaunchSizes(b.Image.Policy.Keys, runnerio.LaunchBound{})
	if err != nil {
		return runnerio.ContainerSize{}, fmt.Errorf("resolve verification size: %w", err)
	}
	return sizes.Verification, nil
}

func (b *BuildCacheUpkeep) build(ctx context.Context, tipSHA string) (buildcache.Record, error) {
	scratch, err := os.MkdirTemp(b.ScratchDir, verify.ScratchPrefix+"build-cache-")
	if err != nil {
		return buildcache.Record{}, fmt.Errorf("create build cache scratch: %w", err)
	}
	defer func() {
		if err := verify.RemoveScratch(scratch); err != nil {
			b.Image.Logger.Warn("build cache: scratch was not removed", "dir", scratch, "error", err)
		}
	}()
	checkout := filepath.Join(scratch, "checkout")
	repositoryID, err := b.Image.Checkout(ctx, tipSHA, checkout)
	if err != nil {
		return buildcache.Record{}, fmt.Errorf("fetch default-branch tip: %w", err)
	}
	if repositoryID != b.Image.RepositoryID {
		return buildcache.Record{}, fmt.Errorf("fetched tip carries repository id %d, not the configured %d: %w",
			repositoryID, b.Image.RepositoryID, domain.ErrRepositoryIdentityMismatch)
	}
	_, image, found, err := b.Image.readPointer(ctx)
	if err != nil {
		return buildcache.Record{}, err
	}
	if !found || !b.Image.current(ctx, checkout, image, tipSHA, nil) {
		return buildcache.Record{}, errBuildCacheUnserved
	}
	binding, err := buildcache.BindingFor(image, tipSHA)
	if err != nil {
		return buildcache.Record{}, err
	}
	recipe, err := b.recipe(ctx, image)
	if err != nil {
		return buildcache.Record{}, err
	}
	room, err := b.room(image)
	if err != nil {
		return buildcache.Record{}, err
	}
	cacheDir := filepath.Join(scratch, "cache")
	if err := os.Mkdir(cacheDir, 0o700); err != nil {
		return buildcache.Record{}, err
	}
	b.tried = binding
	for i, argv := range recipe.ProofCommands() {
		workspace := filepath.Join(scratch, fmt.Sprintf("workspace-%d", i))
		if err := b.runCommand(ctx, room, checkout, tipSHA, workspace, cacheDir, argv); err != nil {
			return buildcache.Record{}, err
		}
	}
	return b.Caches.Put(ctx, cacheDir, binding, b.Image.Now())
}

func (b *BuildCacheUpkeep) runCommand(
	ctx context.Context, room verify.BuildCacheRoom, checkout, tipSHA, workspace, cacheDir string, argv []string,
) error {
	if err := verify.MaterializeExact(ctx, "git", checkout, tipSHA, workspace); err != nil {
		return err
	}
	defer verify.RemoveScratch(workspace) //nolint:errcheck // the build removes its whole scratch
	timeout := b.CommandTimeout
	if timeout == 0 {
		timeout = verify.DefaultCommandTimeout
	}
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := room.RunWithBuildCache(commandCtx, workspace, cacheDir, argv, nil)
	if err != nil {
		return fmt.Errorf("recipe command %q: %w", argv, err)
	}
	if result.ExitCode != 0 {
		if tail := failureOutputTail(result.Output); tail != "" {
			return fmt.Errorf("recipe command %q exited %d\n%s", argv, result.ExitCode, tail)
		}
		return fmt.Errorf("recipe command %q exited %d", argv, result.ExitCode)
	}
	return nil
}

func failureOutputTail(output []byte) string {
	if len(output) > buildCacheFailureOutputBytes {
		output = output[len(output)-buildCacheFailureOutputBytes:]
	}
	return strings.TrimSpace(string(output))
}

func (b *BuildCacheUpkeep) recipe(ctx context.Context, image domain.ProjectImage) (verify.Recipe, error) {
	approved := b.ApprovedRecipes[image.RecipeDigest]
	if err := b.Image.Store.Read(ctx, func(tx *store.ReadTx) error {
		adoptions, err := tx.ListImagePolicyAdoptions(ctx, b.Image.RepositoryID)
		if err != nil {
			return err
		}
		for _, adoption := range adoptions {
			approved = approved || (adoption.RecipeDigest != nil && *adoption.RecipeDigest == image.RecipeDigest)
		}
		if b.ProjectAuthority == nil {
			return nil
		}
		for _, id := range b.Projects {
			project, err := b.ProjectAuthority(ctx, tx, id)
			if errors.Is(err, ErrProjectSettingsRefused) {
				continue
			}
			if err != nil {
				return fmt.Errorf("project %q authority: %w", id, err)
			}
			approved = approved || (project.RepositoryID == b.Image.RepositoryID &&
				project.ApprovedRecipe != "" && project.ApprovedRecipe == image.RecipeDigest)
		}
		return nil
	}); err != nil {
		return verify.Recipe{}, fmt.Errorf("read the repository's approved recipes: %w", err)
	}
	if !approved {
		return verify.Recipe{}, fmt.Errorf("image recipe %s is not approved", image.RecipeDigest)
	}
	raw, err := b.Image.readRecipe(ctx, image)
	if err != nil {
		return verify.Recipe{}, err
	}
	return verify.ParseRecipe(raw)
}

func (b *BuildCacheUpkeep) room(image domain.ProjectImage) (verify.BuildCacheRoom, error) {
	size, err := b.roomSize()
	if err != nil {
		return nil, err
	}
	room, err := b.Image.NewRoom(image, size)
	if err != nil {
		return nil, fmt.Errorf("construct networkless build cache room: %w", err)
	}
	cacheRoom, ok := room.(verify.BuildCacheRoom)
	if !ok {
		return nil, errors.New("the build cache room mounts no build cache")
	}
	return cacheRoom, nil
}
