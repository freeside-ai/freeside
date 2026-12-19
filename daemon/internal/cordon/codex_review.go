package cordon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var ErrNoCodexCLI = errors.New("cordon: no Codex CLI is pinned on this host")

const CodexHomeVariable = "CODEX_HOME"

type CodexReviewRequest struct {
	Class         domain.RunnerBackendClass
	RunID         string
	Repository    string
	BaseRef       string
	HeadSHA       string
	Prompt        []byte
	Instructions  []byte
	Args          []string
	Credential    runnerio.CodexAccessSnapshot
	RequireProof  bool
	Checkout      Seeder
	Inputs        []runnerio.InputFile
	InputBlobs    runnerio.InputBlobSource
	Configuration domain.Digest
}

type CodexReviewPaths struct {
	Checkout, Schema string
}

func (b *Backend) CodexReviewPaths(runID string) CodexReviewPaths {
	l := layoutFor(b.cfg.RunsRoot, runID)
	return CodexReviewPaths{Checkout: l.checkout, Schema: l.codexSchema}
}

func (b *Backend) HasCodexCLI() bool { return b.cfg.CodexCLI != "" }

func (b *Backend) CodexReview(ctx context.Context, req CodexReviewRequest) (LaunchResult, error) {
	if err := req.validate(); err != nil {
		return LaunchResult{}, err
	}
	return b.launchCodex(ctx, codexLaunch{
		class: req.Class, runID: req.RunID, kind: kindCodexReview,
		repository: req.Repository, baseRef: req.BaseRef, baseSHA: req.HeadSHA,
		prompt: req.Prompt, instructions: req.Instructions, args: req.Args, credential: req.Credential,
		requireProof: req.RequireProof, configuration: req.Configuration, inputs: req.Inputs, inputBlobs: req.InputBlobs,
		stage: func(ctx context.Context, l layout) (string, error) {
			if err := req.Checkout.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.HeadSHA, l.checkout); err != nil {
				return "", fmt.Errorf("cordon: copy the review's checkout: %w", err)
			}
			return l.checkout, writeExclusive(l.codexSchema, []byte(reviewjournal.ReviewFindingsJSONSchema))
		},
	})
}

type codexLaunch struct {
	class                        domain.RunnerBackendClass
	runID                        string
	kind                         launchKind
	repository, baseRef, baseSHA string
	prompt, instructions         []byte
	hostInstructions             *runnerio.VendorInstructions
	args                         []string
	credential                   runnerio.CodexAccessSnapshot
	requireProof                 bool
	configuration                domain.Digest
	inputs                       []runnerio.InputFile
	inputBlobs                   runnerio.InputBlobSource
	stage                        func(context.Context, layout) (dir string, err error)
}

