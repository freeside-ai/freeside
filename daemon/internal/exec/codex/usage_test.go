package codex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type usageTransport func(*http.Request) (*http.Response, error)

func (f usageTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestUsageRelayRestrictsProviderRequests(t *testing.T) {
	t.Parallel()
	const host = "127.0.0.1:12345"
	calls := 0
	r := &usageRelay{
		host: host, prefix: "/private", tokens: &runnerio.CodexAuthTokens{AccountID: new("synthetic")},
		transport: usageTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.Method != "GET" || req.URL.String() != "https://chatgpt.com"+usagePath || req.Header.Get("Cookie") != "" {
				t.Error("untrusted request escaped")
			}
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://invalid.example"}}, Body: io.NopCloser(strings.NewReader("private"))}, nil
		}),
	}
	request := func(method, path string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Host = host
		req.Header.Set("ChatGPT-Account-ID", "synthetic")
		req.Header.Set("Cookie", "private")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Body.Len() != 0 || w.Header().Get("Location") != "" {
			t.Fatal("provider response leaked")
		}
		return w.Code
	}
	for _, path := range []string{usagePath, "/private/backend-api/wham/accounts/check", "/private" + usagePath + "?extra", "/private/backend-api/wham/%75sage", "/private/reset-credits"} {
		if request("GET", path) != 403 {
			t.Fatal("admitted", path)
		}
	}
	if request("POST", "/private"+usagePath) != 403 || request("GET", "/private"+usagePath) != 502 || request("GET", "/private"+usagePath) != 403 || calls != 1 || !errors.Is(r.verdict(nil), errUsageNetwork) {
		t.Fatal("method, redirect, or replay escaped")
	}
	if request("POST", "/oauth/token") != 403 || !errors.Is(r.verdict(nil), errUsageRefresh) {
		t.Fatal("refresh was not fatal")
	}
}

func TestUsageProtocolRefusesUntrustedResponses(t *testing.T) {
	t.Parallel()
	for _, reply := range []string{`{"id":3,"result":{}}`, `{"id":2,"error":{"message":"private"}}`, `{"id":2,"id":2,"result":{}}`, strings.Repeat("x", maxUsageBytes+1)} {
		in := strings.NewReader("{\"id\":1,\"result\":{}}\n" + reply + "\n")
		if _, err := usageExchange(io.Discard, in); !errors.Is(err, errUsageReply) {
			t.Fatalf("unexpected protocol result: %v", err)
		}
	}
	req := runnerio.UsageCollectionRequest{Enrollment: domain.ClientEnrollment{ID: "enrollment", AccountBinding: "expected"}, Generation: 1}
	for _, bad := range []string{`"usedPercent":101`, `"usedPercent":-1`, `"usedPercent":null`, `"usedPercent":1,"resetsAt":2`} {
		body := []byte(`{"ordinaryUsageAllowed":true,"rateLimits":{"primary":{"windowDurationMins":300,"resetsAt":100,` + bad + `}}}`)
		if _, err := UsageResult(body, req, time.Now()); !errors.Is(err, errUsageReply) {
			t.Fatal("invalid window admitted")
		}
	}
}

func TestUsageCannotClearARefusalFromPercentAlone(t *testing.T) {
	t.Parallel()
	req := runnerio.UsageCollectionRequest{Enrollment: domain.ClientEnrollment{ID: "enroll"}, Generation: 1}
	const bucket = `{"primary":{"windowDurationMins":300,"usedPercent":42,"resetsAt":1800000000}}`
	at := time.Unix(1799996400, 0).UTC()
	denied, err := UsageResult([]byte(`{"ordinaryUsageAllowed":false,"rateLimits":`+bucket+`}`), req, at)
	if err != nil || len(denied.Windows) != 1 || denied.Windows[0].Status != domain.WindowStatusExhausted {
		t.Fatal("ignored provider denial")
	}
	if _, err := UsageResult([]byte(`{"ordinaryUsageAllowed":null,"rateLimits":`+bucket+`}`), req, at); err == nil {
		t.Fatal("inferred permission from missing verdict")
	}
	for _, cause := range []string{`"rateLimitReachedType":"workspace_member_credits_depleted"`, `"spendControlReached":true`} {
		body := `{"ordinaryUsageAllowed":false,"rateLimits":{` + cause + "," + bucket[1:] + "}"
		got, err := UsageResult([]byte(body), req, at)
		if err == nil || !strings.Contains(err.Error(), "spending controls") || len(got.Windows) != 0 {
			t.Fatal("non-window refusal assigned a window reset")
		}
	}
}

