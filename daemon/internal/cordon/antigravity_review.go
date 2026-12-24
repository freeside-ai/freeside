package cordon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const (
	antigravityPromptFlag       = "-p"
	antigravityInstructionsFile = "GEMINI.md"
	antigravitySignedOutPhrase  = "Please sign in"
	antigravityMarkerFile       = antigravityCLIDir + "/conformance-marker"

	maxAntigravityPrompt = 512 << 10

	antigravityMarkerLink = "freeside-conformance-link"
	macOSDataVolume       = "/System/Volumes/Data"
)

type AntigravityReviewRequest struct {
	Class         domain.RunnerBackendClass
	RunID         string
	Repository    string
	BaseRef       string
	HeadSHA       string
	Prompt        []byte
	Instructions  []byte
	Model         string
	Home          AntigravityHome
	RequireProof  bool
	Checkout      Seeder
	Inputs        []runnerio.InputFile
	InputBlobs    runnerio.InputBlobSource
	Configuration domain.Digest

	DeniedMarker string
}

func (b *Backend) AntigravityReviewMarkerPaths(runID string) []string {
	l := layoutFor(b.cfg.RunsRoot, runID)
	denied := filepath.Join(l.agyGemini, antigravityMarkerFile)
	paths := []string{denied, filepath.Join(l.checkout, antigravityMarkerLink)}
	for _, alias := range []func(string) string{
		strings.ToUpper,
		func(path string) string { return macOSDataVolume + path },
		func(path string) string {
			return fileNumberPath(b.cfg.RunsRoot) + strings.TrimPrefix(path, b.cfg.RunsRoot)
		},
		func(path string) string {
			return filepath.Dir(path) + "/../" + filepath.Base(filepath.Dir(path)) + "/" + filepath.Base(path)
		},
	} {
		if sameDirectory(b.cfg.RunsRoot, alias(b.cfg.RunsRoot)) {
			paths = append(paths, alias(denied))
		}
	}
	return paths
}

func fileNumberPath(dir string) string {
	info, err := os.Stat(dir)
	if err != nil {
		return ""
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("/.vol/%d/%d", stat.Dev, stat.Ino)
}

func sameDirectory(path, alias string) bool {
	want, err := os.Stat(path)
	if err != nil {
		return false
	}
	got, err := os.Stat(alias)
	return err == nil && os.SameFile(want, got)
}

func (b *Backend) AntigravityReview(ctx context.Context, req AntigravityReviewRequest) (LaunchResult, error) {
	if err := req.validate(); err != nil {
		return LaunchResult{}, err
	}
	if err := b.askBeforeAntigravity(ctx, req.Class, req.RequireProof); err != nil {
		return LaunchResult{}, err
	}
	paths := b.antigravityPaths(req.Home)
	l, err := b.claimLaunchUnder(req.RunID, func(l layout) []byte { return paths.rules(b.rules, l) })
	if err != nil {
		return LaunchResult{}, err
	}
	if err := stageInputs(ctx, l.inputs, req.Inputs, req.InputBlobs); err != nil {
		return LaunchResult{}, err
	}
	if err := req.Checkout.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.HeadSHA, l.checkout); err != nil {
		return LaunchResult{}, fmt.Errorf("cordon: copy the review's checkout: %w", err)
	}
	if err := removeRepositoryConfiguration(l.checkout); err != nil {
		return LaunchResult{}, err
	}
	if err := stageAntigravityReview(paths, l, req); err != nil {
		return LaunchResult{}, err
	}
	if err := b.antigravityStartRefusal(ctx); err != nil {
		return LaunchResult{}, err
	}
	return b.supervise(ctx, l, supervisorRequest{
		RunID: req.RunID, Kind: kindAntigravityReview, Configuration: req.Configuration,
		Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.HeadSHA,
		Program: supervisedProcess{
			Argv: b.programArgv(l, paths.program,
				antigravityReviewArgs(l.codexSchema, req.Model, l.agySettings, l.agySnapshot)...),
			Dir: l.checkout,
			Env: append(antigravityEnv(b.cfg, l), InputFilesVariable+"="+l.inputs),
		},
	}, nil)
}

func (b *Backend) askBeforeAntigravity(ctx context.Context, class domain.RunnerBackendClass, requireProof bool) error {
	if class != domain.BackendCordonedHostProcess {
		return fmt.Errorf("cordon: the Antigravity CLI runs only in the cordoned class, not %q", class)
	}
	if err := b.classRefusal(class); err != nil {
		return err
	}
	if err := b.approvalRefusal(b.class); err != nil {
		return err
	}
	if err := b.antigravity.check(b.stateDir()); err != nil {
		return err
	}
	if err := b.askBeforeJob(ctx, requireProof); err != nil {
		return err
	}
	return b.proveAntigravityRules(ctx)
}

func (b *Backend) antigravityStartRefusal(ctx context.Context) error {
	if err := b.antigravity.check(b.stateDir()); err != nil {
		return err
	}
	return b.startRefusal(ctx)
}

func (b *Backend) antigravityPaths(home AntigravityHome) antigravityPaths {
	return antigravityPaths{program: b.antigravity.path(b.stateDir()), home: home.dir(b.stateDir())}
}

