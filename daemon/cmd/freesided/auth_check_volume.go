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

// authCheckVolumeRemedy is the pointer every check-volume refusal ends with.
// It names no delete command: auth add creates the volume and refuses one
// that exists, so an existing unusable volume is the operator's to resolve.
const authCheckVolumeRemedy = "enroll the writer's Claude credential as daemon/README.md " +
	"(Enroll An Agent Credential) describes; freesided auth add -client claude_code " +
	"creates the volume and refuses one that already exists"

// authCheckVolumeDeps are check-volume's side effects, which a test
// replaces: finding the container CLI, and reading the token out of the
// volume through ward.
type authCheckVolumeDeps struct {
	lookPath       func(file string) (string, error)
	readSetupToken func(ctx context.Context, containerBin, exporterImage, volume string) (ward.SetupTokenRead, error)
}

// productionAuthCheckVolumeDeps reads with no runtime authorizer, as auth
// adopt observes: the command runs outside any rig or daemon, so there is no
// resource set to bind the observer's container to.
func productionAuthCheckVolumeDeps() authCheckVolumeDeps {
	return authCheckVolumeDeps{
		lookPath: exec.LookPath,
		readSetupToken: func(ctx context.Context, containerBin, exporterImage, volume string) (ward.SetupTokenRead, error) {
			return ward.ReadSetupToken(ctx, ward.NewCLIRuntime(containerBin), exporterImage, volume, nil)
		},
	}
}

// authCheckVolumeResult is check-volume's one line of stdout on success. It
// names the volume only, never the token or a digest of it.
type authCheckVolumeResult struct {
	Volume string `json:"volume"`
	OK     bool   `json:"ok"`
}

// runAuthCheckVolumeCommand checks, read-only, that a Claude credential
// volume exists and holds a token file that ward.NewSetupToken accepts
// (#3984). It exists because adoption reuses an existing enrollment without
// observing its volume, so an empty or unusable writer volume otherwise
// surfaces late in onboarding. It calls no provider API: a token that passes
// may still be revoked.
//
// The read is ward.ReadSetupToken's, which never puts a byte of the store in
// an error. The token it returns is dropped here unread; nothing reaches
// stdout, stderr, an error, or a file but the volume's name. The command
// takes no -db and no daemon lock, so it runs beside a running daemon.
func runAuthCheckVolumeCommand(
	ctx context.Context, args []string, stdout, stderr io.Writer, deps authCheckVolumeDeps,
) error {
	flags := flag.NewFlagSet("freesided auth check-volume", flag.ContinueOnError)
	flags.SetOutput(stderr)
	exporterImage := flags.String("exporter-image", "", "digest-pinned exporter image the read runs in (required)")
	volume := flags.String("auth-volume", "", "Claude credential volume to check (required)")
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
	resolved, err := deps.lookPath(*containerBin)
	if err != nil {
		return fmt.Errorf("find container CLI: %w", err)
	}
	// The token is discarded: only whether the read succeeded matters.
	if _, err := deps.readSetupToken(ctx, resolved, *exporterImage, *volume); err != nil {
		if errors.Is(err, ward.ErrCredentialStoreAbsent) {
			// ward's error already names the volume and says which: the
			// volume or its token file.
			return fmt.Errorf("%w; %s", err, authCheckVolumeRemedy)
		}
		return fmt.Errorf("credential volume %q holds no valid Claude setup token, or could not be read: %w; %s",
			*volume, err, authCheckVolumeRemedy)
	}
	return json.NewEncoder(stdout).Encode(authCheckVolumeResult{Volume: *volume, OK: true})
}
