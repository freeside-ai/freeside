package credential

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const setupTokenFixture = "sk-ant-" + "oat01-fixture-token-value-0123456789abcdef"

func fixtureToken(t *testing.T) runnerio.SetupToken {
	t.Helper()
	token, err := runnerio.NewSetupToken([]byte(setupTokenFixture))
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func claudeResultLine(isError bool, result string) []byte {
	body, err := json.Marshal(map[string]any{"type": "result", "is_error": isError, "result": result})
	if err != nil {
		panic(err)
	}
	return body
}

func TestClassifySetupTokenProbe(t *testing.T) {
	t.Parallel()
	token := fixtureToken(t)
	failed := func(result string) claudeinference.ProbeOutput {
		return claudeinference.ProbeOutput{Stdout: claudeResultLine(true, result), ExitStatus: 1}
	}
	for _, tc := range []struct {
		name string
		out  claudeinference.ProbeOutput
		want error
		says string
	}{
		{
			name: "pass",
			out:  claudeinference.ProbeOutput{Stdout: claudeResultLine(false, "OK")},
		},
		{
			name: "401 authentication error", out: failed(`Failed to authenticate. API Error: 401 ` +
				`{"type":"error","error":{"type":"authentication_error","message":"Invalid bearer token"}}`),
			want: ErrSetupTokenRejected, says: "claude setup-token",
		},
		{
			name: "403 permission error", out: failed(`API Error: 403 {"type":"error","error":{"type":"permission_error"}}`),
			want: ErrSetupTokenRejected, says: "permission_error",
		},
		{name: "invalid api key", out: failed("Invalid API key · Please run /login"), want: ErrSetupTokenRejected},
		{name: "expired oauth token", out: failed("OAuth token has expired"), want: ErrSetupTokenRejected},
		{
			name: "overloaded", out: failed(`API Error: 529 {"type":"error","error":{"type":"overloaded_error"}}`),
			want: ErrClaudeProviderUnavailable, says: "provider answered with an error",
		},
		{
			name: "server error", out: failed(`API Error: 500 {"type":"error","error":{"type":"api_error"}}`),
			want: ErrClaudeProviderUnavailable, says: "rerun auth add",
		},
		{name: "usage limit", out: failed("Claude AI usage limit reached|1761609600"), want: ErrClaudeProviderUnavailable},
		{name: "rate limit", out: failed("API Error: 429 rate_limit_error"), want: ErrClaudeProviderUnavailable},
		{
			name: "no result envelope",
			out:  claudeinference.ProbeOutput{Stderr: []byte("Segmentation fault\n"), ExitStatus: 139},
			want: ErrClaudeProviderUnavailable, says: "Segmentation fault",
		},
		{
			name: "provider never reached",
			out: claudeinference.ProbeOutput{
				Stdout: claudeResultLine(true, "API Error: Connection error. Please run /login"), ExitStatus: 1,
			},
			want: ErrClaudeProviderUnavailable, says: "didn't reach the provider",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := classifySetupTokenProbe(tc.out, token)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("classify = %v, want a pass", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("classify = %v, want %v", err, tc.want)
			}
			other := ErrSetupTokenRejected
			if errors.Is(tc.want, ErrSetupTokenRejected) {
				other = ErrClaudeProviderUnavailable
			}
			if errors.Is(err, other) {
				t.Fatalf("classify = %v wraps both classes", err)
			}
			if !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("classify = %v, want it to say %q", err, tc.says)
			}
			assertNoSetupToken(t, err.Error())
		})
	}
}

func TestClassifySetupTokenProbeWithholdsARefusalCarryingTheToken(t *testing.T) {
	t.Parallel()
	token := fixtureToken(t)
	cut := setupTokenFixture[:len(setupTokenFixture)-20]
	for name, result := range map[string]string{
		"whole token":   "API Error: 401 authentication_error for token " + setupTokenFixture,
		"token cut off": "API Error: 401 authentication_error for token " + cut,
		"token tail":    "API Error: 401 authentication_error for ..." + setupTokenFixture[20:],
	} {
		t.Run(name, func(t *testing.T) {
			err := classifySetupTokenProbe(claudeinference.ProbeOutput{
				Stdout: claudeResultLine(true, result), ExitStatus: 1,
			}, token)
			if !errors.Is(err, ErrSetupTokenRejected) {
				t.Fatalf("classify = %v, want a rejection", err)
			}
			if !strings.Contains(err.Error(), claudeProbeRefusalWithheld) || strings.Contains(err.Error(), cut[13:]) {
				t.Fatalf("classify = %v, want the refusal withheld", err)
			}
			assertNoSetupToken(t, err.Error())
		})
	}
}

func TestClassifySetupTokenProbeQuotesARefusalNamingOnlyTheTokenPrefix(t *testing.T) {
	t.Parallel()
	refusal := "API Error: 401 authentication_error: an " + runnerio.SetupTokenPrefix + "01- token was refused"
	err := classifySetupTokenProbe(claudeinference.ProbeOutput{
		Stdout: claudeResultLine(true, refusal), ExitStatus: 1,
	}, fixtureToken(t))
	if !errors.Is(err, ErrSetupTokenRejected) || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("classify = %v, want the rejection to quote %q", err, refusal)
	}
}

func assertNoSetupToken(t *testing.T, text string) {
	t.Helper()
	for _, needle := range []string{
		setupTokenFixture,
		fmt.Sprintf("%x", setupTokenFixture),
		setupTokenFixture[len(setupTokenFixture)-16:],
	} {
		if strings.Contains(text, needle) {
			t.Fatalf("setup token leaked into %q", text)
		}
	}
	if bytes.Contains([]byte(text), []byte("fixture-token")) {
		t.Fatalf("setup token leaked into %q", text)
	}
}
