package credential_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	accessIdentity   domain.AuthIdentityID     = "codex-reviewer"
	accessEnrollment domain.ClientEnrollmentID = "codex-reviewer/codex_cli"
	accessAccount                              = "acct-fixture-access"
)

type accessRefresher struct {
	tokens credential.CodexAuthRefreshTokens
}

func (r accessRefresher) RefreshCodexAuth(context.Context, string) (credential.CodexAuthRefreshTokens, error) {
	return r.tokens, nil
}

type accessRig struct {
	st      *store.Store
	reader  credential.CodexAccessReader
	request credential.CodexAccessRequest
	path    string
}

func accessJWT(t *testing.T, expires time.Time) string {
	t.Helper()
	payload, err := json.Marshal(map[string]int64{"exp": expires.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func writeAccessStore(t *testing.T, path, account string, expires time.Time) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"OPENAI_API_KEY": nil,
		"tokens": map[string]any{ //nolint:gosec // G101 false positive: fixture tokens, not credentials.
			"id_token": "fixture-id", "access_token": accessJWT(t, expires),
			"refresh_token": "fixture-old-refresh", "account_id": account,
		},
		"last_refresh": enrollmentTestAt.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return body
}

func newAccessRig(t *testing.T) *accessRig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o700); err != nil { //nolint:gosec // fixture is a private directory, not a file
		t.Fatal(err)
	}
	path := filepath.Join(root, "auth.json")
	body := writeAccessStore(t, path, accessAccount, enrollmentTestAt.Add(90*time.Minute))
	manifest := domain.Digest(contentaddr.Sum(body))
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	enrollments := credential.NewEnrollmentStore(st)
	leaser := credential.NewStoreLeaser(st)
	ctx := context.Background()
	lease, err := enrollments.Begin(ctx, domain.AuthIdentity{
		ID: accessIdentity, Provider: domain.AuthProviderOpenAI, AccountBinding: accessAccount,
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: path, RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		},
	}, runnerio.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: accessEnrollment, AuthIdentityID: accessIdentity, HarnessClient: domain.HarnessClientCodexCLI,
			Route: "openai-subscription", AuthMethod: domain.AuthMethodOAuth,
			CredentialMode: domain.CredentialSubscriptionContained, RefreshStrategy: domain.RefreshOnDemand,
			SupportsReadOnlyAuthSnapshot: true, AccountBinding: accessAccount,
		},
		Binding: domain.LeaseGenerationBinding{
			EnrollmentID: accessEnrollment, AuthStoreVolume: path, StoreManifestDigest: &manifest,
		},
	}, "enroll-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	expiry := enrollmentTestAt.Add(90 * time.Minute)
	if _, err := enrollments.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: accessEnrollment, AuthStoreVolume: path, StoreManifestDigest: &manifest,
		LeaseFence: lease.Fence, AccountBinding: accessAccount, TokenExpiry: &expiry, RecordedAt: enrollmentTestAt,
	}, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	if err := leaser.Release(ctx, accessIdentity, "enroll-1", lease.Fence, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return enrollmentTestAt.Add(time.Minute) }
	return &accessRig{
		st: st, path: path,
		reader: credential.CodexAccessReader{Store: st, Auth: credential.CodexAuthConfig{
			InputRoot: root, AccessTokenLifetimeFloor: time.Hour, AccessTokenRefreshThreshold: 2 * time.Hour,
			AuthStoreLeaser: leaser, AuthState: credential.NewCodexAuthStore(st, now),
			AuthRefresher: accessRefresher{tokens: credential.CodexAuthRefreshTokens{ //nolint:gosec // G101 false positive: fixture tokens, not credentials.
				IDToken: "fixture-new-id", AccessToken: accessJWT(t, enrollmentTestAt.Add(4*time.Hour)),
				RefreshToken: "fixture-new-refresh",
			}},
			Now: now, ReleaseTimeout: time.Minute,
		}},
		request: credential.CodexAccessRequest{
			Launch: credential.CodexAuthLaunch{
				WorkflowRunID: "review-1", AuthMode: runnerio.CodexAuthSubscription,
				AuthIdentityID: accessIdentity, AuthSnapshot: path,
			},
			Admission: &credential.CodexAdmissionGeneration{EnrollmentID: accessEnrollment, Generation: 1},
		},
	}
}

