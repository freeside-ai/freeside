package cordon

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func TestTheCodexRelayAddsTheTokenOnlyToModelRequests(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []*http.Request
	upstream := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Clone(r.Context()))
		mu.Unlock()
		w.Header().Set("Set-Cookie", "session=upstream")
		_, _ = io.WriteString(w, "event: response.completed\n\n")
	})))
	t.Cleanup(upstream.Close)
	l := layoutFor(t.TempDir(), "run-relay")
	for _, dir := range []string{filepath.Dir(l.codexAuth), l.codexHome} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, token, err := inertCodexSnapshot("relay", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := writeCredential(l.codexAuth, snapshot); err != nil {
		t.Fatal(err)
	}
	relay, err := startCodexRelay(l, upstream.URL+"/v1", listenLoopback)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.close)
	if exists(t, l.codexAuth) {
		t.Fatal("the staged snapshot outlived the relay's start")
	}
	visible, err := os.ReadFile(filepath.Join(l.codexHome, "auth.json"))
	if err != nil || bytes.Contains(visible, []byte(token)) || !bytes.Contains(visible, []byte(`"account_id":"acct-probe-relay"`)) {
		t.Fatalf("the CLI's sign-in is %s, %v; want an inert one for the snapshot's account", visible, err)
	}
	send := func(method, target string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer inert")
		req.Header.Set("Cookie", "run=cookie")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp
	}
	resp := send(http.MethodPost, relay.url+"/responses")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("a model request = %d with cookie %q, want 200 and no cookie", resp.StatusCode, resp.Header.Get("Set-Cookie"))
	}
	for name, target := range map[string]struct{ method, url string }{
		"a token refresh":  {http.MethodPost, relay.url + "/oauth/token"},
		"another endpoint": {http.MethodPost, relay.url + "/wham/usage"},
		"a read":           {http.MethodGet, relay.url + "/responses"},
		"a query":          {http.MethodPost, relay.url + "/responses?x=1"},
		"no prefix":        {http.MethodPost, "http://" + relay.host + "/responses"},
	} {
		if resp := send(target.method, target.url); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s = %d, want refused", name, resp.StatusCode)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 {
		t.Fatalf("the upstream saw %d requests, want only the model request", len(seen))
	}
	got := seen[0]
	if got.URL.Path != "/v1/responses" || got.Header.Get("Authorization") != "Bearer "+token ||
		got.Header.Get("ChatGPT-Account-ID") != "acct-probe-relay" || got.Header.Get("Cookie") != "" {
		t.Fatalf("the upstream saw %s with headers %v, want the snapshot's token and account and no cookie", got.URL.Path, got.Header)
	}
}
