package publish_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func TestCheckRerunTokenSourceRevalidatesInstallationBeforeCacheHit(t *testing.T) {
	t.Parallel()
	var discoveries, mints atomic.Int32
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			if discoveries.Add(1) <= 2 {
				_, _ = fmt.Fprintf(w, `[{"id":777,"app_id":%d,"target_id":%d,"repository_selection":"selected","account":{"login":"freeside-ai","id":%d}}]`, fixtureAppID, testOwnerID, testOwnerID)
			} else {
				_, _ = fmt.Fprint(w, `[]`)
			}
			return
		}
		mints.Add(1)
		writeFilingTokenResponse(t, w, map[string]string{"actions": "write", "metadata": "read"})
	})))
	defer srv.Close()
	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, &captureRecorder{}, conformantTrust(t), fixedNow)
	source := publish.NewCheckRerunTokenSource(m, fixedNow)
	for range 2 {
		if _, err := source.Token(context.Background(), testTrustRepo); err != nil {
			t.Fatal(err)
		}
	}
	if got := mints.Load(); got != 1 {
		t.Fatalf("mints = %d, want the second call served from the cache", got)
	}
	if token, err := source.Token(context.Background(), testTrustRepo); !errors.Is(err, publish.ErrNoInstallation) || token.Token.Reveal() != "" {
		t.Fatal("cached rerun token survived installation removal")
	}
}

func TestCheckRerunTokenSourceFormatsWithoutItsCache(t *testing.T) {
	t.Parallel()
	source := publish.NewCheckRerunTokenSource(nil, fixedNow)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if got := fmt.Sprintf(verb, source); got != "publish.CheckRerunTokenSource" {
			t.Errorf("Sprintf(%q) = %q, want only the type name", verb, got)
		}
	}
}
