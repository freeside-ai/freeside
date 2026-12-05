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
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

// enrollApprovedAntigravity records an Antigravity enrollment whose first
// sign-in approved a review, as auth add would.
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
	adapters, err := wardstore.New(st)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	id := domain.ClientEnrollmentID("google-main/antigravity_cli")
	lease, err := adapters.Claude.Begin(ctx, domain.AuthIdentity{
		ID: "google-main", Provider: domain.AuthProviderGoogle, AccountBinding: "acct-fixture-0003",
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
	}, ward.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: id, AuthIdentityID: "google-main", HarnessClient: domain.HarnessClientAntigravityCLI,
			Route: "google-antigravity", AuthMethod: domain.AuthMethodCLIHeld,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: "acct-fixture-0003",
		},
		Binding: domain.LeaseGenerationBinding{EnrollmentID: id, AuthStoreVolume: "freeside-google-main-home"},
	}, "enroll", at, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapters.Claude.AppendSignedInGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: id, AuthStoreVolume: "freeside-google-main-home", LeaseFence: lease.Fence,
		AccountBinding: "acct-fixture-0003", RecordedAt: at,
	}, []domain.AntigravityCallKind{domain.AntigravityCallReview}, at); err != nil {
		t.Fatal(err)
	}
	if err := adapters.Leaser.Release(ctx, "google-main", "enroll", lease.Fence, at); err != nil {
		t.Fatal(err)
	}
	return id
}

// The command ends the live approval, after which the gate refuses, and a
// second run reports that none was live.
func TestAuthWithdrawApprovalEndsTheApproval(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	id := enrollApprovedAntigravity(t, dbPath)
	args := []string{"withdraw-approval", "-db", dbPath, "-client", "antigravity_cli", "-auth-identity", "google-main"}
	withdraw := func() authWithdrawApprovalResult {
		t.Helper()
		var stdout bytes.Buffer
		if err := runAuthCommand(t.Context(), args, nil, &stdout, io.Discard); err != nil {
			t.Fatalf("auth withdraw-approval: %v", err)
		}
		var result authWithdrawApprovalResult
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.EnrollmentID != id {
			t.Fatalf("result = %s (%v)", stdout.String(), err)
		}
		return result
	}
	if !withdraw().Withdrawn {
		t.Fatal("the first withdrawal found no live approval")
	}
	st, _, err := openStoreWithTopicKey(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	err = st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.AntigravityCallApproved(t.Context(), id, domain.AntigravityCallReview)
		return err
	})
	if closeErr := st.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("gate after withdrawal = %v, want ErrAntigravityCallNotApproved", err)
	}
	if withdraw().Withdrawn {
		t.Fatal("a second withdrawal reported a live approval")
	}
}

// Refused flags leave the store unopened.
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
