package publish_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func TestFollowUpFilingTokenSourceScopesCacheAndAudit(t *testing.T) {
	t.Parallel()
	clock, mints := fixtureTime, 0
	want := publish.Permissions{Issues: "write", Metadata: "read"}
	srv := newMintServer(t, func(w http.ResponseWriter, r *http.Request) {
		mints++
		var request struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if len(request.RepositoryIDs) != 1 || request.RepositoryIDs[0] != fixtureRepositoryID ||
			len(request.Permissions) != 2 || request.Permissions["issues"] != "write" || request.Permissions["metadata"] != "read" {
			t.Errorf("filing mint request = %+v", request)
		}
		writeFilingTokenResponse(t, w, map[string]string{"issues": "write", "metadata": "read"})
	})
	defer srv.Close()
	s := newTestStore(t)
	recorder, err := publish.NewStoreRecorder(s)
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return clock }
	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, recorder, conformantTrust(t), now)
	source := publish.NewFollowUpFilingTokenSource(m, now)
	for _, offset := range []time.Duration{0, 30 * time.Minute, 59 * time.Minute} {
		clock = fixtureTime.Add(offset)
		token, err := source.Token(context.Background(), testTrustRepo)
		if err != nil {
			t.Fatal(err)
		}
		if token.Permissions != want {
			t.Errorf("permissions = %+v, want %+v", token.Permissions, want)
		}
	}
	if mints != 2 {
		t.Fatalf("mints = %d, want 2", mints)
	}
	if err := s.Read(context.Background(), func(tx *store.ReadTx) error {
		audits, err := tx.ListMintAudits(context.Background())
		if err != nil {
			return err
		}
		if len(audits) != 2 {
			t.Fatalf("audits = %d, want 2", len(audits))
		}
		for _, audit := range audits {
			requested := publish.Permissions{
				Actions: audit.RequestedActions, Administration: audit.RequestedAdministration,
				Contents: audit.RequestedContents, Environments: audit.RequestedEnvironments, Issues: audit.RequestedIssues,
				PullRequests: audit.RequestedPullRequests, Metadata: audit.RequestedMetadata,
			}
			granted := publish.Permissions{
				Actions: audit.GrantedActions, Administration: audit.GrantedAdministration,
				Contents: audit.GrantedContents, Environments: audit.GrantedEnvironments, Issues: audit.GrantedIssues,
				PullRequests: audit.GrantedPullRequests, Metadata: audit.GrantedMetadata,
			}
			if requested != want || granted != want {
				t.Errorf("audit scopes requested=%+v granted=%+v", requested, granted)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func writeFilingTokenResponse(t *testing.T, w http.ResponseWriter, scopes map[string]string) {
	t.Helper()
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(map[string]any{
		"token": fixtureTokenValue, "expires_at": fixtureTime.Add(time.Hour),
		"permissions": scopes, "repository_selection": "selected",
		"repositories": []map[string]any{{"id": fixtureRepositoryID, "name": "evidence-repo"}},
	}); err != nil {
		t.Error(err)
	}
}

func TestFollowUpFilingTokenSourceRejectsDifferentGrants(t *testing.T) {
	t.Parallel()
	for name, scopes := range map[string]map[string]string{
		"missing issues":    {"metadata": "read"},
		"read only issues":  {"issues": "read", "metadata": "read"},
		"publication scope": {"issues": "write", "metadata": "read", "contents": "write"},
		"unknown scope":     {"issues": "write", "metadata": "read", "unexpected": "read"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newMintServer(t, func(w http.ResponseWriter, _ *http.Request) { writeFilingTokenResponse(t, w, scopes) })
			defer srv.Close()
			recorder := &captureRecorder{}
			m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, recorder, conformantTrust(t), fixedNow)
			token, err := publish.NewFollowUpFilingTokenSource(m, fixedNow).Token(context.Background(), testTrustRepo)
			if !errors.Is(err, publish.ErrGrantMismatch) || token.Token.Reveal() != "" {
				t.Fatal("different grant returned a token or lacked ErrGrantMismatch")
			}
			if len(recorder.records) != 0 {
				t.Fatal("rejected grant reached the successful-mint audit")
			}
		})
	}
}

func TestFollowUpFilingTokenSourceRevalidatesInstallationBeforeCacheHit(t *testing.T) {
	t.Parallel()
	discoveries, mints := 0, 0
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			discoveries++
			if discoveries == 1 {
				_, _ = fmt.Fprintf(w, `[{"id":777,"app_id":%d,"target_id":%d,"repository_selection":"selected","account":{"login":"freeside-ai","id":%d}}]`, fixtureAppID, testOwnerID, testOwnerID)
			} else {
				_, _ = fmt.Fprint(w, `[]`)
			}
			return
		}
		mints++
		writeFilingTokenResponse(t, w, map[string]string{"issues": "write", "metadata": "read"})
	})))
	defer srv.Close()
	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, &captureRecorder{}, conformantTrust(t), fixedNow)
	source := publish.NewFollowUpFilingTokenSource(m, fixedNow)
	if _, err := source.Token(context.Background(), testTrustRepo); err != nil {
		t.Fatal(err)
	}
	if token, err := source.Token(context.Background(), testTrustRepo); !errors.Is(err, publish.ErrNoInstallation) || token.Token.Reveal() != "" {
		t.Fatal("cached token survived installation removal")
	}
	if mints != 1 {
		t.Errorf("mints = %d, want 1", mints)
	}
}

