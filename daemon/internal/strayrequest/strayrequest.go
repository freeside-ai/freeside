package strayrequest

import (
	"io"
	"net/http"
	"testing"
)

// Ignore returns a handler that answers an origin-form GET / with 404 and
// passes every other request to h unchanged.
func Ignore(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Host == "" && r.URL.Path == "/" {
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// Probe sends serverURL the request T3 Code was seen sending, GET / with a
// node user agent, and fails the test only if the request cannot be sent:
// what the server answers is the wrapped fake's business.
func Probe(t *testing.T, serverURL string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, serverURL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("User-Agent", "node")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("stray probe: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}
