package cordon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var ErrNoCodexCLI = errors.New("cordon: no Codex CLI is pinned on this host")

const CodexHomeVariable = "CODEX_HOME"

type CodexReviewRequest struct {
	Class        domain.RunnerBackendClass
	RunID        string
	Repository   string
	BaseRef      string
	HeadSHA      string
	Prompt       []byte
	Instructions []byte
	Args         []string
	Credential   runnerio.CodexAccessSnapshot
	RequireProof bool
	Checkout     Seeder
	Inputs       []runnerio.InputFile
	InputBlobs   runnerio.InputBlobSource
}

type CodexReviewPaths struct {
	Checkout, Schema string
}

func (b *Backend) CodexReviewPaths(runID string) CodexReviewPaths {
	l := layoutFor(b.cfg.RunsRoot, runID)
	return CodexReviewPaths{Checkout: l.checkout, Schema: l.codexSchema}
}

func (b *Backend) HasCodexCLI() bool { return b.cfg.CodexCLI != "" }

func (b *Backend) CodexReview(ctx context.Context, req CodexReviewRequest) (_ LaunchResult, retErr error) {
	if err := req.validate(); err != nil {
		return LaunchResult{}, err
	}
	if !b.HasCodexCLI() {
		return LaunchResult{}, ErrNoCodexCLI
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
	keepsRunning := false
	defer func() {
		if !keepsRunning {
			retErr = errors.Join(retErr, dropStagedCredential(l))
		}
	}()
	if err := stageInputs(ctx, l.inputs, req.Inputs, req.InputBlobs); err != nil {
		return LaunchResult{}, err
	}
	if err := req.Checkout.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.HeadSHA, l.checkout); err != nil {
		return LaunchResult{}, fmt.Errorf("cordon: copy the review's checkout: %w", err)
	}
	if err := stageCodexHome(l, req.Instructions); err != nil {
		return LaunchResult{}, err
	}
	if err := writeExclusive(l.prompt, req.Prompt); err != nil {
		return LaunchResult{}, err
	}
	if err := b.approvalRefusal(b.class); err != nil {
		return LaunchResult{}, err
	}
	credential := req.Credential.Reveal()
	err = writeCredential(l.codexAuth, credential)
	clear(credential)
	if err != nil {
		return LaunchResult{}, err
	}
	res, err := b.supervise(ctx, l, supervisorRequest{
		RunID: req.RunID, Kind: kindCodexReview,
		Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.HeadSHA,
		Program: supervisedProcess{
			Argv: b.programArgv(l, b.cfg.CodexCLI, append(req.Args[:len(req.Args):len(req.Args)], "-")...),
			Dir:  l.checkout,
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
	if err := writeExclusive(l.codexSchema, []byte(reviewjournal.ReviewFindingsJSONSchema)); err != nil {
		return err
	}
	if err := os.Mkdir(l.codexHome, 0o700); err != nil {
		return fmt.Errorf("cordon: create %s: %w", l.codexHome, err)
	}
	links := []struct{ name, target string }{{"auth.json", l.codexAuth}, {"AGENTS.md", l.instructions}}
	for _, link := range links {
		if err := os.Symlink(link.target, filepath.Join(l.codexHome, link.name)); err != nil {
			return fmt.Errorf("cordon: link %s: %w", link.name, err)
		}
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
