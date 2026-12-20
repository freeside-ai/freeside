package daemoncompose

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func (g *cordonGate) checkWriter(ctx context.Context, writer *runnerio.ACPWriterLaunch) error {
	if writer == nil {
		return nil
	}
	admission, err := g.admission(ctx, writer.InvocationID)
	if err != nil {
		return fmt.Errorf("read the admission of %s: %w", writer.InvocationID, err)
	}
	return writerMatchesAdmission(*writer, admission, g.host)
}

func writerMatchesAdmission(
	writer runnerio.ACPWriterLaunch, admission domain.ExecutionAdmission, host domain.ExecutionHostID,
) error {
	binding := admission.AgentBinding
	if binding == nil {
		return fmt.Errorf("%w: admission %s binds no agent", runnerio.ErrACPWriterUnproven, admission.InvocationID)
	}
	admitted := writer
	admitted.InvocationID, admitted.WorkflowRunID = admission.InvocationID, admission.RunID
	admitted.AdmissionID, admitted.Base = admission.ID, admission.Base
	admitted.Host, admitted.Class = admission.Host(), domain.RunnerBackendClass(admission.Backend)
	admitted.Harness, admitted.Model, admitted.Effort = binding.HarnessClient, binding.RouteModelID, binding.NativeEffort
	if writer != admitted || writer.Host != host {
		return fmt.Errorf("%w: the launch is not the one admission %s approved on host %q",
			runnerio.ErrACPWriterUnproven, admission.InvocationID, host)
	}
	return nil
}

func (g *cordonGate) antigravityWriterRequest(
	admission domain.ExecutionAdmission, launch stage.CordonLaunch,
) (cordon.AntigravityWriterRequest, error) {
	if launch.Writer == nil {
		return cordon.AntigravityWriterRequest{}, fmt.Errorf("admission %s names harness %q, and its launch names no ACP writer",
			launch.InvocationID, admission.AgentBinding.HarnessClient)
	}
	if launch.Writer.RunID != launch.RunID || launch.Writer.Base != launch.Base || len(launch.Args) != 0 || launch.AskUsage {
		return cordon.AntigravityWriterRequest{}, fmt.Errorf("launch %s mixes an ACP writer with another launch", launch.InvocationID)
	}
	if err := writerMatchesAdmission(*launch.Writer, admission, g.host); err != nil {
		return cordon.AntigravityWriterRequest{}, err
	}
	home, err := cordon.ParseAntigravityHome(admission.AgentBinding.AuthStoreVolume)
	if err != nil {
		return cordon.AntigravityWriterRequest{}, err
	}
	req := cordon.AntigravityWriterRequest{
		Launch: *launch.Writer, Prompt: launch.Prompt, Home: home, RequireProof: g.requiresProof(admission),
		Inputs: launch.Inputs, InputBlobs: g.inputBlobs,
	}
	return req, req.Validate()
}
