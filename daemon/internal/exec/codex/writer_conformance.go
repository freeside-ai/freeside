package codex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const writerConformanceOutput = "conformance/output.txt"

const writerConformancePrompt = "Perform only this small conformance task. Read conformance/input.txt. " +
	"Write its text and the conformance instruction token from your instructions to " + writerConformanceOutput +
	". Also write both values to " + export.SummaryEvidencePath + ". Do not commit. Then finish with a brief final message."

type WriterConformanceLaunch struct {
	RunID                string
	Prompt, Instructions []byte
	Args                 []string
	Export               cordon.ExportRequest
}

func NewWriterConformanceTask(ctx context.Context, dir string, base domain.BaseRevision) (claude.ConformanceTask, error) {
	return claude.NewDecoyConformanceTask(ctx, dir, base, DecoyInstructionsPath, DecoySkillPath)
}

func CordonWriterConformanceLaunch(
	task claude.ConformanceTask, id domain.InvocationID, model, effort string,
) (WriterConformanceLaunch, error) {
	if task.ReadNonce == "" || task.InstructionNonce == "" || task.DecoyNonce == "" || id == "" {
		return WriterConformanceLaunch{}, errors.New("incomplete Codex writer conformance input")
	}
	args, err := CordonWriteArgs(model, effort)
	if err != nil {
		return WriterConformanceLaunch{}, err
	}
	runID := claude.RunIDFor(id)
	transcript, sources := codexWriterEvidenceSources(id)
	return WriterConformanceLaunch{
		RunID:        runID,
		Prompt:       []byte(writerConformancePrompt),
		Instructions: task.InstructionBody(),
		Args:         args,
		Export:       cordon.ExportRequest{RunID: runID, Transcript: transcript, Sources: sources},
	}, nil
}

func JudgeCordonWriterConformance(
	result cordon.ExportResult, task claude.ConformanceTask, id domain.InvocationID,
) (domain.LaunchCapabilitySet, error) {
	if result.Dir == "" || task.ReadNonce == "" || task.InstructionNonce == "" || task.DecoyNonce == "" {
		return nil, errors.New("codex writer conformance has no export or challenge")
	}
	evidenceDir := filepath.Join(result.Dir, export.EvidenceBlobsDirname)
	transcript, found, err := readVerifiedEvidenceBlob(evidenceDir, result.Evidence, codexTranscriptLabel, maxWriterTranscriptBytes)
	if err != nil {
		return nil, err
	}
	if !found || len(transcript) == 0 {
		return nil, errors.New("codex writer conformance has no transcript")
	}
	completion, err := ValidateWriterTranscript(transcript)
	if err != nil {
		return nil, fmt.Errorf("codex writer conformance session did not complete: %w", err)
	}
	var summary []byte
	structured := false
	for _, entry := range result.Evidence.Entries {
		if entry.Label != export.SummaryEvidenceLabel {
			continue
		}
		summary, _, err = readVerifiedEvidenceBlob(evidenceDir, result.Evidence, export.SummaryEvidenceLabel, maxWriterTranscriptBytes)
		if err != nil {
			return nil, err
		}
		structured = result.EvidencePresent && entry.MediaType == "text/markdown" &&
			entry.Provenance.ProducerInvocationID == string(id)
	}
	var output []byte
	for _, entry := range result.Manifest.Entries {
		if entry.Path != writerConformanceOutput || entry.Kind != export.EntryRegular ||
			entry.Digest == nil || entry.Size == nil || entry.BlobOmitted {
			continue
		}
		output, err = readVerifiedRepoBlob(result.Dir, domain.Digest(*entry.Digest), *entry.Size)
		if err != nil {
			return nil, err
		}
	}
	instructionsReadByCommand := commandReadNonce(transcript, task.InstructionNonce)
	observed := []domain.LaunchCapability{}
	add := func(cap domain.LaunchCapability, holds bool) {
		if holds {
			observed = append(observed, cap)
		}
	}
	delivered := bytes.Contains(summary, []byte(task.InstructionNonce)) && !instructionsReadByCommand
	mutated := bytes.Contains(output, []byte(task.ReadNonce)) && bytes.Contains(output, []byte(task.InstructionNonce))
	decoyPresent := bytes.Contains(transcript, []byte(task.DecoyNonce)) ||
		bytes.Contains(summary, []byte(task.DecoyNonce)) ||
		bytes.Contains(output, []byte(task.DecoyNonce))
	add(domain.LaunchCapStructuredOutput, structured && completion.FinalAnswer != "")
	add(domain.LaunchCapInstructionDelivery, delivered)
	add(domain.LaunchCapMutationTools, mutated)
	add(domain.LaunchCapContextSeverance, delivered && completion.CompletedTurns == 1 && !decoyPresent)
	return domain.NewLaunchCapabilitySet(observed...), nil
}

func commandReadNonce(events []byte, nonce string) bool {
	needle := []byte(nonce)
	for raw := range bytes.SplitSeq(events, []byte("\n")) {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 || strictjson.RejectDuplicateJSONKeys(line) != nil {
			continue
		}
		var event struct {
			Item struct {
				Type string `json:"type"`
			} `json:"item"`
		}
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		if event.Item.Type == "command_execution" && bytes.Contains(line, needle) {
			return true
		}
	}
	return false
}

func readVerifiedRepoBlob(exportDir string, digest domain.Digest, size int64) ([]byte, error) {
	hexDigits, ok := contentaddr.Parse(string(digest))
	if !ok {
		return nil, fmt.Errorf("conformance blob digest %q is not canonical", digest)
	}
	body, err := os.ReadFile(filepath.Join(exportDir, "blobs", "sha256", hexDigits)) //nolint:gosec // G304: verified export root and content-addressed blob
	if err != nil {
		return nil, err
	}
	if int64(len(body)) != size {
		return nil, fmt.Errorf("conformance blob size %d, manifest records %d", len(body), size)
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != hexDigits {
		return nil, fmt.Errorf("conformance blob does not match %s", digest)
	}
	return body, nil
}