func TestCodexAccessRefreshesUnderTheLeaseAndHandsOutNoRefreshToken(t *testing.T) {
	t.Parallel()
	rig := newAccessRig(t)
	for _, admission := range []*credential.CodexAdmissionGeneration{rig.request.Admission, nil} {
		rig.request.Admission = admission
		snapshot, err := rig.reader.Snapshot(context.Background(), rig.request)
		if err != nil {
			t.Fatalf("Snapshot(admission %v) = %v", admission, err)
		}
		body := snapshot.Reveal()
		if bytes.Contains(body, []byte("fixture-new-refresh")) || bytes.Contains(body, []byte("fixture-old-refresh")) {
			t.Fatal("the access-only snapshot carries a refresh token")
		}
		if !snapshot.Expires().Equal(enrollmentTestAt.Add(4 * time.Hour)) {
			t.Fatalf("expires %s, want the refreshed token's", snapshot.Expires())
		}
		if text := fmt.Sprint(snapshot); bytes.Contains([]byte(text), []byte("header.")) {
			t.Fatalf("the snapshot formats its token: %q", text)
		}
	}
}

func TestCodexAccessRefusesAnUnboundSnapshot(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*testing.T, *accessRig) context.Context{
		"an API-key launch": func(_ *testing.T, rig *accessRig) context.Context {
			rig.request.Launch.AuthMode = runnerio.CodexAuthAPIKey
			return context.Background()
		},
		"a token that expires before the deadline plus the floor": func(t *testing.T, _ *accessRig) context.Context {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Hour))
			t.Cleanup(cancel)
			return ctx
		},
		"an admission on a generation that is no longer current": func(_ *testing.T, rig *accessRig) context.Context {
			rig.request.Admission.Generation = 2
			return context.Background()
		},
		"an admission on another enrollment": func(_ *testing.T, rig *accessRig) context.Context {
			rig.request.Admission.EnrollmentID = "codex-other/codex_cli"
			return context.Background()
		},
		"a disabled identity": func(t *testing.T, rig *accessRig) context.Context {
			if err := rig.st.Write(context.Background(), func(tx *store.WriteTx) error {
				identity, err := tx.GetAuthIdentity(context.Background(), accessIdentity)
				if err != nil {
					return err
				}
				identity.Enabled = false
				return tx.RecordAuthIdentity(context.Background(), identity, enrollmentTestAt.Add(time.Second))
			}); err != nil {
				t.Fatal(err)
			}
			return context.Background()
		},
		"a current generation marked damaged": func(t *testing.T, rig *accessRig) context.Context {
			if err := rig.st.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
				_, err := tx.RecordGenerationIntegrityMark(context.Background(), domain.GenerationIntegrityMark{
					EnrollmentID: accessEnrollment, Ordinal: 1,
					Finding: domain.CredentialIntegrityCorruption, ObservedAt: enrollmentTestAt,
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return context.Background()
		},
		"a host store signed in to another account": func(t *testing.T, rig *accessRig) context.Context {
			writeAccessStore(t, rig.path, "acct-fixture-other", enrollmentTestAt.Add(5*time.Hour))
			return context.Background()
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAccessRig(t)
			ctx := setup(t, rig)
			snapshot, err := rig.reader.Snapshot(ctx, rig.request)
			if !errors.Is(err, runnerio.ErrInvalidCodexReviewSpec) || !snapshot.IsZero() {
				t.Fatalf("Snapshot = %v, want an invalid-spec refusal and no snapshot", err)
			}
			if credential.ClassifyCodexLaunchFailure(err) != domain.ReviewFailureConfiguration {
				t.Fatalf("refusal classifies as %q, want configuration", credential.ClassifyCodexLaunchFailure(err))
			}
		})
	}
}
