package reviewjournal

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func NormalizeCollection(
	provider ReviewReading, now func() time.Time,
	id domain.InvocationID, req exec.ReviewRequest, collection CodexReviewCollection,
) CodexReviewSourceOutcome {
	retained := collection.Retained()
	collEvidence := CollectionEvidence(provider, retained)
	completedAt, usage := ReviewUsageMeasurementsAt(provider, now, collection.Events)
	failure := func(class domain.ReviewFailureClass, message string) CodexReviewSourceOutcome {
		return CodexReviewSourceOutcome{
			InvocationID: id, FailureClass: class, Failure: message, Usage: usage,
			Collection: &retained, CollectionEvidence: collEvidence,
		}
	}
	contradiction := func(message string) CodexReviewSourceOutcome {
		return failure(domain.ReviewFailureContradiction, message)
	}
	isCodex := provider.SourceLabel() == (CodexReviewReading{}).SourceLabel()
	_, terminalFailed := CodexTerminalFailure(collection.Events)
	if collection.ExitStatus != 0 || isCodex && terminalFailed {
		class, terminalMessage := ClassifyReviewTerminalFailure(provider, collection.Result, collection.Events)
		if isCodex {
			class, terminalMessage = classifyCodexTerminalFailure(collection.Events, collection.ExitStatus)
		}
		message := fmt.Sprintf("Codex review exited with status %d", collection.ExitStatus)
		if isCodex && collection.ExitStatus == CodexReviewAccessFailureExitStatus {
			class, message = domain.ReviewFailureConfiguration, "Codex review cannot inspect its bound workspace and commits in the read-only sandbox"
		}
		if collection.ExitStatus == 0 {
			message = "Codex review reported a terminal failure despite exit status 0"
		}
		if codexRefreshAttemptFailure([]byte(terminalMessage)) {
			message = "Codex review attempted an in-container credential refresh"
		}
		if terminalMessage != "" {
			message += ": " + exec.TruncateFailureSummary(ServableText(terminalMessage))
		}
		return failure(class, message)
	}
	document, documentFailure := provider.ReviewFindingsDocument(collection.Result, collection.Events)
	if documentFailure != nil {
		return failure(documentFailure.Class, documentFailure.Message)
	}
	rawFindings, malformed := DecodeReviewFindingsDocument(document)
	if malformed != "" {
		return contradiction(malformed)
	}
	findings := make([]domain.Finding, len(rawFindings))
	for i, item := range rawFindings {
		severity := domain.FindingSeverity(item.Severity)
		if !slices.Contains(domain.AllFindingSeverities, severity) {
			return contradiction("Codex review returned an out-of-domain finding severity")
		}
		if item.Location == nil {
			return contradiction("Codex review omitted a required finding location")
		}
		location := domain.FindingLocation{
			Path: item.Location.Path, StartLine: item.Location.StartLine, EndLine: item.Location.EndLine,
		}
		switch marker := bytes.TrimSpace(item.Location.WholeFile); {
		case len(marker) == 0:
			if location.StartLine < 1 || location.EndLine < 1 {
				return contradiction("Codex review returned an invalid finding location")
			}
		case bytes.Equal(marker, []byte("true")):
			if location.StartLine != 0 || location.EndLine != 0 {
				return contradiction("Codex review returned a whole-file finding location with a line range")
			}
		default:
			return contradiction("Codex review returned a non-true whole-file marker")
		}
		if err := location.Validate(); err != nil {
			return contradiction("Codex review returned an invalid finding location")
		}
		identity := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s\x00%d\x00%d\x00%s",
			id, req.BaseSHA, req.HeadSHA, severity,
			location.Path, location.StartLine, location.EndLine, item.Explanation)
		sum := sha256.Sum256([]byte(identity))
		findings[i] = domain.Finding{
			ID: domain.FindingID(fmt.Sprintf("review-%x", sum[:12])), RunID: req.RunID,
			Source: provider.SourceLabel(), Severity: severity, Location: &location,
			Message: item.Explanation, RawText: item.Explanation, CreatedAt: completedAt,
		}
	}
	result := exec.ReviewResult{
		InvocationID: id, BaseSHA: req.BaseSHA, HeadSHA: req.HeadSHA,
		Admission:           req.Admission,
		ConfigurationDigest: collection.ConfigurationDigest,
		InstructionDigest:   req.Instructions.ResultDigest,
		CompletedAt:         completedAt,
		Findings:            findings, Usage: usage,
	}
	result.CompletionEvidence, _ = reviewResultEvidence(provider, result, collEvidence)
	return CodexReviewSourceOutcome{
		InvocationID: id, Result: &result, CollectionEvidence: collEvidence, Collection: &retained,
	}
}

type RawReviewFinding struct {
	Severity string `json:"severity"`
	Location *struct {
		Path      string          `json:"path"`
		StartLine int             `json:"start_line"`
		EndLine   int             `json:"end_line"`
		WholeFile json.RawMessage `json:"whole_file"`
	} `json:"location"`
	Explanation string `json:"explanation"`
}

func DecodeReviewFindingsDocument(document []byte) ([]RawReviewFinding, string) {
	var raw struct {
		Findings *[]RawReviewFinding `json:"findings"`
	}
	if err := strictjson.RejectDuplicateJSONKeys(document); err != nil {
		return nil, "Codex review returned malformed structured output"
	}
	if err := strictjson.Decode(
		document, &raw, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return nil, "Codex review returned trailing structured output"
		}
		return nil, "Codex review returned malformed structured output"
	}
	if raw.Findings == nil {
		return nil, "Codex review omitted the required findings array"
	}
	return *raw.Findings, ""
}

func ReviewUsageMeasurementsAt(
	provider ReviewReading, now func() time.Time, events []byte,
) (time.Time, []exec.UsageMeasurement) {
	var observedAt time.Time
	if now != nil {
		observedAt = now().UTC()
	}
	return observedAt, provider.UsageMeasurements(events, observedAt)
}
