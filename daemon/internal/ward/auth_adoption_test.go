package ward

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type scriptedAdoptionStore struct {
	fakeEnrollmentStore
	enrolled   bool
	enrollment domain.ClientEnrollment
	generation domain.EnrollmentGeneration
	begins     int
}

func (s *scriptedAdoptionStore) Begin(
	ctx context.Context, identity domain.AuthIdentity, bootstrap EnrollmentBootstrap,
	holder domain.InvocationID, now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	s.begins++
	return s.fakeEnrollmentStore.Begin(ctx, identity, bootstrap, holder, now, expiresAt)
}

func (s *scriptedAdoptionStore) Enrolled(
	context.Context, domain.AuthIdentityID, domain.HarnessClientKind,
) (domain.ClientEnrollment, domain.EnrollmentGeneration, bool, error) {
	return s.enrollment, s.generation, s.enrolled, nil
}

type claudeAdoptionFixture struct {
	store    *scriptedAdoptionStore
	leaser   *fakeLeaser
	cfg      ClaudeAuthAdoptionConfig
	observed []string
	tree     domain.Digest
}

func newClaudeAdoptionFixture(t *testing.T) *claudeAdoptionFixture {
	t.Helper()
	leaser := &fakeLeaser{}
	fx := &claudeAdoptionFixture{
		store:  &scriptedAdoptionStore{fakeEnrollmentStore: fakeEnrollmentStore{leaser: leaser}},
		leaser: leaser,
		tree:   domain.Digest(contentaddr.Sum([]byte("setup-token tree"))),
	}
	fx.cfg = ClaudeAuthAdoptionConfig{
		AuthAdoptionConfig: AuthAdoptionConfig{
			Identity: domain.AuthIdentity{
				ID: "claude-main", Provider: domain.AuthProviderClaude, AuthStoreMutationLease: true,
				CostOwner: "operator",
				Interim: domain.InterimClientFacts{
					AuthStoreVolume: "freeside-auth-claude-main", RefreshStrategy: domain.RefreshExternal,
				},
			},
			EnrollmentID: "claude-main/claude_code", Route: "anthropic_subscription", CostOwner: "operator",
			Store: fx.store, AuthStoreLeaser: leaser,
		},
		AccountBinding: "operator@example.test",
		ObserveVolume: func(_ context.Context, volume string) (domain.Digest, error) {
			fx.observed = append(fx.observed, volume)
			return fx.tree, nil
		},
	}
	return fx
}

func TestAdoptClaudeAuthWithoutAnAttestedAccountIsUnadoptable(t *testing.T) {
	t.Parallel()
	fx := newClaudeAdoptionFixture(t)
	fx.cfg.AccountBinding = ""
	_, err := AdoptClaudeAuth(t.Context(), fx.cfg)
	if !errors.Is(err, ErrUnadoptable) || fx.store.begins != 0 || len(fx.observed) != 0 {
		t.Fatalf("adopt = %v after %d begins and observations %v, want ErrUnadoptable before either", err, fx.store.begins, fx.observed)
	}
}

func TestAdoptClaudeAuthEnablesOnlyTheFirstEnrollment(t *testing.T) {
	t.Parallel()
	fx := newClaudeAdoptionFixture(t)
	first, err := AdoptClaudeAuth(t.Context(), fx.cfg)
	if err != nil {
		t.Fatalf("adopt = %v", err)
	}
	if !fx.store.bootstrap.EnableIdentity || fx.store.identity.AccountBinding != "operator@example.test" ||
		fx.store.identity.CostOwner != "operator" {
		t.Fatalf("begin got identity %+v enable %t, want the bound account and cost owner enabled", fx.store.identity, fx.store.bootstrap.EnableIdentity)
	}
	if first.Reused || first.Generation.StoreManifestDigest == nil || *first.Generation.StoreManifestDigest != fx.tree ||
		!fx.leaser.released {
		t.Fatalf("first adoption = %+v released %t, want a new generation at the observed tree with its lease released", first, fx.leaser.released)
	}
	fx.store.enrolled, fx.store.enrollment, fx.store.generation = true, first.Enrollment, first.Generation
	second, err := AdoptClaudeAuth(t.Context(), fx.cfg)
	if err != nil || !second.Reused || second.Generation != first.Generation || fx.store.begins != 1 ||
		len(fx.store.generations) != 1 || len(fx.observed) != 1 {
		t.Fatalf("second adoption = %+v, %v after %d begins, want the first enrollment reused with nothing recorded", second, err, fx.store.begins)
	}
}

func TestReusedAdoptionRefusesAnotherCostOwner(t *testing.T) {
	t.Parallel()
	fx := newClaudeAdoptionFixture(t)
	fx.store.enrolled = true
	fx.cfg.CostOwner = "someone-else"
	result, err := AdoptClaudeAuth(t.Context(), fx.cfg)
	if err == nil || result.Reused || fx.store.begins != 0 {
		t.Fatalf("adopt with another cost owner = %+v, %v, want a refusal", result, err)
	}
}

func TestAdoptionReplacesTheTakenAccountError(t *testing.T) {
	t.Parallel()
	fx := newClaudeAdoptionFixture(t)
	fx.store.beginErr = fmt.Errorf("%w: operator@example.test", domain.ErrAccountBindingTaken)
	_, err := AdoptClaudeAuth(t.Context(), fx.cfg)
	if !errors.Is(err, ErrUnadoptable) || strings.Contains(err.Error(), "operator@example.test") {
		t.Fatalf("adopt over a taken account = %v, want ErrUnadoptable that omits the account", err)
	}
}

