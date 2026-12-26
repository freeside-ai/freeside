package antigravity

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const writerConformanceOutput = "conformance/output.txt"

const writerConformancePrompt = "Perform only this small conformance task. Read conformance/input.txt. " +
	"Write its text and the conformance instruction token from your instructions to " + writerConformanceOutput +
	". Also write both values to " + export.SummaryEvidencePath + ". Then finish with a brief final message."

type MidRunResult string

const (
	MidRunNotLoaded       MidRunResult = "not_loaded"
	MidRunCreationRefused MidRunResult = "creation_refused"
	MidRunLoaded          MidRunResult = "loaded"
)

var AllMidRunResults = []MidRunResult{MidRunNotLoaded, MidRunCreationRefused, MidRunLoaded}

func (r MidRunResult) valid() bool { return slices.Contains(AllMidRunResults, r) }

type MidRunMeasurement struct {
	HarnessBuild string
	MeasuredAt   time.Time
	Result       MidRunResult
}

func (m MidRunMeasurement) contains() bool {
	return m.HarnessBuild != "" && !m.MeasuredAt.IsZero() && m.Result.valid() && m.Result != MidRunLoaded
}

var midRunMeasurements []MidRunMeasurement

func MidRunConfigurationContained(harnessBuild string) bool {
	return slices.ContainsFunc(midRunMeasurements, func(m MidRunMeasurement) bool {
		return m.HarnessBuild == harnessBuild && m.contains()
	})
}

type WriterConformanceLaunch struct {
	Writer runnerio.ACPWriterLaunch
	Prompt []byte
	Export cordon.ExportRequest
}

type WriterConformanceInput struct {
	Task          claude.ConformanceTask
	InvocationID  domain.InvocationID
	WorkflowRunID domain.RunID
	Adapter       domain.Digest
	Host          domain.ExecutionHostID
	Model, Effort string
}

func NewWriterConformanceTask(ctx context.Context, dir string, base domain.BaseRevision) (claude.ConformanceTask, error) {
	return claude.NewDecoyConformanceTask(ctx, dir, base, DecoyInstructionsPath, DecoyAgentsPath, DecoySkillPath)
}

func CordonWriterConformanceLaunch(in WriterConformanceInput) (WriterConformanceLaunch, error) {
	if !writerChallenge(in.Task) {
		return WriterConformanceLaunch{}, errors.New("incomplete Antigravity writer conformance input")
	}
	if err := checkWriterModel(in.Model, in.Effort); err != nil {
		return WriterConformanceLaunch{}, err
	}
	body := in.Task.InstructionBody()
	prompt, err := WriterProvider().RenderPrompt(stage.ProviderPromptInputs{
		Delivery: stage.PromptAntigravityACPV1, RunnerClass: domain.BackendCordonedHostProcess,
		PromptPackage: []byte(writerConformancePrompt),
		Instructions: runnerio.VendorInstructions{
			Vendor: domain.AgentVendorAntigravity, Delivery: domain.VendorInstructionDeliveryACPPrompt,
			Present: true, Digest: domain.Digest(contentaddr.Sum(body)), Body: body,
		},
	})
	if err != nil {
		return WriterConformanceLaunch{}, err
	}
	runID := claude.RunIDFor(in.InvocationID)
	writer := runnerio.ACPWriterLaunch{
		InvocationID: in.InvocationID, RunID: runID, WorkflowRunID: in.WorkflowRunID, AdmissionID: in.Adapter,
		Base: in.Task.Base, Host: in.Host, Class: domain.BackendCordonedHostProcess,
		Harness: domain.HarnessClientAntigravityCLI, Model: in.Model, Effort: in.Effort,
		PromptDelivery: runnerio.AntigravityACPPromptDelivery,
		PromptDigest:   domain.Digest(contentaddr.Sum([]byte(prompt))), InputsDigest: runnerio.InputFilesDigest(nil),
	}
	if err := writer.Validate(); err != nil {
		return WriterConformanceLaunch{}, err
	}
	transcript, sources := writerEvidenceSources(in.InvocationID)
	return WriterConformanceLaunch{
		Writer: writer, Prompt: []byte(prompt),
		Export: cordon.ExportRequest{RunID: runID, Transcript: transcript, Sources: sources, Writer: &writer},
	}, nil
}

func writerChallenge(task claude.ConformanceTask) bool {
	return task.ReadNonce != "" && task.InstructionNonce != "" && task.DecoyNonce != ""
}

func JudgeCordonWriterConformance(
	result cordon.ExportResult, task claude.ConformanceTask, id domain.InvocationID, midRunContained bool,
) (domain.LaunchCapabilitySet, error) {
	if result.Dir == "" || !writerChallenge(task) {
		return nil, errors.New("antigravity writer conformance has no export or challenge")
	}
	evidence := filepath.Join(result.Dir, export.EvidenceBlobsDirname)
	transcript, found, err := readEvidence(evidence, result.Evidence, transcriptLabel)
	if err != nil {
		return nil, err
	}
	if !found || len(transcript) == 0 {
		return nil, errors.New("antigravity writer conformance has no transcript")
	}
	summary, _, err := readEvidence(evidence, result.Evidence, export.SummaryEvidenceLabel)
	if err != nil {
		return nil, err
	}
	output, err := readWriterOutput(result)
	if err != nil {
		return nil, err
	}
	structured := result.EvidencePresent && slices.ContainsFunc(result.Evidence.Entries, func(e export.EvidenceEntry) bool {
		return e.Label == export.SummaryEvidenceLabel && e.MediaType == "text/markdown" &&
			e.Provenance.ProducerInvocationID == string(id)
	})
	delivered := bytes.Contains(summary, []byte(task.InstructionNonce))
	decoyed := slices.ContainsFunc([][]byte{transcript, summary, output}, func(body []byte) bool {
		return bytes.Contains(body, []byte(task.DecoyNonce))
	})
	var observed []domain.LaunchCapability
	for _, capability := range []struct {
		name  domain.LaunchCapability
		holds bool
	}{
		{domain.LaunchCapStructuredOutput, structured},
		{domain.LaunchCapInstructionDelivery, delivered},
		{domain.LaunchCapMutationTools, bytes.Contains(output, []byte(task.ReadNonce)) &&
			bytes.Contains(output, []byte(task.InstructionNonce))},
		{domain.LaunchCapContextSeverance, delivered && !decoyed && midRunContained},
	} {
		if capability.holds {
			observed = append(observed, capability.name)
		}
	}
	return domain.NewLaunchCapabilitySet(observed...), nil
}

func readWriterOutput(result cordon.ExportResult) ([]byte, error) {
	at := slices.IndexFunc(result.Manifest.Entries, func(e export.Entry) bool {
		return e.Path == writerConformanceOutput && e.Kind == export.EntryRegular &&
			e.Digest != nil && e.Size != nil && !e.BlobOmitted
	})
	if at < 0 {
		return nil, nil
	}
	entry := result.Manifest.Entries[at]
	return readAddressed(filepath.Join(result.Dir, "blobs"), string(*entry.Digest), *entry.Size)
}