var issueReadGrant = map[string]string{"issues": "read", "pull_requests": "read", "metadata": "read"}

func TestIssueReadTokenSourceScopesCacheAndAudit(t *testing.T) {
	t.Parallel()
	clock, mints := fixtureTime, 0
	srv := newMintServer(t, func(w http.ResponseWriter, r *http.Request) {
		mints++
		var request struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if len(request.RepositoryIDs) != 1 || request.RepositoryIDs[0] != fixtureRepositoryID ||
			len(request.Permissions) != 3 || request.Permissions["issues"] != "read" ||
			request.Permissions["pull_requests"] != "read" || request.Permissions["metadata"] != "read" {
			t.Errorf("issue read mint request = %+v", request)
		}
		writeFilingTokenResponse(t, w, issueReadGrant)
	})
	defer srv.Close()
	recorder := &captureRecorder{}
	now := func() time.Time { return clock }
	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, recorder, conformantTrust(t), now)
	source := publish.NewIssueReadTokenSource(m, now)
	for _, offset := range []time.Duration{0, 30 * time.Minute, 59 * time.Minute} {
		clock = fixtureTime.Add(offset)
		token, err := source.Token(context.Background(), testTrustRepo)
		if err != nil {
			t.Fatal(err)
		}
		if token.Permissions != publish.IssueReadPermissions || token.RepositoryID != fixtureRepositoryID {
			t.Errorf("token permissions = %+v, repository = %d", token.Permissions, token.RepositoryID)
		}
	}
	if mints != 2 || len(recorder.records) != 2 {
		t.Fatalf("mints = %d, audit records = %d, want 2 each", mints, len(recorder.records))
	}
	for _, record := range recorder.records {
		if record.Requested != publish.IssueReadPermissions || record.Granted != publish.IssueReadPermissions {
			t.Errorf("audit scopes requested=%+v granted=%+v", record.Requested, record.Granted)
		}
	}
}

func TestAutomationReadTokensRejectWriteAccess(t *testing.T) {
	t.Parallel()
	for role, newSource := range map[domain.AutomationRole]func(*publish.Minter, func() time.Time, domain.AutomationHolder) publish.TokenSource{
		domain.LandApprovedPRs: publish.NewLandingReadTokenSource,
		domain.MergeCleanup:    publish.NewCleanupReadTokenSource,
	} {
		t.Run(string(role), func(t *testing.T) { rejectsWriteAccess(t, role, newSource) })
	}
}

