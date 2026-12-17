package wardstore_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

var enrollmentTestAt = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

type fixedCodexRefresher struct{}

func (fixedCodexRefresher) RefreshCodexAuth(context.Context, string) (ward.CodexAuthRefreshTokens, error) {
	return ward.CodexAuthRefreshTokens{
		IDToken: "rotated-id", AccessToken: codexTestJWT(enrollmentTestAt.Add(4 * time.Hour)),
		RefreshToken: "rotated-refresh",
	}, nil
}

func codexTestJWT(expires time.Time) string {
	payload, _ := json.Marshal(map[string]int64{"exp": expires.Unix()})
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func codexTestAuth(t *testing.T, account string) []byte {
	t.Helper()
	tokens := map[string]any{
		"id_token": "operator-id", "access_token": codexTestJWT(enrollmentTestAt.Add(30 * time.Minute)),
		"refresh_token": "operator-refresh",
	}
	if account != "" {
		tokens["account_id"] = account
	}
	body, err := json.Marshal(map[string]any{
		"OPENAI_API_KEY": nil, "tokens": tokens,
		"last_refresh": enrollmentTestAt.Add(-time.Hour).Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

type codexEnrollmentRig struct {
	st        *store.Store
	adapters  wardstore.Adapters
	storePath string
	cfg       ward.CodexAuthEnrollmentConfig
}

func newCodexEnrollmentRig(t *testing.T, account string, request *ward.CodexClientEnrollmentRequest) codexEnrollmentRig {
	t.Helper()
	root := t.TempDir()
	st := storetest.Open(t, filepath.Join(root, "freeside.db"), store.Options{})
	adapters, err := wardstore.New(st)
	if err != nil {
		t.Fatal(err)
	}
	inputRoot, storeRoot := filepath.Join(root, "input"), filepath.Join(root, "store")
	for _, dir := range []string{inputRoot, storeRoot} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	inputPath, storePath := filepath.Join(inputRoot, "auth.json"), filepath.Join(storeRoot, "auth.json")
	if err := os.WriteFile(inputPath, codexTestAuth(t, account), 0o600); err != nil {
		t.Fatal(err)
	}
	return codexEnrollmentRig{
		st: st, adapters: *adapters, storePath: storePath,
		cfg: ward.CodexAuthEnrollmentConfig{
			InputRoot: inputRoot, InputFile: inputPath, AuthStoreRoot: storeRoot, AuthStorePath: storePath,
			AuthIdentityID: "codex-primary", ProjectID: "project-1", Enrollment: request,
			Journal: adapters.Enrollment, AuthStoreLeaser: adapters.Leaser,
			AuthRefresher: fixedCodexRefresher{}, Now: func() time.Time { return enrollmentTestAt },
		},
	}
}

type codexEnrollmentState struct {
	identity   domain.AuthIdentity
	journal    store.CodexReenrollmentJournal
	item       domain.AttentionItem
	storeBytes []byte
}

func (r codexEnrollmentRig) state(t *testing.T, result ward.CodexAuthEnrollmentResult) codexEnrollmentState {
	t.Helper()
	ctx := context.Background()
	var state codexEnrollmentState
	if err := r.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if state.identity, err = tx.GetAuthIdentity(ctx, r.cfg.AuthIdentityID); err != nil {
			return err
		}
		var found bool
		if state.journal, found, err = tx.LatestCodexReenrollmentJournal(ctx, r.cfg.AuthIdentityID); err != nil || !found {
			return errors.Join(err, errors.New("no journal"))
		}
		state.item, err = tx.GetAttentionItem(ctx, result.AttentionItemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(r.storePath)
	if err != nil {
		t.Fatal(err)
	}
	state.storeBytes = body
	return state
}

func TestCodexAuthAddMatchesEnrollCodex(t *testing.T) {
	ctx := context.Background()
	legacy := newCodexEnrollmentRig(t, "acct-fixture-0001", nil)
	legacyResult, err := ward.EnrollCodexAuth(ctx, legacy.cfg)
	if err != nil {
		t.Fatalf("enroll-codex sequence: %v", err)
	}
	request := &ward.CodexClientEnrollmentRequest{
		EnrollmentID: "codex-primary/codex_cli", Route: "openai-subscription", CostOwner: "operator",
	}
	added := newCodexEnrollmentRig(t, "acct-fixture-0001", request)
	addedResult, err := ward.EnrollCodexAuth(ctx, added.cfg)
	if err != nil {
		t.Fatalf("auth add sequence: %v", err)
	}
	if addedResult.EnrollmentID != request.EnrollmentID || legacyResult.EnrollmentID != "" {
		t.Fatalf("enrollment ids = %q, %q", legacyResult.EnrollmentID, addedResult.EnrollmentID)
	}

	want, got := legacy.state(t, legacyResult), added.state(t, addedResult)
	if !bytes.Equal(want.storeBytes, got.storeBytes) {
		t.Fatalf("stored auth differs:\n%s\n%s", want.storeBytes, got.storeBytes)
	}
	if got.identity.AccountBinding != "acct-fixture-0001" || got.identity.CostOwner != "operator" {
		t.Fatalf("auth add identity = %+v, want the account and cost owner bound", got.identity)
	}
	gotIdentity := got.identity
	gotIdentity.AccountBinding, gotIdentity.CostOwner = "", ""
	gotIdentity.Interim.AuthStoreVolume = want.identity.Interim.AuthStoreVolume
	if gotIdentity != want.identity {
		t.Fatalf("identity differs beyond account and cost owner:\n%+v\n%+v", want.identity, got.identity)
	}
	wantJournal, gotJournal := want.journal, got.journal
	gotJournal.Holder, gotJournal.MarkerItemID = wantJournal.Holder, wantJournal.MarkerItemID
	if wantJournal.Terminal == nil || gotJournal.Terminal == nil ||
		*wantJournal.Terminal.AuthStoreDigest != *gotJournal.Terminal.AuthStoreDigest ||
		!wantJournal.Terminal.AccessTokenExpiresAt.Equal(*gotJournal.Terminal.AccessTokenExpiresAt) ||
		wantJournal.Terminal.Outcome != gotJournal.Terminal.Outcome ||
		wantJournal.LeaseFence != gotJournal.LeaseFence || !wantJournal.OpenedAt.Equal(gotJournal.OpenedAt) {
		t.Fatalf("journal differs:\n%+v\n%+v", want.journal, got.journal)
	}
	if want.item.Type != got.item.Type || want.item.Reason != got.item.Reason ||
		legacyResult.AttentionItemVersion != addedResult.AttentionItemVersion ||
		!got.item.Offers(domain.ActionResolveReenrollment) ||
		*want.item.CodexReenrollmentRecoveryBinding != *got.item.CodexReenrollmentRecoveryBinding {
		t.Fatalf("recovery item differs:\n%+v\n%+v", want.item, got.item)
	}

	if err := added.st.Read(ctx, func(tx *store.ReadTx) error {
		enrollments, err := tx.ListClientEnrollments(ctx, "codex-primary")
		if err != nil {
			return err
		}
		if len(enrollments) != 1 || enrollments[0].AuthMethod != domain.AuthMethodOAuth ||
			enrollments[0].AccountBinding != "acct-fixture-0001" || enrollments[0].Route != request.Route {
			t.Fatalf("enrollments = %+v", enrollments)
		}
		generation, err := tx.CurrentEnrollmentGeneration(ctx, request.EnrollmentID)
		if err != nil {
			return err
		}
		if generation.Ordinal != 1 || *generation.StoreManifestDigest != addedResult.AuthStoreDigest ||
			generation.TokenExpiry == nil || !generation.TokenExpiry.Equal(addedResult.AccessTokenExpiresAt) ||
			generation.LeaseFence != addedResult.LeaseFence || generation.AuthStoreVolume != addedResult.AuthStorePath {
			t.Fatalf("generation = %+v, result = %+v", generation, addedResult)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := legacy.st.Read(ctx, func(tx *store.ReadTx) error {
		enrollments, err := tx.ListClientEnrollments(ctx, "codex-primary")
		if err == nil && len(enrollments) != 0 {
			t.Fatalf("enroll-codex recorded enrollments %+v", enrollments)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCodexAuthAddRefusesAuthWithoutAccountID(t *testing.T) {
	rig := newCodexEnrollmentRig(t, "", &ward.CodexClientEnrollmentRequest{
		EnrollmentID: "codex-primary/codex_cli", Route: "openai-subscription", CostOwner: "operator",
	})
	if _, err := ward.EnrollCodexAuth(context.Background(), rig.cfg); err == nil {
		t.Fatal("enrollment without an account id succeeded")
	}
	if _, err := os.Stat(rig.storePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused enrollment wrote the store: %v", err)
	}
	assertNoIdentity(t, rig.st, "codex-primary")
}

func TestCodexAuthAddRefusesASecondIdentityForOneAccount(t *testing.T) {
	ctx := context.Background()
	rig := newCodexEnrollmentRig(t, "acct-fixture-0001", &ward.CodexClientEnrollmentRequest{
		EnrollmentID: "codex-primary/codex_cli", Route: "openai-subscription", CostOwner: "operator",
	})
	if err := rig.st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: "codex-other", Provider: "openai", AccountBinding: "acct-fixture-0001",
			AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		}, enrollmentTestAt)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ward.EnrollCodexAuth(ctx, rig.cfg); !errors.Is(err, domain.ErrAccountBindingTaken) {
		t.Fatalf("second identity for one account = %v, want ErrAccountBindingTaken", err)
	}
	assertNoIdentity(t, rig.st, "codex-primary")
}

func TestClaudeEnrollmentDaemonInternalWritesLeaveTheRevision(t *testing.T) {
	ctx := context.Background()
	r := newEnrollmentRig(t)
	revision := func() int64 {
		t.Helper()
		state, err := r.st.ServerState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return state.Revision
	}
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	lease, err := r.adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	before := revision()
	if _, err := r.adapters.Claude.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: "claude-main-auth",
		StoreManifestDigest: bootstrap.Binding.StoreManifestDigest, LeaseFence: lease.Fence,
		AccountBinding: identity.AccountBinding, RecordedAt: enrollmentTestAt,
	}, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	if got := revision(); got != before {
		t.Errorf("revision after AppendGeneration = %d, want %d", got, before)
	}

	id := r.enrollAntigravity("agy-main", "agy-main-home")
	before = revision()
	at := r.clock.Add(time.Hour)
	reSignIn, enrollment, _, err := r.adapters.Antigravity.BeginReSignIn(ctx, id, "re-sign-in", at, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.adapters.Antigravity.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: id, AuthStoreVolume: "agy-main-home", LeaseFence: reSignIn.Fence,
		AccountBinding: enrollment.AccountBinding, RecordedAt: at, ExecutionHostID: domain.DaemonHostID,
	}, nil, at); err != nil {
		t.Fatalf("append a sign-in with no approval: %v", err)
	}
	if got := revision(); got != before {
		t.Errorf("revision after a re-sign-in = %d, want %d", got, before)
	}
	if err := r.st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.AntigravityCallApproved(ctx, id, domain.DaemonHostID, domain.AntigravityCallReview)
		return err
	}); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Errorf("approval after a sign-in with no kinds = %v, want ErrAntigravityCallNotApproved", err)
	}
}

func openEnrollmentStore(t *testing.T) (*store.Store, *wardstore.Adapters) {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapters, err := wardstore.New(st)
	if err != nil {
		t.Fatal(err)
	}
	return st, adapters
}

type enrollmentRig struct {
	t        *testing.T
	st       *store.Store
	adapters *wardstore.Adapters
	clock    time.Time
}

func newEnrollmentRig(t *testing.T) *enrollmentRig {
	t.Helper()
	st, adapters := openEnrollmentStore(t)
	return &enrollmentRig{t: t, st: st, adapters: adapters, clock: enrollmentTestAt.Add(time.Hour)}
}

func probeDigest(seed string) domain.Digest {
	return domain.Digest(contentaddr.Sum([]byte(seed)))
}

func claudeEnrollmentFixture(id domain.AuthIdentityID, account string) (domain.AuthIdentity, ward.EnrollmentBootstrap) {
	enrollmentID := domain.ClientEnrollmentID(string(id) + "/claude_code")
	return domain.AuthIdentity{
		ID: id, Provider: "claude", AccountBinding: account, AuthStoreMutationLease: true,
		Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{AuthStoreVolume: "claude-main-auth", RefreshStrategy: domain.RefreshOnDemand},
	}, ward.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: enrollmentID, AuthIdentityID: id, HarnessClient: domain.HarnessClientClaudeCode,
			Route: "anthropic-subscription", AuthMethod: domain.AuthMethodSetupToken,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: account,
		},
		Binding: domain.LeaseGenerationBinding{
			EnrollmentID: enrollmentID, AuthStoreVolume: "claude-main-auth",
			StoreManifestDigest: new(domain.Digest(contentaddr.Sum([]byte("token")))),
		},
	}
}

func assertNoIdentity(t *testing.T, st *store.Store, id domain.AuthIdentityID) {
	t.Helper()
	ctx := context.Background()
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetAuthIdentity(ctx, id)
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("refused enrollment left identity %s: %v", id, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBeginReSignIn(t *testing.T) {
	ctx := context.Background()
	t.Run("binds the current generation and appends the next", func(t *testing.T) {
		r := newEnrollmentRig(t)
		id := r.enrollAntigravity("agy-main", "agy-main-home")
		lease, enrollment, current, err := r.adapters.Antigravity.BeginReSignIn(ctx, id, "re-sign-in", r.clock, r.clock.Add(time.Minute))
		if err != nil {
			t.Fatalf("BeginReSignIn: %v", err)
		}
		if enrollment.ID != id || current.Ordinal != 1 || current.AuthStoreVolume != "agy-main-home" {
			t.Fatalf("enrollment = %+v, current = %+v", enrollment, current)
		}
		if lease.EnrollmentID != id || lease.Generation != 1 || lease.AuthStoreVolume != "agy-main-home" ||
			lease.ExecutionHostID != domain.DaemonHostID {
			t.Fatalf("lease = %+v", lease)
		}
		next, err := r.adapters.Antigravity.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: id, AuthStoreVolume: "agy-main-home", LeaseFence: lease.Fence,
			AccountBinding: enrollment.AccountBinding, RecordedAt: r.clock, ExecutionHostID: lease.ExecutionHostID,
		}, nil, r.clock)
		if err != nil || next.Ordinal != 2 || next.StoreManifestDigest != nil {
			t.Fatalf("append = %+v, %v", next, err)
		}
	})
	t.Run("refuses a setup-token enrollment", func(t *testing.T) {
		r := newEnrollmentRig(t)
		id := r.enrollClaude("claude-main", probeDigest("token bytes"))
		_, _, _, err := r.adapters.Antigravity.BeginReSignIn(ctx, id, "re-sign-in", r.clock, r.clock.Add(time.Minute))
		if err == nil || !strings.Contains(err.Error(), "only a cli_held sign-in is re-signed in") {
			t.Fatalf("BeginReSignIn = %v", err)
		}
		if lease, err := r.adapters.Leaser.Get(ctx, "claude-main"); err != nil || lease.HeldAt(r.clock) {
			t.Fatalf("a refused re-sign-in left lease %+v, %v", lease, err)
		}
	})
	t.Run("refuses while the home is read", func(t *testing.T) {
		r := newEnrollmentRig(t)
		id := r.enrollAntigravity("agy-main", "agy-main-home", domain.AntigravityCallReview)
		home := ward.ReviewHome{EnrollmentID: id, Generation: 1, Volume: "agy-main-home"}
		if _, err := r.adapters.Leaser.AcquireCLIHeldHomeRead(ctx, home, "agy-main",
			domain.AntigravityCallReview, "reader", r.clock, r.clock.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		_, _, _, err := r.adapters.Antigravity.BeginReSignIn(ctx, id, "re-sign-in", r.clock, r.clock.Add(time.Minute))
		var held *store.HomeReadHeldError
		if !errors.As(err, &held) {
			t.Fatalf("BeginReSignIn = %v, want %T", err, held)
		}
	})
}

func (r *enrollmentRig) enrollClaude(id domain.AuthIdentityID, recorded domain.Digest) domain.ClientEnrollmentID {
	r.t.Helper()
	identity, bootstrap := claudeEnrollmentFixture(id, "acct-"+string(id))
	volume := string(id) + "-auth"
	identity.Interim.AuthStoreVolume = volume
	bootstrap.Binding.AuthStoreVolume = volume
	bootstrap.Binding.StoreManifestDigest = &recorded
	r.bootstrap(identity, bootstrap, nil)
	return bootstrap.Enrollment.ID
}

func (r *enrollmentRig) enrollCodex(id domain.AuthIdentityID, path string, recorded domain.Digest) domain.ClientEnrollmentID {
	r.t.Helper()
	enrollmentID := domain.ClientEnrollmentID(string(id) + "/codex_cli")
	account := "acct-" + string(id)
	identity := domain.AuthIdentity{
		ID: id, Provider: "openai", AccountBinding: account, AuthStoreMutationLease: true,
		Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: path, RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		},
	}
	expiry := enrollmentTestAt.Add(24 * time.Hour)
	r.bootstrap(identity, ward.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: enrollmentID, AuthIdentityID: id, HarnessClient: domain.HarnessClientCodexCLI,
			Route: "openai-subscription", AuthMethod: domain.AuthMethodOAuth,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: account,
		},
		Binding: domain.LeaseGenerationBinding{
			EnrollmentID: enrollmentID, AuthStoreVolume: path, StoreManifestDigest: new(recorded),
		},
	}, &expiry)
	return enrollmentID
}

func (r *enrollmentRig) enrollAntigravity(
	id domain.AuthIdentityID, volume string, kinds ...domain.AntigravityCallKind,
) domain.ClientEnrollmentID {
	r.t.Helper()
	enrollmentID, err := r.signInAntigravity(id, volume, enrollmentTestAt, kinds...)
	if err != nil {
		r.t.Fatal(err)
	}
	return enrollmentID
}

func (r *enrollmentRig) signInAntigravity(
	id domain.AuthIdentityID, volume string, at time.Time, kinds ...domain.AntigravityCallKind,
) (domain.ClientEnrollmentID, error) {
	r.t.Helper()
	ctx := context.Background()
	identity, bootstrap := antigravityEnrollmentFixture(id, volume)
	lease, err := r.adapters.Antigravity.Begin(ctx, identity, bootstrap, "enroll", at, at.Add(time.Minute))
	if err != nil {
		r.t.Fatal(err)
	}
	_, appendErr := r.adapters.Antigravity.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: volume, LeaseFence: lease.Fence,
		AccountBinding: identity.AccountBinding, RecordedAt: at, ExecutionHostID: lease.ExecutionHostID,
	}, kinds, at)
	if err := r.adapters.Antigravity.ReleaseSignIn(ctx, lease, at); err != nil {
		r.t.Fatal(err)
	}
	return bootstrap.Enrollment.ID, appendErr
}

