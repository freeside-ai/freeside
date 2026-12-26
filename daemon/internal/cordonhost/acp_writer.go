package cordonhost

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
)

func (c *Client) AntigravityWriter(ctx context.Context, req cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
	if err := req.Validate(); err != nil {
		return cordon.LaunchResult{}, err
	}
	launch := req.Launch
	c.starting.Add(1)
	defer c.starting.Add(-1)
	inputs, err := c.stageInputs(ctx, launch.RunID, req.Inputs, req.InputBlobs)
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	defer func() { _ = os.RemoveAll(inputs) }()
	reply, err := c.start(ctx, launch.Class, req.Seeder, launch.RunID, launch.Base.Repo, launch.Base.BaseRef, launch.Base.BaseSHA,
		func(cc *clientConn, seed string) error {
			return cc.send(frame{Kind: kindAntigravityWriter, Writer: &antigravityWriterBody{
				Launch: launch, Prompt: req.Prompt, Home: req.Home.Locator(), RequireProof: req.RequireProof, Inputs: inputBodies(req.Inputs),
				ProtectedPaths: req.ProtectedPaths,
			}}, seed, inputs)
		})
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	return c.launchResult(reply, launch.RunID, &launch)
}

func (s *Server) receiveAntigravityWriter(
	r io.Reader, body *antigravityWriterBody,
) (string, cordon.AntigravityWriterRequest, *replyBody) {
	if _, err := s.serving(body.Launch.Class); err != nil {
		return "", cordon.AntigravityWriterRequest{}, refuse(err)
	}
	req, err := s.antigravityWriterRequest(body)
	if err != nil {
		return "", cordon.AntigravityWriterRequest{}, refuse(fmt.Errorf("%w: %w", ErrProtocol, err))
	}
	staged, refusal := s.stageSeedAndInputs(r, req.Launch.RunID, req.Inputs)
	if refusal != nil {
		return "", cordon.AntigravityWriterRequest{}, refusal
	}
	return staged, req, nil
}

func (s *Server) antigravityWriterRequest(body *antigravityWriterBody) (cordon.AntigravityWriterRequest, error) {
	home, err := cordon.ParseAntigravityHome(body.Home)
	if err != nil {
		return cordon.AntigravityWriterRequest{}, err
	}
	base, inputs := body.Launch.Base, inputFiles(body.Inputs)
	staged := filepath.Join(s.seedRoot, body.Launch.RunID)
	req := cordon.AntigravityWriterRequest{
		Launch: body.Launch, Prompt: body.Prompt, Home: home, RequireProof: body.RequireProof,
		ProtectedPaths: body.ProtectedPaths,
		Seeder: &stagedSeed{
			tree: filepath.Join(staged, "tree"), repository: base.Repo, baseRef: base.BaseRef, baseSHA: base.BaseSHA,
		},
		Inputs: inputs, InputBlobs: stagedInputsOf(filepath.Join(staged, stagedInputsDir), inputs),
	}
	return req, req.Validate()
}

func (s *Server) antigravityWriter(ctx context.Context, req cordon.AntigravityWriterRequest) *replyBody {
	release := s.awake.hold()
	defer release()
	runID := req.Launch.RunID
	backend, err := s.serving(req.Launch.Class)
	if err != nil {
		return refuse(err)
	}
	s.logger.Info("cordon host: Antigravity writer", "run", runID)
	res, err := backend.AntigravityWriter(ctx, req)
	if err != nil {
		s.logger.Warn("cordon host: Antigravity writer refused or blocked", "run", runID, "error", err)
		return refuse(err)
	}
	s.logger.Info("cordon host: Antigravity writer ended", "run", runID, "ended_by", res.EndedBy, "exit_code", res.ExitCode)
	return &replyBody{End: failedEnd(
		endBody{EndedBy: res.EndedBy, ExitCode: res.ExitCode, Writer: res.Writer}, res.TranscriptPath, res.StderrPath)}
}