func rejectsWriteAccess(t *testing.T, role domain.AutomationRole, newSource func(*publish.Minter, func() time.Time, domain.AutomationHolder) publish.TokenSource) {
	t.Helper()
	h := domain.AutomationHolder{Scope: domain.AutomationScope{Project: "project", RepositoryID: fixtureRepositoryID, Role: role}, OwnerID: testOwnerID, AppID: fixtureAppID, BotID: 17, AppInstallationID: 777, Operator: "owner", Installation: "machine", Generation: 1}
	want := map[string]string{"metadata": "read", "pull_requests": "read", "actions": "read", "contents": "read"}
	other := h
	other.Scope.Role = domain.LandApprovedPRs
	if role == domain.LandApprovedPRs {
		other.Scope.Role = domain.MergeCleanup
	} else {
		delete(want, "actions")
		want["issues"] = "read"
	}
	for _, contents := range []string{"read", "write"} {
		t.Run(contents, func(t *testing.T) {
			srv := newMintServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/users/freeside-publish[bot]" {
					_, _ = fmt.Fprint(w, `{"login":"freeside-publish[bot]","type":"Bot","id":17}`)
					return
				}
				var request struct {
					Permissions map[string]string
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !maps.Equal(request.Permissions, want) {
					t.Errorf("read permissions %v, error %v", request.Permissions, err)
				}
				granted := maps.Clone(want)
				granted["contents"] = contents
				writeFilingTokenResponse(t, w, granted)
			})
			defer srv.Close()
			m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, &captureRecorder{}, conformantTrust(t), fixedNow)
			wrong := h
			wrong.AppInstallationID++
			for _, holder := range []domain.AutomationHolder{wrong, other} {
				if _, err := newSource(m, fixedNow, holder).Token(t.Context(), testTrustRepo); !errors.Is(err, domain.ErrAutomationDenied) {
					t.Fatal("accepted another holder", err)
				}
			}
			token, err := newSource(m, fixedNow, h).Token(t.Context(), testTrustRepo)
			if contents == "write" {
				if !errors.Is(err, publish.ErrGrantMismatch) || token.Token.Reveal() != "" {
					t.Fatal("accepted a write grant")
				}
			} else if err != nil || token.RepositoryID != fixtureRepositoryID {
				t.Fatal("rejected read-only grant", err)
			}
		})
	}
}

func TestIssueReadTokenSourceRejectsDifferentGrants(t *testing.T) {
	t.Parallel()
	for name, scopes := range map[string]map[string]string{
		"missing issues":        {"pull_requests": "read", "metadata": "read"},
		"missing pull requests": {"issues": "read", "metadata": "read"},
		"write issues":          {"issues": "write", "pull_requests": "read", "metadata": "read"},
		"write pull requests":   {"issues": "read", "pull_requests": "write", "metadata": "read"},
		"publication scope":     {"issues": "read", "pull_requests": "read", "metadata": "read", "contents": "write"},
		"unknown scope":         {"issues": "read", "pull_requests": "read", "metadata": "read", "unexpected": "read"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newMintServer(t, func(w http.ResponseWriter, _ *http.Request) { writeFilingTokenResponse(t, w, scopes) })
			defer srv.Close()
			recorder := &captureRecorder{}
			m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, recorder, conformantTrust(t), fixedNow)
			token, err := publish.NewIssueReadTokenSource(m, fixedNow).Token(context.Background(), testTrustRepo)
			if !errors.Is(err, publish.ErrGrantMismatch) || token.Token.Reveal() != "" {
				t.Fatal("different grant returned a token or lacked ErrGrantMismatch")
			}
			if len(recorder.records) != 0 {
				t.Fatal("rejected grant reached the successful-mint audit")
			}
		})
	}
}

func TestIssueReadTokenSourceRevalidatesInstallationBeforeCacheHit(t *testing.T) {
	t.Parallel()
	discoveries, mints := 0, 0
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			discoveries++
			if discoveries == 1 {
				_, _ = fmt.Fprintf(w, `[{"id":777,"app_id":%d,"target_id":%d,"repository_selection":"selected","account":{"login":"freeside-ai","id":%d}}]`, fixtureAppID, testOwnerID, testOwnerID)
			} else {
				_, _ = fmt.Fprint(w, `[]`)
			}
			return
		}
		mints++
		writeFilingTokenResponse(t, w, issueReadGrant)
	})))
	defer srv.Close()
	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, &captureRecorder{}, conformantTrust(t), fixedNow)
	source := publish.NewIssueReadTokenSource(m, fixedNow)
	if _, err := source.Token(context.Background(), testTrustRepo); err != nil {
		t.Fatal(err)
	}
	if token, err := source.Token(context.Background(), testTrustRepo); !errors.Is(err, publish.ErrNoInstallation) || token.Token.Reveal() != "" {
		t.Fatal("cached token survived installation removal")
	}
	if mints != 1 {
		t.Errorf("mints = %d, want 1", mints)
	}
}

