package wardstore_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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

// fixedCodexRefresher answers every refresh with the same rotated tokens, so
// two enrollments at one fixed clock write byte-identical stores.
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

// TestCodexAuthAddMatchesEnrollCodex is the acceptance round trip: `auth add`
// for codex_cli leaves exactly the state enroll-codex leaves (identity,
// verified journal, rotated store bytes, recovery item) and adds only the
// account and cost-owner facts, one enrollment, and generation one bound to
// the verified store.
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
	// Each rig has its own temporary store root.
	gotIdentity.Interim.AuthStoreVolume = want.identity.Interim.AuthStoreVolume
	if gotIdentity != want.identity {
		t.Fatalf("identity differs beyond account and cost owner:\n%+v\n%+v", want.identity, got.identity)
	}
	// The holder and marker are minted per run; everything else is the same
	// verified operation.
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

func TestClaudeEnrollmentBeginBindsIdentityEnrollmentAndLease(t *testing.T) {
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	lease, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if lease.GenerationBinding == nil || !reflect.DeepEqual(*lease.GenerationBinding, bootstrap.Binding) {
		t.Fatalf("lease binding = %+v, want the bootstrap binding", lease.GenerationBinding)
	}
	generation, err := adapters.Claude.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: "claude-main-auth",
		StoreManifestDigest: bootstrap.Binding.StoreManifestDigest, LeaseFence: lease.Fence,
		AccountBinding: "acct-fixture-0002", RecordedAt: enrollmentTestAt,
	}, enrollmentTestAt)
	if err != nil || generation.Ordinal != 1 {
		t.Fatalf("append generation = %+v, %v", generation, err)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, "holder-1", lease.Fence, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	later := enrollmentTestAt.Add(2 * time.Minute)
	if _, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-2", later, later.Add(time.Minute)); !errors.Is(err, ward.ErrEnrollmentExists) {
		t.Fatalf("second bootstrap of an enrolled client = %v, want ErrEnrollmentExists", err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetAuthIdentity(ctx, identity.ID)
		if err == nil && stored != identity {
			t.Fatalf("stored identity = %+v, want %+v", stored, identity)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestClaudeEnrollmentBeginRaisesTheRevision: clients see the identity, its
// pool, and the enrollment through the bootstrap's usage_pools, so recording
// an enrollment raises the revision a heartbeat compares (plan §5.14).
func TestClaudeEnrollmentBeginRaisesTheRevision(t *testing.T) {
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	revision := func() int64 {
		t.Helper()
		state, err := st.ServerState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return state.Revision
	}
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	before := revision()
	if _, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1",
		enrollmentTestAt, enrollmentTestAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := revision(); got != before+1 {
		t.Fatalf("revision = %d, want %d", got, before+1)
	}
}

// TestClaudeEnrollmentBeginRetriesAFailedBootstrap proves a bootstrap that
// never appended a generation leaves an enrollment a retry can reuse, rather
// than one that strands the client.
func TestClaudeEnrollmentBeginRetriesAFailedBootstrap(t *testing.T) {
	ctx := context.Background()
	_, adapters := openEnrollmentStore(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	lease, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, "holder-1", lease.Fence, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	retry := bootstrap
	retry.Binding.StoreManifestDigest = new(domain.Digest(contentaddr.Sum([]byte("retry-token"))))
	later := enrollmentTestAt.Add(time.Minute)
	if _, err := adapters.Claude.Begin(ctx, identity, retry, "holder-2", later, later.Add(time.Minute)); err != nil {
		t.Fatalf("retry after failed bootstrap: %v", err)
	}
}

func TestClaudeEnrollmentBeginRefusesAChangedEnrollmentUnderItsID(t *testing.T) {
	ctx := context.Background()
	_, adapters := openEnrollmentStore(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	lease, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, "holder-1", lease.Fence, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	changed := bootstrap
	changed.Enrollment.SupportsReadOnlyAuthSnapshot = false
	later := enrollmentTestAt.Add(time.Minute)
	if _, err := adapters.Claude.Begin(ctx, identity, changed, "holder-2", later, later.Add(time.Minute)); !errors.Is(err, ward.ErrEnrollmentExists) {
		t.Fatalf("a changed enrollment under a recorded id = %v, want ErrEnrollmentExists", err)
	}
}

func TestClaudeEnrollmentBeginRecordsNothingWhenTheLeaseIsHeld(t *testing.T) {
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, identity, enrollmentTestAt)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := adapters.Leaser.Acquire(ctx, identity.ID, "mutator", enrollmentTestAt, enrollmentTestAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute)); err == nil {
		t.Fatal("Begin took the lease another holder holds")
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetClientEnrollment(ctx, bootstrap.Enrollment.ID)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("enrollment after a refused Begin = %v, want ErrNotFound", err)
	}
}

func TestClaudeEnrollmentDaemonInternalWritesLeaveTheRevision(t *testing.T) {
	ctx := context.Background()
	r := newProbeRig(t)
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
	reSignIn, enrollment, _, err := r.adapters.Claude.BeginReSignIn(ctx, id, "re-sign-in", at, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.adapters.Claude.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: id, AuthStoreVolume: "agy-main-home", LeaseFence: reSignIn.Fence,
		AccountBinding: enrollment.AccountBinding, RecordedAt: at,
	}, nil, at); err != nil {
		t.Fatalf("append a sign-in with no approval: %v", err)
	}
	if got := revision(); got != before {
		t.Errorf("revision after a re-sign-in = %d, want %d", got, before)
	}
	if err := r.st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.AntigravityCallApproved(ctx, id, domain.AntigravityCallReview)
		return err
	}); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Errorf("approval after a sign-in with no kinds = %v, want ErrAntigravityCallNotApproved", err)
	}
}

