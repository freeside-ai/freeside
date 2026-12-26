package cordon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type ReviewRequest struct {
	Class         domain.RunnerBackendClass
	RunID         string
	Repository    string
	BaseRef       string
	HeadSHA       string
	Prompt        []byte
	Instructions  []byte
	Args          []string
	Token         runnerio.SetupToken
	RequireProof  bool
	Checkout      Seeder
	Inputs        []runnerio.InputFile
	InputBlobs    runnerio.InputBlobSource
	Configuration domain.Digest
}

func (b *Backend) ReviewInputDir(runID string) string {
	return layoutFor(b.cfg.RunsRoot, runID).inputs
}

func (b *Backend) Review(ctx context.Context, req ReviewRequest) (LaunchResult, error) {
	if err := req.validate(); err != nil {
		return LaunchResult{}, err
	}
	if err := b.classRefusal(req.Class); err != nil {
		return LaunchResult{}, err
	}
	if err := b.approvalRefusal(b.class); err != nil {
		return LaunchResult{}, err
	}
	if err := b.askBeforeJob(ctx, req.RequireProof); err != nil {
		return LaunchResult{}, err
	}
	l, err := b.claimLaunch(req.RunID)
	if err != nil {
		return LaunchResult{}, err
	}
	if err := stageInputs(ctx, l.inputs, req.Inputs, req.InputBlobs); err != nil {
		return LaunchResult{}, err
	}
	if err := req.Checkout.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.HeadSHA, l.checkout); err != nil {
		return LaunchResult{}, fmt.Errorf("cordon: copy the review's checkout: %w", err)
	}
	instructions, err := stageInstructions(l, req.Instructions)
	if err != nil {
		return LaunchResult{}, err
	}
	if err := writeExclusive(l.prompt, req.Prompt); err != nil {
		return LaunchResult{}, err
	}
	if err := os.Mkdir(l.messages, 0o700); err != nil {
		return LaunchResult{}, fmt.Errorf("cordon: create the inbox: %w", err)
	}
	if err := b.startRefusal(ctx); err != nil {
		return LaunchResult{}, err
	}
	token := req.Token.Reveal()
	defer clear(token)
	return b.supervise(ctx, l, supervisorRequest{
		RunID: req.RunID, Kind: kindReview, Configuration: req.Configuration,
		Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.HeadSHA,
		Program: supervisedProcess{
			Argv: b.programArgv(l, b.cfg.AgentCLI, AgentArgs(instructions, req.Args)...),
			Dir:  l.checkout,
			Env:  agentEnv(b.cfg, l),
		},
	}, token)
}

func (r ReviewRequest) validate() error {
	if r.Class != domain.BackendCordonedHostProcess {
		return fmt.Errorf("cordon: a review runs only in the cordoned class, not %q", r.Class)
	}
	if !plainRunID(r.RunID) {
		return fmt.Errorf("cordon: run id %q must be one plain path component", r.RunID)
	}
	if r.Repository == "" || r.BaseRef == "" || r.HeadSHA == "" {
		return errors.New("cordon: a review needs its repository, base ref, and head commit")
	}
	if r.Checkout == nil {
		return errors.New("cordon: a review needs the copy of its checkout")
	}
	if err := validateAgentArgs(r.Args); err != nil {
		return err
	}
	if len(r.Instructions) == 0 || !utf8.Valid(r.Instructions) {
		return errors.New("cordon: a review needs UTF-8 instructions")
	}
	if len(r.Prompt) == 0 || !utf8.Valid(r.Prompt) {
		return errors.New("cordon: a review needs a UTF-8 prompt")
	}
	token := r.Token.Reveal()
	defer clear(token)
	if len(token) == 0 {
		return errors.New("cordon: a review needs the identity's setup token")
	}
	return validateInputs(r.Inputs, r.InputBlobs)
}

func (b *Backend) RecoverReview(ctx context.Context, runID string) (LaunchResult, error) {
	if err := b.attached(); err != nil {
		return LaunchResult{}, err
	}
	l, err := b.existingRun(ctx, runID)
	if err != nil {
		return LaunchResult{}, err
	}
	meta, err := readLaunchMeta(l, runID)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return LaunchResult{}, err
	case !meta.Kind.isReview():
		return LaunchResult{}, fmt.Errorf("cordon: %s is a %s launch, not a review", runID, meta.Kind)
	}
	end, _, err := b.awaitEnd(ctx, l, runID)
	if err != nil {
		return LaunchResult{}, err
	}
	if meta.Kind == "" && end.Kind != "" && !end.Kind.isReview() {
		return LaunchResult{}, fmt.Errorf("cordon: %s is a %s launch, not a review", runID, end.Kind)
	}
	cfg := meta.Configuration
	if cfg == "" {
		cfg = end.Configuration
	}
	return LaunchResult{
		ExitCode: end.ExitCode, EndedBy: end.EndedBy, TranscriptPath: l.transcript, StderrPath: l.stderr,
		Configuration: cfg,
	}, nil
}