func newMintCountingSource(t *testing.T, clock *time.Time) (*publish.CachedTokenSource, *int) {
	t.Helper()
	mints := 0
	srv := newMintServer(t, func(w http.ResponseWriter, _ *http.Request) {
		mints++
		w.WriteHeader(http.StatusCreated)
		fixture, err := os.ReadFile(filepath.Join("testdata", "token-response.json"))
		if err != nil {
			t.Errorf("read fixture: %v", err)
		}
		_, _ = w.Write(fixture)
	})
	t.Cleanup(srv.Close)

	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, &captureRecorder{}, conformantTrust(t), func() time.Time { return *clock })
	return publish.NewCachedTokenSource(m, func() time.Time { return *clock }), &mints
}

func TestCachedTokenSourceReusesUntilExpiry(t *testing.T) {
	t.Parallel()
	clock := fixtureTime
	src, mints := newMintCountingSource(t, &clock)

	first, err := src.Token(context.Background(), testTrustRepo)
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	clock = fixtureTime.Add(30 * time.Minute)
	second, err := src.Token(context.Background(), testTrustRepo)
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if *mints != 1 {
		t.Errorf("minted %d times, want 1", *mints)
	}
	if first.Token.Reveal() != second.Token.Reveal() {
		t.Error("cached call returned a different token")
	}
}

func TestCachedTokenSourceRemintsNearExpiry(t *testing.T) {
	t.Parallel()
	clock := fixtureTime
	src, mints := newMintCountingSource(t, &clock)

	if _, err := src.Token(context.Background(), testTrustRepo); err != nil {
		t.Fatalf("Token: %v", err)
	}
	clock = fixtureTime.Add(59 * time.Minute)
	if _, err := src.Token(context.Background(), testTrustRepo); err != nil {
		t.Fatalf("Token near expiry: %v", err)
	}
	if *mints != 2 {
		t.Errorf("minted %d times, want 2 (re-mint inside the skew)", *mints)
	}
}

func TestCachedTokenSourceRevalidatesInstallationBeforeCacheHit(t *testing.T) {
	t.Parallel()
	discoveries := 0
	mints := 0
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			discoveries++
			if discoveries == 1 {
				_, _ = fmt.Fprintf(w, `[{"id":777,"app_id":%d,"target_id":%d,"repository_selection":"selected","account":{"login":"freeside-ai","id":%d}}]`,
					fixtureAppID, testOwnerID, testOwnerID)
			} else {
				_, _ = fmt.Fprint(w, `[]`)
			}
			return
		}
		mints++
		w.WriteHeader(http.StatusCreated)
		fixture, _ := os.ReadFile(filepath.Join("testdata", "token-response.json"))
		_, _ = w.Write(fixture)
	})))
	defer srv.Close()

	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, &captureRecorder{}, conformantTrust(t), fixedNow)
	src := publish.NewCachedTokenSource(m, fixedNow)
	if _, err := src.Token(context.Background(), testTrustRepo); err != nil {
		t.Fatalf("first Token: %v", err)
	}
	if _, err := src.Token(context.Background(), testTrustRepo); !errors.Is(err, publish.ErrNoInstallation) {
		t.Fatalf("second Token err = %v, want ErrNoInstallation", err)
	}
	if mints != 1 {
		t.Errorf("minted %d times, want the first mint only", mints)
	}
}

type repositoryTrustSource map[string]domain.AutomationTrustProfile

func (s repositoryTrustSource) CurrentTrust(_ context.Context, repo string) (publish.CurrentTrust, error) {
	profile, ok := s[repo]
	if !ok {
		return publish.CurrentTrust{}, nil
	}
	return publish.CurrentTrust{Profile: &profile}, nil
}

