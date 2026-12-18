package wardstore_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

var enrollmentTestAt = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

type fixedCodexRefresher struct{}

func (fixedCodexRefresher) RefreshCodexAuth(context.Context, string) (credential.CodexAuthRefreshTokens, error) {
	return credential.CodexAuthRefreshTokens{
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
	cfg       credential.CodexAuthEnrollmentConfig
}

func newCodexEnrollmentRig(t *testing.T, account string, request *credential.CodexClientEnrollmentRequest) codexEnrollmentRig {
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
		cfg: credential.CodexAuthEnrollmentConfig{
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

func (r codexEnrollmentRig) state(t *testing.T, result credential.CodexAuthEnrollmentResult) codexEnrollmentState {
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
	legacyResult, err := credential.EnrollCodexAuth(ctx, legacy.cfg)
	if err != nil {
		t.Fatalf("enroll-codex sequence: %v", err)
	}
	request := &credential.CodexClientEnrollmentRequest{
		EnrollmentID: "codex-primary/codex_cli", Route: "openai-subscription", CostOwner: "operator",
	}
	added := newCodexEnrollmentRig(t, "acct-fixture-0001", request)
	addedResult, err := credential.EnrollCodexAuth(ctx, added.cfg)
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
	rig := newCodexEnrollmentRig(t, "", &credential.CodexClientEnrollmentRequest{
		EnrollmentID: "codex-primary/codex_cli", Route: "openai-subscription", CostOwner: "operator",
	})
	if _, err := credential.EnrollCodexAuth(context.Background(), rig.cfg); err == nil {
		t.Fatal("enrollment without an account id succeeded")
	}
	if _, err := os.Stat(rig.storePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused enrollment wrote the store: %v", err)
	}
	assertNoIdentity(t, rig.st, "codex-primary")
}

func TestCodexAuthAddRefusesASecondIdentityForOneAccount(t *testing.T) {
	ctx := context.Background()
	rig := newCodexEnrollmentRig(t, "acct-fixture-0001", &credential.CodexClientEnrollmentRequest{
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
	if _, err := credential.EnrollCodexAuth(ctx, rig.cfg); !errors.Is(err, domain.ErrAccountBindingTaken) {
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
