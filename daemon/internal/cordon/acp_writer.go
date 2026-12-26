package cordon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type AntigravityWriterRequest struct {
	Launch         runnerio.ACPWriterLaunch
	Prompt         []byte
	Home           AntigravityHome
	RequireProof   bool
	Seeder         Seeder
	Inputs         []runnerio.InputFile
	InputBlobs     runnerio.InputBlobSource
	ProtectedPaths []string
}

func (r AntigravityWriterRequest) Validate() error {
	if err := r.Launch.Validate(); err != nil {
		return fmt.Errorf("cordon: %w", err)
	}
	if !plainRunID(r.Launch.RunID) {
		return fmt.Errorf("cordon: run id %q must be one plain path component", r.Launch.RunID)
	}
	if r.Home == (AntigravityHome{}) {
		return errors.New("cordon: an Antigravity writer needs its sign-in's home")
	}
	if err := r.Launch.CheckContent(r.Prompt, r.Inputs); err != nil {
		return fmt.Errorf("cordon: %w", err)
	}
	for _, pattern := range r.ProtectedPaths {
		if err := pathfold.ValidGlob(pattern); err != nil {
			return fmt.Errorf("cordon: protected path %q: %w", pattern, err)
		}
	}
	return validateInputs(r.Inputs, r.InputBlobs)
}

func (b *Backend) AntigravityWriter(ctx context.Context, req AntigravityWriterRequest) (LaunchResult, error) {
	if err := req.Validate(); err != nil {
		return LaunchResult{}, err
	}
	launch := req.Launch
	if err := b.askBeforeAntigravity(ctx, launch.Class, req.RequireProof); err != nil {
		return LaunchResult{}, err
	}
	paths := b.antigravityPaths(req.Home)
	l, err := b.claimLaunchUnder(launch.RunID, func(l layout) []byte { return paths.writerRules(b.rules, l) })
	if err != nil {
		return LaunchResult{}, err
	}
	if err := b.seed(ctx, req.Seeder, launch.Base.Repo, launch.Base.BaseRef, launch.Base.BaseSHA, l); err != nil {
		return LaunchResult{}, err
	}
	configured, err := withholdConfiguration(l)
	if err != nil {
		return LaunchResult{}, err
	}
	if err := writeWriterScope(l, launch.RunID, configured, req.ProtectedPaths); err != nil {
		return LaunchResult{}, err
	}
	if err := stageWriterInputs(ctx, l, req.Inputs, req.InputBlobs); err != nil {
		return LaunchResult{}, err
	}
	if err := stageAntigravityRelay(paths, l, req.Prompt); err != nil {
		return LaunchResult{}, err
	}
	if err := b.antigravityStartRefusal(ctx); err != nil {
		return LaunchResult{}, err
	}
	res, err := b.supervise(ctx, l, supervisorRequest{
		RunID: launch.RunID, Kind: kindAntigravityWriter,
		Repository: launch.Base.Repo, BaseRef: launch.Base.BaseRef, BaseSHA: launch.Base.BaseSHA, Writer: &launch,
		Program: supervisedProcess{
			Argv: b.programArgv(l, paths.program, antigravitySessionArgs(l.agyGemini, l.agySettings)...),
			Dir:  l.worktree,
			Env:  antigravityEnv(b.cfg, l),
		},
	}, nil)
	if err != nil {
		return LaunchResult{}, err
	}
	res.Writer, err = readWriterEvidence(l)
	return res, err
}

func stageWriterInputs(ctx context.Context, l layout, files []runnerio.InputFile, blobs runnerio.InputBlobSource) error {
	if len(files) == 0 {
		return nil
	}
	dir := filepath.Join(l.worktree, filepath.FromSlash(WriterInputFilesDir))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("cordon: create the input directory: %w", err)
	}
	staged := slices.Clone(files)
	for i := range staged {
		name, err := filepath.Rel(WriterInputFilesDir, WriterInputPath(string(staged[i].Name)))
		if err != nil {
			return err
		}
		staged[i].Name = domain.TaskAttachmentName(name)
	}
	return stageInputs(ctx, dir, staged, blobs)
}

