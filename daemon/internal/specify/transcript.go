package specify

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const MaxTranscriptRecordBytes = strictjson.Limit(4 << 20)

var ErrTranscriptResultMissing = errors.New("specifier transcript has no successful result")

type transcriptRecord struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	IsError          *bool           `json:"is_error"`
	Result           *string         `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output,omitempty"`
}

func DecodeTranscript(reader io.Reader) (Output, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), int(MaxTranscriptRecordBytes))
	var payload []byte
	found := false
	for line := 1; scanner.Scan(); line++ {
		var record transcriptRecord
		if err := strictjson.DecodeAllowingUnknownFields(
			scanner.Bytes(), &record, strictjson.RejectInvalidUTF8, MaxTranscriptRecordBytes,
		); err != nil {
			return Output{}, fmt.Errorf("decode specifier transcript line %d: %w", line, err)
		}
		if record.Type != "result" {
			continue
		}
		if found {
			return Output{}, fmt.Errorf("decode specifier transcript: multiple result records: %w", ErrInvalidOutput)
		}
		if record.Subtype != "success" || record.IsError == nil || *record.IsError {
			return Output{}, fmt.Errorf("decode specifier transcript: unsuccessful result record: %w", ErrInvalidOutput)
		}
		switch {
		case len(record.StructuredOutput) > 0 && string(record.StructuredOutput) != "null":
			payload = record.StructuredOutput
		case record.Result != nil:
			payload = []byte(*record.Result)
		default:
			return Output{}, fmt.Errorf("decode specifier transcript: unsuccessful result record: %w", ErrInvalidOutput)
		}
		found = true
	}
	if err := scanner.Err(); err != nil {
		return Output{}, fmt.Errorf("decode specifier transcript: %w", err)
	}
	if !found {
		return Output{}, ErrTranscriptResultMissing
	}
	return DecodeOutput(payload)
}

func EncodeTranscript(out Output) ([]byte, error) {
	body, err := EncodeOutput(out)
	if err != nil {
		return nil, err
	}
	isError := false
	result := string(body)
	record, err := json.Marshal(transcriptRecord{
		Type: "result", Subtype: "success", IsError: &isError, Result: &result,
		StructuredOutput: body,
	})
	if err != nil {
		return nil, fmt.Errorf("encode specifier transcript: %w", err)
	}
	return append(record, '\n'), nil
}
