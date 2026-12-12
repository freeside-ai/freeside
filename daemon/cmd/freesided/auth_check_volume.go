package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"

	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const authCheckVolumeRemedy = "enroll the writer's Claude credential as daemon/README.md " +
	"(Enroll An Agent Credential) describes; freesided auth add -client claude_code " +
	"stores it in the host token store of the state directory it is given"

type authCheckVolumeDeps struct {
	lookPath       func(file string) (string, error)
	readSetupToken func(ctx context.Context, containerBin, exporterImage, volume string) (ward.SetupTokenRead, error)
}

func productionAuthCheckVolumeDeps() authCheckVolumeDeps {
	return authCheckVolumeDeps{
		lookPath: exec.LookPath,
		readSetupToken: func(ctx context.Context, containerBin, exporterImage, volume string) (ward.SetupTokenRead, error) {
			return ward.ReadSetupToken(ctx, ward.NewCLIRuntime(containerBin), exporterImage, volume, nil)
		},
	}
}

type authCheckVolumeResult struct {
	Volume string `json:"volume"`
	OK     bool   `json:"ok"`
}

func runAuthCheckVolumeCommand(
	ctx context.Context, args []string, stdout, stderr io.Writer, deps authCheckVolumeDeps,
) error {
	flags := flag.NewFlagSet("freesided auth check-volume", flag.ContinueOnError)
	flags.SetOutput(stderr)
	exporterImage := flags.String("exporter-image", "", "digest-pinned exporter image the read runs in (required)")
	volume := flags.String("auth-volume", "", "Claude credential volume to check (required)")
	stateDir := flags.String("state-dir", "",
		"daemon state directory holding claude-tokens/; a valid host entry there passes without a container")
	containerBin := flags.String("container-bin", deputyContainerBin, "Apple container CLI path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	switch {
	case flags.NArg() != 0:
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	case *volume == "":
		return errors.New("-auth-volume is required")
	case *exporterImage == "":
		return errors.New("-exporter-image is required")
	}
	var hostErr error
	if *stateDir != "" {
		if _, hostErr = readHostSetupToken(*stateDir, *volume); hostErr == nil {
			return json.NewEncoder(stdout).Encode(authCheckVolumeResult{Volume: *volume, OK: true})
		}
	}
	resolved, err := deps.lookPath(*containerBin)
	if err != nil {
		return fmt.Errorf("find container CLI: %w", errors.Join(hostErr, err))
	}
	if _, err := deps.readSetupToken(ctx, resolved, *exporterImage, *volume); err != nil {
		if errors.Is(err, ward.ErrCredentialStoreAbsent) {
			return fmt.Errorf("%w; %s", errors.Join(hostErr, err), authCheckVolumeRemedy)
		}
		return fmt.Errorf("credential volume %q holds no valid Claude setup token, or could not be read: %w; %s",
			*volume, errors.Join(hostErr, err), authCheckVolumeRemedy)
	}
	return json.NewEncoder(stdout).Encode(authCheckVolumeResult{Volume: *volume, OK: true})
}