func writeRelayResult(l layout, req supervisorRequest, endedBy EndedBy, exitCode int, result acpResultRecord) error {
	if req.Writer == nil {
		return writeACPResult(l, result)
	}
	return writeRecord(l.acpWriterResult, runnerio.ACPWriterEvidence{
		Version: runnerio.ACPWriterEvidenceVersion, Launch: *req.Writer, End: ACPWriterEnd(endedBy, exitCode),
		Relay: result.Relay, SignedOut: &result.SignedOut,
	})
}

func ACPWriterEnd(endedBy EndedBy, exitCode int) runnerio.ACPWriterEnd {
	return runnerio.ACPWriterEnd{EndedBy: runnerio.ACPWriterEndedBy(endedBy), ExitCode: exitCode}
}

func CheckExportedWriter(runID string, want *runnerio.ACPWriterLaunch, got *runnerio.ACPWriterEvidence) error {
	if err := validateExportWriter(want, runID); err != nil {
		return fmt.Errorf("%w: %w", runnerio.ErrACPWriterUnproven, err)
	}
	return runnerio.CheckACPWriterEnd(want, got, ACPWriterEnd(EndedByExited, 0))
}

type UnprovenWriterError struct {
	Evidence *runnerio.ACPWriterEvidence
	Err      error
}

func (e *UnprovenWriterError) Error() string { return e.Err.Error() }

func (e *UnprovenWriterError) Unwrap() error { return e.Err }

func CheckWriterEnd(
	want *runnerio.ACPWriterLaunch, got *runnerio.ACPWriterEvidence, endedBy EndedBy, exitCode int,
) error {
	end := ACPWriterEnd(endedBy, exitCode)
	err := runnerio.CheckACPWriterEnd(want, got, end)
	if err != nil && writersOwn(want, got) && got.End == end {
		return &UnprovenWriterError{Evidence: got, Err: err}
	}
	return err
}

func UnprovenWriterEvidence(want *runnerio.ACPWriterLaunch, err error) *runnerio.ACPWriterEvidence {
	var unproven *UnprovenWriterError
	if !errors.As(err, &unproven) || !writersOwn(want, unproven.Evidence) {
		return nil
	}
	return unproven.Evidence
}

func WriterSignedOut(want *runnerio.ACPWriterLaunch, got *runnerio.ACPWriterEvidence) bool {
	return writersOwn(want, got) && *got.SignedOut
}

func writersOwn(want *runnerio.ACPWriterLaunch, got *runnerio.ACPWriterEvidence) bool {
	return want != nil && got != nil && got.Validate() == nil && got.Launch == *want
}

type WriterExportError struct {
	Evidence *runnerio.ACPWriterEvidence
	Err      error
}

func (e *WriterExportError) Error() string { return e.Err.Error() }

func (e *WriterExportError) Unwrap() error { return e.Err }

func WriterExportEvidence(want *runnerio.ACPWriterLaunch, err error) *runnerio.ACPWriterEvidence {
	var refused *WriterExportError
	if !errors.As(err, &refused) || !writersOwn(want, refused.Evidence) {
		return nil
	}
	return refused.Evidence
}

func provenWriter(l layout, want *runnerio.ACPWriterLaunch, end endRecord) (*runnerio.ACPWriterEvidence, error) {
	got, err := readWriterEvidence(l)
	if err != nil {
		return nil, err
	}
	if err := CheckWriterEnd(want, got, end.EndedBy, end.ExitCode); err != nil {
		return nil, fmt.Errorf("cordon: %w", err)
	}
	return got, nil
}

func readWriterEvidence(l layout) (*runnerio.ACPWriterEvidence, error) {
	var got runnerio.ACPWriterEvidence
	err := readRecord(l.acpWriterResult, &got)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case errors.Is(err, errMalformedRecord):
		return nil, fmt.Errorf("%w: %w", runnerio.ErrACPWriterUnproven, err)
	case err != nil:
		return nil, err
	}
	return &got, nil
}

func validateExportWriter(writer *runnerio.ACPWriterLaunch, runID string) error {
	if writer == nil {
		return nil
	}
	if err := writer.Validate(); err != nil {
		return fmt.Errorf("cordon: %w", err)
	}
	if writer.RunID != runID {
		return fmt.Errorf("cordon: %s's export names the ACP writer launch of %s", runID, writer.RunID)
	}
	return nil
}
