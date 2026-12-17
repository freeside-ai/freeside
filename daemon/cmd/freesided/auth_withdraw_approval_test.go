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

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func enrollApprovedAntigravity(t *testing.T, dbPath string) domain.ClientEnrollmentID {
	t.Helper()
	ctx := t.Context()
	st, _, err := openStoreWithTopicKey(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	id := domain.ClientEnrollmentID("google-main/antigravity_cli")
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: "google-main", Provider: domain.AuthProviderGoogle, AccountBinding: "acct-fixture-0003",
			AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		}, at); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, domain.ClientEnrollment{
			ID: id, AuthIdentityID: "google-main", HarnessClient: domain.HarnessClientAntigravityCLI,
			Route: "google-antigravity", AuthMethod: domain.AuthMethodCLIHeld,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: "acct-fixture-0003",
		}, at)
	}); err != nil {
		t.Fatal(err)
	}
	storetest.SignInAntigravity(
		t, st, id, domain.DaemonHostID, "freeside-google-main-home", at, domain.AntigravityCallReview)
	return id
}

func addStudioHost(t *testing.T, st *store.Store) {
	t.Helper()
	account := "runner"
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.AddExecutionHost(t.Context(), domain.ExecutionHost{
			ID: "studio", Name: "Studio", RunAccount: domain.HostRunAccount{Name: &account},
			Reach:      &domain.HostReach{Address: "studio.local", HostKey: "ssh-ed25519 AAAA"},
			Conditions: []domain.HostObservedCondition{},
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAuthWithdrawApprovalEndsTheNamedHostsApprovalOrEveryHosts(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	id := enrollApprovedAntigravity(t, dbPath)
	const studio = domain.ExecutionHostID("studio")
	inStore := func(use func(*store.Store)) {
		t.Helper()
		st, _, err := openStoreWithTopicKey(t.Context(), dbPath, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		use(st)
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	inStore(func(st *store.Store) {
		addStudioHost(t, st)
		storetest.SignInAntigravity(t, st, id, studio, "studio-home",
			time.Date(2026, 12, 3, 13, 0, 0, 0, time.UTC), domain.AntigravityCallReview)
	})
	withdraw := func(flags ...string) (authWithdrawApprovalResult, error) {
		t.Helper()
		args := append([]string{
			"withdraw-approval", "-db", dbPath, "-client", "antigravity_cli", "-auth-identity", "google-main",
		}, flags...)
		var stdout bytes.Buffer
		if err := runAuthCommand(t.Context(), args, nil, &stdout, io.Discard); err != nil {
			return authWithdrawApprovalResult{}, err
		}
		var result authWithdrawApprovalResult
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.EnrollmentID != id {
			t.Fatalf("result = %s (%v)", stdout.String(), err)
		}
		return result, nil
	}
	requireApproved := func(want map[domain.ExecutionHostID]bool) {
		t.Helper()
		inStore(func(st *store.Store) {
			for host, approved := range want {
				err := st.Read(t.Context(), func(tx *store.ReadTx) error {
					_, err := tx.AntigravityCallApproved(t.Context(), id, host, domain.AntigravityCallReview)
					return err
				})
				if approved != (err == nil) || (!approved && !errors.Is(err, domain.ErrAntigravityCallNotApproved)) {
					t.Errorf("gate on %s = %v, want approved %v", host, err, approved)
				}
			}
		})
	}

	if _, err := withdraw("-host", "nowhere"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("withdrawal on an unknown host = %v, want ErrNotFound", err)
	}
	if got, err := withdraw("-host", "studio"); err != nil || !got.Withdrawn || got.ExecutionHostID != studio {
		t.Fatalf("withdrawal on studio = %+v, %v", got, err)
	}
	requireApproved(map[domain.ExecutionHostID]bool{domain.DaemonHostID: true, studio: false})
	inStore(func(st *store.Store) {
		storetest.SignInAntigravity(t, st, id, studio, "studio-home",
			time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC), domain.AntigravityCallReview)
	})
	if got, err := withdraw(); err != nil || !got.Withdrawn {
		t.Fatalf("withdrawal everywhere = %+v, %v", got, err)
	}
	requireApproved(map[domain.ExecutionHostID]bool{domain.DaemonHostID: false, studio: false})
	if got, err := withdraw(); err != nil || got.Withdrawn {
		t.Fatalf("a second withdrawal = %+v, %v, want none live", got, err)
	}
}

func TestAuthWithdrawApprovalRefusesBeforeOpeningTheStore(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"claude client": {[]string{"-db", dbPath, "-client", "claude_code", "-auth-identity", "a"}, "only for antigravity_cli"},
		"no identity":   {[]string{"-db", dbPath, "-client", "antigravity_cli"}, "-auth-identity is required"},
	} {
		t.Run(name, func(t *testing.T) {
			err := runAuthWithdrawApprovalCommand(context.Background(), tc.args, io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("auth withdraw-approval = %v, want %q", err, tc.want)
			}
			if _, statErr := os.Stat(dbPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("refused flags still opened the store: %v", statErr)
			}
		})
	}
}

func TestAuthWithdrawApprovalRefusesADatabaseADaemonHolds(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	id := enrollApprovedAntigravity(t, dbPath)
	lock, err := daemonlock.Acquire(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	err = runAuthWithdrawApprovalCommand(context.Background(),
		[]string{"-db", dbPath, "-client", "antigravity_cli", "-auth-identity", "google-main"}, io.Discard, io.Discard)
	if closeErr := lock.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err == nil || !strings.Contains(err.Error(), "stop the daemon first") {
		t.Fatalf("held database: %v, want the stop-the-daemon refusal", err)
	}
	if err := antigravityReviewApproval(t, dbPath, id); err != nil {
		t.Fatalf("a refused withdrawal ended the approval: %v", err)
	}
}
