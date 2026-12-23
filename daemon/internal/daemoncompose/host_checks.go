package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	osexec "os/exec"

	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const maxSeedEntries = 100_000

type HostCheckError struct {
	Check, Evidence, Fix string
	Err                  error
}

func (e *HostCheckError) Error() string {
	return fmt.Sprintf("%s: %s; %s", e.Check, e.Evidence, e.Fix)
}

func (e *HostCheckError) Unwrap() error { return e.Err }

type hostProbes struct {
	imageInStore func(ctx context.Context, containerBin, ref string) error
	lookPath     func(file string) (string, error)
	seedClean    func(ctx context.Context, dir string) error
}

func productionHostProbes() hostProbes {
	return hostProbes{
		imageInStore: CheckImageInStore,
		lookPath:     osexec.LookPath,
		seedClean: func(ctx context.Context, dir string) error {
			return gitrun.CheckCanonicalSeedWorkspaceClean(ctx, dir, maxSeedEntries)
		},
	}
}

func checkHost(ctx context.Context, cfg ClaudeDriverConfig, probes hostProbes) error {
	if !cfg.containersOff {
		if err := checkContainerCLI(cfg.ContainerBin); err != nil {
			return err
		}
	}
	if _, err := probes.lookPath("git"); err != nil {
		return &HostCheckError{
			Check: "host_tools.git", Evidence: "git does not resolve on this daemon's PATH",
			Fix: "install the Xcode command line tools with xcode-select --install", Err: err,
		}
	}
	if !cfg.containersOff {
		if err := checkImages(ctx, cfg, probes); err != nil {
			return err
		}
	}
	if err := probes.seedClean(ctx, cfg.SeedRoot); err != nil {
		return &HostCheckError{
			Check: "seed_root", Evidence: "seed root " + cfg.SeedRoot + " is dirty or unreadable",
			Fix: "restore the exact-base clean seed checkout, or set another with freesided settings set " +
				"-section seed_root",
			Err: err,
		}
	}
	if _, err := ReadPromptPackages(cfg); err != nil {
		return &HostCheckError{
			Check: "prompt_packages", Evidence: err.Error(),
			Fix: "correct the prompt package files, or set others with freesided settings set -section prompts",
			Err: err,
		}
	}
	var forbidden []string
	if cfg.ReviewAuthSnapshot != "" {
		forbidden = append(forbidden, cfg.ReviewAuthSnapshot)
	}
	if cfg.ShadowReviewAuthSnapshot != "" {
		forbidden = append(forbidden, cfg.ShadowReviewAuthSnapshot)
	}
	if _, err := engine.SnapshotReviewHostInstructions(ctx, cfg.ReviewInstructions, forbidden...); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &HostCheckError{
			Check: "review_instructions", Evidence: "review host instructions are absent, unreadable, or invalid",
			Fix: "provide a stable review-instructions file outside the credential snapshot, set with " +
				"freesided settings set -section review",
			Err: err,
		}
	}
	return nil
}

func checkImages(ctx context.Context, cfg ClaudeDriverConfig, probes hostProbes) error {
	images := []struct{ check, ref string }{
		{"exporter_image", cfg.ExporterImage},
	}
	if cfg.ReviewAuthMode != runnerio.CodexAuthCLIHeld && !NativeCodexReviewer(cfg) {
		images = append(images, struct{ check, ref string }{"reviewer_image", cfg.ReviewImage})
	}
	if cfg.hasNoImageProject() {
		images = append(images, struct{ check, ref string }{"agent_base_image", string(cfg.AgentBaseImage)})
	}
	if cfg.ShadowReviewImage != "" {
		images = append(images, struct{ check, ref string }{"shadow_reviewer_image", cfg.ShadowReviewImage})
	}
	for _, image := range images {
		if err := probes.imageInStore(ctx, cfg.ContainerBin, image.ref); err != nil {
			evidence, fix := ImageStoreFailure(image.ref, err)
			return &HostCheckError{Check: image.check, Evidence: evidence, Fix: fix, Err: err}
		}
	}
	return nil
}

type MissingContainerCLIError struct {
	Path string
	Err  error
}

func (e *MissingContainerCLIError) Error() string {
	return "the container CLI is missing at " + e.Path + ": " + e.Err.Error()
}

func (e *MissingContainerCLIError) Unwrap() error { return e.Err }

func checkContainerCLI(path string) *HostCheckError {
	info, err := os.Stat(path)
	if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		err = &MissingContainerCLIError{Path: path, Err: err}
	}
	return containerCLICheckError(path, err)
}

func containerCLICheckError(path string, err error) *HostCheckError {
	return &HostCheckError{
		Check:    "host_tools.container",
		Evidence: "no executable container CLI is at " + path,
		Fix: "install the Apple container CLI there, or set its path with freesided settings set " +
			"-section host_tools",
		Err: err,
	}
}

func namedCompositionFailure(err error) *HostCheckError {
	var (
		named            *HostCheckError
		roleFailure      *RoleAdmissionError
		providerMismatch *ReviewProviderMismatch
	)
	switch {
	case errors.As(err, &named):
		return named
	case errors.As(err, &providerMismatch):
		return &HostCheckError{
			Check: "agent_selection", Evidence: providerMismatch.Error(),
			Fix: "select a reviewer agent whose auth mode the review section accepts, then adopt it with " +
				"freesided auth adopt",
			Err: err,
		}
	case errors.As(err, &roleFailure):
		return &HostCheckError{
			Check:    "agent_selection",
			Evidence: fmt.Sprintf("role %s has no lineup line that resolves against the store", roleFailure.Role),
			Fix: "adopt the agent tree at the commit the agent_tree section names with freesided auth adopt, " +
				"or set another commit with freesided settings set -section agent_tree",
			Err: err,
		}
	}
	return nil
}
