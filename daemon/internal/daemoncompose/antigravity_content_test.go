package daemoncompose

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func TestOnlyARepositoryGitHubShowsAnonymouslyIsPublic(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status  int
		body    string
		public  bool
		private bool
	}{
		"public":               {status: 200, body: `{"id":42,"private":false}`, public: true},
		"private":              {status: 200, body: `{"id":42,"private":true}`, private: true},
		"hidden":               {status: 404, body: `{"message":"Not Found"}`, private: true},
		"another repository":   {status: 200, body: `{"id":7,"private":false}`},
		"visibility unstated":  {status: 200, body: `{"id":42}`},
		"a contradiction":      {status: 200, body: `{"id":42,"private":true,"private":false}`},
		"moved":                {status: 301, body: ``},
		"over the rate limit":  {status: 403, body: `{"message":"rate limit"}`},
		"GitHub is unwell":     {status: 502, body: ``},
		"not the API's answer": {status: 200, body: `<html>`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repositories/42" || r.Header.Get("Authorization") != "" {
					t.Errorf("request %s carries authorization %t", r.URL.Path, r.Header.Get("Authorization") != "")
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})))
			defer server.Close()
			err := anonymousPublicRepositoryCheck(server.Client(), server.URL)(t.Context(), 42)
			if (err == nil) != tc.public || errors.Is(err, errAntigravityPrivateContent) != tc.private {
				t.Fatalf("check = %v, want public %t, private %t", err, tc.public, tc.private)
			}
		})
	}
}
