package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	projectImageRebuildScratchDir = "project-image-rebuild"
	imageUpkeepScratchDir         = "image-upkeep"
)

func newProjectImageRebuild(
	cfg ClaudeDriverConfig, dbPath string, st *store.Store, memory *engine.DaemonMemory,
) (*engine.ProjectImageRebuild, error) {
	if cfg.Rebuild.BaseBuildRef == "" || cfg.containersOff {
		return nil, nil
	}
	scratch := filepath.Join(cfg.SeedRoot, projectImageRebuildScratchDir)
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return nil, fmt.Errorf("create project-image rebuild scratch: %w", err)
	}
	builder, err := projectimage.New(projectimage.Options{
		ContainerPath: cfg.ContainerBin, TempDir: scratch, Log: os.Stderr,
		DatabasePath: dbPath,
		Record: func(ctx context.Context, image domain.ProjectImage) error {
			return st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				return tx.RecordProjectImage(ctx, image)
			})
		},
		LookupRecordedRef: func(ctx context.Context, ref string) (bool, error) {
			recorded := false
			err := st.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				recorded, err = tx.ProjectImageRefRecorded(ctx, domain.ImageRef(ref))
				return err
			})
			return recorded, err
		},
		LookupRecordedBase: func(ctx context.Context, ref string) (bool, error) {
			found := false
			err := st.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				_, found, err = tx.FindAdmittedAgentBaseByImage(ctx, domain.ImageRef(ref))
				return err
			})
			return found, err
		},
		Registry:      registryMemory{memory: memory},
		ManageBuilder: true,
	})
	if err != nil {
		return nil, fmt.Errorf("compose project-image rebuild: %w", err)
	}
	return &engine.ProjectImageRebuild{
		Builder: builder, Inputs: cfg.Rebuild, Memory: memory, BuildLimit: cfg.ImageBuildLimit,
		RecoverBuild: func(ctx context.Context, id domain.InvocationID) error {
			return projectimage.RecoverBuild(ctx, cfg.ContainerBin, id)
		},
		TurnHeld: projectimage.BuilderTurnHeld,
	}, nil
}

type repositoryUpkeep struct {
	loop   repositoryLoop
	upkeep *engine.ImageUpkeep
	caches *engine.BuildCacheUpkeep
}

type imageUpkeeps []repositoryUpkeep

func (u imageUpkeeps) all() []*engine.ImageUpkeep {
	upkeeps := make([]*engine.ImageUpkeep, 0, len(u))
	for _, served := range u {
		upkeeps = append(upkeeps, served.upkeep)
	}
	return upkeeps
}

func (u imageUpkeeps) pendingResolution(ctx context.Context, repositoryID int64) (*domain.ImageUpkeepHold, error) {
	for _, served := range u {
		if served.loop.RepositoryID == repositoryID {
			return served.upkeep.PendingResolution(ctx)
		}
	}
	return nil, nil
}

func (u imageUpkeeps) runScheduled(ctx context.Context, logger *slog.Logger) error {
	failed := make([]error, len(u))
	var passes sync.WaitGroup
	for at, served := range u {
		passes.Go(func() {
			if err := served.upkeep.RunScheduled(ctx); err != nil {
				failed[at] = fmt.Errorf("repository %s: %w", served.loop.Repo, err)
				if ctx.Err() == nil {
					logger.Warn("scheduled image upkeep pass failed", "repository", served.loop.Repo, "error", err)
				}
			}
		})
	}
	passes.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Join(failed...)
}

func composeImageUpkeeps(
	st *store.Store,
	attention *signet.Service,
	blobs signet.EvidenceBlobWriter,
	cfg ClaudeStartupConfig,
	wiring *ClaudeComposition,
	rebuild *engine.ProjectImageRebuild,
	loops []repositoryLoop,
	doctorLock *sync.Mutex,
) (imageUpkeeps, error) {
	noImage := cfg.Claude.noImageRepositoryIDs()
	var imaged []repositoryLoop
	for _, loop := range loops {
		if !noImage[loop.RepositoryID] {
			imaged = append(imaged, loop)
		}
	}
	if len(imaged) == 0 {
		return nil, nil
	}
	workDir := filepath.Join(cfg.Claude.SeedRoot, imageUpkeepScratchDir)
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return nil, fmt.Errorf("create image upkeep scratch: %w", err)
	}
	keep := make([]domain.ProjectID, 0, len(imaged))
	for _, loop := range imaged {
		keep = append(keep, loop.cardProject())
	}
	cards := &orphanUpkeepCards{store: st, attention: attention, cfg: cfg, keep: keep}
	upkeeps := make(imageUpkeeps, 0, len(imaged))
	for _, loop := range imaged {
		upkeeps = append(upkeeps, repositoryUpkeep{
			loop: loop, upkeep: composeImageUpkeep(st, attention, blobs, cfg, wiring, rebuild, loop, workDir, doctorLock, cards),
		})
	}
	return upkeeps, nil
}

