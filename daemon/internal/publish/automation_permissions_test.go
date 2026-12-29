package publish_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestAutomationProbeAndExactMint(t *testing.T) {
	t.Parallel()
	h := domain.AutomationHolder{Scope: domain.AutomationScope{Project: "project", RepositoryID: fixtureRepositoryID, Role: domain.LandApprovedPRs}, OwnerID: testOwnerID, AppID: fixtureAppID, BotID: 17, AppInstallationID: 777, Operator: "owner", Installation: "machine", Generation: 1}
	permissions := make(chan string, 4)
	permissions <- `{"actions":"write","metadata":"read","issues":"write"}`
	permissions <- `{"metadata":"read"}`
	permissions <- `{"actions":"write","metadata":"read"}`
	permissions <- `{"metadata":"read","pull_requests":"write"}`
	close(permissions)
	srv := newMintServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /users/freeside-publish[bot]":
			_, _ = io.WriteString(w, `{"login":"freeside-publish[bot]","type":"Bot","id":17}`)
		case "GET /repos/" + testTrustRepo + "/installation":
			_, _ = fmt.Fprintf(w, `{"id":777,"app_id":%d,"target_id":%d,"repository_selection":"selected","account":{"login":"freeside-ai","id":%d},"permissions":{"actions":"write","metadata":"read"}}`, fixtureAppID, testOwnerID, testOwnerID)
		case "POST /app/installations/777/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"fixture","expires_at":"2026-07-16T13:00:00Z","permissions":%s,"repository_selection":"selected","repositories":[{"id":%d,"name":"%s"}]}`, <-permissions, fixtureRepositoryID, "evidence-repo")
		default:
			t.Error(r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer srv.Close()
	rec := &captureRecorder{}
	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, rec, conformantTrust(t), fixedNow)
	ctx := context.Background()
	p, err := m.ProbeAutomation(ctx, testTrustRepo, h)
	if err != nil || !p.Matches(h) || len(permissions) != 4 || len(rec.records) != 0 {
		t.Fatal("read-only probe", err)
	}
	wrong := h
	wrong.BotID++
	if _, err = m.MintAutomation(ctx, testTrustRepo, wrong, domain.RetryCI); !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal(err)
	}
	for range 2 {
		if _, err = m.MintAutomation(ctx, testTrustRepo, h, domain.RetryCI); !errors.Is(err, publish.ErrGrantMismatch) {
			t.Fatal("granted wrong permissions", err)
		}
	}
	tok, err := m.MintAutomation(ctx, testTrustRepo, h, domain.RetryCI)
	if err != nil || len(rec.records) != 1 || tok.Permissions != (publish.Permissions{Actions: "write", Metadata: "read"}) {
		t.Fatal("exact mint", err)
	}
	h.Scope.Role = domain.MergeCleanup
	tok, err = m.MintAutomation(ctx, testTrustRepo, h, domain.RetargetPR)
	if err != nil || tok.Permissions != (publish.Permissions{PullRequests: "write", Metadata: "read"}) {
		t.Fatal("child retarget mint", err)
	}
}