func antigravityEnrollmentFixture(id domain.AuthIdentityID, volume string) (domain.AuthIdentity, ward.EnrollmentBootstrap) {
	enrollmentID := domain.ClientEnrollmentID(string(id) + "/antigravity_cli")
	account := "acct-" + string(id)
	return domain.AuthIdentity{
		ID: id, Provider: domain.AuthProviderGoogle, AccountBinding: account,
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
	}, ward.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: enrollmentID, AuthIdentityID: id, HarnessClient: domain.HarnessClientAntigravityCLI,
			Route: "google_antigravity", AuthMethod: domain.AuthMethodCLIHeld,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: account,
		},
		Binding: domain.LeaseGenerationBinding{EnrollmentID: enrollmentID, AuthStoreVolume: volume},
	}
}

func (r *enrollmentRig) bootstrap(identity domain.AuthIdentity, bootstrap ward.EnrollmentBootstrap, expiry *time.Time) {
	r.t.Helper()
	ctx := context.Background()
	holder := domain.InvocationID("enroll-" + string(identity.ID))
	lease, err := r.adapters.Claude.Begin(ctx, identity, bootstrap, holder, enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.adapters.Claude.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: bootstrap.Binding.AuthStoreVolume,
		StoreManifestDigest: bootstrap.Binding.StoreManifestDigest, LeaseFence: lease.Fence,
		AccountBinding: identity.AccountBinding, TokenExpiry: expiry, RecordedAt: enrollmentTestAt,
	}, enrollmentTestAt); err != nil {
		r.t.Fatal(err)
	}
	if err := r.adapters.Leaser.Release(ctx, identity.ID, holder, lease.Fence, enrollmentTestAt); err != nil {
		r.t.Fatal(err)
	}
}

