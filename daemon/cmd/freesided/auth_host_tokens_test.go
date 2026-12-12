package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func seedClaudeHostTokenEnrollment(
	t *testing.T, st *store.Store, identity domain.AuthIdentityID, enrollment domain.ClientEnrollmentID,
	volume string, digest domain.Digest, enabled bool, at time.Time,
) {
	t.Helper()
	ctx := t.Context()
	account := "acct-" + string(identity)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: identity, Provider: domain.AuthProviderClaude, AccountBinding: account,
			UsagePool: string(identity), AuthStoreMutationLease: true, Enabled: enabled,
		}, at); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(ctx, domain.ClientEnrollment{
			ID: enrollment, AuthIdentityID: identity, HarnessClient: domain.HarnessClientClaudeCode,
			Route: "anthropic-subscription", AuthMethod: domain.AuthMethodSetupToken,
			CredentialMode: domain.CredentialSubscriptionContained, RefreshStrategy: domain.RefreshExternal,
			SupportsReadOnlyAuthSnapshot: true, AccountBinding: account,
		}, at); err != nil {
			return err
		}
		binding := &domain.LeaseGenerationBinding{
			EnrollmentID: enrollment, AuthStoreVolume: volume, StoreManifestDigest: new(digest),
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, identity, "seed", binding, at, at.Add(time.Minute))
		if err != nil {
			return err
		}
		if _, err := tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: enrollment, AuthStoreVolume: volume, StoreManifestDigest: new(digest),
			LeaseFence: lease.Fence, AccountBinding: account, RecordedAt: at,
		}, at); err != nil {
			return err
		}
		return tx.ReleaseAuthStoreMutationLease(ctx, identity, "seed", lease.Fence, at)
	}); err != nil {
		t.Fatalf("seed %s: %v", enrollment, err)
	}
}

func TestAuthHostTokensReportsEachStateWithoutLeakingTokens(t *testing.T) {
	t.Parallel()
	for _, state := range allHostTokenStates {
		if !state.valid() {
			t.Errorf("state %q is not valid", state)
		}
	}
	for _, matchedBy := range allHostTokenMatchedBy {
		if !matchedBy.valid() {
			t.Errorf("matched_by %q is not valid", matchedBy)
		}
	}
	if hostTokenState("").valid() || hostTokenMatchedBy("").valid() {
		t.Fatal("empty enum value validated")
	}

	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}

	tokenBytes := []byte(authAddTestToken)
	tokenDigest := domain.Digest(contentaddr.Sum(tokenBytes))
	treeDigest := domain.Digest(contentaddr.Sum([]byte("adopted-tree")))
	otherToken := []byte("sk-ant-" + "oat01-other-fixture-0123456789abcdef")

	st := storetest.Open(t, dbPath, store.Options{})
	at := time.Now().UTC().Add(-time.Hour)
	seedClaudeHostTokenEnrollment(t, st, "auth-token", "enroll-token", "vol-token", tokenDigest, true, at)
	seedClaudeHostTokenEnrollment(t, st, "auth-volume", "enroll-volume", "vol-volume", treeDigest, true, at.Add(time.Minute))
	seedClaudeHostTokenEnrollment(t, st, "auth-absent", "enroll-absent", "vol-absent", tokenDigest, true, at.Add(2*time.Minute))
	seedClaudeHostTokenEnrollment(t, st, "auth-mismatch", "enroll-mismatch", "vol-mismatch", tokenDigest, true, at.Add(3*time.Minute))
	seedClaudeHostTokenEnrollment(t, st, "auth-damaged", "enroll-damaged", "vol-damaged", tokenDigest, true, at.Add(4*time.Minute))
	seedClaudeHostTokenEnrollment(t, st, "auth-unreadable", "enroll-unreadable", "vol-unreadable", tokenDigest, true, at.Add(5*time.Minute))
	seedClaudeHostTokenEnrollment(t, st, "auth-disabled", "enroll-disabled", "vol-disabled", tokenDigest, false, at.Add(6*time.Minute))
	seedUsageEnrollment(t, st, "auth-codex", "enroll-codex", "pool-codex", domain.HarnessClientCodexCLI, at.Add(7*time.Minute))
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	storeDir := daemoncompose.ClaudeTokenStoreDir(stateDir)
	hostTokens, err := claudetoken.Open(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := hostTokens.Write("vol-token", tokenBytes, []domain.Digest{tokenDigest, treeDigest}); err != nil {
		t.Fatal(err)
	}
	if err := hostTokens.Write("vol-volume", tokenBytes, []domain.Digest{tokenDigest, treeDigest}); err != nil {
		t.Fatal(err)
	}
	if err := hostTokens.Write("vol-mismatch", otherToken, nil); err != nil {
		t.Fatal(err)
	}
	if err := hostTokens.Write("vol-damaged", tokenBytes, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storeDir, "vol-damaged.token"), otherToken, 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.WriteFile(outside, tokenBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(storeDir, "vol-unreadable.token")); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	cmdErr := runAuthCommand(t.Context(), []string{"host-tokens", "-db", dbPath, "-state-dir", stateDir}, nil, &stdout, io.Discard)
	if cmdErr == nil {
		t.Fatal("auth host-tokens succeeded while unmatched entries exist")
	}
	combined := stdout.String() + cmdErr.Error()
	if strings.Contains(combined, authAddTestToken) || strings.Contains(combined, string(otherToken)) {
		t.Fatal("auth host-tokens leaked token bytes")
	}

	var output authHostTokensOutput
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("decode %q: %v", stdout.String(), err)
	}
	byID := map[domain.ClientEnrollmentID]authHostTokenRow{}
	for _, row := range output.Tokens {
		byID[row.EnrollmentID] = row
	}
	want := map[domain.ClientEnrollmentID]authHostTokenRow{
		"enroll-token":      {EnrollmentID: "enroll-token", Generation: 1, Name: "vol-token", State: hostTokenMatching, MatchedBy: hostTokenMatchedTokenDigest},
		"enroll-volume":     {EnrollmentID: "enroll-volume", Generation: 1, Name: "vol-volume", State: hostTokenMatching, MatchedBy: hostTokenMatchedVolumeDigest},
		"enroll-absent":     {EnrollmentID: "enroll-absent", Generation: 1, Name: "vol-absent", State: hostTokenAbsent},
		"enroll-mismatch":   {EnrollmentID: "enroll-mismatch", Generation: 1, Name: "vol-mismatch", State: hostTokenNotMatching},
		"enroll-damaged":    {EnrollmentID: "enroll-damaged", Generation: 1, Name: "vol-damaged", State: hostTokenDamaged},
		"enroll-unreadable": {EnrollmentID: "enroll-unreadable", Generation: 1, Name: "vol-unreadable", State: hostTokenUnreadable},
	}
	if len(byID) != len(want) {
		t.Fatalf("rows = %+v, want %d rows", output.Tokens, len(want))
	}
	for id, expected := range want {
		if got := byID[id]; got != expected {
			t.Errorf("row[%s] = %+v, want %+v", id, got, expected)
		}
	}
}

