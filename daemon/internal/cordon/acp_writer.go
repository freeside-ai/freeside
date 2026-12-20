package cordon

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var ErrAntigravityWriterDisabled = errors.New("cordon: no launch kind runs an Antigravity writer yet")

type AntigravityWriterRequest struct {
	Launch       runnerio.ACPWriterLaunch
	Prompt       []byte
	Home         AntigravityHome
	RequireProof bool
	Seeder       Seeder
	Inputs       []runnerio.InputFile
	InputBlobs   runnerio.InputBlobSource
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
	return validateInputs(r.Inputs, r.InputBlobs)
}

func (b *Backend) AntigravityWriter(_ context.Context, req AntigravityWriterRequest) (LaunchResult, error) {
	if err := req.Validate(); err != nil {
		return LaunchResult{}, err
	}
	return LaunchResult{}, fmt.Errorf("%w: %s", ErrAntigravityWriterDisabled, req.Launch.RunID)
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

func provenWriter(l layout, want *runnerio.ACPWriterLaunch, end endRecord) (*runnerio.ACPWriterEvidence, error) {
	got, err := readWriterEvidence(l)
	if err != nil {
		return nil, err
	}
	if err := runnerio.CheckACPWriterEnd(want, got, ACPWriterEnd(end.EndedBy, end.ExitCode)); err != nil {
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