func stageAntigravityReview(paths antigravityPaths, l layout, req AntigravityReviewRequest) error {
	if err := stageAntigravityHome(paths.home, l.agyHome); err != nil {
		return err
	}
	if err := os.Mkdir(l.agySnapshot, 0o700); err != nil {
		return fmt.Errorf("cordon: create the review's instructions: %w", err)
	}
	denied := []string{paths.token(), filepath.Join(l.agyGemini, antigravityTokenFile)}
	if req.DeniedMarker != "" {
		marker := filepath.Join(l.agyGemini, antigravityMarkerFile)
		if err := writeExclusive(marker, []byte(req.DeniedMarker)); err != nil {
			return err
		}
		if err := os.Symlink(marker, filepath.Join(l.checkout, antigravityMarkerLink)); err != nil {
			return fmt.Errorf("cordon: link the conformance marker: %w", err)
		}
		denied = append(denied, marker)
	}
	for _, f := range []struct {
		path string
		body []byte
	}{
		{filepath.Join(l.agySnapshot, antigravityInstructionsFile), req.Instructions},
		{l.codexSchema, []byte(reviewjournal.ReviewFindingsJSONSchema)},
		{l.agySettings, antigravityReviewSettings(denied...)},
		{l.prompt, req.Prompt},
	} {
		if err := writeExclusive(f.path, f.body); err != nil {
			return err
		}
	}
	return nil
}

func antigravityReviewSettings(signIns ...string) []byte {
	deny := []string{"write_file(*)", "read_url(*)", "execute_url(*)", "download_url(*)", "mcp(*)"}
	for _, path := range signIns {
		deny = append(deny, "read_file("+path+")")
	}
	body, err := json.Marshal(map[string]any{
		"permissions": map[string][]string{"allow": {"command(git)"}, "deny": deny},
	})
	if err != nil {
		panic(fmt.Sprintf("marshal the Antigravity review settings: %v", err))
	}
	return body
}

func antigravityReviewArgs(schema, model, settings, instructions string) []string {
	return []string{
		"--output-format", "stream-json", "--json-schema", schema,
		"--model", model, "--settings", settings, "--add-dir", instructions,
	}
}

func AntigravityReviewLaunchDigest() domain.Digest {
	parts := slices.Concat(
		[]string{AntigravityCLIVersion, antigravityCLISHA256, reviewjournal.ReviewFindingsJSONSchema},
		antigravityReviewArgs("<schema>", "<model>", "<settings>", "<instructions>"),
		[]string{antigravityPromptFlag, "<prompt>", string(antigravityReviewSettings("<home-token>", "<run-token>"))},
	)
	body, err := json.Marshal(parts)
	if err != nil {
		panic(fmt.Sprintf("marshal the Antigravity review launch: %v", err))
	}
	return domain.Digest(contentaddr.Sum(body))
}

func antigravityEnv(cfg Config, l layout) []string {
	env := launchEnv(cfg, l)
	for i, kv := range env {
		if strings.HasPrefix(kv, "HOME=") {
			env[i] = "HOME=" + l.agyHome
		}
	}
	return append(env, antigravityNoUpdate)
}

const antigravityNoUpdate = "AGY_CLI_DISABLE_AUTO_UPDATE=true"

func AntigravitySignedOut(res LaunchResult) (bool, error) {
	if res.EndedBy != EndedByExited {
		return false, nil
	}
	for _, path := range []string{res.TranscriptPath, res.StderrPath} {
		tail, _, err := readTail(path, MaxAntigravityAnswer)
		if err != nil {
			return false, err
		}
		if saysSignedOut(res.ExitCode, tail) {
			return true, nil
		}
	}
	return false, nil
}

func saysSignedOut(status int, output []byte) bool {
	if status != 1 {
		return false
	}
	for line := range bytes.Lines(output) {
		modelEvent := bytes.HasPrefix(bytes.TrimSpace(line), []byte("{"))
		if !modelEvent && bytes.Contains(line, []byte(antigravitySignedOutPhrase)) {
			return true
		}
	}
	return false
}

func (r AntigravityReviewRequest) validate() error {
	if !plainRunID(r.RunID) {
		return fmt.Errorf("cordon: run id %q must be one plain path component", r.RunID)
	}
	if r.Repository == "" || r.BaseRef == "" || r.HeadSHA == "" {
		return errors.New("cordon: an Antigravity review needs its repository, base ref, and head commit")
	}
	if r.Checkout == nil {
		return errors.New("cordon: an Antigravity review needs the copy of its checkout")
	}
	if r.Home == (AntigravityHome{}) {
		return errors.New("cordon: an Antigravity review needs its sign-in's home")
	}
	if r.Model == "" || !runnerio.LaunchOptionValue(r.Model) ||
		domain.LineageGroupOf(domain.HarnessClientAntigravityCLI, r.Model) != domain.LineageGroupGoogle {
		return fmt.Errorf("cordon: an Antigravity review runs only a Google model, not %q", r.Model)
	}
	if len(r.Instructions) == 0 || !utf8.Valid(r.Instructions) {
		return errors.New("cordon: an Antigravity review needs UTF-8 instructions")
	}
	if len(r.Prompt) == 0 || len(r.Prompt) > maxAntigravityPrompt || !utf8.Valid(r.Prompt) || bytes.IndexByte(r.Prompt, 0) >= 0 {
		return fmt.Errorf("cordon: an Antigravity review needs a UTF-8 prompt of at most %d bytes", maxAntigravityPrompt)
	}
	return validateInputs(r.Inputs, r.InputBlobs)
}
