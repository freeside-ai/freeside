package ward

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func codexReviewSeederCommand(cfg Config) []string {
	return []string{"sh", "-c", seederScript(cfg) + "; chown -R 0:0 " + shellQuote(cfg.WorkspaceTarget) + "; sync"}
}

func (b *CodexReviewLifecycle) PrepareCodexReviewWorkspace(
	ctx context.Context,
	journal CodexReviewJournal,
	runID, sourceDir string,
	candidate domain.BaseRevision,
	workspaceSizeMB int64,
) (CodexReviewWorkspaceBinding, error) {
	return b.prepareReviewWorkspace(ctx, journal, runID, sourceDir, candidate, workspaceSizeMB, nil)
}

func (b *CodexReviewLifecycle) prepareReviewWorkspace(
	ctx context.Context,
	journal CodexReviewJournal,
	runID, sourceDir string,
	candidate domain.BaseRevision,
	workspaceSizeMB int64,
	removedPaths []string,
) (_ CodexReviewWorkspaceBinding, retErr error) {
	if !b.valid() {
		return CodexReviewWorkspaceBinding{}, fmt.Errorf("%w: Codex review lifecycle is not initialized", ErrInvalidConfig)
	}
	if journal == nil || !runIDPattern.MatchString(runID) || workspaceSizeMB <= 0 {
		return CodexReviewWorkspaceBinding{}, fmt.Errorf("%w: invalid review workspace request", ErrInvalidCodexReviewSpec)
	}
	seed := WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: sourceDir, Base: candidate}
	if err := seed.validate(); err != nil {
		return CodexReviewWorkspaceBinding{}, err
	}
	if err := checkReviewRemovedPaths(b.reviewProvider(), removedPaths); err != nil {
		return CodexReviewWorkspaceBinding{}, err
	}
	names := namesFor(runID)
	var binding CodexReviewWorkspaceBinding
	binding, err := journal.GetCodexReviewWorkspaceBinding(ctx, runID)
	switch {
	case err == nil:
		if binding.SourceRunID != runID || binding.Volume != names.Workspace ||
			binding.OwnershipToken == "" {
			return CodexReviewWorkspaceBinding{}, failf(CheckWorkspaceSeeding,
				"stored Codex review workspace preparation is invalid")
		}
		if binding.CreationFingerprint != "" {
			return binding, nil
		}
	case errors.Is(err, ErrCodexReviewWorkspaceNotFound):
		owner, ownerErr := newOwnershipLabel()
		if ownerErr != nil {
			return CodexReviewWorkspaceBinding{}, fmt.Errorf("mint review workspace ownership: %w", ownerErr)
		}
		binding = CodexReviewWorkspaceBinding{
			SourceRunID: runID, Volume: names.Workspace, OwnershipToken: owner.Value,
		}
		if err := journal.PutCodexReviewWorkspaceBinding(ctx, binding); err != nil {
			return CodexReviewWorkspaceBinding{}, codexReviewJournalCheckf(
				CheckWorkspaceSeeding, "persist workspace preparation: %v", err)
		}
	default:
		return CodexReviewWorkspaceBinding{}, err
	}
	owner := Label{Key: ownershipLabelKey, Value: binding.OwnershipToken}
	if err := b.deleteCodexReviewVolume(ctx, names.Workspace,
		objectClaim{attempted: true, owned: true}, owner); err != nil {
		return CodexReviewWorkspaceBinding{}, err
	}
	hs := HandoffSpec{
		RunID: runID, WorkspaceSizeMB: workspaceSizeMB, Seed: seed,
		Class: LaunchReview, Size: DefaultLaunchSize(LaunchReview),
	}
	st := &runState{ownershipLabel: owner}
	cleanup := true
	defer func() {
		if st.seedSnapshotDir != "" {
			_ = os.RemoveAll(st.seedSnapshotDir)
		}
		if st.baseArchiveDir != "" {
			_ = os.RemoveAll(st.baseArchiveDir)
		}
		if cleanup {
			retErr = errors.Join(retErr, b.teardown(context.WithoutCancel(ctx), names, st))
		}
	}()

	st.workspace.attempted = true
	labels := append(runLabels(runID), owner)
	if err := b.rt.CreateVolume(ctx, names.Workspace, workspaceSizeMB, slices.Clone(labels)); err != nil {
		return CodexReviewWorkspaceBinding{}, fmt.Errorf("%w: create workspace volume: %w",
			ErrCodexReviewOperational, err)
	}
	st.workspace.owned = true
	view, err := b.rt.InspectVolume(ctx, names.Workspace)
	if err != nil {
		return CodexReviewWorkspaceBinding{}, fmt.Errorf("%w: inspect workspace volume: %w",
			ErrCodexReviewOperational, err)
	}
	if view.Name != names.Workspace {
		return CodexReviewWorkspaceBinding{}, failf(CheckWorkspaceSeeding,
			"observe Codex review workspace identity")
	}
	st.workspace.fingerprint, err = ownedFingerprint(
		view.CreationDate, view.Labels, view.LabelsObserved, owner,
	)
	if err != nil {
		return CodexReviewWorkspaceBinding{}, failw(CheckWorkspaceSeeding, err,
			"authenticate Codex review workspace: %v", err)
	}
	if err := b.seedWorkspace(ctx, hs, names, st); err != nil {
		return CodexReviewWorkspaceBinding{}, err
	}
	if _, err := b.observeSeededBase(ctx, hs, names, st); err != nil {
		return CodexReviewWorkspaceBinding{}, err
	}
	if len(removedPaths) > 0 {
		if err := b.stripReviewWorkspace(ctx, hs, names, st, removedPaths); err != nil {
			return CodexReviewWorkspaceBinding{}, err
		}
	}
	binding.CreationFingerprint = st.workspace.fingerprint
	if err := journal.PutCodexReviewWorkspaceBinding(ctx, binding); err != nil {
		return CodexReviewWorkspaceBinding{}, codexReviewJournalCheckf(
			CheckWorkspaceSeeding, "persist workspace binding: %v", err)
	}
	cleanup = false
	return binding, nil
}

