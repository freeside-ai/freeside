package reviewjournal

import (
	"os"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func codexRejectedCredentialFixture(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile("testdata/codex_review_rejected_credential.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func codexRejectedCredentialStderrOnly(t *testing.T) string {
	t.Helper()
	fixture := codexRejectedCredentialFixture(t)
	const terminal = `{"type":"turn.failed","error":{"message":"error sending request for url (https://auth.openai.com/oauth/token)"}}`
	if !strings.Contains(fixture, terminal) {
		t.Fatal("fixture lacks its recorded turn.failed line")
	}
	return strings.Replace(fixture, terminal, "", 1)
}

func TestCodexReviewSourceClassifiesTerminalFailures(t *testing.T) {
	t.Parallel()
	fixture := codexRejectedCredentialFixture(t)
	stderrOnly := codexRejectedCredentialStderrOnly(t)
	beforeStart, _, found := strings.Cut(fixture, `{"type":"turn.started"}`)
	if !found || !strings.Contains(beforeStart, "401 Unauthorized") {
		t.Fatal("fixture lacks 401 stderr lines before its turn.started")
	}
	for _, tc := range []struct {
		name   string
		events string
		want   domain.ReviewFailureClass
	}{
		{
			"quota",
			`{"type":"turn.failed","error":{"message":"quota exceeded"}}`,
			domain.ReviewFailureQuota,
		},
		{
			"rate limit",
			`{"type":"turn.failed","error":{"message":"rate limit exceeded"}}`,
			domain.ReviewFailureQuota,
		},
		{
			"too many requests",
			`{"type":"turn.failed","error":{"message":"too many requests"}}`,
			domain.ReviewFailureQuota,
		},
		{
			"authentication",
			`{"type":"turn.failed","error":{"message":"authentication failed"}}`,
			domain.ReviewFailureConfiguration,
		},
		{
			"unauthorized",
			`{"type":"turn.failed","error":{"message":"unauthorized"}}`,
			domain.ReviewFailureConfiguration,
		},
		{
			"invalid API key",
			`{"type":"turn.failed","error":{"message":"invalid api key"}}`,
			domain.ReviewFailureConfiguration,
		},
		{
			"configuration",
			`{"type":"turn.failed","error":{"message":"configuration is invalid"}}`,
			domain.ReviewFailureConfiguration,
		},
		{
			"refresh failure",
			`{"type":"turn.failed","error":{"message":"prefix FAILED TO REFRESH TOKEN suffix"}}`,
			domain.ReviewFailureConfiguration,
		},
		{
			"spent refresh",
			`{"type":"turn.failed","error":{"message":"Refresh token was already used."}}`,
			domain.ReviewFailureConfiguration,
		},
		{
			"invalid refresh",
			`{"type":"turn.failed","error":{"message":"error: invalid 'refresh_token' value"}}`,
			domain.ReviewFailureConfiguration,
		},
		{
			"earlier failure terms do not classify transient terminal",
			"{\"type\":\"item.completed\",\"item\":{\"text\":\"quota rate limit authentication configuration\"}}\n" +
				"unauthorized: diagnostic from stderr\n" +
				`{"type":"turn.failed","error":{"message":"connection reset"}}`,
			domain.ReviewFailureTransient,
		},
		{
			"terminal quota overrides benign history",
			"{\"type\":\"item.completed\",\"item\":{\"text\":\"reviewing files\"}}\n" +
				`{"type":"turn.failed","error":{"message":"quota exhausted"}}`,
			domain.ReviewFailureQuota,
		},
		{
			"last failed turn wins",
			"{\"type\":\"turn.failed\",\"error\":{\"message\":\"quota exhausted\"}}\n" +
				`{"type":"turn.failed","error":{"message":"connection reset"}}`,
			domain.ReviewFailureTransient,
		},
		{"empty transcript", "", domain.ReviewFailureTransient},
		{
			"no failed turn",
			`{"type":"turn.completed","usage":{"input_tokens":12}}`,
			domain.ReviewFailureTransient,
		},
		{
			"invalid JSON terminal line",
			`{"type":"turn.failed",this-is-not-json}`,
			domain.ReviewFailureTransient,
		},
		{
			"duplicate message keys",
			`{"type":"turn.failed","error":{"message":"connection reset","message":"quota exceeded"}}`,
			domain.ReviewFailureTransient,
		},
		{
			"case variant duplicate message keys",
			`{"type":"turn.failed","error":{"message":"connection reset","MESSAGE":"configuration invalid"}}`,
			domain.ReviewFailureTransient,
		},
		{
			"missing error message",
			`{"type":"turn.failed","error":{}}`,
			domain.ReviewFailureTransient,
		},
		{
			"truncated terminal line",
			`{"type":"turn.failed","error":{"message":"quota`,
			domain.ReviewFailureTransient,
		},
		{
			"malformed later line preserves last decoded failure",
			"{\"type\":\"turn.failed\",\"error\":{\"message\":\"quota exhausted\"}}\n" +
				`{"type":"turn.failed","error":{"message":"connection reset`,
			domain.ReviewFailureQuota,
		},
		{
			"interleaved stderr is ignored",
			"warning: quota configuration unauthorized\n" +
				`{"type":"turn.failed","error":{"message":"connection reset"}}` + "\nretrying after rate limit",
			domain.ReviewFailureTransient,
		},
		{
			"unknown fields are tolerated",
			`{"type":"turn.failed","future":{"nested":true},"error":{"code":"limit","message":"quota exhausted"}}`,
			domain.ReviewFailureQuota,
		},
		{
			"unrecognized terminal failure",
			`{"type":"turn.failed","error":{"message":"connection reset"}}`,
			domain.ReviewFailureTransient,
		},
		{"recorded rejected credential", fixture, domain.ReviewFailureConfiguration},
		{
			"hand-observed refresh failure",
			`{"type":"turn.failed","error":{"message":"Your access token could not be refreshed. Please log out and sign in again."}}`,
			domain.ReviewFailureConfiguration,
		},
		{"stderr-only rejected credential", stderrOnly, domain.ReviewFailureConfiguration},
		{
			"usage limit",
			`{"type":"turn.failed","error":{"message":"You've hit your usage limit. Try again later."}}`,
			domain.ReviewFailureQuota,
		},
		{
			"rejected credential stderr before a completed turn",
			stderrOnly + `{"type":"turn.completed","usage":{"input_tokens":12}}`,
			domain.ReviewFailureTransient,
		},
		{
			"rejected credential stderr before a transient terminal",
			stderrOnly + `{"type":"turn.failed","error":{"message":"connection reset"}}`,
			domain.ReviewFailureTransient,
		},
		{
			"rejected credential stderr only before the last turn.started",
			beforeStart + `{"type":"turn.started"}`,
			domain.ReviewFailureTransient,
		},
		{
			"401 markers inside an event are not stderr",
			"{\"type\":\"turn.started\"}\n" +
				`{"type":"item.completed","item":{"text":"HTTP error: 401 Unauthorized, auth error: 401"}}`,
			domain.ReviewFailureTransient,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := classifyCodexTerminalFailure([]byte(tc.events), 1); got != tc.want {
				t.Fatalf("class = %q, want %q", got, tc.want)
			}
		})
	}
	if got, _ := classifyCodexTerminalFailure([]byte(stderrOnly), 0); got != domain.ReviewFailureTransient {
		t.Fatalf("stderr-only shape at exit 0 = %q, want transient", got)
	}
}

func TestCodexReviewSourceNamesInContainerRefreshAttempt(t *testing.T) {
	t.Parallel()
	source := newFixedReviewSource()
	outcome := source.normalizeCollection("review-run-1-1", exec.ReviewRequest{}, CodexReviewCollection{
		Events:     []byte(`{"type":"turn.failed","error":{"message":"Failed to refresh token while starting"}}`),
		ExitStatus: 1,
	})
	if outcome.FailureClass != domain.ReviewFailureConfiguration ||
		outcome.Failure != "Codex review attempted an in-container credential refresh: Failed to refresh token while starting" {
		t.Fatalf("refresh attempt normalized as %#v", outcome)
	}

	outcome = source.normalizeCollection("review-run-1-2", exec.ReviewRequest{}, CodexReviewCollection{
		Events: []byte("{\"type\":\"item.completed\",\"item\":{\"text\":\"Failed to refresh token\"}}\n" +
			`{"type":"turn.failed","error":{"message":"connection reset"}}`),
		ExitStatus: 1,
	})
	if outcome.FailureClass != domain.ReviewFailureTransient ||
		outcome.Failure != "Codex review exited with status 1: connection reset" {
		t.Fatalf("historical refresh mention normalized as %#v", outcome)
	}

	outcome = source.normalizeCollection("review-run-1-3", exec.ReviewRequest{}, CodexReviewCollection{
		Events: []byte(codexRejectedCredentialFixture(t)), ExitStatus: 1,
	})
	if outcome.FailureClass != domain.ReviewFailureConfiguration ||
		outcome.Failure != "Codex review attempted an in-container credential refresh: "+
			"error sending request for url (https://auth.openai.com/oauth/token)" {
		t.Fatalf("recorded rejected credential normalized as %#v", outcome)
	}

	outcome = source.normalizeCollection("review-run-1-4", exec.ReviewRequest{}, CodexReviewCollection{
		Events: []byte(codexRejectedCredentialStderrOnly(t)), ExitStatus: 1,
	})
	if outcome.FailureClass != domain.ReviewFailureConfiguration ||
		outcome.Failure != "Codex review exited with status 1: 2026-10-21T15:31:21.312669Z ERROR "+
			"codex_api::endpoint::responses_websocket: failed to connect to websocket: "+
			"HTTP error: 401 Unauthorized, url: wss://chatgpt.com/backend-api/codex/responses" {
		t.Fatalf("stderr-only rejected credential normalized as %#v", outcome)
	}

	outcome = source.normalizeCollection("review-run-1-5", exec.ReviewRequest{}, CodexReviewCollection{
		Events: []byte(`{"type":"turn.started"}`), ExitStatus: 1,
	})
	if outcome.FailureClass != domain.ReviewFailureTransient ||
		outcome.Failure != "Codex review exited with status 1" {
		t.Fatalf("unfinished turn without a message normalized as %#v", outcome)
	}

	const cause = "stream disconnected before completion"
	long := strings.Repeat("x", 4*exec.MaxSummaryBytes) + " " + cause
	outcome = source.normalizeCollection("review-run-1-6", exec.ReviewRequest{}, CodexReviewCollection{
		Events:     []byte(`{"type":"turn.failed","error":{"message":"` + long + `"}}`),
		ExitStatus: 1,
	})
	if want := "Codex review exited with status 1: " + exec.TruncateFailureSummary(long); outcome.Failure != want {
		t.Fatalf("long terminal message recorded as %d bytes, want %d", len(outcome.Failure), len(want))
	}
	if !strings.HasSuffix(outcome.Failure, cause) {
		t.Fatalf("long terminal message %q lost its cause", outcome.Failure)
	}
}

func TestFailureMessageWithholdsCredentialAcrossTheCut(t *testing.T) {
	t.Parallel()
	const withheld = "Withheld because it may contain a credential."
	const lead = "quota exceeded for "
	token := "gh" + "p_" + strings.Repeat("A", 36)
	leaked := lead + strings.Repeat("x", 120-len(lead)-1) + " " + token + " " + strings.Repeat("y", exec.MaxSummaryBytes)
	plain := lead + strings.Repeat("x", exec.MaxSummaryBytes)
	codex := func(message string) (domain.ReviewFailureClass, string) {
		outcome := newFixedReviewSource().normalizeCollection("review-run-1-1", exec.ReviewRequest{}, CodexReviewCollection{
			Events:     []byte(`{"type":"turn.failed","error":{"message":"` + message + `"}}`),
			ExitStatus: 1,
		})
		return outcome.FailureClass, outcome.Failure
	}
	antigravity := func(result string) (domain.ReviewFailureClass, string) {
		_, failure := AntigravityReviewReading{}.ReviewFindingsDocument([]byte(`{"event":"result","result":`+result+`}`), nil)
		if failure == nil {
			t.Fatalf("result %s has no failure", result)
		}
		return failure.Class, failure.Message
	}
	for _, tc := range []struct {
		name   string
		read   func(text string) (domain.ReviewFailureClass, string)
		class  domain.ReviewFailureClass
		prefix string
	}{
		{"codex turn failure", codex, domain.ReviewFailureQuota, "Codex review exited with status 1: "},
		{
			"antigravity response", func(text string) (domain.ReviewFailureClass, string) {
				return antigravity(`{"status":"ERROR","response":"` + text + `"}`)
			},
			domain.ReviewFailureQuota, "Antigravity review reported status ERROR: ",
		},
		{
			"antigravity status", func(text string) (domain.ReviewFailureClass, string) {
				return antigravity(`{"status":"` + text + `"}`)
			},
			domain.ReviewFailureTransient, "Antigravity review reported status ",
		},
		{
			"antigravity without an answer", func(text string) (domain.ReviewFailureClass, string) {
				return antigravity(`{"status":"SUCCESS","response":"` + text + `"}`)
			},
			domain.ReviewFailureContradiction, "Antigravity review returned no structured answer: ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if class, message := tc.read(leaked); class != tc.class || message != tc.prefix+withheld {
				t.Errorf("credential message = %s %q, want %s %q", class, message, tc.class, tc.prefix+withheld)
			}
			want := tc.prefix + exec.TruncateFailureSummary(plain)
			if class, message := tc.read(plain); class != tc.class || message != want {
				t.Errorf("plain message = %s %q, want %s %q", class, message, tc.class, want)
			}
		})
	}
}
