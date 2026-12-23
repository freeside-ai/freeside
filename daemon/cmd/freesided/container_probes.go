package main

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

type codexModelDiscoverer func(
	ctx context.Context, image string, credential ward.LineupProbeCredential,
) (runnerio.ModelReport, error)

func containerCodexModelDiscoverer(runtime ward.Runtime) codexModelDiscoverer {
	return func(ctx context.Context, image string, credential ward.LineupProbeCredential) (runnerio.ModelReport, error) {
		return ward.DiscoverCodexModels(ctx, runtime, image, credential, nil, "")
	}
}

func volumeSetupTokenReader(
	runtime ward.Runtime, exporterImage string, authorize ward.RuntimeResourceAuthorizer,
) func(context.Context, string) (runnerio.SetupTokenRead, error) {
	return func(ctx context.Context, volume string) (runnerio.SetupTokenRead, error) {
		return ward.ReadSetupTokenIn(ctx, runtime, exporterImage, volume, authorize, "")
	}
}

func rigRuntimeAuthorizer(stateRoot, tokenFile string) ward.RuntimeResourceAuthorizer {
	if tokenFile == "" {
		return nil
	}
	return func(_ context.Context, resources ward.RuntimeResourceNames) error {
		return bindRigRuntimeResources(stateRoot, tokenFile, resources)
	}
}

func bindRigRuntimeResources(stateRoot, tokenFile string, resources ward.RuntimeResourceNames) error {
	token, err := daemoncompose.ReadRigToken(tokenFile)
	if err != nil {
		return fmt.Errorf("read production rig token: %w", err)
	}
	if _, err := daemonlock.BindRigRuntimeResources(
		stateRoot, token, resources.Containers, resources.Volumes, resources.Networks,
	); err != nil {
		return fmt.Errorf("bind production rig runtime resources: %w", err)
	}
	return nil
}
