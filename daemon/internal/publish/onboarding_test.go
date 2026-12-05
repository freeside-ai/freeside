package publish_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const fixtureRepositoryOwnerID = int64(98765)

type credentialForge struct {
	t *testing.T

	mu           sync.Mutex
	installed    bool
	public       bool
	appID        int64
	trailing     bool
	installedFor int64
	authenticate bool
}

func newCredentialForge(t *testing.T) *credentialForge {
	t.Helper()
	return &credentialForge{
		t: t, public: true, appID: fixtureAppID, installedFor: fixtureAppID,
	}
}

func (f *credentialForge) setInstalled(installed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installed = installed
}

func (f *credentialForge) setPublic(public bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.public = public
}

func (f *credentialForge) setAuthenticate(authenticate bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.authenticate = authenticate
}

func (f *credentialForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	installed, public, appID, trailing, installedFor, authenticate := f.installed, f.public, f.appID, f.trailing, f.installedFor, f.authenticate
	f.mu.Unlock()

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/app-manifests/CODE123/conversions":
		raw, err := os.ReadFile(filepath.Join("testdata", "conversion-response.json"))
		if err != nil {
			f.t.Errorf("read conversion fixture: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var response map[string]any
		if err := json.Unmarshal(raw, &response); err != nil {
			f.t.Errorf("decode conversion fixture: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		response["owner"].(map[string]any)["type"] = "User"
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(response)
	case r.Method == http.MethodGet && r.URL.Path == "/app":
		if r.Header.Get("Authorization") == "" {
			f.t.Error("authenticated App request has no authorization")
		}
		if authenticate && requestJWTIssuer(f.t, r) != appID {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": appID, "name": "freeside-publish", "slug": "freeside-publish",
			"client_id": "Iv1.deadbeefdeadbeef",
			"owner":     map[string]any{"login": "freeside-ai", "id": testOwnerID},
		})
		if trailing {
			_, _ = io.WriteString(w, "garbage")
		}
	case r.Method == http.MethodGet && r.URL.Path == "/apps/freeside-publish":
		if !public {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": appID})
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		if r.URL.Query().Get("per_page") != "100" || r.URL.Query().Get("page") != "1" {
			f.t.Errorf("installation query = %q", r.URL.RawQuery)
		}
		if !installed || requestJWTIssuer(f.t, r) != installedFor {
			_, _ = io.WriteString(w, "[]")
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id": 777, "app_id": installedFor,
			"target_id":            fixtureRepositoryOwnerID,
			"repository_selection": "selected",
			"account": map[string]any{
				"login": "repo-org", "id": fixtureRepositoryOwnerID,
			},
		}})
	default:
		f.t.Errorf("unexpected forge request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func requestJWTIssuer(t *testing.T, r *http.Request) int64 {
	t.Helper()
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Errorf("authorization is not a JWT")
		return 0
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Errorf("decode JWT claims: %v", err)
		return 0
	}
	var claims struct {
		Iss string `json:"iss"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Errorf("decode JWT claims JSON: %v", err)
		return 0
	}
	issuer, err := strconv.ParseInt(claims.Iss, 10, 64)
	if err != nil {
		t.Errorf("parse JWT issuer: %v", err)
		return 0
	}
	return issuer
}

func publicFixtureRegistration() publish.AppRegistration {
	return publish.AppRegistration{
		Owner: "freeside-ai", OwnerID: testOwnerID,
		Visibility: publish.AppVisibilityPublic,
		AppID:      fixtureAppID, Name: "freeside-publish", Slug: "freeside-publish",
		ClientID: "Iv1.deadbeefdeadbeef",
	}
}

func publicFixtureCredentials(t *testing.T) publish.AppCredentials {
	t.Helper()
	registration := publicFixtureRegistration()
	return publish.AppCredentials{
		Owner: registration.Owner, OwnerID: registration.OwnerID,
		Visibility: registration.Visibility, AppID: registration.AppID,
		Name: registration.Name, Slug: registration.Slug, ClientID: registration.ClientID,
		Key: fixtureKey(t),
	}
}

func newTestOnboarder(
	t *testing.T,
	ks *publish.Keystore,
	janitor publish.JanitorStatus,
) (*publish.CredentialOnboarder, *credentialForge, *httptest.Server) {
	t.Helper()
	forge := newCredentialForge(t)
	srv := httptest.NewServer(strayrequest.Ignore(forge))
	t.Cleanup(srv.Close)
	return publish.NewCredentialOnboarder(
		ks,
		srv.Client(),
		srv.URL,
		"https://github.example",
		fixedNow,
		janitor,
	), forge, srv
}

func TestCredentialOnboardingRegistrationAndInstallationFlow(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	onboarder, forge, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
	request := publish.CredentialRequest{
		Operator: "freeside-ai", OperatorID: testOwnerID,
		RepositoryOwner: "repo-org",
		Manifest:        publish.Manifest{URL: "https://freeside.example"},
	}

	step, err := onboarder.Next(context.Background(), request)
	if err != nil {
		t.Fatalf("Next without registration: %v", err)
	}
	if step.Kind != publish.CredentialStepRegister ||
		step.ManifestAction != "https://github.example/settings/apps/new" {
		t.Fatalf("registration step = %+v", step)
	}
	var manifest publish.Manifest
	if err := json.Unmarshal([]byte(step.ManifestFields.Get("manifest")), &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if !manifest.Public || manifest.Name != "freeside-freeside-ai" {
		t.Errorf("public manifest = %+v", manifest)
	}

	creds, err := onboarder.CompleteRegistration(
		context.Background(),
		"CODE123",
		request.Operator,
		request.OperatorID,
	)
	if err != nil {
		t.Fatalf("CompleteRegistration: %v", err)
	}
	if creds.Visibility != publish.AppVisibilityPublic || creds.KeyID == "" {
		t.Errorf("registered credentials = %+v", creds)
	}

	step, err = onboarder.Next(context.Background(), request)
	if err != nil {
		t.Fatalf("Next without installation: %v", err)
	}
	if step.Kind != publish.CredentialStepInstall ||
		step.URL != "https://github.example/apps/freeside-publish/installations/new" ||
		!step.OrganizationApprovalMayBeNeeded {
		t.Fatalf("installation step = %+v", step)
	}

	go func() {
		time.Sleep(20 * time.Millisecond)
		forge.setInstalled(true)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	binding, err := onboarder.WaitForInstallation(
		ctx,
		fixtureAppID,
		"repo-org",
		5*time.Millisecond,
	)
	if err != nil {
		t.Fatalf("WaitForInstallation: %v", err)
	}
	if binding.RegistrationID != fixtureAppID ||
		binding.InstallationID != 777 ||
		binding.AccountID != fixtureRepositoryOwnerID {
		t.Errorf("binding = %+v", binding)
	}
}

func TestCredentialOnboardingImportsPerMachineKey(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
	registration := publicFixtureRegistration()
	request := publish.CredentialRequest{
		Operator: "freeside-ai", OperatorID: testOwnerID,
		RepositoryOwner: "repo-org", Registration: &registration,
	}

	step, err := onboarder.Next(context.Background(), request)
	if err != nil {
		t.Fatalf("Next without machine key: %v", err)
	}
	if step.Kind != publish.CredentialStepKey ||
		step.URL != "https://github.example/settings/apps/freeside-publish" {
		t.Fatalf("machine-key step = %+v", step)
	}

	raw := fixtureKeyPEM(t)
	creds, err := onboarder.ImportKey(context.Background(), registration, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("ImportKey: %v", err)
	}
	if creds.KeyID == "" {
		t.Fatal("ImportKey recorded no key fingerprint")
	}
	stored, err := ks.LoadApp(testOwnerID)
	if err != nil {
		t.Fatalf("LoadApp: %v", err)
	}
	if stored.KeyID != creds.KeyID || stored.AppID != registration.AppID {
		t.Errorf("stored credentials = %+v, imported = %+v", stored, creds)
	}
}

func TestCredentialOnboardingScopesInstallationToSelectedRegistration(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
		t.Fatal(err)
	}
	other := publish.AppCredentials{
		Owner: "other-operator", OwnerID: testOwnerID + 1,
		Visibility: publish.AppVisibilityPublic,
		AppID:      fixtureAppID + 1, Name: "other-app", Slug: "other-app",
		ClientID: "Iv1.other", Key: fixtureKey(t),
	}
	if err := ks.SaveApp(other); err != nil {
		t.Fatal(err)
	}
	onboarder, forge, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
	forge.installedFor = other.AppID
	forge.setInstalled(true)
	registration := publicFixtureRegistration()
	step, err := onboarder.Next(context.Background(), publish.CredentialRequest{
		Operator: "freeside-ai", OperatorID: testOwnerID,
		RepositoryOwner: "repo-org", Registration: &registration,
	})
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if step.Kind != publish.CredentialStepInstall {
		t.Fatalf("step kind = %q, want selected registration's install prerequisite", step.Kind)
	}
}

func TestCredentialOnboardingKeyRotationPreservesManifestSecrets(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	existing := publicFixtureCredentials(t)
	existing.WebhookSecret = publish.Secret("webhook-existing")
	existing.ClientSecret = publish.Secret("client-existing")
	if err := ks.SaveApp(existing); err != nil {
		t.Fatal(err)
	}
	onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
	raw := fixtureKeyPEM(t)
	if _, err := onboarder.ImportKey(
		context.Background(),
		publicFixtureRegistration(),
		bytes.NewReader(raw),
	); err != nil {
		t.Fatalf("ImportKey: %v", err)
	}
	stored, err := ks.LoadApp(testOwnerID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.WebhookSecret.Reveal() != "webhook-existing" ||
		stored.ClientSecret.Reveal() != "client-existing" {
		t.Error("machine-key rotation erased one-time manifest secrets")
	}
}

func TestCredentialOnboardingRejectsUnsafeSlug(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
	registration := publicFixtureRegistration()
	registration.Slug = ".."
	if _, err := onboarder.KeySettingsURL(registration); err == nil {
		t.Fatal("KeySettingsURL accepted a path-relative App slug")
	}
}

func TestCredentialOnboardingRejectsUntrustedKeyOrAppMetadata(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		mutate    func(*credentialForge)
		pemPrefix string
		pemSuffix string
		want      error
	}{
		{
			name: "wrong canonical App",
			mutate: func(f *credentialForge) {
				f.appID = fixtureAppID + 1
			},
			want: publish.ErrAppRegistrationMismatch,
		},
		{
			name: "visibility mismatch",
			mutate: func(f *credentialForge) {
				f.setPublic(false)
			},
			want: publish.ErrAppVisibilityMismatch,
		},
		{
			name:      "leading PEM content",
			mutate:    func(*credentialForge) {},
			pemPrefix: "not-the-key\n",
		},
		{
			name:      "trailing PEM content",
			mutate:    func(*credentialForge) {},
			pemSuffix: "\nnot-a-second-key",
		},
		{
			name: "trailing App response",
			mutate: func(f *credentialForge) {
				f.trailing = true
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ks := newTestKeystore(t)
			onboarder, forge, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
			tt.mutate(forge)
			raw := fixtureKeyPEM(t)
			raw = append([]byte(tt.pemPrefix), raw...)
			raw = append(raw, tt.pemSuffix...)
			_, err := onboarder.ImportKey(
				context.Background(),
				publicFixtureRegistration(),
				bytes.NewReader(raw),
			)
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("ImportKey error = %v, want %v", err, tt.want)
			}
			if tt.want == nil && err == nil {
				t.Fatal("ImportKey accepted malformed PEM")
			}
			if _, loadErr := ks.LoadApp(testOwnerID); !errors.Is(loadErr, publish.ErrNoAppRegistration) {
				t.Fatalf("rejected import changed keystore: %v", loadErr)
			}
		})
	}
}

type inactiveJanitorStatus struct{}

func (inactiveJanitorStatus) ActiveFor(int64) bool { return false }
func (inactiveJanitorStatus) AllowsRepository(int64, int64, int64) bool {
	return false
}

// faultedJanitorStatus is an inactive janitor that also reports why, the way
// the real one does for a registration its latest pass could not complete.
type faultedJanitorStatus struct {
	inactiveJanitorStatus
	registrationID int64
}

func (s faultedJanitorStatus) RegistrationFaults() []publish.JanitorRegistrationFault {
	return []publish.JanitorRegistrationFault{{
		RegistrationID: s.registrationID,
		Err:            errors.New("authority snapshot names no such registration"),
	}}
}

type churningJanitorStatus struct {
	inactiveJanitorStatus
	registrationID int64
}

func (s churningJanitorStatus) ChurningRegistrations() []publish.JanitorRegistrationChurn {
	return []publish.JanitorRegistrationChurn{{
		RegistrationID:    s.registrationID,
		ConsecutivePasses: 3,
	}}
}

type incompleteJanitorStatus struct {
	inactiveJanitorStatus
	registrationID int64
}

func (s incompleteJanitorStatus) IncompleteRegistrations() []publish.JanitorRegistrationIncomplete {
	return []publish.JanitorRegistrationIncomplete{{RegistrationID: s.registrationID}}
}

type faultedChurningJanitorStatus struct {
	churningJanitorStatus
}

func (s faultedChurningJanitorStatus) RegistrationFaults() []publish.JanitorRegistrationFault {
	return []publish.JanitorRegistrationFault{{
		RegistrationID: s.registrationID,
		Err:            errors.New("delete installation: conflict"),
	}}
}

type mutableJanitorStatus struct {
	mu     sync.Mutex
	active bool
}

func (s *mutableJanitorStatus) ActiveFor(int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

func (*mutableJanitorStatus) AllowsRepository(int64, int64, int64) bool {
	return true
}

func (s *mutableJanitorStatus) setActive(active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = active
}

func TestCredentialOnboardingWaitsThroughJanitorPass(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
		t.Fatal(err)
	}
	janitor := &mutableJanitorStatus{}
	onboarder, forge, _ := newTestOnboarder(t, ks, janitor)
	forge.setInstalled(true)
	go func() {
		time.Sleep(20 * time.Millisecond)
		janitor.setActive(true)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := onboarder.WaitForInstallation(
		ctx,
		fixtureAppID,
		"repo-org",
		5*time.Millisecond,
	); err != nil {
		t.Fatalf("WaitForInstallation during janitor pass: %v", err)
	}
}

func TestCredentialOnboardingNormalizesTrailingSlashBaseURLs(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	forge := newCredentialForge(t)
	srv := httptest.NewServer(strayrequest.Ignore(forge))
	t.Cleanup(srv.Close)
	// Trailing slashes on both bases must not survive into emitted URLs: the
	// registrar and the onboarder's own builders concatenate leading-slash
	// paths, so a raw trailing slash would produce a doubled separator.
	onboarder := publish.NewCredentialOnboarder(
		ks, srv.Client(), srv.URL+"/", "https://github.example/", fixedNow, activeJanitorStatus{},
	)
	step, err := onboarder.Next(context.Background(), publish.CredentialRequest{
		Operator: "freeside-ai", OperatorID: testOwnerID,
		RepositoryOwner: "repo-org",
		Manifest:        publish.Manifest{URL: "https://freeside.example"},
	})
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if step.ManifestAction != "https://github.example/settings/apps/new" {
		t.Fatalf("manifest action = %q, want no doubled slash", step.ManifestAction)
	}
	registration := publicFixtureRegistration()
	keyURL, err := onboarder.KeySettingsURL(registration)
	if err != nil {
		t.Fatalf("KeySettingsURL: %v", err)
	}
	if keyURL != "https://github.example/settings/apps/freeside-publish" {
		t.Fatalf("key settings URL = %q, want no doubled slash", keyURL)
	}
	installURL, err := onboarder.InstallationURL(registration)
	if err != nil {
		t.Fatalf("InstallationURL: %v", err)
	}
	if installURL != "https://github.example/apps/freeside-publish/installations/new" {
		t.Fatalf("installation URL = %q, want no doubled slash", installURL)
	}
}

func TestCredentialOnboardingNextTreatsInactiveJanitorAsNotReady(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
		t.Fatal(err)
	}
	onboarder, forge, _ := newTestOnboarder(t, ks, inactiveJanitorStatus{})
	// Even with an installation present on the forge, an inactive janitor must
	// route to the install/resume step rather than a fatal error: coverage has
	// not yet confirmed the binding.
	forge.setInstalled(true)
	registration := publicFixtureRegistration()
	step, err := onboarder.Next(context.Background(), publish.CredentialRequest{
		Operator: "freeside-ai", OperatorID: testOwnerID,
		RepositoryOwner: "repo-org", Registration: &registration,
	})
	if err != nil {
		t.Fatalf("Next with inactive janitor: %v", err)
	}
	if step.Kind != publish.CredentialStepInstall {
		t.Fatalf("step kind = %q, want install prerequisite while janitor is inactive", step.Kind)
	}
}

func TestCredentialDoctorDetections(t *testing.T) {
	t.Parallel()
	t.Run("missing key", func(t *testing.T) {
		ks := newTestKeystore(t)
		onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
		findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).
			Check(context.Background(), []publish.AppRegistration{publicFixtureRegistration()})
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingMissingKey)
	})

	t.Run("bad modes", func(t *testing.T) {
		ks := newTestKeystore(t)
		if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
			t.Fatal(err)
		}
		keyPath := filepath.Join(
			ks.Dir(), "github-app", strconv.FormatInt(testOwnerID, 10), "app.pem",
		)
		if err := os.Chmod(keyPath, 0o644); err != nil { //nolint:gosec // deliberately exposed doctor fixture
			t.Fatal(err)
		}
		onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
		findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingBadPermissions)
	})

	// A keystore-wide failure has no owner to name; a per-record one always
	// does, whichever finding code it lands on. Without the owner the
	// operator cannot tell which of several registrations blocks every
	// resolver and janitor cycle, which is the whole point of #271.
	t.Run("per-record failures name their owner", func(t *testing.T) {
		cases := []struct {
			name   string
			damage func(t *testing.T, appDir string)
			want   publish.CredentialFindingCode
		}{
			{"absent key", func(t *testing.T, appDir string) {
				if err := os.Remove(filepath.Join(appDir, "app.pem")); err != nil {
					t.Fatal(err)
				}
			}, publish.CredentialFindingMissingKey},
			{"widened key permissions", func(t *testing.T, appDir string) {
				//nolint:gosec // deliberately exposed doctor fixture
				if err := os.Chmod(filepath.Join(appDir, "app.pem"), 0o644); err != nil {
					t.Fatal(err)
				}
			}, publish.CredentialFindingBadPermissions},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ks := newTestKeystore(t)
				damaged := publicFixtureCredentials(t)
				other := publicFixtureCredentials(t)
				other.OwnerID = damaged.OwnerID + 1
				other.AppID = damaged.AppID + 1
				for _, creds := range []publish.AppCredentials{damaged, other} {
					if err := ks.SaveApp(creds); err != nil {
						t.Fatal(err)
					}
				}
				tc.damage(t, filepath.Join(
					ks.Dir(), "github-app", strconv.FormatInt(damaged.OwnerID, 10),
				))

				onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
				findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).
					Check(context.Background(), nil)
				if err != nil {
					t.Fatalf("Check: %v", err)
				}
				assertFinding(t, findings, tc.want)
				if len(findings) != 1 || findings[0].OwnerID != damaged.OwnerID {
					t.Fatalf("findings = %+v, want owner %d", findings, damaged.OwnerID)
				}
			})
		}
	})

	t.Run("keystore-wide failure names no owner", func(t *testing.T) {
		ks := newTestKeystore(t)
		if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
			t.Fatal(err)
		}
		// Widening the registration root, not one record: the failure belongs
		// to no single owner, so the finding must not name one.
		if err := os.Chmod(filepath.Join(ks.Dir(), "github-app"), 0o755); err != nil { //nolint:gosec // deliberately exposed doctor fixture
			t.Fatal(err)
		}
		onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
		findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		assertFinding(t, findings, publish.CredentialFindingBadPermissions)
		if len(findings) != 1 || findings[0].OwnerID != 0 {
			t.Fatalf("findings = %+v, want no owner named", findings)
		}
	})

	t.Run("unreadable registration", func(t *testing.T) {
		ks := newTestKeystore(t)
		if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
			t.Fatal(err)
		}
		stripOwnerMetadata(t, ks, testOwnerID)
		onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
		findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatalf("Check over an unreadable record returned an operational error: %v", err)
		}
		assertFinding(t, findings, publish.CredentialFindingUnreadableRecord)
		if len(findings) != 1 || findings[0].OwnerID != testOwnerID {
			t.Fatalf("findings = %+v, want the unreadable record's owner %d", findings, testOwnerID)
		}
	})

	// Enumeration skips the artifact an operating system writes into a
	// directory it merely displays (#284), so the doctor is the only place it
	// stays visible. It must not read as a permissions problem: the keystore's
	// permissions are intact, and that diagnosis routes the operator nowhere.
	t.Run("unexpected keystore entry", func(t *testing.T) {
		ks := newTestKeystore(t)
		if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
			t.Fatal(err)
		}
		plantFinderArtifact(t, ks)
		onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
		findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		assertFinding(t, findings, publish.CredentialFindingUnexpectedEntry)
		for _, finding := range findings {
			if finding.Code == publish.CredentialFindingBadPermissions {
				t.Fatalf("findings = %+v, want no permissions finding for an intact keystore", findings)
			}
		}
	})

	// A damaged record and a stray artifact are independent problems, and
	// enumeration still fails closed on the record. That early return must
	// carry the artifact too, or fixing the record is the only way to learn
	// the artifact was ever there.
	t.Run("unexpected entry survives a damaged record", func(t *testing.T) {
		ks := newTestKeystore(t)
		if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
			t.Fatal(err)
		}
		stripOwnerMetadata(t, ks, testOwnerID)
		plantFinderArtifact(t, ks)
		onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
		findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		assertFinding(t, findings, publish.CredentialFindingUnreadableRecord)
		assertFinding(t, findings, publish.CredentialFindingUnexpectedEntry)
	})

	t.Run("visibility mismatch", func(t *testing.T) {
		ks := newTestKeystore(t)
		if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
			t.Fatal(err)
		}
		onboarder, forge, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
		forge.setPublic(false)
		findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingVisibilityMismatch)
	})

	t.Run("janitor inactive", func(t *testing.T) {
		ks := newTestKeystore(t)
		if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
			t.Fatal(err)
		}
		onboarder, _, _ := newTestOnboarder(t, ks, inactiveJanitorStatus{})
		findings, err := publish.NewCredentialDoctor(onboarder, inactiveJanitorStatus{}).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingJanitorInactive)
	})

	// The loop survives a per-registration failure (#281), so a registration
	// it keeps failing is inactive forever and looks exactly like one waiting
	// for its first pass. Only the fault tells them apart.
	t.Run("janitor failing this registration", func(t *testing.T) {
		ks := newTestKeystore(t)
		credentials := publicFixtureCredentials(t)
		if err := ks.SaveApp(credentials); err != nil {
			t.Fatal(err)
		}
		status := faultedJanitorStatus{registrationID: credentials.AppID}
		onboarder, _, _ := newTestOnboarder(t, ks, status)
		findings, err := publish.NewCredentialDoctor(onboarder, status).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingJanitorFailed)
		for _, finding := range findings {
			if finding.Code == publish.CredentialFindingJanitorInactive {
				t.Error("a failing registration also reported the waiting-for-first-pass code")
			}
		}
	})

	// A registration the janitor is not failing keeps the generic code even
	// when another registration has a fault.
	t.Run("janitor failing another registration", func(t *testing.T) {
		ks := newTestKeystore(t)
		credentials := publicFixtureCredentials(t)
		if err := ks.SaveApp(credentials); err != nil {
			t.Fatal(err)
		}
		status := faultedJanitorStatus{registrationID: credentials.AppID + 1}
		onboarder, _, _ := newTestOnboarder(t, ks, status)
		findings, err := publish.NewCredentialDoctor(onboarder, status).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingJanitorInactive)
	})

	t.Run("janitor repeatedly removing from this registration", func(t *testing.T) {
		ks := newTestKeystore(t)
		credentials := publicFixtureCredentials(t)
		if err := ks.SaveApp(credentials); err != nil {
			t.Fatal(err)
		}
		status := churningJanitorStatus{registrationID: credentials.AppID}
		onboarder, _, _ := newTestOnboarder(t, ks, status)
		findings, err := publish.NewCredentialDoctor(onboarder, status).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingJanitorChurning)
		for _, finding := range findings {
			if finding.Code == publish.CredentialFindingJanitorInactive {
				t.Error("removal churn also reported the waiting-for-first-pass code")
			}
		}
	})

	t.Run("janitor repeatedly removing from another registration", func(t *testing.T) {
		ks := newTestKeystore(t)
		credentials := publicFixtureCredentials(t)
		if err := ks.SaveApp(credentials); err != nil {
			t.Fatal(err)
		}
		status := churningJanitorStatus{registrationID: credentials.AppID + 1}
		onboarder, _, _ := newTestOnboarder(t, ks, status)
		findings, err := publish.NewCredentialDoctor(onboarder, status).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingJanitorInactive)
	})

	t.Run("janitor reconciliation incomplete for this registration", func(t *testing.T) {
		ks := newTestKeystore(t)
		credentials := publicFixtureCredentials(t)
		if err := ks.SaveApp(credentials); err != nil {
			t.Fatal(err)
		}
		status := incompleteJanitorStatus{registrationID: credentials.AppID}
		onboarder, _, _ := newTestOnboarder(t, ks, status)
		findings, err := publish.NewCredentialDoctor(onboarder, status).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingJanitorIncomplete)
		for _, finding := range findings {
			if finding.Code == publish.CredentialFindingJanitorInactive {
				t.Error("incomplete reconciliation also reported the waiting-for-first-pass code")
			}
		}
	})

	t.Run("janitor failure takes precedence over removal churn", func(t *testing.T) {
		ks := newTestKeystore(t)
		credentials := publicFixtureCredentials(t)
		if err := ks.SaveApp(credentials); err != nil {
			t.Fatal(err)
		}
		status := faultedChurningJanitorStatus{
			churningJanitorStatus: churningJanitorStatus{registrationID: credentials.AppID},
		}
		onboarder, _, _ := newTestOnboarder(t, ks, status)
		findings, err := publish.NewCredentialDoctor(onboarder, status).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingJanitorFailed)
	})

	t.Run("private janitor inactive", func(t *testing.T) {
		ks := newTestKeystore(t)
		credentials := publicFixtureCredentials(t)
		credentials.Visibility = publish.AppVisibilityPrivate
		if err := ks.SaveApp(credentials); err != nil {
			t.Fatal(err)
		}
		onboarder, forge, _ := newTestOnboarder(t, ks, inactiveJanitorStatus{})
		forge.setPublic(false)
		findings, err := publish.NewCredentialDoctor(onboarder, inactiveJanitorStatus{}).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingJanitorInactive)
	})

	t.Run("legacy singleton", func(t *testing.T) {
		ks := newTestKeystore(t)
		legacyDir := filepath.Join(ks.Dir(), "github-app")
		if err := os.MkdirAll(legacyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw := fixtureKeyPEM(t)
		if err := os.WriteFile(filepath.Join(legacyDir, "app.pem"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		metadata := fmt.Sprintf(
			`{"app_id":%d,"slug":"freeside-publish","client_id":"Iv1.test","webhook_secret":"x","client_secret":"y"}`,
			fixtureAppID,
		)
		if err := os.WriteFile(filepath.Join(legacyDir, "app.json"), []byte(metadata), 0o600); err != nil {
			t.Fatal(err)
		}
		onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
		findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingLegacyLayout)
	})

	t.Run("reused machine key", func(t *testing.T) {
		ks := newTestKeystore(t)
		if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
			t.Fatal(err)
		}
		second := publish.AppCredentials{
			Owner: "second-owner", OwnerID: testOwnerID + 1,
			Visibility: publish.AppVisibilityPublic,
			AppID:      fixtureAppID + 1, Name: "second-app", Slug: "second-app",
			ClientID: "Iv1.second", Key: fixtureKey(t),
		}
		if err := ks.SaveApp(second); err != nil {
			t.Fatal(err)
		}
		onboarder, forge, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
		forge.setAuthenticate(true)
		findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).
			Check(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		assertFinding(t, findings, publish.CredentialFindingReusedMachineKey)
	})
}

// plantFinderArtifact reproduces what Finder leaves behind whenever it
// displays the credentials directory.
func plantFinderArtifact(t *testing.T, ks *publish.Keystore) {
	t.Helper()
	artifact := filepath.Join(ks.Dir(), "github-app", ".DS_Store")
	if err := os.WriteFile(artifact, []byte("finder"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertFinding(t *testing.T, findings []publish.CredentialFinding, want publish.CredentialFindingCode) {
	t.Helper()
	for _, finding := range findings {
		if finding.Code == want {
			return
		}
	}
	t.Fatalf("findings = %+v, want code %q", findings, want)
}

func TestCredentialOnboardingStepsCarryOnlyTheirOwnFields(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	onboarder, forge, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
	request := publish.CredentialRequest{
		Operator: "freeside-ai", OperatorID: testOwnerID,
		RepositoryOwner: "repo-org",
		Manifest:        publish.Manifest{URL: "https://freeside.example"},
	}
	steps := map[publish.CredentialStepKind]publish.CredentialStep{}
	next := func() {
		t.Helper()
		step, err := onboarder.Next(context.Background(), request)
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		steps[step.Kind] = step
	}
	next()
	registration := publicFixtureRegistration()
	request.Registration = &registration
	next()
	if _, err := onboarder.ImportKey(context.Background(), registration, bytes.NewReader(fixtureKeyPEM(t))); err != nil {
		t.Fatalf("ImportKey: %v", err)
	}
	next()
	forge.setInstalled(true)
	next()
	for _, kind := range []publish.CredentialStepKind{
		publish.CredentialStepRegister, publish.CredentialStepKey,
		publish.CredentialStepInstall, publish.CredentialStepReady,
	} {
		step, ok := steps[kind]
		if !ok {
			t.Errorf("flow never reached %q", kind)
			continue
		}
		if (step.ManifestFields != nil) != (kind == publish.CredentialStepRegister) {
			t.Errorf("%q manifest fields = %v", kind, step.ManifestFields)
		}
		if (step.URL != "") != (kind == publish.CredentialStepKey || kind == publish.CredentialStepInstall) {
			t.Errorf("%q URL = %q", kind, step.URL)
		}
		if (step.Binding != nil) != (kind == publish.CredentialStepReady) {
			t.Errorf("%q binding = %+v", kind, step.Binding)
		}
	}
}

func TestCredentialOnboardingKeySettingsURLRefusesAPrivateRegistration(t *testing.T) {
	t.Parallel()
	onboarder, _, _ := newTestOnboarder(t, newTestKeystore(t), activeJanitorStatus{})
	registration := publicFixtureRegistration()
	registration.Visibility = publish.AppVisibilityPrivate
	if url, err := onboarder.KeySettingsURL(registration); err == nil {
		t.Fatalf("KeySettingsURL for a private registration = %q, want refusal", url)
	}
}

func TestCredentialOnboardingWaitForInstallationObservesOnlyTransientAbsence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ks := newTestKeystore(t)
		if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
			t.Fatal(err)
		}
		onboarder := publish.NewCredentialOnboarder(
			ks, http.DefaultClient, "https://api.github.example", "https://github.example",
			fixedNow, inactiveJanitorStatus{},
		)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		start := time.Now()
		if _, err := onboarder.WaitForInstallation(ctx, fixtureAppID, "repo-org", time.Second); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("wait through inactive coverage = %v, want the context deadline", err)
		}
		if waited := time.Since(start); waited != time.Minute {
			t.Errorf("waited %v, want the whole context lifetime", waited)
		}
		ctx, cancel = context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		start = time.Now()
		if _, err := onboarder.WaitForInstallation(ctx, fixtureAppID+1, "repo-org", time.Second); !errors.Is(err, publish.ErrNoAppRegistration) {
			t.Fatalf("wait for an unknown registration = %v, want ErrNoAppRegistration", err)
		}
		if waited := time.Since(start); waited != 0 {
			t.Errorf("unknown registration waited %v, want an immediate refusal", waited)
		}
	})
}

func TestCredentialDoctorNamesAKeyOnlyForKeyReuse(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
		t.Fatal(err)
	}
	second := publish.AppCredentials{
		Owner: "second-owner", OwnerID: testOwnerID + 1,
		Visibility: publish.AppVisibilityPublic,
		AppID:      fixtureAppID + 1, Name: "second-app", Slug: "second-app",
		ClientID: "Iv1.second", Key: fixtureKey(t),
	}
	if err := ks.SaveApp(second); err != nil {
		t.Fatal(err)
	}
	apps, err := ks.ListApps()
	if err != nil || len(apps) != 2 || apps[0].KeyID == "" {
		t.Fatalf("ListApps = %d apps, %v", len(apps), err)
	}
	onboarder, forge, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
	forge.setAuthenticate(true)
	findings, err := publish.NewCredentialDoctor(onboarder, nil).Check(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	assertFinding(t, findings, publish.CredentialFindingReusedMachineKey)
	for _, finding := range findings {
		if finding.Code == publish.CredentialFindingReusedMachineKey && finding.KeyID != apps[0].KeyID {
			t.Errorf("reuse finding KeyID = %q, want the shared fingerprint %q", finding.KeyID, apps[0].KeyID)
		}
	}
	single := newTestKeystore(t)
	if err := single.SaveApp(publicFixtureCredentials(t)); err != nil {
		t.Fatal(err)
	}
	onboarder, forge, _ = newTestOnboarder(t, single, activeJanitorStatus{})
	forge.setAuthenticate(true)
	findings, err = publish.NewCredentialDoctor(onboarder, nil).Check(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	assertFinding(t, findings, publish.CredentialFindingJanitorInactive)
	for _, finding := range findings {
		if finding.KeyID != "" {
			t.Errorf("%s finding carries KeyID %q", finding.Code, finding.KeyID)
		}
	}
}

func TestCredentialDoctorReportsAnUnreachableForgeAsAnError(t *testing.T) {
	t.Parallel()
	ks := newTestKeystore(t)
	if err := ks.SaveApp(publicFixtureCredentials(t)); err != nil {
		t.Fatal(err)
	}
	onboarder, _, srv := newTestOnboarder(t, ks, activeJanitorStatus{})
	srv.Close()
	findings, err := publish.NewCredentialDoctor(onboarder, activeJanitorStatus{}).Check(context.Background(), nil)
	if err == nil {
		t.Fatalf("unreachable forge = findings %+v and no error", findings)
	}
}

func TestCredentialOnboardingRefusesToInferAmongSeveralRegistrations(t *testing.T) {
	t.Parallel()
	ks := twoRegistrationKeystore(t)
	onboarder, _, _ := newTestOnboarder(t, ks, activeJanitorStatus{})
	_, err := onboarder.Next(context.Background(), publish.CredentialRequest{
		Operator: "operator", OperatorID: 101, RepositoryOwner: "repo-org",
	})
	if !errors.Is(err, publish.ErrAmbiguousAppRegistration) {
		t.Fatalf("Next = %v, want ErrAmbiguousAppRegistration", err)
	}
}
