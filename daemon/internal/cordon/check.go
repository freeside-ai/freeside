package cordon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type CheckRequest struct {
	Class          domain.RunnerBackendClass
	RunID          string
	Repository     string
	BaseRef        string
	BaseSHA        string
	Argv           []string
	MaxOutputBytes int64
	RequireProof   bool
	Seeder         Seeder
}

type CheckResult struct {
	ExitCode  int
	EndedBy   EndedBy
	Output    []byte
	Truncated bool
	Reason    string
}

type CheckRecoverRequest struct {
	RunID          string
	MaxOutputBytes int64
}

func (b *Backend) Check(ctx context.Context, req CheckRequest) (CheckResult, error) {
	if err := req.validate(); err != nil {
		return CheckResult{}, err
	}
	if err := b.classRefusal(req.Class); err != nil {
		return CheckResult{}, err
	}
	if err := b.approvalRefusal(req.Class); err != nil {
		return CheckResult{}, err
	}
	if err := b.askBeforeJob(ctx, req.RequireProof); err != nil {
		return CheckResult{}, err
	}
	l, err := b.claimLaunch(req.RunID)
	if err != nil {
		return CheckResult{}, err
	}
	if err := b.seed(ctx, req.Seeder, req.Repository, req.BaseRef, req.BaseSHA, l); err != nil {
		return CheckResult{}, err
	}
	if err := b.startRefusal(ctx); err != nil {
		return CheckResult{}, err
	}
	sim, simEnv := b.simulatorPart(req.RunID)
	res, err := b.supervise(ctx, l, supervisorRequest{
		RunID: req.RunID, Kind: kindCheck, Simulator: sim,
		Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.BaseSHA,
		Program: supervisedProcess{
			Argv: b.programArgv(l, req.Argv[0], req.Argv[1:]...),
			Dir:  l.worktree,
			Env:  append(launchEnv(b.cfg, l), simEnv...),
		},
	}, nil)
	if err != nil {
		return CheckResult{}, err
	}
	return checkResultFor(l, endRecord{EndedBy: res.EndedBy, ExitCode: res.ExitCode}, "", req.MaxOutputBytes)
}

func (r CheckRequest) validate() error {
	if !r.Class.RunsUnderCordon() {
		return fmt.Errorf("cordon: runner class %q doesn't run under the cordon", r.Class)
	}
	if !plainRunID(r.RunID) {
		return fmt.Errorf("cordon: run id %q must be one plain path component", r.RunID)
	}
	if r.Repository == "" || r.BaseRef == "" || r.BaseSHA == "" {
		return errors.New("cordon: a check needs its repository, base ref, and base commit")
	}
	if len(r.Argv) == 0 || r.Argv[0] == "" {
		return errors.New("cordon: a check needs a command")
	}
	for _, arg := range r.Argv {
		if strings.ContainsRune(arg, 0) {
			return errors.New("cordon: a check's command holds a NUL byte")
		}
	}
	if r.MaxOutputBytes <= 0 {
		return errors.New("cordon: a check needs a positive output bound")
	}
	return nil
}

func (b *Backend) RecoverCheck(ctx context.Context, req CheckRecoverRequest) (CheckResult, error) {
	if err := b.attached(); err != nil {
		return CheckResult{}, err
	}
	if req.MaxOutputBytes <= 0 {
		return CheckResult{}, errors.New("cordon: a check needs a positive output bound")
	}
	l, err := b.existingRun(ctx, req.RunID)
	if err != nil {
		return CheckResult{}, err
	}
	meta, err := readLaunchMeta(l, req.RunID)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return CheckResult{}, err
	case meta.Kind != kindCheck:
		return CheckResult{}, fmt.Errorf("cordon: %s is a %s launch, not a check", req.RunID, meta.Kind)
	}
	end, reason, err := b.awaitEnd(ctx, l, req.RunID)
	if err != nil {
		return CheckResult{}, err
	}
	if meta.Kind == "" && end.Kind != "" && end.Kind != kindCheck {
		return CheckResult{}, fmt.Errorf("cordon: %s is a %s launch, not a check", req.RunID, end.Kind)
	}
	return checkResultFor(l, end, reason, req.MaxOutputBytes)
}

func checkResultFor(l layout, end endRecord, reason string, maxBytes int64) (CheckResult, error) {
	res := CheckResult{ExitCode: end.ExitCode, EndedBy: end.EndedBy}
	if end.EndedBy == EndedByLost {
		res.Reason = lostReason(reason)
	}
	var err error
	res.Output, res.Truncated, err = readTail(l.transcript, maxBytes)
	return res, err
}

func readTail(path string, maxBytes int64) ([]byte, bool, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the transcript in the launch's own control directory
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("cordon: open the check's output: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("cordon: inspect the check's output: %w", err)
	}
	truncated := info.Size() > maxBytes
	if truncated {
		if _, err := f.Seek(-maxBytes, io.SeekEnd); err != nil {
			return nil, false, fmt.Errorf("cordon: seek the check's output: %w", err)
		}
	}
	body, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, false, fmt.Errorf("cordon: read the check's output: %w", err)
	}
	return body, truncated, nil
}