func TestCachedTokenSourceIsolatesRegistrations(t *testing.T) {
	t.Parallel()
	const (
		secondOwner   = "freeasinbird"
		secondOwnerID = testOwnerID + 1
		secondAppID   = fixtureAppID + 1
		secondRepoID  = fixtureRepositoryID + 1
		secondRepo    = secondOwner + "/evidence-repo"
	)
	ks := newRegisteredKeystore(t)
	if err := ks.SaveApp(publish.AppCredentials{
		Owner:      secondOwner,
		OwnerID:    secondOwnerID,
		Visibility: publish.AppVisibilityPrivate,
		AppID:      secondAppID,
		Name:       "second-app",
		Key:        fixtureKey(t),
	}); err != nil {
		t.Fatalf("SaveApp(second): %v", err)
	}
	firstJWT, err := publish.AppJWT(fixtureKey(t), fixtureAppID, fixtureTime)
	if err != nil {
		t.Fatal(err)
	}
	secondJWT, err := publish.AppJWT(fixtureKey(t), secondAppID, fixtureTime)
	if err != nil {
		t.Fatal(err)
	}
	mints := map[string]int{}
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			switch auth {
			case "Bearer " + firstJWT.Reveal():
				_, _ = fmt.Fprintf(w, `[{"id":777,"app_id":%d,"target_id":%d,"repository_selection":"selected","account":{"login":"freeside-ai","id":%d}}]`,
					fixtureAppID, testOwnerID, testOwnerID)
			case "Bearer " + secondJWT.Reveal():
				_, _ = fmt.Fprintf(w, `[{"id":777,"app_id":%d,"target_id":%d,"repository_selection":"selected","account":{"login":"%s","id":%d}}]`,
					secondAppID, secondOwnerID, secondOwner, secondOwnerID)
			default:
				t.Errorf("unexpected discovery authorization")
			}
			return
		}
		mints[auth]++
		w.WriteHeader(http.StatusCreated)
		fixture, _ := os.ReadFile(filepath.Join("testdata", "token-response.json"))
		if auth == "Bearer "+secondJWT.Reveal() {
			fixture = bytes.Replace(fixture, []byte(`"id": 990011`), []byte(`"id": 990012`), 1)
		}
		_, _ = w.Write(fixture)
	})))
	defer srv.Close()

	firstProfile := trustProfileForRepo(t, testTrustRepo)
	secondProfile := trustProfileForRepoID(t, secondRepo, secondRepoID)
	trust := repositoryTrustSource{testTrustRepo: firstProfile, secondRepo: secondProfile}
	m := newCoveredMinter(ks, srv.Client(), srv.URL, &captureRecorder{}, trust, fixedNow)
	src := publish.NewCachedTokenSource(m, fixedNow)

	var tokens []publish.InstallationToken
	for _, repo := range []string{testTrustRepo, secondRepo, testTrustRepo, secondRepo} {
		token, err := src.Token(context.Background(), repo)
		if err != nil {
			t.Fatalf("Token(%s): %v", repo, err)
		}
		tokens = append(tokens, token)
	}
	if got := mints["Bearer "+firstJWT.Reveal()]; got != 1 {
		t.Errorf("first registration minted %d times, want 1", got)
	}
	if got := mints["Bearer "+secondJWT.Reveal()]; got != 1 {
		t.Errorf("second registration minted %d times, want 1", got)
	}
	for _, index := range []int{0, 2} {
		if tokens[index].RegistrationID != fixtureAppID || tokens[index].InstallationID != 777 ||
			tokens[index].RepositoryID != fixtureRepositoryID {
			t.Errorf("first registration token %d binding = %+v", index, tokens[index])
		}
	}
	for _, index := range []int{1, 3} {
		if tokens[index].RegistrationID != secondAppID || tokens[index].InstallationID != 777 ||
			tokens[index].RepositoryID != secondRepoID {
			t.Errorf("second registration token %d binding = %+v", index, tokens[index])
		}
	}
}

func TestCachedTokenSourceValidation(t *testing.T) {
	t.Parallel()
	clock := fixtureTime
	src, _ := newMintCountingSource(t, &clock)
	if _, err := src.Token(context.Background(), ""); err == nil {
		t.Error("empty repo accepted, want error")
	}
}

