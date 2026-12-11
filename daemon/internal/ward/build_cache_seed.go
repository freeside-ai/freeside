package ward

import (
	"context"
	"os"
	"path/filepath"
	"slices"
)

func (b *Backend) resolveBuildCache(ctx context.Context, hs *HandoffSpec, st *runState) error {
	if hs.BuildCache == nil {
		return nil
	}
	tempDir, err := os.MkdirTemp(b.cfg.ScratchParent, "freeside-handoff-"+hs.RunID+"-gocache-")
	if err != nil {
		if b.cfg.Logger != nil {
			b.cfg.Logger.Warn("create writer build-cache scratch failed; writer runs cold",
				"run", hs.RunID, "error", err)
		}
		hs.BuildCache = nil
		return nil
	}
	st.buildCacheTempDir = tempDir
	unpackDir := filepath.Join(tempDir, "cache")
	unpackCtx, cancel := context.WithTimeout(ctx, b.cfg.SeedTimeout)
	digest, err := hs.BuildCache.Unpack(unpackCtx, unpackDir)
	cancel()
	if err != nil {
		_ = os.RemoveAll(tempDir)
		st.buildCacheTempDir = ""
		hs.BuildCache = nil
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if b.cfg.Logger != nil {
			b.cfg.Logger.Warn("writer build cache unpack failed; writer runs cold",
				"run", hs.RunID, "error", err)
		}
		return nil
	}
	st.buildCacheDir = unpackDir
	st.buildCacheDigest = digest
	return nil
}

func (o runtimeOps) seedBuildCache(
	ctx context.Context, hs HandoffSpec, names handoffNames, st *runState,
) error {
	if hs.BuildCache == nil || st.buildCacheDir == "" {
		return nil
	}
	source := st.buildCacheDir
	defer func() {
		if st.buildCacheTempDir != "" {
			_ = os.RemoveAll(st.buildCacheTempDir)
			st.buildCacheTempDir = ""
		}
		st.buildCacheDir = ""
	}()

	st.buildCache.attempted = true
	volumeLabels := append(runLabels(hs.RunID), st.ownershipLabel)
	if err := o.rt.CreateVolume(ctx, names.BuildCache, writerBuildCacheVolumeSizeMB, slices.Clone(volumeLabels)); err != nil {
		return failw(CheckWorkspaceSeeding, err, "create build-cache volume: %v", err)
	}
	st.buildCache.owned = true
	volView, err := o.rt.InspectVolume(ctx, names.BuildCache)
	if err != nil {
		return failw(CheckWorkspaceSeeding, err, "observe build-cache volume identity: %v", err)
	}
	if volView.Name != names.BuildCache {
		return failf(CheckWorkspaceSeeding, "build-cache volume observation returned the wrong identity")
	}
	st.buildCache.fingerprint, err = ownedFingerprint(
		volView.CreationDate, volView.Labels, volView.LabelsObserved, st.ownershipLabel,
	)
	if err != nil {
		return failw(CheckWorkspaceSeeding, err, "build-cache volume %q: %v", names.BuildCache, err)
	}

	readyDir, err := os.MkdirTemp(o.cfg.ScratchParent, "freeside-handoff-"+hs.RunID+"-gocache-ready-")
	if err != nil {
		return failw(CheckWorkspaceSeeding, err, "create build-cache seed sentinel directory: %v", err)
	}
	defer os.RemoveAll(readyDir) //nolint:errcheck // best-effort cleanup of a host scratch dir holding no run output
	if err := os.WriteFile(filepath.Join(readyDir, seedReadyFile), []byte("ready\n"), 0o600); err != nil {
		return failw(CheckWorkspaceSeeding, err, "write build-cache seed sentinel: %v", err)
	}

	spec := buildBuildCacheSeederSpec(o.cfg.seedConfig(), hs, names, st.ownershipLabel)
	if err := o.runHelperRole(ctx, helperRole{
		spec: spec, label: "build-cache seeder container", claim: &st.buildCacheSeeder,
		owner: st.ownershipLabel, check: CheckWorkspaceSeeding, class: hs.Class, timeout: o.cfg.SeedTimeout,
		verify: func(rep InspectReport) error {
			return verifySeedRoleAllowlist(
				rep, spec, names.BuildCache, WriterBuildCacheTarget, CheckWorkspaceSeeding,
			)
		},
		afterStart: func(ctx context.Context) error {
			if err := o.copyIntoSeeder(ctx, names.BuildCacheSeeder, source, o.cfg.SeedStageDir); err != nil {
				return err
			}
			return o.copyIntoSeeder(ctx, names.BuildCacheSeeder, readyDir, o.cfg.SeedReadyDir)
		},
	}); err != nil {
		return err
	}
	st.buildCacheSeeded = true
	return nil
}
