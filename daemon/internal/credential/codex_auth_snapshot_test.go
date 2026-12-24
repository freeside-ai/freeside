package credential

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func writeCodexReviewFile(t *testing.T, root, name string, body []byte) string {
	t.Helper()
	file := filepath.Join(root, name)
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestInspectCodexAuthReadinessRequiresRefreshMaterialBelowThreshold(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil { //nolint:gosec // private test input directory requires owner traversal
		t.Fatal(err)
	}
	now := codexReviewEpoch
	expires := now.Add(90 * time.Minute)
	writeAuth := func(refresh string) string {
		t.Helper()
		return writeCodexReviewFile(t, root, "auth.json", []byte(fmt.Sprintf(
			`{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"id_token":"fixture-id","access_token":%q,"refresh_token":%q}}`,
			codexReviewJWT(t, expires), refresh,
		)))
	}
	path := writeAuth("")
	if _, _, err := InspectCodexAuthReadiness(
		root, path, runnerio.CodexAuthSubscription, "codex-readiness", now, time.Hour, 2*time.Hour, true,
	); err == nil {
		t.Fatal("on-demand refresh without refresh material unexpectedly passed")
	}
	if _, _, err := InspectCodexAuthReadiness(
		root, path, runnerio.CodexAuthSubscription, "codex-readiness", now, time.Hour, 2*time.Hour, false,
	); err != nil {
		t.Fatalf("externally refreshed identity readiness: %v", err)
	}
	path = writeAuth("fixture-refresh")
	resolved, gotExpiry, err := InspectCodexAuthReadiness(
		root, path, runnerio.CodexAuthSubscription, "codex-readiness", now, time.Hour, 2*time.Hour, true,
	)
	wantResolved, resolveErr := filepath.EvalSymlinks(path)
	if err != nil || resolveErr != nil || resolved != wantResolved || gotExpiry == nil || !gotExpiry.Equal(expires) {
		t.Fatalf("readiness = (%q, %v, %v), want (%q, %v, nil)", resolved, gotExpiry, err, wantResolved, expires)
	}
}

func TestCodexAgentAuthSnapshotFailsClosed(t *testing.T) {
	t.Parallel()
	healthy := codexReviewEpoch.Add(2 * time.Hour)
	for _, tc := range []struct{ name, document string }{
		{"mixed API key", `{"OPENAI_API_KEY":"not-a-real-key","tokens":{"id_token":"id","access_token":%q,"refresh_token":""}}`},
		{
			"refresh token aliased into id token",
			`{"OPENAI_API_KEY":null,"tokens":{"id_token":"prefix-family-revoking","access_token":%q,"refresh_token":"family-revoking"}}`,
		},
		{"refresh token field omitted", `{"OPENAI_API_KEY":null,"tokens":{"id_token":"id","access_token":%q}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, _, err := CodexAgentAuthSnapshot(
				runnerio.CodexAuthSubscription, fmt.Appendf(nil, tc.document, codexReviewJWT(t, healthy)),
			)
			if err == nil || snapshot != nil {
				t.Fatalf("snapshot = %d bytes, %v; want a refusal", len(snapshot), err)
			}
		})
	}
}

func TestInspectCodexAuthReadinessRefusesATokenBelowTheLifetimeFloor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lifetime time.Duration
		refused  bool
	}{
		"below the floor": {lifetime: 59 * time.Minute, refused: true},
		"at the floor":    {lifetime: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0o700); err != nil { //nolint:gosec // private test input directory requires owner traversal
				t.Fatal(err)
			}
			path := writeCodexReviewFile(t, root, "auth.json", fmt.Appendf(nil,
				`{"OPENAI_API_KEY":null,"tokens":{"id_token":"id","access_token":%q,"refresh_token":""}}`,
				codexReviewJWT(t, codexReviewEpoch.Add(tc.lifetime))))
			_, _, err := InspectCodexAuthReadiness(
				root, path, runnerio.CodexAuthSubscription, "codex-readiness", codexReviewEpoch, time.Hour, 2*time.Hour, false,
			)
			if (err != nil) != tc.refused {
				t.Fatalf("readiness = %v, want refused %t", err, tc.refused)
			}
		})
	}
}

func TestCodexAgentAuthSnapshotDropsTheRefreshToken(t *testing.T) {
	t.Parallel()
	hostBody := fmt.Appendf(nil,
		`{"OPENAI_API_KEY":null,"tokens":{"id_token":"id","access_token":%q,"refresh_token":"family-revoking"}}`,
		codexReviewJWT(t, codexReviewEpoch.Add(2*time.Hour)))
	before := bytes.Clone(hostBody)
	snapshotBody, _, err := CodexAgentAuthSnapshot(runnerio.CodexAuthSubscription, hostBody)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(snapshotBody, []byte("family-revoking")) {
		t.Fatal("derived agent snapshot carries the host refresh token")
	}
	if _, err := runnerio.InspectCodexAuthSnapshot(runnerio.CodexAuthSubscription, snapshotBody); err != nil {
		t.Fatalf("derived agent snapshot = %v", err)
	}
	if !bytes.Equal(hostBody, before) {
		t.Fatal("deriving the agent snapshot mutated the host store")
	}
}

func TestCodexReviewSnapshotKeepsCodex0167TokenMembers(t *testing.T) {
	t.Parallel()
	hostBody := marshalCodexHostAuthDocument(t, codex0167HostAuthDocument(
		t, "family-revoking", codexReviewEpoch.Add(2*time.Hour), codexReviewEpoch,
	))
	snapshotBody, _, err := CodexAgentAuthSnapshot(runnerio.CodexAuthSubscription, hostBody)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(snapshotBody, []byte("family-revoking")) {
		t.Fatal("derived agent snapshot carries the host refresh token")
	}
	if _, err := runnerio.InspectCodexAuthSnapshot(runnerio.CodexAuthSubscription, snapshotBody); err != nil {
		t.Fatalf("derived agent snapshot = %v", err)
	}
	assertCodex0167TokenMembers(t, snapshotBody)
}

func TestCodexAPIKeyAuthLeaseIsARepeatableNoOp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	launch := CodexAuthLaunch{AuthMode: runnerio.CodexAuthAPIKey}
	lease, err := AcquireCodexAuth(ctx, CodexAuthConfig{}, launch)
	if err != nil || lease != nil {
		t.Fatalf("AcquireCodexAuth = %v, %v; want no lease to hold", lease, err)
	}
	if err := lease.VerifyAdmission(ctx, launch); err != nil {
		t.Fatalf("VerifyAdmission = %v, want nil with no lease held", err)
	}
	for range 2 {
		if err := lease.Release(ctx); err != nil {
			t.Fatalf("Release = %v, want a repeatable no-op", err)
		}
	}
}

func TestClassifyCodexLaunchFailureKeepsRuntimePreparationRetryable(t *testing.T) {
	t.Parallel()
	if got := ClassifyCodexLaunchFailure(errors.New("runtime unavailable")); got != domain.ReviewFailureTransient {
		t.Fatalf("runtime failure class = %q", got)
	}
	if got := ClassifyCodexLaunchFailure(runnerio.ErrInvalidCodexReviewSpec); got != domain.ReviewFailureConfiguration {
		t.Fatalf("invalid spec class = %q", got)
	}
	if got := ClassifyCodexLaunchFailure(fmt.Errorf("%w: create volume", reviewjournal.ErrCodexReviewOperational)); got != domain.ReviewFailureTransient {
		t.Fatalf("operational preparation class = %q", got)
	}
	operationalConformance := codexOperationalCheckf(
		runnerio.CheckControlPlaneIsolation, "create volume: %v", errors.New("runtime unavailable"),
	)
	if !errors.Is(operationalConformance, runnerio.ErrConformance) {
		t.Fatal("operational failure lost its check context")
	}
	if got := ClassifyCodexLaunchFailure(operationalConformance); got != domain.ReviewFailureTransient {
		t.Fatalf("operational check class = %q", got)
	}
}

func TestClassifyCodexLaunchFailure(t *testing.T) {
	t.Parallel()
	conformance := func(c runnerio.Check) error {
		return &runnerio.ConformanceFailure{Backend: runnerio.BackendName, Check: c, Reason: "test"}
	}
	cases := []struct {
		name string
		err  error
		want domain.ReviewFailureClass
	}{
		{"operational alone", reviewjournal.ErrCodexReviewOperational, domain.ReviewFailureTransient},
		{"operational wrapped", fmt.Errorf("read: %w", reviewjournal.ErrCodexReviewOperational), domain.ReviewFailureTransient},
		{
			"operational joined with conformance context",
			errors.Join(reviewjournal.ErrCodexReviewOperational, conformance(runnerio.CheckWorkspaceSeeding)),
			domain.ReviewFailureTransient,
		},
		{
			"operational joined with spec",
			errors.Join(reviewjournal.ErrCodexReviewOperational, runnerio.ErrInvalidCodexReviewSpec),
			domain.ReviewFailureTransient,
		},
		{"bare conformance sentinel", runnerio.ErrConformance, domain.ReviewFailureContradiction},
		{"changed auth/instruction snapshot", conformance(runnerio.CheckCredentialSeparation), domain.ReviewFailureContradiction},
		{"command/mount divergence", conformance(runnerio.CheckObservedBaseIdentity), domain.ReviewFailureContradiction},
		{"invalid or divergent journal binding", conformance(runnerio.CheckWorkspaceSeeding), domain.ReviewFailureContradiction},
		{"foreign/unprovable owned object", conformance(runnerio.CheckTeardown), domain.ReviewFailureContradiction},
		{"persisted binding disagreement", conformance(runnerio.CheckControlPlaneIsolation), domain.ReviewFailureContradiction},
		{
			"conformance joined with spec takes the loud branch",
			errors.Join(conformance(runnerio.CheckWorkspaceSeeding), runnerio.ErrInvalidCodexReviewSpec),
			domain.ReviewFailureContradiction,
		},
		{"invalid static spec", runnerio.ErrInvalidCodexReviewSpec, domain.ReviewFailureConfiguration},
		{"invalid static spec wrapped", fmt.Errorf("%w: bad prompt", runnerio.ErrInvalidCodexReviewSpec), domain.ReviewFailureConfiguration},
		{"unknown error", errors.New("boom"), domain.ReviewFailureTransient},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyCodexLaunchFailure(tc.err); got != tc.want {
				t.Fatalf("ClassifyCodexLaunchFailure(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

func TestCodexAuthLeaseReleaseFailureIsOperational(t *testing.T) {
	t.Parallel()
	_, cfg, launch := testCodexAuth(t)
	cfg.AuthStoreLeaser = &fakeLeaser{
		volume: launch.AuthSnapshot,
		onRelease: func(domain.AuthIdentityID, domain.InvocationID, int64, time.Time) error {
			return errors.New("store is closed")
		},
	}
	cfg.AuthRefresher = &fakeCodexAuthRefresher{}
	cfg.AuthState = &fakeCodexAuthState{}
	lease, err := AcquireCodexAuth(t.Context(), cfg, launch)
	if err != nil {
		t.Fatal(err)
	}
	err = lease.Release(t.Context())
	var failure *runnerio.ConformanceFailure
	if !errors.As(err, &failure) || failure.Check != runnerio.CheckAuthStoreMutationLease ||
		!errors.Is(err, reviewjournal.ErrCodexReviewOperational) {
		t.Fatalf("failed release = %v, want an operational auth-store lease failure", err)
	}
}
