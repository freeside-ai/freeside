package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type AgentBaseBuilder interface {
	BuildAgentBase(context.Context, projectimage.AgentBaseRequest) (projectimage.AgentBase, error)
}

type AgentBaseUpkeep struct {
	Builder      AgentBaseBuilder
	Source       func(context.Context) (*domain.AgentBaseSettings, error)
	Repository   string
	HarnessBuild string
	LocalDigest  func(ctx context.Context, ref string) (string, error)
}

type agentBaseFailure struct {
	tree, harnessBuild, fault string
}

func harnessBuildFor(claudeVersion string) string {
	return "claude-code " + claudeVersion
}

func (u *ImageUpkeep) keepAgentBase(
	ctx context.Context, dir, tipSHA string, image domain.ProjectImage,
) (*domain.AdmittedAgentBase, string, error) {
	keeper := u.AgentBase
	if keeper == nil {
		return nil, "", nil
	}
	settings, err := keeper.Source(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", err
		}
		return nil, "the agent_base setting could not be read: " + boundedRebuildText(err.Error()), nil
	}
	if settings == nil {
		return nil, "", nil
	}
	if settings.RepositoryID != u.RepositoryID || settings.Repository != keeper.Repository {
		return nil, fmt.Sprintf(
			"the agent_base setting names %s (id %d), not the repository this daemon serves, %s (id %d)",
			settings.Repository, settings.RepositoryID, keeper.Repository, u.RepositoryID), nil
	}
	if err := u.pointerTurn.acquire(ctx, 1); err != nil {
		return nil, "", err
	}
	defer u.pointerTurn.release()
	var (
		base  domain.AdmittedAgentBase
		found bool
	)
	if err := u.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		_, base, found, err = tx.GetAdmittedAgentBasePointer(ctx, imageUpkeepHarness)
		return err
	}); err != nil {
		return nil, "", fmt.Errorf("read admitted agent base pointer: %w", err)
	}
	var admitted *domain.AdmittedAgentBase
	if found && base.SourceRepoID == settings.RepositoryID && base.SourceRepository == settings.Repository &&
		base.HarnessBuild == keeper.HarnessBuild {
		admitted = &base
	}
	source, err := projectimage.ReadAgentBaseSource(ctx, "git", dir, tipSHA)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", err
		}
		return admitted, "the agent base source at the tip could not be read: " +
			boundedRebuildText(err.Error()), nil
	}
	u.settledMu.Lock()
	u.tipBaseVersion = source.ClaudeVersion
	u.settledMu.Unlock()
	pinned := harnessBuildFor(source.ClaudeVersion)
	if pinned != keeper.HarnessBuild {
		return admitted, fmt.Sprintf(
			"the agent base at the tip pins %s; it waits for a daemon update that pins the same release (this daemon pins %s)",
			pinned, keeper.HarnessBuild), nil
	}
	if admitted != nil && admitted.SourceTreeSHA == source.TreeSHA && admitted.HarnessBuild == pinned {
		usable, err := u.agentBaseTagged(ctx, *admitted)
		if err != nil || usable {
			return admitted, "", err
		}
	}
	u.settledMu.Lock()
	failed := u.baseFailed
	u.settledMu.Unlock()
	if failed != nil && failed.tree == source.TreeSHA && failed.harnessBuild == pinned {
		return admitted, failed.fault, nil
	}
	built, fault, remember, err := u.buildAgentBase(ctx, dir, tipSHA, image, source)
	if err != nil || built == nil {
		if remember {
			u.settledMu.Lock()
			u.baseFailed = &agentBaseFailure{tree: source.TreeSHA, harnessBuild: pinned, fault: fault}
			u.settledMu.Unlock()
		}
		return admitted, fault, err
	}
	record, err := domain.NewAdmittedAgentBase(domain.AdmittedAgentBaseInput{
		Harness: imageUpkeepHarness, ImageRef: built.ImageRef, HarnessBuild: pinned,
		SourceRepoID: settings.RepositoryID, SourceRepository: settings.Repository,
		SourceCommit: tipSHA, SourceTreeSHA: source.TreeSHA, AdmittedAt: u.Now().UTC(),
	})
	if err != nil {
		return nil, "", fmt.Errorf("admit the agent base built at %s: %w", tipSHA, err)
	}
	if err := u.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		stored, err := tx.RecordAdmittedAgentBase(ctx, record)
		if err != nil {
			return err
		}
		record = stored
		return tx.AdvanceAdmittedAgentBasePointer(ctx, domain.AdmittedAgentBasePointer{
			Harness: imageUpkeepHarness, BaseID: stored.ID, AdvancedAt: u.Now().UTC(),
		})
	}); err != nil {
		return nil, "", fmt.Errorf("admit the agent base built at %s: %w", tipSHA, err)
	}
	u.settledMu.Lock()
	u.baseFailed = nil
	u.settledMu.Unlock()
	u.Logger.Info("image upkeep: admitted a new agent base",
		"tip", tipSHA, "image", record.ImageRef, "harness_build", record.HarnessBuild)
	return &record, "", nil
}

