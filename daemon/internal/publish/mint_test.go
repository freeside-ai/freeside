package publish_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const fixtureTokenValue = "ghs_" + "FIXTURETOKENFIXTURETOKEN0000"

type captureRecorder struct {
	records []publish.MintRecord
	err     error
}

func (r *captureRecorder) RecordMint(rec publish.MintRecord) error {
	if r.err != nil {
		return r.err
	}
	r.records = append(r.records, rec)
	return nil
}

func newRegisteredKeystore(t *testing.T) *publish.Keystore {
	t.Helper()
	ks := newTestKeystore(t)
	if err := ks.SaveApp(publish.AppCredentials{
		Owner:         "freeside-ai",
		OwnerID:       testOwnerID,
		Visibility:    publish.AppVisibilityPrivate,
		AppID:         fixtureAppID,
		Name:          "freeside-publish",
		Slug:          "freeside-publish",
		ClientID:      "Iv1.deadbeefdeadbeef",
		Key:           fixtureKey(t),
		WebhookSecret: publish.Secret("whsec_WEBHOOKWEBHOOK"),
		ClientSecret:  publish.Secret("cs_CLIENTSECRETCLIENTSECRET"),
	}); err != nil {
		t.Fatalf("SaveApp: %v", err)
	}
	return ks
}

func fixedNow() time.Time { return fixtureTime }

func newCoveredMinter(
	ks *publish.Keystore,
	client *http.Client,
	baseURL string,
	recorder publish.Recorder,
	trust publish.TrustSource,
	now func() time.Time,
) *publish.Minter {
	return publish.NewMinterWithJanitor(
		ks,
		client,
		baseURL,
		recorder,
		trust,
		now,
		activeJanitorStatus{},
	)
}

func newMintServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	return httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			_, _ = io.WriteString(w, `[{"id":777,"app_id":`+
				fmt.Sprint(fixtureAppID)+`,"target_id":`+fmt.Sprint(testOwnerID)+
				`,"repository_selection":"selected"`+
				`,"account":{"login":"freeside-ai","id":`+
				fmt.Sprint(testOwnerID)+`}}]`)
			return
		}
		handler(w, r)
	})))
}

func TestMintInstallationToken(t *testing.T) {
	t.Parallel()
	ks := newRegisteredKeystore(t)
	wantJWT, err := publish.AppJWT(fixtureKey(t), fixtureAppID, fixtureTime)
	if err != nil {
		t.Fatal(err)
	}

	var gotBody []byte
	srv := newMintServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/777/access_tokens" {
			t.Errorf("request = %s %s, want POST /app/installations/777/access_tokens", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantJWT.Reveal() {
			t.Error("Authorization header does not carry the App JWT")
		}
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept = %q", got)
		}
		if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
			t.Errorf("X-GitHub-Api-Version = %q", got)
		}
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
		fixture, err := os.ReadFile(filepath.Join("testdata", "token-response.json"))
		if err != nil {
			t.Errorf("read fixture: %v", err)
		}
		_, _ = w.Write(fixture)
	})
	defer srv.Close()

	rec := &captureRecorder{}
	m := newCoveredMinter(ks, srv.Client(), srv.URL, rec, conformantTrust(t), fixedNow)
	tok, err := m.MintInstallationToken(context.Background(), testTrustRepo)
	if err != nil {
		t.Fatalf("MintInstallationToken: %v", err)
	}

	golden.Assert(t, "mint-request", gotBody)

	if tok.Token.Reveal() != fixtureTokenValue {
		t.Error("token does not match the fixture response")
	}
	if want := time.Date(2026, 7, 16, 13, 0, 0, 0, time.UTC); !tok.ExpiresAt.Equal(want) {
		t.Errorf("ExpiresAt = %v, want %v", tok.ExpiresAt, want)
	}
	if tok.Repo != testTrustRepo {
		t.Errorf("Repo = %q", tok.Repo)
	}
	if tok.RegistrationID != fixtureAppID || tok.InstallationID != 777 {
		t.Errorf("token binding = %+v", tok)
	}
	if tok.RepositoryID != fixtureRepositoryID {
		t.Errorf("token repository ID = %d, want %d", tok.RepositoryID, fixtureRepositoryID)
	}
	if tok.Permissions != publish.PublishPermissions {
		t.Errorf("granted permissions = %+v, want %+v", tok.Permissions, publish.PublishPermissions)
	}

	if len(rec.records) != 1 {
		t.Fatalf("recorded %d mints, want 1", len(rec.records))
	}
	r := rec.records[0]
	if r.Requested != publish.PublishPermissions || r.Granted != publish.PublishPermissions {
		t.Errorf("record scopes = %+v", r)
	}
	if r.RegistrationID != fixtureAppID || r.InstallationID != 777 ||
		r.RepositoryID != fixtureRepositoryID || r.Repo != testTrustRepo {
		t.Errorf("record identity = %+v", r)
	}
	if !r.MintedAt.Equal(fixtureTime) {
		t.Errorf("MintedAt = %v, want %v", r.MintedAt, fixtureTime)
	}

	line, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(line), fixtureTokenValue) || strings.Contains(string(line), `"token"`) {
		t.Errorf("audit record carries token material: %s", line)
	}
}