func (b *Backend) launchCodex(ctx context.Context, c codexLaunch) (_ LaunchResult, retErr error) {
	if !b.HasCodexCLI() {
		return LaunchResult{}, ErrNoCodexCLI
	}
	if err := b.classRefusal(c.class); err != nil {
		return LaunchResult{}, err
	}
	if err := b.approvalRefusal(b.class); err != nil {
		return LaunchResult{}, err
	}
	model, err := codexLaunchModel(c.args)
	if err != nil {
		return LaunchResult{}, err
	}
	if err := b.askBeforeJob(ctx, c.requireProof); err != nil {
		return LaunchResult{}, err
	}
	catalog, err := b.sealedCodexCatalog(ctx, model)
	if err != nil {
		return LaunchResult{}, err
	}
	if err := b.proveCodexRules(ctx); err != nil {
		return LaunchResult{}, err
	}
	l, err := b.claimLaunchUnder(c.runID, func(l layout) []byte { return codexRules(b.rules, b.cfg.CodexCLI, l) })
	if err != nil {
		return LaunchResult{}, err
	}
	keepsRunning := false
	defer func() {
		if !keepsRunning {
			retErr = errors.Join(retErr, dropStagedCredential(l))
		}
	}()
	if err := stageInputs(ctx, l.inputs, c.inputs, c.inputBlobs); err != nil {
		return LaunchResult{}, err
	}
	dir, err := c.stage(ctx, l)
	if err != nil {
		return LaunchResult{}, err
	}
	instructions := c.instructions
	if c.hostInstructions != nil {
		instructions, err = composeCodexInstructions(dir, *c.hostInstructions)
		if err != nil {
			return LaunchResult{}, err
		}
	}
	if err := stageCodexHome(l, instructions); err != nil {
		return LaunchResult{}, err
	}
	if err := writeExclusive(l.codexCatalog, catalog); err != nil {
		return LaunchResult{}, err
	}
	if err := writeExclusive(l.prompt, c.prompt); err != nil {
		return LaunchResult{}, err
	}
	if err := b.startRefusal(ctx); err != nil {
		return LaunchResult{}, err
	}
	credential := c.credential.Reveal()
	err = writeCredential(l.codexAuth, credential)
	clear(credential)
	if err != nil {
		return LaunchResult{}, err
	}
	res, err := b.supervise(ctx, l, supervisorRequest{
		RunID: c.runID, Kind: c.kind, Configuration: c.configuration, CodexRelay: &codexRelayRequest{Upstream: codexUpstream},
		Repository: c.repository, BaseRef: c.baseRef, BaseSHA: c.baseSHA,
		Program: supervisedProcess{
			Argv: b.programArgv(l, b.cfg.CodexCLI, slices.Concat(c.args, codexClosureArgs(l.codexCatalog), []string{"-"})...),
			Dir:  dir,
			Env:  codexEnv(b.cfg, l),
		},
	}, nil)
	keepsRunning = errors.Is(err, ErrDetached)
	return res, err
}

func stageCodexHome(l layout, instructions []byte) error {
	if _, err := stageInstructions(l, instructions); err != nil {
		return err
	}
	if err := os.Mkdir(l.codexHome, 0o700); err != nil {
		return fmt.Errorf("cordon: create %s: %w", l.codexHome, err)
	}
	if err := os.Symlink(l.instructions, filepath.Join(l.codexHome, "AGENTS.md")); err != nil {
		return fmt.Errorf("cordon: link AGENTS.md: %w", err)
	}
	return nil
}

func writeCredential(path string, body []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400) //nolint:gosec // G304: the launch's own given directory
	if err != nil {
		return fmt.Errorf("cordon: create the staged credential: %w", err)
	}
	_, err = f.Write(body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.Join(fmt.Errorf("cordon: write the staged credential: %w", err), os.Remove(path))
	}
	return nil
}

func dropStagedCredential(l layout) error {
	if err := os.Remove(l.codexAuth); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cordon: remove the staged credential: %w", err)
	}
	return nil
}

func codexEnv(cfg Config, l layout) []string {
	return append(launchEnv(cfg, l), CodexHomeVariable+"="+l.codexHome, InputFilesVariable+"="+l.inputs)
}

func (r CodexReviewRequest) validate() error {
	if r.Class != domain.BackendCordonedHostProcess {
		return fmt.Errorf("cordon: a Codex review runs only in the cordoned class, not %q", r.Class)
	}
	if !plainRunID(r.RunID) {
		return fmt.Errorf("cordon: run id %q must be one plain path component", r.RunID)
	}
	if r.Repository == "" || r.BaseRef == "" || r.HeadSHA == "" {
		return errors.New("cordon: a Codex review needs its repository, base ref, and head commit")
	}
	if r.Checkout == nil {
		return errors.New("cordon: a Codex review needs the copy of its checkout")
	}
	if len(r.Args) == 0 {
		return errors.New("cordon: a Codex review needs the Codex CLI's arguments")
	}
	if len(r.Instructions) == 0 || !utf8.Valid(r.Instructions) {
		return errors.New("cordon: a Codex review needs UTF-8 instructions")
	}
	if len(r.Prompt) == 0 || !utf8.Valid(r.Prompt) {
		return errors.New("cordon: a Codex review needs a UTF-8 prompt")
	}
	if r.Credential.IsZero() {
		return errors.New("cordon: a Codex review needs the identity's access-only snapshot")
	}
	return validateInputs(r.Inputs, r.InputBlobs)
}