func (b *CodexReviewLifecycle) CleanupCodexReviewWorkspace(
	ctx context.Context, journal CodexReviewJournal, sourceRunID string,
) error {
	return b.cleanupCodexReviewWorkspace(ctx, journal, sourceRunID, false)
}

func (b *CodexReviewLifecycle) cleanupOrphanedCodexReviewWorkspace(
	ctx context.Context, journal CodexReviewJournal, sourceRunID string,
) error {
	return b.cleanupCodexReviewWorkspace(ctx, journal, sourceRunID, true)
}

func (b *CodexReviewLifecycle) cleanupCodexReviewWorkspace(
	ctx context.Context, journal CodexReviewJournal, sourceRunID string, deleteBinding bool,
) error {
	binding, err := journal.GetCodexReviewWorkspaceBinding(ctx, sourceRunID)
	if err != nil {
		return err
	}
	if binding.SourceRunID != sourceRunID || binding.Volume != namesFor(sourceRunID).Workspace ||
		binding.OwnershipToken == "" {
		return failf(CheckTeardown, "stored Codex review workspace ownership is invalid")
	}
	if err := b.authorizeRuntime(ctx, codexReviewWorkspaceRuntimeResourceNames(sourceRunID)); err != nil {
		return codexReviewOperationalf("authorize Codex review workspace cleanup resources: %v", err)
	}
	owner := Label{Key: ownershipLabelKey, Value: binding.OwnershipToken}
	if err := b.deleteCodexReviewVolume(
		ctx, binding.Volume,
		objectClaim{attempted: true, owned: true, fingerprint: binding.CreationFingerprint}, owner,
	); err != nil {
		return err
	}
	if !deleteBinding {
		return nil
	}
	if err := journal.DeleteCodexReviewWorkspaceBinding(ctx, binding); err != nil {
		return codexReviewJournalCheckf(
			CheckControlPlaneIsolation, "delete Codex review workspace binding: %v", err)
	}
	return nil
}

func reviewWorkspaceStripCommand(workspaceTarget string, removedPaths []string) []string {
	script := "cd " + shellQuote(workspaceTarget) + " || exit 1; " +
		"for p do rm -rf -- \"./$p\" || exit 1; done; sync"
	return append([]string{"sh", "-c", script, "sh"}, removedPaths...)
}

func (b *CodexReviewLifecycle) stripReviewWorkspace(
	ctx context.Context, hs HandoffSpec, names handoffNames, st *runState, removedPaths []string,
) error {
	ops := b.runtimeOps
	spec := buildSeederSpec(ops.cfg.seedConfig(), hs, names, st.ownershipLabel)
	spec.Command = reviewWorkspaceStripCommand(ops.cfg.WorkspaceTarget, removedPaths)
	return ops.runHelperRole(ctx, helperRole{
		spec: spec, label: "review workspace strip container", claim: &st.seeder, owner: st.ownershipLabel,
		check: CheckWorkspaceSeeding, class: hs.Class, timeout: ops.cfg.SeedTimeout,
		verify: func(rep InspectReport) error {
			return verifySeedRoleAllowlist(
				rep, spec, names.Workspace, ops.cfg.WorkspaceTarget, CheckWorkspaceSeeding,
			)
		},
	})
}
