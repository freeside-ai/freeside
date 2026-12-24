package acp

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var ErrMalformedTranscript = errors.New("acp: malformed transcript")

type PromptUsage struct {
	Ordinal int
	Usage   Usage
}

func TranscriptUsage(transcript []byte) ([]PromptUsage, error) {
	unanswered := map[string]int{}
	var usage []PromptUsage
	number, prompts := 0, 0
	for line := range bytes.Lines(transcript) {
		number++
		malformed := func(reason string) ([]PromptUsage, error) {
			return nil, fmt.Errorf("%w: line %d %s", ErrMalformedTranscript, number, reason)
		}
		var rec record
		if strictjson.Decode(
			bytes.TrimSpace(line), &rec, strictjson.RejectInvalidUTF8, strictjson.Limit(MaxRecordBytes),
		) != nil {
			return malformed("is not a record")
		}
		var f frame
		if strictjson.Decode(rec.Msg, &f, strictjson.RejectInvalidUTF8, strictjson.Limit(MaxFrameBytes)) != nil {
			return malformed("holds no JSON-RPC message")
		}
		id := string(f.ID)
		switch {
		case rec.Dir == "out" && f.Method == promptMethod:
			prompts++
			unanswered[id] = prompts
		case rec.Dir == "in" && f.Method == "" && unanswered[id] != 0:
			ordinal := unanswered[id]
			delete(unanswered, id)
			if f.Error != nil {
				continue
			}
			answer, ok := decodePromptAnswer(f)
			if !ok {
				return malformed("answers a prompt with no usable result")
			}
			if answer.Usage != nil {
				usage = append(usage, PromptUsage{Ordinal: ordinal, Usage: *answer.Usage})
			}
		}
	}
	return usage, nil
}
