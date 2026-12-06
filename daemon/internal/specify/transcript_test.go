package specify_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/specify"
)

func TestTranscriptRoundTrip(t *testing.T) {
	want := specify.Output{Specification: &specify.Specification{
		Summary: "Ready.", Body: "# Specification\n\nRequire approval.", Addressals: []specify.Addressal{},
	}}
	body, err := specify.EncodeTranscript(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := specify.DecodeTranscript(strings.NewReader(
		`{"type":"system","session_id":"session"}` + "\n" + string(body),
	))
	if err != nil {
		t.Fatal(err)
	}
	if got.Specification == nil || got.Specification.Body != want.Specification.Body {
		t.Fatalf("output = %+v, want %+v", got, want)
	}
}

func TestTranscriptRejectsInvalidResults(t *testing.T) {
	cases := []struct {
		name string
		body string
		want error
	}{
		{"missing", `{"type":"assistant"}` + "\n", specify.ErrTranscriptResultMissing},
		{"duplicate", `{"type":"result","subtype":"success","is_error":false,"result":"{}"}` + "\n" + `{"type":"result","subtype":"success","is_error":false,"result":"{}"}` + "\n", specify.ErrInvalidOutput},
		{"failed", `{"type":"result","subtype":"error","is_error":true,"result":"{}"}` + "\n", specify.ErrInvalidOutput},
		{"bad structured output", `{"type":"result","subtype":"success","is_error":false,"structured_output":{"reply":"R","fetch_requests":[{"url":"https://ex.com","purpose":"P"}]}}` + "\n", specify.ErrInvalidOutput},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := specify.DecodeTranscript(strings.NewReader(tc.body)); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestTranscriptDecodesStructuredOutput(t *testing.T) {
	rec := `{"type":"result","subtype":"success","is_error":false,` +
		`"structured_output":{"fetch_requests":[{"url":"https://github.com/o/r/issues/1","purpose":"Read the issue."}]}}` + "\n"
	out, err := specify.DecodeTranscript(strings.NewReader(rec))
	if err != nil || len(out.FetchRequests) != 1 || out.FetchRequests[0].URL != "https://github.com/o/r/issues/1" {
		t.Fatalf("output = %+v, %v", out, err)
	}
}
