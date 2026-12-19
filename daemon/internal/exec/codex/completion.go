package codex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const maxWriterTranscriptBytes = 100 << 20

var (
	ErrIncompleteWriterTranscript  = errors.New("codex writer transcript does not prove a completed turn and final answer")
	ErrConflictingWriterTranscript = errors.New("codex writer transcript contains conflicting or malformed events")
	ErrFailedWriterTurn            = errors.New("codex writer transcript reports a failed turn")
	ErrExactResumeUnsupported      = errors.New("codex cordoned writer supports only fresh ephemeral launches; exact resume is unsupported")
)

type WriterCompletion struct {
	ThreadID       string
	CompletedTurns int
	FinalAnswer    string
}

func WriterFinalAnswer(events []byte) (string, error) {
	completion, err := ValidateWriterTranscript(events)
	if err != nil {
		return "", err
	}
	return completion.FinalAnswer, nil
}

func ValidateWriterTranscript(events []byte) (WriterCompletion, error) {
	if len(events) == 0 {
		return WriterCompletion{}, fmt.Errorf("%w: transcript is empty", ErrIncompleteWriterTranscript)
	}
	if int64(len(events)) > maxWriterTranscriptBytes {
		return WriterCompletion{}, fmt.Errorf("%w: transcript is %d bytes, limit %d",
			ErrConflictingWriterTranscript, len(events), maxWriterTranscriptBytes)
	}
	if !utf8.Valid(events) {
		return WriterCompletion{}, fmt.Errorf("%w: transcript is not valid UTF-8", ErrConflictingWriterTranscript)
	}

	var (
		threadID        string
		threadCount     int
		turnOpen        bool
		openTurnID      string
		completedTurns  int
		turnFinalAnswer string
		finalAnswer     string
	)
	lineNumber := 0
	for raw := range bytes.SplitSeq(events, []byte("\n")) {
		lineNumber++
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		if err := strictjson.RejectDuplicateJSONKeys(line); err != nil {
			return WriterCompletion{}, fmt.Errorf("%w: line %d: %w", ErrConflictingWriterTranscript, lineNumber, err)
		}
		var event struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
			TurnID   string `json:"turn_id"`
			Item     *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			return WriterCompletion{}, fmt.Errorf("%w: line %d: %w", ErrConflictingWriterTranscript, lineNumber, err)
		}
		if event.Type == "" {
			return WriterCompletion{}, fmt.Errorf("%w: line %d has no event type", ErrConflictingWriterTranscript, lineNumber)
		}
		if event.ThreadID != "" && threadID != "" && event.ThreadID != threadID {
			return WriterCompletion{}, fmt.Errorf("%w: line %d names thread %q, expected %q",
				ErrConflictingWriterTranscript, lineNumber, event.ThreadID, threadID)
		}
		switch event.Type {
		case "thread.started":
			if event.ThreadID == "" {
				return WriterCompletion{}, fmt.Errorf("%w: line %d thread.started omits thread_id",
					ErrConflictingWriterTranscript, lineNumber)
			}
			threadCount++
			if threadCount > 1 {
				return WriterCompletion{}, fmt.Errorf("%w: line %d starts a second thread",
					ErrConflictingWriterTranscript, lineNumber)
			}
			threadID = event.ThreadID
		case "turn.started":
			if threadID == "" {
				return WriterCompletion{}, fmt.Errorf("%w: line %d starts a turn before thread.started",
					ErrConflictingWriterTranscript, lineNumber)
			}
			if turnOpen {
				return WriterCompletion{}, fmt.Errorf("%w: line %d starts a turn while another is open",
					ErrConflictingWriterTranscript, lineNumber)
			}
			turnOpen = true
			openTurnID = event.TurnID
			turnFinalAnswer = ""
		case "turn.completed":
			if !turnOpen {
				return WriterCompletion{}, fmt.Errorf("%w: line %d completes a turn without a matching turn.started",
					ErrConflictingWriterTranscript, lineNumber)
			}
			if openTurnID != "" && event.TurnID != "" && event.TurnID != openTurnID {
				return WriterCompletion{}, fmt.Errorf("%w: line %d completes turn %q, open turn is %q",
					ErrConflictingWriterTranscript, lineNumber, event.TurnID, openTurnID)
			}
			turnOpen = false
			openTurnID = ""
			completedTurns++
			finalAnswer = turnFinalAnswer
		case "turn.failed":
			detail := ""
			if event.Error != nil && event.Error.Message != "" {
				detail = ": " + event.Error.Message
			}
			return WriterCompletion{}, fmt.Errorf("%w: line %d reports turn.failed%s",
				ErrFailedWriterTurn, lineNumber, detail)
		case "error":
			detail := event.Message
			if detail == "" && event.Error != nil {
				detail = event.Error.Message
			}
			if detail != "" {
				detail = ": " + detail
			}
			return WriterCompletion{}, fmt.Errorf("%w: line %d reports error%s",
				ErrFailedWriterTurn, lineNumber, detail)
		case "item.completed":
			if !turnOpen {
				return WriterCompletion{}, fmt.Errorf("%w: line %d completes an item outside an open turn",
					ErrConflictingWriterTranscript, lineNumber)
			}
			if event.Item != nil && event.Item.Type == "agent_message" && strings.TrimSpace(event.Item.Text) != "" {
				turnFinalAnswer = event.Item.Text
			}
		default:
			if strings.HasPrefix(event.Type, "item.") && !turnOpen {
				return WriterCompletion{}, fmt.Errorf("%w: line %d reports %s outside an open turn",
					ErrConflictingWriterTranscript, lineNumber, event.Type)
			}
		}
	}
	if threadCount != 1 || threadID == "" {
		return WriterCompletion{}, fmt.Errorf("%w: missing thread.started", ErrIncompleteWriterTranscript)
	}
	if turnOpen {
		return WriterCompletion{}, fmt.Errorf("%w: turn never completed", ErrIncompleteWriterTranscript)
	}
	if completedTurns == 0 {
		return WriterCompletion{}, fmt.Errorf("%w: no completed turn", ErrIncompleteWriterTranscript)
	}
	if strings.TrimSpace(finalAnswer) == "" {
		return WriterCompletion{}, fmt.Errorf("%w: completed turn has no final agent message", ErrIncompleteWriterTranscript)
	}
	return WriterCompletion{
		ThreadID:       threadID,
		CompletedTurns: completedTurns,
		FinalAnswer:    finalAnswer,
	}, nil
}

