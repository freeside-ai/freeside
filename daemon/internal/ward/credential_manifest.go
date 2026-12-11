package ward

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

func InspectCredentialVolumeManifest(
	ctx context.Context,
	runtime Runtime,
	exporterImage, volume string,
	manifest CredentialManifestPolicy,
	authorize RuntimeResourceAuthorizer,
) error {
	_, err := observeCredentialVolume(ctx, runtime, exporterImage, volume, manifest, authorize)
	return err
}

func observeCredentialVolume(
	ctx context.Context,
	runtime Runtime,
	exporterImage, volume string,
	manifest CredentialManifestPolicy,
	authorize RuntimeResourceAuthorizer,
) (string, error) {
	proof, _, err := observeCredentialVolumeProof(
		ctx, runtime, exporterImage, volume, manifest, authorize, credObserverGate, "")
	return proof.tree, err
}

func preflightCredentialContainerName(ownerSlice string) string {
	return wardname.BareName(wardname.PreflightCredentialPrefix, ownerSlice)
}

func observeCredentialVolumeProof(
	ctx context.Context,
	runtime Runtime,
	exporterImage, volume string,
	manifest CredentialManifestPolicy,
	authorize RuntimeResourceAuthorizer,
	observer credObserver,
	scratchParent string,
) (credProof, SetupToken, error) {
	fail := func(err error) (credProof, SetupToken, error) { return credProof{}, SetupToken{}, err }
	if runtime == nil || exporterImage == "" || volume == "" || !manifest.valid() {
		return fail(errors.New("credential manifest inspection requires a runtime, exporter image, volume, and policy"))
	}
	if scratchParent != "" && !cleanAbs(scratchParent) {
		return fail(fmt.Errorf("%w: ScratchParent %q is not a clean absolute non-root path", ErrInvalidConfig, scratchParent))
	}
	cfg := (Config{ExporterImage: exporterImage, ScratchParent: scratchParent}).withDefaults()
	owner, err := newOwnershipLabel()
	if err != nil {
		return fail(err)
	}
	runID := "preflight-" + owner.Value[:12]
	name := preflightCredentialContainerName(owner.Value[:12])
	if authorize != nil {
		if err := authorize(ctx, RuntimeResourceNames{Containers: []string{name}}); err != nil {
			return fail(err)
		}
	}
	handoff := HandoffSpec{
		RunID: runID,
		Agent: AgentSpec{CredentialMounts: []CredentialMount{{
			Volume: volume, Target: "/credentials", Manifest: manifest,
		}}},
		AuthStoreLease: &AuthStoreLeaseClaim{},
		Class:          LaunchConformance,
		Size:           DefaultLaunchSize(LaunchConformance),
	}
	backend := &Backend{
		rt: runtime, cfg: cfg, runtimeOps: newRuntimeOps(runtime, cfg), initialized: true,
	}
	state := &runState{ownershipLabel: owner}
	var claim objectClaim
	proof, token, inspectErr := backend.observeCredentialProof(ctx, handoff, name, state, &claim, observer)
	if inspectErr == nil {
		return proof, token, nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), max(cfg.TeardownTimeout, time.Second))
	defer cancel()
	cleanupErr := backend.runtimeOps.reapUnlistedContainer(cleanupCtx, name, claim, owner)
	return fail(errors.Join(inspectErr, cleanupErr))
}
