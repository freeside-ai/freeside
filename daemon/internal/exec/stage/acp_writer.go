package stage

import (
	"bytes"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func (i intent) validateACPPairing() error {
	parts := []struct {
		name string
		acp  bool
	}{
		{"prompt delivery", i.PromptDelivery == PromptAntigravityACPV1},
		{"instruction delivery", i.Instructions.Delivery == domain.VendorInstructionDeliveryACPPrompt},
		{"instruction vendor", i.Instructions.Vendor == domain.AgentVendorAntigravity},
		{"harness", i.Harness == domain.HarnessClientAntigravityCLI},
	}
	for _, part := range parts[1:] {
		if part.acp != parts[0].acp {
			return fmt.Errorf("driver intent %q pairs prompt delivery %q with another %s",
				i.InvocationID, i.PromptDelivery, part.name)
		}
	}
	if parts[0].acp && i.Spec.BackendClass != domain.BackendCordonedHostProcess {
		return fmt.Errorf("driver intent %q gives an ACP writer runner class %q", i.InvocationID, i.Spec.BackendClass)
	}
	return nil
}

func acpWriterLaunch(in intent) (*runnerio.ACPWriterLaunch, error) {
	if err := in.validateACPPairing(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	if in.PromptDelivery != PromptAntigravityACPV1 {
		return nil, nil
	}
	inputs := InputFilesFor(in.Spec)
	launch := runnerio.ACPWriterLaunch{
		InvocationID: in.InvocationID, RunID: in.RunID, WorkflowRunID: in.Spec.RunID,
		AdmissionID: in.Spec.AdmissionID, Base: in.Spec.Base,
		Host: cordonHost(in.Spec), Class: in.Spec.BackendClass, Harness: in.Harness,
		Model: in.Spec.RouteModelID, Effort: in.Spec.NativeEffort,
		PromptDelivery: string(in.PromptDelivery),
		PromptDigest:   domain.Digest(contentaddr.Sum([]byte(in.Prompt))),
		InputsDigest:   runnerio.InputFilesDigest(inputs),
	}
	if err := launch.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	if err := launch.CheckContent([]byte(in.Prompt), inputs); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	if !bytes.Contains([]byte(in.Prompt), in.Instructions.Body) {
		return nil, fmt.Errorf("%w: the ACP prompt omits the admitted instructions", ErrUnsupportedStart)
	}
	return &launch, nil
}

func refuseUnprovenWriter(want *runnerio.ACPWriterLaunch, end CordonEnd) *CordonExportRefusal {
	if end.EndedBy != CordonEndedByExited && end.EndedBy != CordonEndedByStalled {
		return nil
	}
	err := runnerio.CheckACPWriterEnd(want, end.Writer, runnerio.ACPWriterEnd{
		EndedBy: runnerio.ACPWriterEndedBy(end.EndedBy), ExitCode: end.ExitCode,
	})
	if err == nil {
		return nil
	}
	return &CordonExportRefusal{Reason: "the returned ACP result does not prove the approved launch completed", Err: err}
}
