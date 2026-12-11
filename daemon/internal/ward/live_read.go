package ward

import (
	"context"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

const (
	LiveReadMountTarget              = "/freeside-live-read"
	liveReadBinaryName               = "freeside-export"
	LiveReadBinaryPath               = LiveReadMountTarget + "/" + liveReadBinaryName
	liveReadSeederVolumeTarget       = "/live-read-volume"
	liveReadVolumeSizeMB       int64 = 32
)

func (b *Backend) seedLiveRead(
	ctx context.Context, hs HandoffSpec, names handoffNames, st *runState,
) error {
	st.liveRead.attempted = true
	volumeLabels := append(runLabels(hs.RunID), st.ownershipLabel)
	if err := b.rt.CreateVolume(ctx, names.LiveRead, liveReadVolumeSizeMB, slices.Clone(volumeLabels)); err != nil {
		return failw(CheckControlPlaneIsolation, err, "create live-read volume: %v", err)
	}
	st.liveRead.owned = true
	volView, err := b.rt.InspectVolume(ctx, names.LiveRead)
	if err != nil {
		return failw(CheckControlPlaneIsolation, err, "observe live-read volume identity: %v", err)
	}
	if volView.Name != names.LiveRead {
		return failf(CheckControlPlaneIsolation, "live-read volume observation returned the wrong identity")
	}
	st.liveRead.fingerprint, err = ownedFingerprint(
		volView.CreationDate, volView.Labels, volView.LabelsObserved, st.ownershipLabel,
	)
	if err != nil {
		return failw(CheckControlPlaneIsolation, err, "live-read volume %q: %v", names.LiveRead, err)
	}

	spec := buildLiveReadSeederSpec(b.cfg, hs, names, st.ownershipLabel)
	var startAttached func(context.Context) error
	if attached, ok := attachedRuntime(b.rt); ok {
		startAttached = func(ctx context.Context) error {
			startCtx, cancel := context.WithTimeout(ctx, b.cfg.SeedTimeout)
			defer cancel()
			status, err := attached.StartAttached(startCtx, names.LiveReadSeeder, nil, nil, nil)
			if err != nil {
				return err
			}
			if status != 0 {
				return fmt.Errorf("live-read seeder exited with status %d", status)
			}
			return nil
		}
	}
	return b.runtimeOps.runHelperRole(ctx, helperRole{
		spec:          spec,
		label:         "live-read seeder container",
		claim:         &st.liveReadSeeder,
		owner:         st.ownershipLabel,
		check:         CheckControlPlaneIsolation,
		class:         hs.Class,
		timeout:       b.cfg.SeedTimeout,
		startAttached: startAttached,
		verify: func(rep InspectReport) error {
			return verifySeedRoleAllowlist(
				rep, spec, names.LiveRead, liveReadSeederVolumeTarget, CheckControlPlaneIsolation,
			)
		},
	})
}

func attachedRuntime(rt Runtime) (AttachedRuntime, bool) {
	if r, ok := rt.(retryingReadRuntime); ok {
		rt = r.Runtime
	}
	a, ok := rt.(AttachedRuntime)
	return a, ok
}

func buildLiveReadSeederSpec(
	cfg Config, hs HandoffSpec, names handoffNames, ownershipLabel Label,
) ContainerSpec {
	return ContainerSpec{
		Size:            hs.Size,
		Name:            names.LiveReadSeeder,
		Image:           cfg.ExporterImage,
		Command:         []string{"sh", "-c", liveReadSeederScript()},
		NetworkDisabled: true,
		Mounts: []Mount{{
			Type:   MountVolume,
			Source: names.LiveRead,
			Target: liveReadSeederVolumeTarget,
		}},
		Labels: append(runLabels(hs.RunID), ownershipLabel),
	}
}

func liveReadSeederScript() string {
	src := shellQuote(export.HelperPath)
	dir := shellQuote(liveReadSeederVolumeTarget)
	dst := shellQuote(liveReadSeederVolumeTarget + "/" + liveReadBinaryName)
	return "set -eu; " +
		"cp " + src + " " + dst + "; " +
		"chown 0:0 " + dir + " " + dst + "; " +
		"chmod 0555 " + dir + " " + dst + "; " +
		"cmp -s " + src + " " + dst + "; " +
		"sync"
}