func TestMintRejectsGrantMismatch(t *testing.T) {
	t.Parallel()
	const (
		expiry    = `"expires_at":"2026-07-16T13:00:00Z"`
		wantRepos = `"repository_selection":"selected","repositories":[{"id":990011,"name":"evidence-repo"}]`
		wantPerms = `"permissions":{"actions":"read","administration":"read","contents":"write","environments":"read","pull_requests":"write","metadata":"read"}`
	)
	cases := []struct {
		name string
		body string
	}{
		{"narrower permissions", `{"token":"` + fixtureTokenValue + `",` + expiry + `,` +
			`"permissions":{"contents":"write","metadata":"read"},` + wantRepos + `}`},
		{"extra permission key", `{"token":"` + fixtureTokenValue + `",` + expiry + `,` +
			`"permissions":{"actions":"read","administration":"read","contents":"write","environments":"read","pull_requests":"write","metadata":"read","issues":"write"},` + wantRepos + `}`},
		{"workflows under block", `{"token":"` + fixtureTokenValue + `",` + expiry + `,` +
			`"permissions":{"actions":"read","administration":"read","contents":"write","environments":"read","pull_requests":"write","metadata":"read","workflows":"write"},` + wantRepos + `}`},
		{"credential-shaped permission", `{"token":"` + fixtureTokenValue + `",` + expiry + `,` +
			`"permissions":{"actions":"read","administration":"read","contents":"` + fixtureTokenValue + `","environments":"read","pull_requests":"write","metadata":"read"},` + wantRepos + `}`},
		{"all repositories", `{"token":"` + fixtureTokenValue + `",` + expiry + `,` +
			wantPerms + `,"repository_selection":"all","repositories":[]}`},
		{"credential-shaped repository selection", `{"token":"` + fixtureTokenValue + `",` + expiry + `,` +
			wantPerms + `,"repository_selection":"` + fixtureTokenValue + `","repositories":[]}`},
		{"different repository ID", `{"token":"` + fixtureTokenValue + `",` + expiry + `,` +
			wantPerms + `,"repository_selection":"selected","repositories":[{"id":990012,"name":"evidence-repo"}]}`},
		{"different repository", `{"token":"` + fixtureTokenValue + `",` + expiry + `,` +
			wantPerms + `,"repository_selection":"selected","repositories":[{"id":990011,"name":"other-repo"}]}`},
		{"credential-shaped repository", `{"token":"` + fixtureTokenValue + `",` + expiry + `,` +
			wantPerms + `,"repository_selection":"selected","repositories":[{"id":990011,"name":"` + fixtureTokenValue + `"}]}`},
		{"extra repository", `{"token":"` + fixtureTokenValue + `",` + expiry + `,` +
			wantPerms + `,"repository_selection":"selected","repositories":[{"id":990011,"name":"evidence-repo"},{"id":990012,"name":"other-repo"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ks := newRegisteredKeystore(t)
			srv := newMintServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, tc.body)
			})
			defer srv.Close()

			rec := &captureRecorder{}
			m := newCoveredMinter(ks, srv.Client(), srv.URL, rec, conformantTrust(t), fixedNow)
			_, err := m.MintInstallationToken(context.Background(), testTrustRepo)
			if !errors.Is(err, publish.ErrGrantMismatch) {
				t.Fatalf("err = %v, want ErrGrantMismatch", err)
			}
			if strings.Contains(err.Error(), fixtureTokenValue) {
				t.Errorf("error carries the token: %v", err)
			}
			if len(rec.records) != 0 {
				t.Errorf("rejected mint recorded %d audit rows, want 0", len(rec.records))
			}
		})
	}
}

func TestMintRejectsUnusableToken(t *testing.T) {
	t.Parallel()
	const wantPerms = `"permissions":{"actions":"read","administration":"read","contents":"write","environments":"read","pull_requests":"write","metadata":"read"}`
	cases := []struct {
		name string
		body string
	}{
		{"empty token", `{"token":"","expires_at":"2026-07-16T13:00:00Z",` +
			wantPerms + `,` +
			`"repository_selection":"selected","repositories":[{"id":990011,"name":"evidence-repo"}]}`},
		{"expired token", `{"token":"` + fixtureTokenValue + `","expires_at":"2026-07-16T11:00:00Z",` +
			wantPerms + `,` +
			`"repository_selection":"selected","repositories":[{"id":990011,"name":"evidence-repo"}]}`},
		{"credential-shaped invalid expiry", `{"token":"` + fixtureTokenValue + `","expires_at":"` + fixtureTokenValue + `",` +
			wantPerms + `,` +
			`"repository_selection":"selected","repositories":[{"id":990011,"name":"evidence-repo"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ks := newRegisteredKeystore(t)
			srv := newMintServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, tc.body)
			})
			defer srv.Close()

			rec := &captureRecorder{}
			m := newCoveredMinter(ks, srv.Client(), srv.URL, rec, conformantTrust(t), fixedNow)
			_, err := m.MintInstallationToken(context.Background(), testTrustRepo)
			if err == nil {
				t.Error("unusable token accepted, want error")
			}
			for _, needle := range []string{fixtureTokenValue, "2026-07-16T11:00:00Z"} {
				if strings.Contains(err.Error(), needle) {
					t.Errorf("unusable-token error carries response value %q: %v", needle, err)
				}
			}
			if len(rec.records) != 0 {
				t.Errorf("unusable mint recorded %d audit rows, want 0", len(rec.records))
			}
		})
	}
}