func TestCheckRerunTokenSourceMintsOnlyRerun(t *testing.T) {
	t.Parallel()
	want := publish.Permissions{Actions: "write", Metadata: "read"}
	if publish.CheckRerunPermissions != want {
		t.Fatalf("CheckRerunPermissions = %+v, want %+v", publish.CheckRerunPermissions, want)
	}
	for name, scopes := range map[string]map[string]string{
		"exact":             {"actions": "write", "metadata": "read"},
		"read only":         {"actions": "read", "metadata": "read"},
		"publication scope": {"actions": "write", "metadata": "read", "contents": "write"},
	} {
		t.Run(name, func(t *testing.T) {
			var requested map[string]string
			srv := newMintServer(t, func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Permissions map[string]string `json:"permissions"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				requested = request.Permissions
				writeFilingTokenResponse(t, w, scopes)
			})
			defer srv.Close()
			recorder := &captureRecorder{}
			m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, recorder, conformantTrust(t), fixedNow)
			token, err := publish.NewCheckRerunTokenSource(m, fixedNow).Token(context.Background(), testTrustRepo)
			if len(requested) != 2 || requested["actions"] != "write" || requested["metadata"] != "read" {
				t.Errorf("mint request permissions = %v", requested)
			}
			if name == "exact" {
				if err != nil || token.Permissions != want || len(recorder.records) != 1 {
					t.Fatalf("exact grant: permissions %+v, audits %d, err %v", token.Permissions, len(recorder.records), err)
				}
				return
			}
			if !errors.Is(err, publish.ErrGrantMismatch) || token.Token.Reveal() != "" || len(recorder.records) != 0 {
				t.Fatal("a different grant returned a token, lacked ErrGrantMismatch, or reached the audit")
			}
		})
	}
}

func TestHandBackLabelTokenSourceMintsOnlyLabelRemoval(t *testing.T) {
	t.Parallel()
	want := publish.Permissions{PullRequests: "write", Metadata: "read"}
	if publish.HandBackLabelPermissions != want {
		t.Fatalf("HandBackLabelPermissions = %+v, want %+v", publish.HandBackLabelPermissions, want)
	}
	for name, scopes := range map[string]map[string]string{
		"exact":             {"pull_requests": "write", "metadata": "read"},
		"read only":         {"pull_requests": "read", "metadata": "read"},
		"publication scope": {"pull_requests": "write", "metadata": "read", "contents": "write"},
		"issues scope":      {"pull_requests": "write", "metadata": "read", "issues": "write"},
	} {
		t.Run(name, func(t *testing.T) {
			var requested map[string]string
			srv := newMintServer(t, func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Permissions map[string]string `json:"permissions"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				requested = request.Permissions
				writeFilingTokenResponse(t, w, scopes)
			})
			defer srv.Close()
			recorder := &captureRecorder{}
			m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, recorder, conformantTrust(t), fixedNow)
			token, err := publish.NewHandBackLabelTokenSource(m, fixedNow).Token(context.Background(), testTrustRepo)
			if len(requested) != 2 || requested["pull_requests"] != "write" || requested["metadata"] != "read" {
				t.Errorf("mint request permissions = %v", requested)
			}
			if name == "exact" {
				if err != nil || token.Permissions != want || len(recorder.records) != 1 {
					t.Fatalf("exact grant: permissions %+v, audits %d, err %v", token.Permissions, len(recorder.records), err)
				}
				return
			}
			if !errors.Is(err, publish.ErrGrantMismatch) || token.Token.Reveal() != "" || len(recorder.records) != 0 {
				t.Fatal("a different grant returned a token, lacked ErrGrantMismatch, or reached the audit")
			}
		})
	}
}

func TestHandBackLabelTokenSourceRevalidatesInstallationBeforeCacheHit(t *testing.T) {
	t.Parallel()
	var discoveries, mints atomic.Int32
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			if discoveries.Add(1) == 1 {
				_, _ = fmt.Fprintf(w, `[{"id":777,"app_id":%d,"target_id":%d,"repository_selection":"selected","account":{"login":"freeside-ai","id":%d}}]`, fixtureAppID, testOwnerID, testOwnerID)
			} else {
				_, _ = fmt.Fprint(w, `[]`)
			}
			return
		}
		mints.Add(1)
		writeFilingTokenResponse(t, w, map[string]string{"pull_requests": "write", "metadata": "read"})
	})))
	defer srv.Close()
	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, &captureRecorder{}, conformantTrust(t), fixedNow)
	source := publish.NewHandBackLabelTokenSource(m, fixedNow)
	if _, err := source.Token(context.Background(), testTrustRepo); err != nil {
		t.Fatal(err)
	}
	if token, err := source.Token(context.Background(), testTrustRepo); !errors.Is(err, publish.ErrNoInstallation) || token.Token.Reveal() != "" {
		t.Fatal("cached label-removal token survived installation removal")
	}
	if got := mints.Load(); got != 1 {
		t.Errorf("mints = %d, want 1", got)
	}
}