func ExtractWriterUsage(events []byte, observedAt time.Time) []exec.UsageMeasurement {
	at := observedAt.UTC()
	totals := map[string]int64{}
	order := []string{"input_tokens", "cached_input_tokens", "output_tokens"}
	seen := map[string]bool{}
	for raw := range bytes.SplitSeq(events, []byte("\n")) {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 || strictjson.RejectDuplicateJSONKeys(line) != nil {
			continue
		}
		var event struct {
			Type  string `json:"type"`
			Usage *struct {
				InputTokens       *int64 `json:"input_tokens"`
				CachedInputTokens *int64 `json:"cached_input_tokens"`
				OutputTokens      *int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := strictjson.DecodeAllowingUnknownFields(
			line, &event, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
		); err != nil || event.Type != "turn.completed" || event.Usage == nil {
			continue
		}
		metrics := []struct {
			name     string
			quantity *int64
		}{
			{"input_tokens", event.Usage.InputTokens},
			{"cached_input_tokens", event.Usage.CachedInputTokens},
			{"output_tokens", event.Usage.OutputTokens},
		}
		validTurn := true
		for _, m := range metrics {
			if m.quantity != nil && *m.quantity < 0 {
				validTurn = false
				break
			}
		}
		if !validTurn {
			continue
		}
		for _, m := range metrics {
			if m.quantity == nil {
				continue
			}
			totals[m.name] += *m.quantity
			seen[m.name] = true
		}
	}
	var measurements []exec.UsageMeasurement
	for _, name := range order {
		if !seen[name] {
			continue
		}
		measurements = append(measurements, exec.UsageMeasurement{
			Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementReportedUsage,
			Metric: name, Unit: "tokens", Quantity: totals[name],
			Sequence: 1, ObservedAt: at,
		})
	}
	if len(measurements) == 0 {
		return nil
	}
	return measurements
}

func readVerifiedEvidenceBlob(
	evidenceDir string, evidence export.EvidenceManifest, label string, limit int64,
) ([]byte, bool, error) {
	at := slices.IndexFunc(evidence.Entries, func(e export.EvidenceEntry) bool { return e.Label == label })
	if at < 0 {
		return nil, false, nil
	}
	entry := evidence.Entries[at]
	if limit > 0 && entry.Size > limit {
		return nil, true, fmt.Errorf("%s size %d exceeds limit %d", label, entry.Size, limit)
	}
	hexDigits, ok := contentaddr.Parse(string(entry.Digest))
	if !ok {
		return nil, true, fmt.Errorf("%s digest %q is not canonical", label, entry.Digest)
	}
	path := filepath.Join(evidenceDir, "sha256", hexDigits)
	f, err := os.Open(path) //nolint:gosec // G304: verified evidence root and content-addressed entry
	if err != nil {
		return nil, true, fmt.Errorf("read %s: %w", label, err)
	}
	defer f.Close() //nolint:errcheck // read-only
	readLimit := entry.Size
	if limit > 0 && limit < readLimit {
		readLimit = limit
	}
	body, err := io.ReadAll(io.LimitReader(f, readLimit+1))
	if err != nil {
		return nil, true, fmt.Errorf("read %s: %w", label, err)
	}
	if limit > 0 && int64(len(body)) > limit {
		return nil, true, fmt.Errorf("%s size exceeds limit %d", label, limit)
	}
	if int64(len(body)) != entry.Size {
		return nil, true, fmt.Errorf("%s size %d, manifest records %d", label, len(body), entry.Size)
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != hexDigits {
		return nil, true, fmt.Errorf("%s does not match digest %s", label, entry.Digest)
	}
	return body, true, nil
}
