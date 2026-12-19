package codex

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestModelRelayForwardsOnlyTheModelList(t *testing.T) {
	t.Parallel()
	const host, models = "127.0.0.1:12345", "/private" + modelsPath + "0.177.4"
	calls, status := 0, http.StatusOK
	newRelay := func() *modelRelay {
		calls = 0
		return &modelRelay{usageRelay: usageRelay{
			host: host, prefix: "/private", tokens: &runnerio.CodexAuthTokens{AccountID: new("synthetic"), AccessToken: "held"},
			transport: usageTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != "GET" || req.URL.String() != "https://chatgpt.com"+modelsPath+"0.177.4" ||
					req.Header.Get("Cookie") != "" || req.Header.Get("Authorization") != "Bearer held" ||
					req.Header.Get("User-Agent") != "codex" {
					t.Errorf("unexpected upstream request %s %s", req.Method, req.URL)
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://invalid.example"}}, Body: io.NopCloser(strings.NewReader("catalog"))}, nil
			}),
		}}
	}
	send := func(r *modelRelay, method, path, account string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Host = host
		req.Header.Set("ChatGPT-Account-ID", account)
		req.Header.Set("Authorization", "Bearer from-the-cli")
		req.Header.Set("Cookie", "private")
		req.Header.Set("User-Agent", "codex")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	r := newRelay()
	for _, path := range []string{
		modelsPath + "0.177.4", "/private" + modelsPath, models + "&extra=1", models + "%26",
		"/private/backend-api/codex/responses", "/private/backend-api/codex/models", "/private" + usagePath,
	} {
		if send(r, "GET", path, "synthetic").Code != http.StatusForbidden {
			t.Errorf("admitted %s", path)
		}
	}
	if send(r, "POST", models, "synthetic").Code != http.StatusForbidden || send(r, "GET", models, "other").Code != http.StatusForbidden || calls != 0 {
		t.Fatal("admitted another method or account")
	}
	if err := r.verdict(nil); !errors.Is(err, errUsageNetwork) {
		t.Fatalf("a session that never asked the provider = %v, want a failure", err)
	}
	for range 2 {
		if w := send(r, "GET", models, "synthetic"); w.Code != http.StatusOK || w.Body.String() != "catalog" {
			t.Fatalf("model list = %d %q", w.Code, w.Body)
		}
	}
	if calls != 1 || r.verdict(nil) != nil {
		t.Fatalf("provider calls = %d, verdict = %v; want one call and a pass", calls, r.verdict(nil))
	}
	if send(r, "POST", "/oauth/token", "synthetic").Code != http.StatusForbidden || !errors.Is(r.verdict(nil), errUsageRefresh) {
		t.Fatal("a renewal attempt was not fatal")
	}
	for _, status = range []int{http.StatusFound, http.StatusUnauthorized, http.StatusInternalServerError} {
		r := newRelay()
		w := send(r, "GET", models, "synthetic")
		if w.Code != http.StatusBadGateway || w.Body.Len() != 0 || w.Header().Get("Location") != "" || !errors.Is(r.verdict(nil), errModelProvider) {
			t.Fatalf("provider status %d = %d, verdict %v; want the session refused", status, w.Code, r.verdict(nil))
		}
	}
}

func modelServer(t *testing.T, replies ...string) ([]byte, []string, error) {
	t.Helper()
	inRead, inWrite := io.Pipe()
	outRead, outWrite := io.Pipe()
	var requests []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(inRead)
		for scanner.Scan() {
			requests = append(requests, scanner.Text())
			if scanner.Text() == credential.CodexModelListInitialized {
				continue
			}
			if len(replies) == 0 {
				break
			}
			_, _ = io.WriteString(outWrite, replies[0]+"\n")
			replies = replies[1:]
		}
		_ = inRead.Close()
		_ = outWrite.Close()
	}()
	transcript, err := modelListExchange(inWrite, outRead)
	_ = outRead.Close()
	<-done
	return transcript, requests, err
}

func TestModelListSessionPagesAndRefusesPartialAnswers(t *testing.T) {
	t.Parallel()
	const (
		hello = `{"id":1,"result":{}}`
		model = `{"model":"%","displayName":"%","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}`
	)
	named := func(id string) string { return strings.ReplaceAll(model, "%", id) }
	snapshot, _ := usageFixture(t, usageFloor+usageDeadline)
	decode := func(transcript []byte) (runnerio.ModelReport, error) {
		return credential.DecodeCodexModelReport(transcript, []byte("codex-cli 0.177.4\n"), 0, runnerio.CodexAuthSubscription, snapshot.Reveal())
	}
	transcript, requests, err := modelServer(t, `{"method":"notice"}`+"\n"+hello,
		`{"id":2,"result":{"data":[`+named("first")+`],"nextCursor":"more"}}`,
		`{"id":3,"result":{"data":[`+named("second")+`],"nextCursor":null}}`)
	if err != nil {
		t.Fatal(err)
	}
	report, err := decode(transcript)
	if err != nil || len(report.Models) != 2 || len(requests) != 4 ||
		requests[3] != `{"id":3,"method":"model/list","params":{"cursor":"more","limit":100}}` {
		t.Fatalf("report = %+v, %v; requests = %q", report, err, requests)
	}
	for name, replies := range map[string][]string{
		"no second page": {hello, `{"id":2,"result":{"data":[` + named("first") + `],"nextCursor":"more"}}`},
		"refused page":   {hello, `{"id":2,"error":{"message":"private"}}`},
		"no greeting":    {},
	} {
		transcript, _, err := modelServer(t, replies...)
		if err == nil {
			_, err = decode(transcript)
		}
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("%s = %v, want a refusal that quotes nothing", name, err)
		}
	}
	if _, _, err := modelServer(t, strings.Repeat("x", maxModelSession+1)); !errors.Is(err, errModelSession) {
		t.Fatalf("an oversized answer = %v", err)
	}
}
