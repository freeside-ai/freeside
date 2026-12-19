package cordon

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type CodexWriteRequest struct {
	Class            domain.RunnerBackendClass
	RunID            string
	Repository       string
	BaseRef          string
	BaseSHA          string
	Prompt           []byte
	Instructions     []byte
	HostInstructions *runnerio.VendorInstructions
	Args             []string
	Credential       runnerio.CodexAccessSnapshot
	RequireProof     bool
	Seeder           Seeder
	Inputs           []runnerio.InputFile
	InputBlobs       runnerio.InputBlobSource
}

func (b *Backend) CodexWrite(ctx context.Context, req CodexWriteRequest) (LaunchResult, error) {
	if err := req.validate(); err != nil {
		return LaunchResult{}, err
	}
	return b.launchCodex(ctx, codexLaunch{
		class: req.Class, runID: req.RunID, kind: kindCodexWriter,
		repository: req.Repository, baseRef: req.BaseRef, baseSHA: req.BaseSHA,
		prompt: req.Prompt, instructions: req.Instructions, hostInstructions: req.HostInstructions,
		args: req.Args, credential: req.Credential,
		requireProof: req.RequireProof, inputs: req.Inputs, inputBlobs: req.InputBlobs,
		stage: func(ctx context.Context, l layout) (string, error) {
			return l.worktree, b.seed(ctx, req.Seeder, req.Repository, req.BaseRef, req.BaseSHA, l)
		},
	})
}

func (r CodexWriteRequest) validate() error {
	if r.Class != domain.BackendCordonedHostProcess {
		return fmt.Errorf("cordon: a Codex writer runs only in the cordoned class, not %q", r.Class)
	}
	if !plainRunID(r.RunID) {
		return fmt.Errorf("cordon: run id %q must be one plain path component", r.RunID)
	}
	if r.Repository == "" || r.BaseRef == "" || r.BaseSHA == "" {
		return errors.New("cordon: a Codex writer needs its repository, base ref, and base commit")
	}
	switch {
	case len(r.Instructions) > 0 && r.HostInstructions != nil:
		return errors.New("cordon: a Codex writer takes either pre-built instructions or host instructions, not both")
	case len(r.Instructions) == 0 && r.HostInstructions == nil:
		return errors.New("cordon: a Codex writer needs instructions")
	case len(r.Instructions) > 0 && !utf8.Valid(r.Instructions):
		return errors.New("cordon: a Codex writer needs UTF-8 instructions")
	case r.HostInstructions != nil:
		if r.HostInstructions.Vendor != domain.AgentVendorCodex {
			return fmt.Errorf("cordon: a Codex writer refuses %q host instructions", r.HostInstructions.Vendor)
		}
		if err := r.HostInstructions.Validate(); err != nil {
			return fmt.Errorf("cordon: Codex writer host instructions: %w", err)
		}
	}
	if len(r.Args) == 0 {
		return errors.New("cordon: a Codex writer needs the Codex CLI's arguments")
	}
	if err := CheckCodexArgs(r.Args); err != nil {
		return err
	}
	if len(r.Prompt) == 0 || !utf8.Valid(r.Prompt) {
		return errors.New("cordon: a Codex writer needs a UTF-8 prompt")
	}
	if r.Credential.IsZero() {
		return errors.New("cordon: a Codex writer needs the identity's access-only snapshot")
	}
	return validateInputs(r.Inputs, r.InputBlobs)
}