func TestObserveSetupTokenVolumeRefusesAnUnpinnedExporter(t *testing.T) {
	t.Parallel()
	f := newFakeRuntime(t)
	authorized := 0
	authorize := func(context.Context, RuntimeResourceNames) error {
		authorized++
		return nil
	}
	_, err := ObserveSetupTokenVolume(f, "registry.test/exporter", authorize)(t.Context(), "freeside-auth-claude-main")
	if err == nil || authorized != 0 || f.callCount() != 0 {
		t.Fatalf("observe with an unpinned exporter = %v after %d authorizations and %d runtime calls, want a refusal before either", err, authorized, f.callCount())
	}
}

func codexAdoptionFixture(t *testing.T, body []byte) (CodexAuthAdoptionConfig, *scriptedAdoptionStore, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(root, "store")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(root, "auth.json")
	if err := os.WriteFile(storePath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	leaser := &fakeLeaser{}
	store := &scriptedAdoptionStore{fakeEnrollmentStore: fakeEnrollmentStore{leaser: leaser}}
	return CodexAuthAdoptionConfig{
		AuthAdoptionConfig: AuthAdoptionConfig{
			Identity: domain.AuthIdentity{
				ID: "codex-main", Provider: domain.AuthProviderOpenAI, AuthStoreMutationLease: true,
				CostOwner: "operator",
				Interim: domain.InterimClientFacts{
					AuthStoreVolume: storePath, RefreshStrategy: domain.RefreshOnDemand,
				},
			},
			EnrollmentID: "codex-main/codex_cli", Route: "openai_subscription", CostOwner: "operator",
			Store: store, AuthStoreLeaser: leaser,
			Now: func() time.Time { return codexReviewEpoch },
		},
		AuthStoreRoot: root,
	}, store, storePath
}

func TestAdoptCodexAuthBindsTheAccountItsStoreNames(t *testing.T) {
	t.Parallel()
	doc := codexHostAuthDocument(t, "operator-refresh", codexReviewEpoch.Add(time.Hour), codexReviewEpoch)
	doc["tokens"].(map[string]any)["account_id"] = "account-from-store"
	body := marshalCodexHostAuthDocument(t, doc)
	cfg, _, storePath := codexAdoptionFixture(t, body)
	result, err := AdoptCodexAuth(t.Context(), cfg)
	if err != nil {
		t.Fatalf("adopt = %v", err)
	}
	gen := result.Generation
	if gen.StoreManifestDigest == nil || *gen.StoreManifestDigest != domain.Digest(contentaddr.Sum(body)) ||
		gen.AccountBinding != "account-from-store" || result.Enrollment.AccountBinding != "account-from-store" {
		t.Fatalf("adopted generation = %+v, want the store's own digest and account", gen)
	}
	after, err := os.ReadFile(storePath) //nolint:gosec // G304: the store path is under a t.TempDir root
	if err != nil || string(after) != string(body) {
		t.Fatalf("store after adoption = %q, %v, want it unchanged", after, err)
	}
}

func TestAdoptCodexAuthKeepsStoreDetailOutOfTheUnadoptableError(t *testing.T) {
	t.Parallel()
	noAccount := marshalCodexHostAuthDocument(t,
		codexHostAuthDocument(t, "operator-refresh", codexReviewEpoch.Add(time.Hour), codexReviewEpoch))
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"no account id", noAccount},
		{"unreadable login", []byte(`{"tokens":`)},
	} {
		cfg, store, _ := codexAdoptionFixture(t, tc.body)
		_, err := AdoptCodexAuth(t.Context(), cfg)
		want := "auth identity codex-main: its store is not a subscription login that names its account: " + ErrUnadoptable.Error()
		if err == nil || err.Error() != want || !errors.Is(err, ErrUnadoptable) || store.begins != 0 {
			t.Errorf("%s: adopt = %v, want exactly %q with nothing begun", tc.name, err, want)
		}
	}
}

type fakeEnrollmentStore struct {
	leaser      *fakeLeaser
	identity    domain.AuthIdentity
	bootstrap   EnrollmentBootstrap
	generations []domain.EnrollmentGeneration
	beginErr    error
	appendErr   error
}

func (s *fakeEnrollmentStore) Begin(
	_ context.Context, identity domain.AuthIdentity, bootstrap EnrollmentBootstrap,
	holder domain.InvocationID, now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	if s.beginErr != nil {
		return domain.AuthStoreMutationLease{}, s.beginErr
	}
	s.identity, s.bootstrap = identity, bootstrap
	binding := bootstrap.Binding
	s.leaser.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: identity.ID, Holder: holder, Fence: 7,
		AcquiredAt: now, ExpiresAt: expiresAt, GenerationBinding: &binding,
	}
	return s.leaser.lease, nil
}

func (s *fakeEnrollmentStore) AppendGeneration(
	_ context.Context, generation domain.EnrollmentGeneration, _ time.Time,
) (domain.EnrollmentGeneration, error) {
	if s.appendErr != nil {
		return domain.EnrollmentGeneration{}, s.appendErr
	}
	generation.Ordinal = len(s.generations) + 1
	s.generations = append(s.generations, generation)
	return generation, nil
}