func TestCodexDenialAppliesOnlyToTheExhaustedWindow(t *testing.T) {
	t.Parallel()
	req := runnerio.UsageCollectionRequest{Enrollment: domain.ClientEnrollment{ID: "enroll", AccountBinding: "private-account"}, Generation: 1}
	const body = `{"ordinaryUsageAllowed":false,"rateLimits":{"limitId":"codex","primary":{"usedPercent":100,"resetsAt":1800000000},"secondary":{"usedPercent":5,"resetsAt":null,"windowDurationMins":null}}}`
	at := time.Unix(1799996400, 0).UTC()
	result, err := UsageResult([]byte(body), req, at)
	if err != nil || len(result.Windows) != 2 || result.Windows[0].Status != domain.WindowStatusExhausted || result.Windows[1].Status != domain.WindowStatusAllowed ||
		result.Windows[1].Length != nil || result.Windows[1].ResetsAt != nil {
		t.Fatal("wrong attribution of account-wide denial", err)
	}
	allowed, err := UsageResult([]byte(`{"ordinaryUsageAllowed":true,"rateLimits":{"primary":{"usedPercent":100}}}`), req, at)
	if err != nil || len(allowed.Windows) != 1 || allowed.Windows[0].Status != domain.WindowStatusAllowed || *allowed.Windows[0].UsedPercent != 100 {
		t.Fatal("rounded percentage overrode provider permission")
	}
	for _, id := range []string{"private-account", "abcfabcf-0123-abcd-1234-012345678901"} {
		if _, err := UsageResult([]byte(strings.Replace(body, "codex", id, 1)), req, at); !errors.Is(err, errUsageReply) {
			t.Fatal("account identifier reached usage")
		}
	}
}

type suspendedUsageContext struct{ context.Context }

func (suspendedUsageContext) Deadline() (time.Time, bool) { return time.Unix(1, 0), true }

func TestUsageRelayRefusesExpiredHoldBeforeTimerFires(t *testing.T) {
	t.Parallel()
	r := usageRelay{tokens: &runnerio.CodexAuthTokens{AccountID: new("synthetic")}, transport: usageTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("forwarded a credential after its hold expired")
		return nil, nil
	})}
	if _, err := r.fetch(suspendedUsageContext{t.Context()}); !errors.Is(err, errUsageTimeout) {
		t.Fatal("missed the absolute deadline")
	}
	client, peer := net.Pipe()
	_ = peer.Close()
	defer func() { _ = client.Close() }()
	conn := usageConn{Conn: client, deadline: time.Unix(1, 0)}
	if n, err := conn.Write([]byte("synthetic")); n != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("used the socket after expiry during connection setup")
	}
}

func TestProviderFailureDoesNotExposeAccountOrResponse(t *testing.T) {
	t.Parallel()
	for _, code := range []int{0, 401, 403, 429, 500} {
		r := usageRelay{tokens: &runnerio.CodexAuthTokens{AccountID: new("private-account")}, transport: usageTransport(func(*http.Request) (*http.Response, error) {
			if code == 0 {
				return nil, fmt.Errorf("private-network: %w", context.DeadlineExceeded)
			}
			return &http.Response{StatusCode: code, Header: http.Header{"Retry-After": {"7200"}}, Body: io.NopCloser(strings.NewReader("private-body"))}, nil
		})}
		body, err := r.fetch(t.Context())
		if err == nil || len(body) != 0 || strings.Contains(err.Error(), "private") {
			t.Fatal("unsafe provider error")
		}
		if code == 0 && !errors.Is(err, errUsageTimeout) {
			t.Fatal("missing timeout reason")
		}
		if code == 429 {
			r.failure = err
			var throttle *runnerio.UsageThrottleError
			if !errors.As(r.verdict(errUsageTimeout), &throttle) || throttle.RetryAfter != 2*time.Hour {
				t.Fatal("lost provider delay")
			}
		}
	}
}

func usageFixture(t *testing.T, life time.Duration) (runnerio.CodexAccessSnapshot, runnerio.UsageCollectionRequest) {
	t.Helper()
	jwt := func(s string) string { return "e30." + base64.RawURLEncoding.EncodeToString([]byte(s)) + ".fixture" }
	tokens := &runnerio.CodexAuthTokens{
		IDToken:     jwt(`{"https://api.openai.com/auth":{"chatgpt_user_id":"fixture","chatgpt_account_id":"synthetic","chatgpt_plan_type":"pro"}}`),
		AccessToken: jwt(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(life).Unix())), RefreshToken: new(""), AccountID: new("synthetic"),
	}
	body, err := json.Marshal(runnerio.CodexAuthFile{AuthMode: "chatgpt", Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := runnerio.NewCodexAccessSnapshot(body)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot, runnerio.UsageCollectionRequest{Enrollment: domain.ClientEnrollment{ID: "synthetic-enrollment", AccountBinding: "synthetic"}, Generation: 1}
}