func TestAntigravitySignInApproval(t *testing.T) {
	ctx := context.Background()
	gate := func(r *enrollmentRig, id domain.ClientEnrollmentID, kind domain.AntigravityCallKind) (int, error) {
		var generation domain.EnrollmentGeneration
		err := r.st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			generation, err = tx.AntigravityCallApproved(ctx, id, domain.DaemonHostID, kind)
			return err
		})
		return generation.Ordinal, err
	}
	enroll := func(r *enrollmentRig, kinds ...domain.AntigravityCallKind) (domain.ClientEnrollmentID, error) {
		return r.signInAntigravity("agy-main", "agy-main-home", r.clock, kinds...)
	}

	t.Run("a failed approval write records no generation", func(t *testing.T) {
		r := newEnrollmentRig(t)
		id, err := enroll(r, "writer")
		if !errors.Is(err, domain.ErrAntigravityCallKindUnknown) {
			t.Fatalf("append with a writer kind = %v, want ErrAntigravityCallKindUnknown", err)
		}
		if err := r.st.Read(ctx, func(tx *store.ReadTx) error {
			_, err := tx.CurrentEnrollmentGenerationOn(ctx, id, domain.DaemonHostID)
			return err
		}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("current generation after a failed approval = %v, want ErrNotFound", err)
		}
	})

	t.Run("a re-sign-in ends the approval and the next one takes its own", func(t *testing.T) {
		r := newEnrollmentRig(t)
		id, err := enroll(r, domain.AntigravityCallReview)
		if err != nil {
			t.Fatalf("enroll: %v", err)
		}
		if ordinal, err := gate(r, id, domain.AntigravityCallReview); err != nil || ordinal != 1 {
			t.Fatalf("gate(review) after enrollment = %d, %v; want 1, nil", ordinal, err)
		}
		at := r.clock.Add(time.Hour)
		lease, enrollment, _, err := r.adapters.Antigravity.BeginReSignIn(ctx, id, "re-sign-in", at, at.Add(time.Minute))
		if err != nil {
			t.Fatalf("BeginReSignIn: %v", err)
		}
		if _, err := gate(r, id, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("gate(review) once the re-sign-in began = %v, want ErrAntigravityCallNotApproved", err)
		}
		if _, err := r.adapters.Antigravity.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: id, AuthStoreVolume: "agy-main-home", LeaseFence: lease.Fence,
			AccountBinding: enrollment.AccountBinding, RecordedAt: at, ExecutionHostID: lease.ExecutionHostID,
		}, []domain.AntigravityCallKind{domain.AntigravityCallModelList}, at); err != nil {
			t.Fatalf("append the re-sign-in: %v", err)
		}
		if ordinal, err := gate(r, id, domain.AntigravityCallModelList); err != nil || ordinal != 2 {
			t.Fatalf("gate(model_list) after the re-sign-in = %d, %v; want 2, nil", ordinal, err)
		}
		if _, err := gate(r, id, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("gate(review) after the re-sign-in = %v, want ErrAntigravityCallNotApproved", err)
		}
	})
}