func TestMintAPIError(t *testing.T) {
	t.Parallel()
	ks := newRegisteredKeystore(t)
	srv := newMintServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"message":"boom ghs_LEAKYBODYVALUE"}`)
	})
	defer srv.Close()

	rec := &captureRecorder{}
	m := newCoveredMinter(ks, srv.Client(), srv.URL, rec, conformantTrust(t), fixedNow)
	_, err := m.MintInstallationToken(context.Background(), testTrustRepo)
	if !errors.Is(err, publish.ErrGitHubAPI) {
		t.Fatalf("err = %v, want ErrGitHubAPI", err)
	}
	var apiErr *publish.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusInternalServerError {
		t.Errorf("err = %v, want *APIError with status 500", err)
	}
	if strings.Contains(err.Error(), "LEAKYBODYVALUE") {
		t.Errorf("error carries response body: %v", err)
	}
	if len(rec.records) != 0 {
		t.Errorf("failed mint recorded %d audit rows, want 0", len(rec.records))
	}
}

func TestMintFailsWhenRecorderFails(t *testing.T) {
	t.Parallel()
	ks := newRegisteredKeystore(t)
	srv := newMintServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fixture, _ := os.ReadFile(filepath.Join("testdata", "token-response.json"))
		_, _ = w.Write(fixture)
	})
	defer srv.Close()

	rec := &captureRecorder{err: errors.New("audit disk full")}
	m := newCoveredMinter(ks, srv.Client(), srv.URL, rec, conformantTrust(t), fixedNow)
	if _, err := m.MintInstallationToken(context.Background(), testTrustRepo); err == nil {
		t.Error("mint succeeded with a failing recorder, want error")
	}
}

func TestMintValidation(t *testing.T) {
	t.Parallel()
	ks := newRegisteredKeystore(t)
	m := newCoveredMinter(ks, http.DefaultClient, "http://unreachable.invalid", &captureRecorder{}, conformantTrust(t), fixedNow)
	if _, err := m.MintInstallationToken(context.Background(), "repo"); err == nil {
		t.Error("bare repository name accepted, want error")
	}
	if _, err := m.MintInstallationToken(context.Background(), ""); err == nil {
		t.Error("empty repo accepted, want error")
	}
}

func TestMintRejectsRepositoryOutsideTrustedSet(t *testing.T) {
	t.Parallel()
	requests := 0
	client := &http.Client{Transport: cleanupTransportFunc(func(*http.Request) (*http.Response, error) {
		requests++
		return nil, errors.New("request should not be sent")
	})}
	m := newCoveredMinter(
		newRegisteredKeystore(t),
		client,
		"https://api.github.test",
		&captureRecorder{},
		memoryTrustSource{},
		fixedNow,
	)
	_, err := m.MintInstallationToken(context.Background(), testTrustRepo)
	if !errors.Is(err, publish.ErrTrustProfileDrift) {
		t.Fatalf("err = %v, want ErrTrustProfileDrift", err)
	}
	if requests != 0 {
		t.Errorf("sent %d GitHub requests before the trust gate, want 0", requests)
	}
}

func TestMintRejectsRegistrationChangeAfterResolution(t *testing.T) {
	t.Parallel()
	ks := newRegisteredKeystore(t)
	tokenRequests := 0
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			_, _ = io.WriteString(w, `[{"id":777,"app_id":`+
				fmt.Sprint(fixtureAppID)+`,"target_id":`+fmt.Sprint(testOwnerID)+
				`,"repository_selection":"selected"`+
				`,"account":{"login":"freeside-ai","id":`+fmt.Sprint(testOwnerID)+`}}]`)
			if err := ks.SaveApp(publish.AppCredentials{
				Owner:      "freeside-ai",
				OwnerID:    testOwnerID,
				Visibility: publish.AppVisibilityPrivate,
				AppID:      fixtureAppID + 1,
				Name:       "replacement-app",
				Key:        fixtureKey(t),
			}); err != nil {
				t.Errorf("replace registration: %v", err)
			}
			return
		}
		tokenRequests++
		w.WriteHeader(http.StatusCreated)
	})))
	defer srv.Close()

	rec := &captureRecorder{}
	m := newCoveredMinter(ks, srv.Client(), srv.URL, rec, conformantTrust(t), fixedNow)
	if _, err := m.MintInstallationToken(context.Background(), testTrustRepo); !errors.Is(err, publish.ErrInstallationResolution) {
		t.Fatalf("err = %v, want ErrInstallationResolution", err)
	}
	if tokenRequests != 0 || len(rec.records) != 0 {
		t.Errorf("registration change reached %d token requests and %d audit rows", tokenRequests, len(rec.records))
	}
}

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
}

func TestStoreRecorder(t *testing.T) {
	t.Parallel()
	ks := newRegisteredKeystore(t)
	srv := newMintServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fixture, _ := os.ReadFile(filepath.Join("testdata", "token-response.json"))
		_, _ = w.Write(fixture)
	})
	defer srv.Close()

	s := newTestStore(t)
	rec, err := publish.NewStoreRecorder(s)
	if err != nil {
		t.Fatalf("NewStoreRecorder: %v", err)
	}
	m := newCoveredMinter(ks, srv.Client(), srv.URL, rec, conformantTrust(t), fixedNow)
	if _, err := m.MintInstallationToken(context.Background(), testTrustRepo); err != nil {
		t.Fatalf("MintInstallationToken: %v", err)
	}

	var audits []store.MintAudit
	err = s.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		audits, err = tx.ListMintAudits(context.Background())
		return err
	})
	if err != nil {
		t.Fatalf("ListMintAudits: %v", err)
	}
	if len(audits) != 1 {
		t.Fatalf("recorded %d audits, want 1", len(audits))
	}
	got := audits[0]
	if got.RegistrationID != fixtureAppID || got.InstallationID != 777 ||
		got.RepositoryID != fixtureRepositoryID || got.Repo != testTrustRepo {
		t.Errorf("audit identity = %+v", got)
	}
	if !got.MintedAt.Equal(fixtureTime) {
		t.Errorf("MintedAt = %v, want %v", got.MintedAt, fixtureTime)
	}
	want := publish.PublishPermissions
	if got.RequestedIssues != "" || got.GrantedIssues != "" {
		t.Error("publication audit carries an issues scope")
	}
	if got.RequestedContents != want.Contents || got.RequestedPullRequests != want.PullRequests ||
		got.RequestedMetadata != want.Metadata || got.GrantedContents != want.Contents ||
		got.GrantedPullRequests != want.PullRequests || got.GrantedMetadata != want.Metadata {
		t.Errorf("audit scopes = %+v, want %+v for requested and granted", got, want)
	}
}

func TestStoreRecorderFailsClosed(t *testing.T) {
	t.Parallel()
	if _, err := publish.NewStoreRecorder(nil); err == nil {
		t.Error("NewStoreRecorder(nil) succeeded, want error")
	}

	ks := newRegisteredKeystore(t)
	srv := newMintServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fixture, _ := os.ReadFile(filepath.Join("testdata", "token-response.json"))
		_, _ = w.Write(fixture)
	})
	defer srv.Close()

	s := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	rec, err := publish.NewStoreRecorder(s)
	if err != nil {
		t.Fatalf("NewStoreRecorder: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	m := newCoveredMinter(ks, srv.Client(), srv.URL, rec, conformantTrust(t), fixedNow)
	if _, err := m.MintInstallationToken(context.Background(), testTrustRepo); err == nil {
		t.Error("mint succeeded with an unwritable audit store, want error")
	}
}

func TestNewMinterRefusesPublicationMintWithoutAJanitor(t *testing.T) {
	t.Parallel()
	requests := 0
	client := &http.Client{Transport: cleanupTransportFunc(func(*http.Request) (*http.Response, error) {
		requests++
		return nil, errors.New("request should not be sent")
	})}
	rec := &captureRecorder{}
	m := publish.NewMinter(newRegisteredKeystore(t), client, "https://api.github.test", rec, conformantTrust(t), fixedNow)
	if _, err := m.MintInstallationToken(context.Background(), testTrustRepo); !errors.Is(err, publish.ErrJanitorInactive) {
		t.Fatalf("err = %v, want ErrJanitorInactive", err)
	}
	if requests != 0 || len(rec.records) != 0 {
		t.Errorf("janitor-less mint sent %d requests and recorded %d audits, want none", requests, len(rec.records))
	}
}

func TestMinterNeverFollowsARedirect(t *testing.T) {
	t.Parallel()
	followed := 0
	srv := newMintServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed++
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	defer srv.Close()
	rec := &captureRecorder{}
	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, rec, conformantTrust(t), fixedNow)
	tok, err := m.MintInstallationToken(context.Background(), testTrustRepo)
	var apiErr *publish.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTemporaryRedirect || tok.Token.Reveal() != "" {
		t.Fatalf("redirected mint = %v, want the 307 as an APIError", err)
	}
	if followed != 0 || len(rec.records) != 0 {
		t.Errorf("redirect followed %d times with %d audits, want none", followed, len(rec.records))
	}
}

func TestNewMinterTrimsATrailingSlashFromItsBaseURL(t *testing.T) {
	t.Parallel()
	srv := newMintServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/installations/777/access_tokens" {
			t.Errorf("mint path = %q, want no doubled separator", r.URL.Path)
		}
		writeFilingTokenResponse(t, w, map[string]string{"issues": "read", "metadata": "read"})
	})
	defer srv.Close()
	minter := publish.NewMinter(newRegisteredKeystore(t), srv.Client(), srv.URL+"/", &captureRecorder{}, nil, fixedNow)
	source := publish.NewIssueInspectionTokenSource(
		minter, &onboardingAuthoritySource{authority: trustedIssueInspectionAuthority()},
		fixtureAppID, fixtureRepositoryID,
	)
	if _, err := source.Token(context.Background(), testTrustRepo); err != nil {
		t.Fatal(err)
	}
}

func TestMintStampsTheAuditAtTheInstantItJudgedTheExpiry(t *testing.T) {
	t.Parallel()
	var responded atomic.Bool
	var readsAfterResponse atomic.Int64
	now := func() time.Time {
		if !responded.Load() {
			return fixtureTime
		}
		return fixtureTime.Add(time.Duration(readsAfterResponse.Add(1)) * time.Second)
	}
	srv := newMintServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fixture, err := os.ReadFile(filepath.Join("testdata", "token-response.json"))
		if err != nil {
			t.Errorf("read fixture: %v", err)
		}
		responded.Store(true)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(fixture)
	})
	defer srv.Close()
	rec := &captureRecorder{}
	m := newCoveredMinter(newRegisteredKeystore(t), srv.Client(), srv.URL, rec, conformantTrust(t), now)
	if _, err := m.MintInstallationToken(context.Background(), testTrustRepo); err != nil {
		t.Fatal(err)
	}
	if want := fixtureTime.Add(time.Second); len(rec.records) != 1 || !rec.records[0].MintedAt.Equal(want) {
		t.Fatalf("audit = %+v, want one stamped at the first read after the response, %v", rec.records, want)
	}
}