func TestAuthHostTokensWorksAgainstRunningDaemonAndIsReadOnly(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	seedTemplateStore(t, dbPath)
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral, DBPath: dbPath, ListenAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})

	tokenBytes := []byte(authAddTestToken)
	tokenDigest := domain.Digest(contentaddr.Sum(tokenBytes))
	seedClaudeHostTokenEnrollment(t, h.Store, "auth-main", "enroll-main", "vol-main", tokenDigest, true, time.Now().UTC().Add(-time.Hour))

	ctx := context.WithValue(t.Context(), directStoreOpenerKey{}, directStoreOpener(
		func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
			return nil, errors.New("unexpected direct store open")
		}))

	var stdout bytes.Buffer
	err = runAuthCommand(ctx, []string{"host-tokens", "-db", dbPath, "-state-dir", stateDir}, nil, &stdout, io.Discard)
	if err == nil {
		t.Fatal("host-tokens succeeded before any host token was stored")
	}
	if _, statErr := os.Lstat(daemoncompose.ClaudeTokenStoreDir(stateDir)); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("host-tokens created the missing store directory: %v", statErr)
	}
	var before authHostTokensOutput
	if err := json.Unmarshal(stdout.Bytes(), &before); err != nil {
		t.Fatalf("decode %q: %v", stdout.String(), err)
	}
	if len(before.Tokens) != 1 || before.Tokens[0].State != hostTokenAbsent {
		t.Fatalf("before = %+v, want one absent row", before)
	}

	hostTokens, err := claudetoken.Open(daemoncompose.ClaudeTokenStoreDir(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if err := hostTokens.Write("vol-main", tokenBytes, []domain.Digest{tokenDigest}); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	if err := runAuthCommand(ctx, []string{"host-tokens", "-db", dbPath, "-state-dir", stateDir}, nil, &stdout, io.Discard); err != nil {
		t.Fatalf("host-tokens with all matching = %v (%s)", err, stdout.String())
	}
	if strings.Contains(stdout.String(), authAddTestToken) {
		t.Fatal("host-tokens output leaked token bytes")
	}
	var after authHostTokensOutput
	if err := json.Unmarshal(stdout.Bytes(), &after); err != nil {
		t.Fatalf("decode %q: %v", stdout.String(), err)
	}
	if len(after.Tokens) != 1 || after.Tokens[0].State != hostTokenMatching || after.Tokens[0].MatchedBy != hostTokenMatchedTokenDigest {
		t.Fatalf("after = %+v, want matching by token_digest", after)
	}
}