func (u *ImageUpkeep) agentBaseTagged(ctx context.Context, base domain.AdmittedAgentBase) (bool, error) {
	_, digest, _ := strings.Cut(string(base.ImageRef), "@")
	observed, err := u.AgentBase.LocalDigest(ctx, projectimage.AgentBaseLocalTag(base.ImageRef))
	if err != nil {
		if ctx.Err() != nil {
			return false, err
		}
		u.Logger.Info("image upkeep: the admitted agent base's local tag does not resolve; building it again",
			"image", base.ImageRef, "error", err)
		return false, nil
	}
	return observed == digest, nil
}

func (u *ImageUpkeep) buildAgentBase(
	ctx context.Context, dir, tipSHA string, image domain.ProjectImage, source projectimage.AgentBaseSource,
) (*projectimage.AgentBase, string, bool, error) {
	if u.Rebuild == nil {
		return nil, "start the daemon with -base-build-ref to let it build the agent base", false, nil
	}
	if err := u.Rebuild.gate.acquire(ctx, u.Rebuild.BuildLimit); err != nil {
		return nil, "", false, err
	}
	err := u.Rebuild.RecoverLeftBuilds(ctx)
	u.Rebuild.gate.release()
	if err != nil {
		return nil, "", false, err
	}
	reservation, err := u.Rebuild.reserveBuild(ctx, u.Policy.Keys)
	if err != nil {
		return nil, "", false, err
	}
	var absence error
	defer func() {
		if err := reservation.Release(ctx, absence); err != nil {
			u.Logger.Error("image upkeep: release the agent base build's memory reservation",
				"reservation", reservation.ID(), "error", err)
		}
	}()
	if err := u.Rebuild.gate.acquire(ctx, u.Rebuild.BuildLimit); err != nil {
		return nil, "", false, err
	}
	defer u.Rebuild.gate.release()
	end, err := u.Running.BeginUnlessDraining(ctx, u.Store, domain.RestartBlockerImageBuild, ReservationWork(reservation.ID()))
	if store.NewWorkClosed(err) {
		u.Logger.Info("image upkeep: skipped the agent base build while an update drain or an execution pause is in force",
			"tip", tipSHA)
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	defer end()
	timeout := u.Rebuild.Timeout
	if timeout == 0 {
		timeout = defaultProjectImageRebuildTimeout
	}
	bounded, cancel := context.WithCancelCause(reservation.Context(ctx))
	defer cancel(nil)
	bound := startBuildBound(timeout, cancel)
	defer bound.stop()
	turnBound := projectimage.WithTurnBusy(bounded, bound.pause)
	result, err := u.AgentBase.Builder.BuildAgentBase(turnBound, projectimage.AgentBaseRequest{
		SourceDir: dir, CommitSHA: tipSHA, ClaudeVersion: source.ClaudeVersion,
		Destination: image.ImageRef, DNS: append([]string{}, u.Rebuild.Inputs.DNS...),
		BuildProxy: u.Rebuild.Inputs.BuildProxy,
	})
	absence = containersUnproven(err)
	if err == nil {
		return &result, "", false, nil
	}
	if ctx.Err() != nil {
		return nil, "", false, err
	}
	if errors.Is(err, domain.ErrMachineCapacity) {
		u.Logger.Info("image upkeep: skipped the agent base build until memory frees", "tip", tipSHA, "error", err)
		return nil, "", false, nil
	}
	remember := errors.Is(err, projectimage.ErrAgentBaseSource) || errors.Is(err, projectimage.ErrInstallFailed) ||
		errors.Is(err, projectimage.ErrProofFailed)
	if errors.Is(context.Cause(bounded), errBuildBoundExceeded) {
		err = fmt.Errorf("the build and its probes did not finish within %s: %w", timeout, err)
		remember = false
	}
	return nil, "the agent base could not be built at the tip: " + boundedRebuildText(err.Error()), remember, nil
}

func (u *ImageUpkeep) TipAgentBaseVersion() string {
	u.settledMu.Lock()
	defer u.settledMu.Unlock()
	return u.tipBaseVersion
}

func joinUpkeepFaults(base, image string) string {
	switch {
	case base == "":
		return image
	case image == "":
		return base
	default:
		return base + "; " + image
	}
}
