package acp

import (
	"errors"
	"testing"
)

func TestTranscriptUsageCreditsEachPromptItsOwnAnswerOnce(t *testing.T) {
	t.Parallel()
	const (
		first  = `{"dir":"out","msg":{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{}}}` + "\n"
		second = `{"dir":"out","msg":{"jsonrpc":"2.0","id":5,"method":"session/prompt","params":{}}}` + "\n"
		update = `{"dir":"in","msg":{"jsonrpc":"2.0","method":"session/update","params":{"usage":{"totalTokens":9}}}}` + "\n"
		ask    = `{"dir":"in","msg":{"jsonrpc":"2.0","id":4,"method":"session/request_permission","params":{}}}` + "\n"
		failed = `{"dir":"in","msg":{"jsonrpc":"2.0","id":4,"error":{"code":-32603,"message":"overloaded"}}}` + "\n"
	)
	answer := func(id, total string) string {
		return `{"dir":"in","msg":{"jsonrpc":"2.0","id":` + id +
			`,"result":{"stopReason":"end_turn","usage":{"totalTokens":` + total + `}}}}` + "\n"
	}
	for name, tc := range map[string]struct {
		transcript string
		want       map[int]int64
	}{
		"answers out of order":           {first + second + answer("5", "50") + answer("4", "40"), map[int]int64{1: 40, 2: 50}},
		"an answer repeated":             {first + answer("4", "40") + answer("4", "41"), map[int]int64{1: 40}},
		"an agent request reuses the id": {first + ask + update + answer("4", "40"), map[int]int64{1: 40}},
		"a prompt answered by an error":  {first + failed + second + answer("5", "50"), map[int]int64{2: 50}},
		"an unanswered prompt":           {first, map[int]int64{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := TranscriptUsage([]byte(tc.transcript))
			if err != nil || len(got) != len(tc.want) {
				t.Fatalf("TranscriptUsage = %+v, %v; want %v", got, err, tc.want)
			}
			for _, prompt := range got {
				if prompt.Usage.TotalTokens == nil || *prompt.Usage.TotalTokens != tc.want[prompt.Ordinal] {
					t.Fatalf("prompt %d reported %+v, want %d", prompt.Ordinal, prompt.Usage, tc.want[prompt.Ordinal])
				}
			}
		})
	}
	for name, transcript := range map[string]string{
		"a cut record":      first[:len(first)-20],
		"a negative count":  first + answer("4", "-1"),
		"an empty result":   first + `{"dir":"in","msg":{"jsonrpc":"2.0","id":4}}` + "\n",
		"no message at all": `{"dir":"in"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, err := TranscriptUsage([]byte(transcript)); !errors.Is(err, ErrMalformedTranscript) {
				t.Fatalf("TranscriptUsage = %+v, %v; want %v", got, err, ErrMalformedTranscript)
			}
		})
	}
}