func composeImageUpkeep(
	st *store.Store,
	attention *signet.Service,
	blobs signet.EvidenceBlobWriter,
	cfg ClaudeStartupConfig,
	wiring *ClaudeComposition,
	rebuild *engine.ProjectImageRebuild,
	loop repositoryLoop,
	workDir string,
	doctorLock *sync.Mutex,
	orphans *orphanUpkeepCards,
) *engine.ImageUpkeep {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	cardProject := loop.cardProject()
	upkeep := &engine.ImageUpkeep{
		Store: st, Rebuild: rebuild, RepositoryID: loop.RepositoryID,
		Projects: loop.Projects, Blobs: blobs,
		ReadTip: func(ctx context.Context) (string, error) {
			return wiring.observeRepositoryTip(ctx, loop.Repo, loop.BaseRef)
		},
		Checkout: func(ctx context.Context, tipSHA, dir string) (int64, error) {
			return wiring.fetchTip(ctx, loop.Repo, loop.BaseRef, tipSHA, dir)
		},
		NewRoom: func(image domain.ProjectImage, size runnerio.ContainerSize) (engine.ProductionVerificationRoom, error) {
			return ward.NewProjectImageRoom(wiring.ContainerBin, image, size, wiring.wardScratch, cfg.Logger)
		},
		Policy:            loop.Policy,
		PreparationDigest: projectimage.PreparationDigest(),
		WorkDir:           workDir,
		Health: func(ctx context.Context, fault string) error {
			doctorLock.Lock()
			defer doctorLock.Unlock()
			if err := orphans.conclude(ctx); err != nil {
				return err
			}
			return (operations.Doctor{
				Store: st, Attention: attention, ProjectID: cardProject,
				Mode: cfg.Claude.OperatingMode, Now: cfg.Now,
			}).ConvergeImageUpkeep(ctx, fault)
		},
		Now:    cfg.Now,
		Logger: logger.With("subsystem", "image_upkeep", "repository", loop.Repo),
	}
	if wiring.selectImage != nil {
		upkeep.SubmitMaintenance = func(ctx context.Context, refusal domain.ImageUpkeepRefusal) error {
			project, ok := ImageRepairProject(loop.Manual)
			if !ok {
				return fmt.Errorf("no project on repository %s is configured for manual submission: %w",
					loop.Repo, store.ErrNotFound)
			}
			_, err := attention.SubmitImageRepairTask(ctx, project, refusal.ID)
			return err
		}
		upkeep.MaintenancePending = func(
			ctx context.Context, refusal domain.ImageUpkeepRefusal,
		) (domain.Digest, domain.TaskID, bool, error) {
			return PendingImageRepairTask(ctx, st, refusal)
		}
	}
	upkeep.AdoptionPending = upkeep.PendingAdoption
	if rebuild != nil {
		if builder, ok := rebuild.Builder.(engine.AgentBaseBuilder); ok {
			upkeep.AgentBase = &engine.AgentBaseUpkeep{
				Builder: builder, Source: agentBaseSourceFor(*cfg.Claude, loop.RepositoryID, agentBaseSourceSetting(st)),
				Repository: loop.Repo, HarnessBuild: agentbaseline.ClaudeCodeHarnessBuild,
				LocalDigest: func(ctx context.Context, ref string) (string, error) {
					return projectimage.InspectImageDigest(ctx, cfg.Claude.ContainerBin, ref)
				},
			}
		}
	}
	return upkeep
}

type orphanUpkeepCards struct {
	store     *store.Store
	attention *signet.Service
	cfg       ClaudeStartupConfig
	keep      []domain.ProjectID
	concluded bool
}

func (c *orphanUpkeepCards) conclude(ctx context.Context) error {
	if c.concluded {
		return nil
	}
	if err := (operations.Doctor{
		Store: c.store, Attention: c.attention, Mode: c.cfg.Claude.OperatingMode, Now: c.cfg.Now,
	}).ConcludeImageUpkeepExcept(ctx, c.keep); err != nil {
		return fmt.Errorf("conclude image upkeep cards no served repository keeps: %w", err)
	}
	c.concluded = true
	return nil
}

func ImageRepairProject(projects map[domain.ProjectID]engine.ManualInitiator) (domain.ProjectID, bool) {
	if len(projects) == 0 {
		return "", false
	}
	return slices.Min(slices.Collect(maps.Keys(projects))), true
}

func PendingImageRepairTask(
	ctx context.Context, st *store.Store, refusal domain.ImageUpkeepRefusal,
) (domain.Digest, domain.TaskID, bool, error) {
	var (
		open    signet.ImageRepairTask
		pending bool
	)
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		open, pending, err = signet.OpenImageRepairTask(ctx, tx, refusal)
		return err
	})
	return open.RefusalID, open.TaskID, pending, err
}