func TestAcquireCLIHeldHomeRead(t *testing.T) {
	ctx := context.Background()
	enroll := func(r *enrollmentRig, kinds ...domain.AntigravityCallKind) domain.ClientEnrollmentID {
		id, err := r.signInAntigravity("agy-main", "agy-main-home", r.clock, kinds...)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	acquire := func(
		r *enrollmentRig, home ward.ReviewHome, identity domain.AuthIdentityID, holder domain.InvocationID,
	) (domain.CLIHeldHomeHold, error) {
		return r.adapters.Leaser.AcquireCLIHeldHomeRead(
			ctx, home, identity, domain.AntigravityCallReview, holder, r.clock, r.clock.Add(time.Minute),
		)
	}

	t.Run("launches share the approved home", func(t *testing.T) {
		r := newEnrollmentRig(t)
		id := enroll(r, domain.AntigravityCallReview)
		home := ward.ReviewHome{EnrollmentID: id, Generation: 1, Volume: "agy-main-home"}
		for _, holder := range []domain.InvocationID{"review-1", "review-2"} {
			hold, err := acquire(r, home, "agy-main", holder)
			if err != nil || hold.Holder != holder || !hold.HeldAt(r.clock) {
				t.Fatalf("acquire %s = %+v, %v", holder, hold, err)
			}
		}
	})

	t.Run("the recheck before start sees a withdrawn approval", func(t *testing.T) {
		r := newEnrollmentRig(t)
		id := enroll(r, domain.AntigravityCallReview)
		home := ward.ReviewHome{EnrollmentID: id, Generation: 1, Volume: "agy-main-home"}
		taken, err := acquire(r, home, "agy-main", "review-1")
		if err != nil {
			t.Fatal(err)
		}
		recheck := func() (domain.CLIHeldHomeHold, error) {
			return r.adapters.Leaser.GetCLIHeldHomeRead(ctx, home, "agy-main", domain.AntigravityCallReview, "review-1")
		}
		if hold, err := recheck(); err != nil || !hold.AcquiredAt.Equal(taken.AcquiredAt) {
			t.Fatalf("recheck under the approval = %+v, %v", hold, err)
		}
		if err := r.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			_, err := tx.EndAntigravityCallApprovals(ctx, id, r.clock)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := recheck(); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("recheck after the withdrawal = %v, want %v", err, domain.ErrAntigravityCallNotApproved)
		}
	})

	t.Run("a signed-out answer closes the home to the next launch", func(t *testing.T) {
		r := newEnrollmentRig(t)
		home := ward.ReviewHome{EnrollmentID: enroll(r, domain.AntigravityCallReview), Generation: 1, Volume: "agy-main-home"}
		hold, err := acquire(r, home, "agy-main", "review-1")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.adapters.Leaser.RecordCLIHeldHomeLapse(ctx, home, r.clock); err != nil {
			t.Fatal(err)
		}
		if err := r.adapters.Leaser.ReleaseCLIHeldHomeRead(ctx, hold, r.clock); err != nil {
			t.Fatalf("release after the lapse: %v", err)
		}
		if _, err := acquire(r, home, "agy-main", "review-2"); !errors.Is(err, domain.ErrNoAntigravitySignIn) {
			t.Fatalf("acquire after the lapse = %v, want ErrNoAntigravitySignIn", err)
		}
	})

	for _, tc := range []struct {
		name    string
		arrange func(*enrollmentRig, *ward.ReviewHome, *domain.AuthIdentityID)
		want    error
	}{
		{"the call is not approved", func(r *enrollmentRig, h *ward.ReviewHome, _ *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallModelList)
		}, domain.ErrAntigravityCallNotApproved},
		{"a re-sign-in withdrew the approval", func(r *enrollmentRig, h *ward.ReviewHome, _ *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallReview)
			if _, _, _, err := r.adapters.Antigravity.BeginReSignIn(
				ctx, h.EnrollmentID, "re-sign-in", r.clock, r.clock.Add(time.Minute),
			); err != nil {
				t.Fatal(err)
			}
		}, domain.ErrAntigravityCallNotApproved},
		{"admission recorded another generation", func(r *enrollmentRig, h *ward.ReviewHome, _ *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallReview)
			h.Generation = 2
		}, ward.ErrCLIHeldHomeMoved},
		{"admission recorded another home", func(r *enrollmentRig, h *ward.ReviewHome, _ *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallReview)
			h.Volume = "agy-other-home"
		}, ward.ErrCLIHeldHomeMoved},
		{"another identity", func(r *enrollmentRig, h *ward.ReviewHome, identity *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallReview)
			*identity = "agy-other"
		}, domain.ErrEnrollmentPairing},
		{"a sign-in holds the home", func(r *enrollmentRig, h *ward.ReviewHome, _ *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallReview)
			lease, enrollment, _, err := r.adapters.Antigravity.BeginReSignIn(
				ctx, h.EnrollmentID, "re-sign-in", r.clock, r.clock.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			next, err := r.adapters.Antigravity.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
				EnrollmentID: h.EnrollmentID, AuthStoreVolume: "agy-main-home", LeaseFence: lease.Fence,
				AccountBinding: enrollment.AccountBinding, RecordedAt: r.clock, ExecutionHostID: lease.ExecutionHostID,
			}, []domain.AntigravityCallKind{domain.AntigravityCallReview}, r.clock)
			if err != nil {
				t.Fatal(err)
			}
			h.Generation = next.Ordinal
		}, ward.ErrCLIHeldHomeSigningIn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newEnrollmentRig(t)
			home := ward.ReviewHome{Generation: 1, Volume: "agy-main-home"}
			identity := domain.AuthIdentityID("agy-main")
			tc.arrange(r, &home, &identity)
			if _, err := acquire(r, home, identity, "review-1"); !errors.Is(err, tc.want) {
				t.Fatalf("acquire = %v, want %v", err, tc.want)
			}
			if err := r.st.Read(ctx, func(tx *store.ReadTx) error {
				_, err := tx.GetCLIHeldHomeHold(ctx, home.EnrollmentID, domain.DaemonHostID, "review-1")
				return err
			}); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("home hold after a refused launch = %v, want ErrNotFound", err)
			}
		})
	}
}