func TestClaudeEnrollmentBeginEnforcesIdentityBindings(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		seed   *domain.AuthIdentity
		mutate func(*domain.AuthIdentity, *ward.EnrollmentBootstrap)
		want   error
	}{
		"new identity without cost owner": {
			mutate: func(identity *domain.AuthIdentity, _ *ward.EnrollmentBootstrap) { identity.CostOwner = "" },
		},
		"account taken by another identity": {
			seed: &domain.AuthIdentity{
				ID: "claude-other", Provider: "claude", AccountBinding: "acct-fixture-0002",
				AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
			},
			want: domain.ErrAccountBindingTaken,
		},
		"identity bound to another account": {
			seed: func() *domain.AuthIdentity {
				identity, _ := claudeEnrollmentFixture("claude-main", "acct-fixture-9999")
				return &identity
			}(),
			want: domain.ErrAccountBindingMismatch,
		},
		"enrollment binding differs from its identity": {
			mutate: func(_ *domain.AuthIdentity, bootstrap *ward.EnrollmentBootstrap) {
				bootstrap.Enrollment.AccountBinding = "acct-fixture-7777"
			},
			want: domain.ErrAccountBindingMismatch,
		},
		"existing identity with another cost owner": {
			seed: func() *domain.AuthIdentity {
				identity, _ := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
				identity.CostOwner = "someone-else"
				return &identity
			}(),
		},
		"existing ownerless identity without cost owner": {
			seed: func() *domain.AuthIdentity {
				identity, _ := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
				identity.CostOwner = ""
				return &identity
			}(),
			mutate: func(identity *domain.AuthIdentity, _ *ward.EnrollmentBootstrap) { identity.CostOwner = "" },
		},
		"existing identity with other fixed bindings": {
			seed: func() *domain.AuthIdentity {
				identity, _ := claudeEnrollmentFixture("claude-main", "")
				identity.Interim.AuthStoreVolume = "other-volume"
				return &identity
			}(),
			want: domain.ErrImmutableTransition,
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, adapters := openEnrollmentStore(t)
			if tc.seed != nil {
				if err := st.Write(ctx, func(tx *store.WriteTx) error {
					return tx.RecordAuthIdentity(ctx, *tc.seed, enrollmentTestAt)
				}); err != nil {
					t.Fatal(err)
				}
			}
			identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
			if tc.mutate != nil {
				tc.mutate(&identity, &bootstrap)
			}
			_, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("Begin = %v, want refusal %v", err, tc.want)
			}
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				enrollments, err := tx.ListClientEnrollments(ctx, "claude-main")
				if err == nil && len(enrollments) != 0 {
					t.Fatalf("refused bootstrap recorded %+v", enrollments)
				}
				if errors.Is(err, store.ErrNotFound) {
					return nil
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestClaudeEnrollmentBeginBindsAnUnboundInterimIdentity proves a flag-era
// identity (no account, no cost owner) takes both on its first enrollment
// and keeps every other stored fact.
func TestClaudeEnrollmentBeginBindsAnUnboundInterimIdentity(t *testing.T) {
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	stored, _ := claudeEnrollmentFixture("claude-main", "")
	stored.CostOwner, stored.Enabled = "", false
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, stored, enrollmentTestAt)
	}); err != nil {
		t.Fatal(err)
	}
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	later := enrollmentTestAt.Add(time.Minute)
	if _, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", later, later.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	want := stored
	want.AccountBinding, want.CostOwner = "acct-fixture-0002", "operator"
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetAuthIdentity(ctx, "claude-main")
		if err == nil && got != want {
			t.Fatalf("bound identity = %+v, want %+v", got, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestClaudeEnrollmentBeginEnablesAnIdentityWhenAsked covers the bootstrap's
// EnableIdentity: a disabled flag-era identity is enabled in the write that
// binds it, keeping every other stored fact, and a bootstrap the transaction
// refuses leaves it disabled and unbound.
func TestClaudeEnrollmentBeginEnablesAnIdentityWhenAsked(t *testing.T) {
	ctx := context.Background()
	stored, _ := claudeEnrollmentFixture("claude-main", "")
	stored.CostOwner, stored.Enabled = "", false
	bound := stored
	bound.AccountBinding, bound.CostOwner, bound.Enabled = "acct-fixture-0002", "operator", true
	for name, tc := range map[string]struct {
		accountHolder bool
		wantErr       error
		want          domain.AuthIdentity
	}{
		"first enrollment":                  {want: bound},
		"account taken by another identity": {accountHolder: true, wantErr: domain.ErrAccountBindingTaken, want: stored},
	} {
		t.Run(name, func(t *testing.T) {
			st, adapters := openEnrollmentStore(t)
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				if tc.accountHolder {
					if err := tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
						ID: "claude-other", Provider: "claude", AccountBinding: "acct-fixture-0002",
						AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
					}, enrollmentTestAt); err != nil {
						return err
					}
				}
				return tx.RecordAuthIdentity(ctx, stored, enrollmentTestAt)
			}); err != nil {
				t.Fatal(err)
			}
			identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
			bootstrap.EnableIdentity = true
			later := enrollmentTestAt.Add(time.Minute)
			_, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", later, later.Add(time.Minute))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Begin = %v, want %v", err, tc.wantErr)
			}
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				got, err := tx.GetAuthIdentity(ctx, "claude-main")
				if err == nil && got != tc.want {
					t.Fatalf("identity = %+v, want %+v", got, tc.want)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestClaudeEnrollmentBeginRefusesEnablingAnEnrolledIdentity covers the
// store's gate on EnableIdentity: an identity whose enrollment holds a
// generation, disabled since, is not enabled by a bootstrap under another
// enrollment id. The bootstrap refuses and records nothing.
func TestClaudeEnrollmentBeginRefusesEnablingAnEnrolledIdentity(t *testing.T) {
	ctx := context.Background()
	st, adapters := openEnrollmentStore(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-fixture-0002")
	lease, err := adapters.Claude.Begin(ctx, identity, bootstrap, "holder-1", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapters.Claude.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: "claude-main-auth",
		StoreManifestDigest: bootstrap.Binding.StoreManifestDigest, LeaseFence: lease.Fence,
		AccountBinding: "acct-fixture-0002", RecordedAt: enrollmentTestAt,
	}, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(ctx, identity.ID, "holder-1", lease.Fence, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	disabled := identity
	disabled.Enabled = false
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, disabled, enrollmentTestAt.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}

	second := bootstrap
	second.Enrollment.ID = "claude-main/second"
	second.Binding.EnrollmentID = second.Enrollment.ID
	second.EnableIdentity = true
	later := enrollmentTestAt.Add(2 * time.Minute)
	_, err = adapters.Claude.Begin(ctx, identity, second, "holder-2", later, later.Add(time.Minute))
	if err == nil || !strings.Contains(err.Error(), "is already enrolled") {
		t.Fatalf("enabling bootstrap of an enrolled identity = %v, want the already-enrolled refusal", err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetAuthIdentity(ctx, identity.ID)
		if err != nil {
			return err
		}
		if got != disabled {
			t.Fatalf("identity = %+v, want it left disabled: %+v", got, disabled)
		}
		if _, err := tx.GetClientEnrollment(ctx, second.Enrollment.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("second enrollment = %v, want it unrecorded", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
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

// TestBeginReSignIn runs the re-sign-in port on a real store: it binds the
// lease to the current generation with no digest, the next append lands
// under it, and it refuses a method whose store the daemon reads and an
// identity whose store is being read.
func TestBeginReSignIn(t *testing.T) {
	ctx := context.Background()
	t.Run("binds the current generation and appends the next", func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollAntigravity("agy-main", "agy-main-home")
		lease, enrollment, current, err := r.adapters.Claude.BeginReSignIn(ctx, id, "re-sign-in", r.clock, r.clock.Add(time.Minute))
		if err != nil {
			t.Fatalf("BeginReSignIn: %v", err)
		}
		if enrollment.ID != id || current.Ordinal != 1 || current.AuthStoreVolume != "agy-main-home" {
			t.Fatalf("enrollment = %+v, current = %+v", enrollment, current)
		}
		if b := lease.GenerationBinding; b == nil || b.EnrollmentID != id || b.Generation != 1 ||
			b.AuthStoreVolume != "agy-main-home" || b.StoreManifestDigest != nil {
			t.Fatalf("lease binding = %+v", lease.GenerationBinding)
		}
		next, err := r.adapters.Claude.AppendGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: id, AuthStoreVolume: "agy-main-home", LeaseFence: lease.Fence,
			AccountBinding: enrollment.AccountBinding, RecordedAt: r.clock,
		}, r.clock)
		if err != nil || next.Ordinal != 2 || next.StoreManifestDigest != nil {
			t.Fatalf("append = %+v, %v", next, err)
		}
	})
	t.Run("refuses a setup-token enrollment", func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollClaude("claude-main", probeDigest("token bytes"))
		_, _, _, err := r.adapters.Claude.BeginReSignIn(ctx, id, "re-sign-in", r.clock, r.clock.Add(time.Minute))
		if err == nil || !strings.Contains(err.Error(), "only a cli_held sign-in is re-signed in") {
			t.Fatalf("BeginReSignIn = %v", err)
		}
		if lease, err := r.adapters.Leaser.Get(ctx, "claude-main"); err != nil || lease.HeldAt(r.clock) {
			t.Fatalf("a refused re-sign-in left lease %+v, %v", lease, err)
		}
	})
	t.Run("refuses while the home is read", func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollAntigravity("agy-main", "agy-main-home")
		if _, err := r.adapters.Leaser.AcquireRead(ctx, "agy-main", "reader", r.clock, r.clock.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		_, _, _, err := r.adapters.Claude.BeginReSignIn(ctx, id, "re-sign-in", r.clock, r.clock.Add(time.Minute))
		var held *store.ReadHeldError
		if !errors.As(err, &held) {
			t.Fatalf("BeginReSignIn = %v, want %T", err, held)
		}
	})
}

// enrollAntigravity records an Antigravity enrollment whose home lives on
// volume. Its generation carries no digest: the daemon never reads the home.
func (r *probeRig) enrollAntigravity(id domain.AuthIdentityID, volume string) domain.ClientEnrollmentID {
	r.t.Helper()
	identity, bootstrap := antigravityEnrollmentFixture(id, volume)
	r.bootstrap(identity, bootstrap, nil)
	return bootstrap.Enrollment.ID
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

// TestAntigravitySignInApproval runs the approval through the Antigravity
// ports on a real store (#3946): the sign-in's generation and its approval
// are recorded together or not at all, and a re-sign-in ends the earlier
// approval when it takes the lease, so one that never appends leaves none.
func TestAntigravitySignInApproval(t *testing.T) {
	ctx := context.Background()
	gate := func(r *probeRig, id domain.ClientEnrollmentID, kind domain.AntigravityCallKind) (int, error) {
		var generation domain.EnrollmentGeneration
		err := r.st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			generation, err = tx.AntigravityCallApproved(ctx, id, kind)
			return err
		})
		return generation.Ordinal, err
	}
	enroll := func(r *probeRig, kinds ...domain.AntigravityCallKind) (domain.ClientEnrollmentID, error) {
		identity, bootstrap := antigravityEnrollmentFixture("agy-main", "agy-main-home")
		lease, err := r.adapters.Claude.Begin(ctx, identity, bootstrap, "enroll", r.clock, r.clock.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.adapters.Claude.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: "agy-main-home", LeaseFence: lease.Fence,
			AccountBinding: identity.AccountBinding, RecordedAt: r.clock,
		}, kinds, r.clock)
		if releaseErr := r.adapters.Leaser.Release(ctx, identity.ID, "enroll", lease.Fence, r.clock); releaseErr != nil {
			t.Fatal(releaseErr)
		}
		return bootstrap.Enrollment.ID, err
	}

	t.Run("a failed approval write records no generation", func(t *testing.T) {
		r := newProbeRig(t)
		id, err := enroll(r, "writer")
		if !errors.Is(err, domain.ErrAntigravityCallKindUnknown) {
			t.Fatalf("append with a writer kind = %v, want ErrAntigravityCallKindUnknown", err)
		}
		if err := r.st.Read(ctx, func(tx *store.ReadTx) error {
			_, err := tx.CurrentEnrollmentGeneration(ctx, id)
			return err
		}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("current generation after a failed approval = %v, want ErrNotFound", err)
		}
	})

	t.Run("a re-sign-in ends the approval and the next one takes its own", func(t *testing.T) {
		r := newProbeRig(t)
		id, err := enroll(r, domain.AntigravityCallReview)
		if err != nil {
			t.Fatalf("enroll: %v", err)
		}
		if ordinal, err := gate(r, id, domain.AntigravityCallReview); err != nil || ordinal != 1 {
			t.Fatalf("gate(review) after enrollment = %d, %v; want 1, nil", ordinal, err)
		}
		at := r.clock.Add(time.Hour)
		lease, enrollment, _, err := r.adapters.Claude.BeginReSignIn(ctx, id, "re-sign-in", at, at.Add(time.Minute))
		if err != nil {
			t.Fatalf("BeginReSignIn: %v", err)
		}
		// Here a failed sign-in would stop, appending nothing.
		if _, err := gate(r, id, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("gate(review) once the re-sign-in began = %v, want ErrAntigravityCallNotApproved", err)
		}
		if _, err := r.adapters.Claude.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: id, AuthStoreVolume: "agy-main-home", LeaseFence: lease.Fence,
			AccountBinding: enrollment.AccountBinding, RecordedAt: at,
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
	enroll := func(r *probeRig, kinds ...domain.AntigravityCallKind) domain.ClientEnrollmentID {
		identity, bootstrap := antigravityEnrollmentFixture("agy-main", "agy-main-home")
		lease, err := r.adapters.Claude.Begin(ctx, identity, bootstrap, "enroll", r.clock, r.clock.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.adapters.Claude.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: "agy-main-home", LeaseFence: lease.Fence,
			AccountBinding: identity.AccountBinding, RecordedAt: r.clock,
		}, kinds, r.clock); err != nil {
			t.Fatal(err)
		}
		if err := r.adapters.Leaser.Release(ctx, identity.ID, "enroll", lease.Fence, r.clock); err != nil {
			t.Fatal(err)
		}
		return bootstrap.Enrollment.ID
	}
	acquire := func(
		r *probeRig, home ward.ReviewHome, identity domain.AuthIdentityID, holder domain.InvocationID,
	) (domain.AuthStoreReadHold, error) {
		return r.adapters.Leaser.AcquireCLIHeldHomeRead(
			ctx, home, identity, domain.AntigravityCallReview, holder, r.clock, r.clock.Add(time.Minute),
		)
	}

	t.Run("launches share the approved home", func(t *testing.T) {
		r := newProbeRig(t)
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
		r := newProbeRig(t)
		id := enroll(r, domain.AntigravityCallReview)
		home := ward.ReviewHome{EnrollmentID: id, Generation: 1, Volume: "agy-main-home"}
		taken, err := acquire(r, home, "agy-main", "review-1")
		if err != nil {
			t.Fatal(err)
		}
		recheck := func() (domain.AuthStoreReadHold, error) {
			return r.adapters.Leaser.GetCLIHeldHomeRead(ctx, home, "agy-main", domain.AntigravityCallReview, "review-1")
		}
		if hold, err := recheck(); err != nil || !hold.AcquiredAt.Equal(taken.AcquiredAt) {
			t.Fatalf("recheck under the approval = %+v, %v", hold, err)
		}
		if err := r.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			_, err := tx.EndAntigravityCallApproval(ctx, id, r.clock)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := recheck(); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("recheck after the withdrawal = %v, want %v", err, domain.ErrAntigravityCallNotApproved)
		}
	})

	for _, tc := range []struct {
		name    string
		arrange func(*probeRig, *ward.ReviewHome, *domain.AuthIdentityID)
		want    error
	}{
		{"the call is not approved", func(r *probeRig, h *ward.ReviewHome, _ *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallModelList)
		}, domain.ErrAntigravityCallNotApproved},
		{"a re-sign-in withdrew the approval", func(r *probeRig, h *ward.ReviewHome, _ *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallReview)
			if _, _, _, err := r.adapters.Claude.BeginReSignIn(
				ctx, h.EnrollmentID, "re-sign-in", r.clock, r.clock.Add(time.Minute),
			); err != nil {
				t.Fatal(err)
			}
		}, domain.ErrAntigravityCallNotApproved},
		{"admission recorded another generation", func(r *probeRig, h *ward.ReviewHome, _ *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallReview)
			h.Generation = 2
		}, ward.ErrCLIHeldHomeMoved},
		{"admission recorded another home", func(r *probeRig, h *ward.ReviewHome, _ *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallReview)
			h.Volume = "agy-other-home"
		}, ward.ErrCLIHeldHomeMoved},
		{"another identity", func(r *probeRig, h *ward.ReviewHome, identity *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallReview)
			*identity = "agy-other"
		}, domain.ErrEnrollmentPairing},
		{"a sign-in holds the home", func(r *probeRig, h *ward.ReviewHome, _ *domain.AuthIdentityID) {
			h.EnrollmentID = enroll(r, domain.AntigravityCallReview)
			if _, err := r.adapters.Leaser.Acquire(ctx, "agy-main", "sign-in", r.clock, r.clock.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
		}, ward.ErrCLIHeldHomeSigningIn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newProbeRig(t)
			home := ward.ReviewHome{Generation: 1, Volume: "agy-main-home"}
			identity := domain.AuthIdentityID("agy-main")
			tc.arrange(r, &home, &identity)
			if _, err := acquire(r, home, identity, "review-1"); !errors.Is(err, tc.want) {
				t.Fatalf("acquire = %v, want %v", err, tc.want)
			}
			if hold, err := r.adapters.Leaser.GetRead(ctx, "agy-main", "review-1"); err == nil {
				t.Errorf("a refused launch left read hold %+v", hold)
			}
		})
	}
}
