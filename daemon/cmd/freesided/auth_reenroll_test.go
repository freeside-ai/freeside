package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func authReEnrollArgs(dbPath string) []string {
	return []string{
		"-db", dbPath, "-client", "antigravity_cli", "-auth-identity", "google-main",
		"-account", "acct-fixture-0003",
		"-agent-cli", "/opt/agy/bin/agy", "-approve-calls", "review,model_list", "-telemetry-off",
	}
}

func TestAuthReEnrollRefusesBeforeOpeningTheStore(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	args := authReEnrollArgs(dbPath)
	without := func(flag string) []string {
		i := slices.Index(args, flag)
		return append(append([]string{}, args[:i]...), args[i+2:]...)
	}
	replaced := func(flag, value string) []string {
		out := slices.Clone(args)
		out[slices.Index(out, flag)+1] = value
		return out
	}
	elsewhere := func(extra ...string) []string {
		return slices.Concat(without("-agent-cli"), []string{"-host", "studio"}, extra)
	}
	for name, tc := range map[string]struct {
		args     []string
		terminal antigravityTerminalFunc
		want     error
		message  string
	}{
		"claude client": {args: replaced("-client", "claude_code"), want: errAuthReEnrollClientUnsupported},
		"codex client":  {args: replaced("-client", "codex_cli"), want: errAuthReEnrollClientUnsupported},
		"no account":    {args: without("-account"), message: "-account is required"},
		"no agent cli":  {args: without("-agent-cli"), message: "-agent-cli is required"},
		"no terminal":   {args: args, terminal: noTerminal, want: cordon.ErrNoTerminal},
		"no telemetry check": {
			args: args[:len(args)-1], message: "-telemetry-off is required",
		},
		"another host without its home": {args: elsewhere(), message: "-home is required for another host"},
		"another host with a ward volume": {
			args: elsewhere("-home", "freeside-google-main-home"), want: cordon.ErrAntigravityHome,
		},
		"another host with a local cli": {
			args: append(slices.Clone(args), "-host", "studio"), message: "applies only to a sign-in on the daemon's host",
		},
		"positional args": {args: append(slices.Clone(args), "extra"), message: "unexpected positional"},
		"no approval":     {args: without("-approve-calls"), message: "-approve-calls is required"},
		"writer kind":     {args: replaced("-approve-calls", "writer"), want: domain.ErrAntigravityCallKindUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			terminal := tc.terminal
			if terminal == nil {
				terminal = (&fakeTerminal{}).claim
			}
			err := runAuthReEnrollCommand(context.Background(), tc.args, strings.NewReader(""),
				io.Discard, io.Discard, antigravityTestDeps(terminal, &fakeConsole{}))
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) ||
				(tc.message != "" && !strings.Contains(err.Error(), tc.message)) {
				t.Fatalf("auth re-enroll = %v, want %v %q", err, tc.want, tc.message)
			}
			if _, statErr := os.Stat(dbPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("refused run still created the store: %v", statErr)
			}
		})
	}
}

func TestAuthReEnrollRefusesAMissingEnrollment(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	terminal := &fakeTerminal{}
	err := runAuthReEnrollCommand(context.Background(), authReEnrollArgs(dbPath), strings.NewReader(""),
		io.Discard, io.Discard, antigravityTestDeps(terminal.claim, &fakeConsole{}))
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("auth re-enroll = %v, want %v", err, store.ErrNotFound)
	}
	if terminal.restored != 1 {
		t.Fatalf("terminal restored %d times, want 1", terminal.restored)
	}
}

func TestAuthCommandDispatchesReEnroll(t *testing.T) {
	t.Parallel()
	err := runAuthCommand(context.Background(), []string{"re-enroll", "-client", "claude_code"}, nil,
		io.Discard, io.Discard)
	if err == nil || strings.Contains(err.Error(), "unknown auth command") {
		t.Fatalf("re-enroll dispatch = %v", err)
	}
}

func failingSignInDeps() antigravityDeps {
	return antigravityTestDeps((&fakeTerminal{}).claim, &fakeConsole{err: errors.New("the CLI gave up")})
}

func antigravityReviewApproval(t *testing.T, dbPath string, id domain.ClientEnrollmentID) error {
	t.Helper()
	st, _, err := openStoreWithTopicKey(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	return st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.AntigravityCallApproved(t.Context(), id, domain.DaemonHostID, domain.AntigravityCallReview)
		return err
	})
}

func TestAuthReEnrollEndsTheApprovalAuthAddRecordedEvenWhenTheSignInFails(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	id := enrollApprovedAntigravity(t, dbPath)
	if err := antigravityReviewApproval(t, dbPath, id); err != nil {
		t.Fatalf("gate before re-enroll = %v, want approved", err)
	}
	err := runAuthReEnrollCommand(context.Background(), authReEnrollArgs(dbPath), strings.NewReader(""),
		io.Discard, io.Discard, failingSignInDeps())
	if err == nil || !strings.Contains(err.Error(), "the CLI gave up") {
		t.Fatalf("auth re-enroll = %v, want the sign-in failure on auth add's enrollment", err)
	}
	if err := antigravityReviewApproval(t, dbPath, id); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("gate after a failed re-enroll = %v, want ErrAntigravityCallNotApproved", err)
	}
}

func TestAuthReEnrollRefusesADatabaseADaemonHolds(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	id := enrollApprovedAntigravity(t, dbPath)
	lock, err := daemonlock.Acquire(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	err = runAuthReEnrollCommand(context.Background(), authReEnrollArgs(dbPath), strings.NewReader(""),
		io.Discard, io.Discard, failingSignInDeps())
	if closeErr := lock.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err == nil || !strings.Contains(err.Error(), "stop the daemon first") {
		t.Fatalf("held database: %v, want the stop-the-daemon refusal", err)
	}
	if err := antigravityReviewApproval(t, dbPath, id); err != nil {
		t.Fatalf("a refused re-enroll ended the approval: %v", err)
	}
}

func TestAuthReEnrollRecordsAHomeSignedInAtAnotherHostsConsole(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	id := enrollApprovedAntigravity(t, dbPath)
	st, _, err := openStoreWithTopicKey(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	addStudioHost(t, st)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	home := cordon.NewAntigravityHome()
	console := &fakeConsole{}
	args := []string{
		"-db", dbPath, "-client", "antigravity_cli", "-auth-identity", "google-main", "-account", "acct-fixture-0003",
		"-host", "studio", "-home", home.Locator(), "-approve-calls", "usage_reading", "-telemetry-off",
	}
	if err := runAuthReEnrollCommand(context.Background(), args, strings.NewReader(""), io.Discard, io.Discard,
		antigravityTestDeps(noTerminal, console)); err != nil {
		t.Fatalf("auth re-enroll: %v", err)
	}
	if len(console.signedIn) != 0 {
		t.Fatal("recording another host's home signed in here")
	}
	if st, _, err = openStoreWithTopicKey(t.Context(), dbPath, store.Options{}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		generation, err := tx.AntigravityCallApproved(t.Context(), id, "studio", domain.AntigravityCallUsageReading)
		if err == nil && generation.AuthStoreVolume != home.Locator() {
			t.Errorf("recorded home = %s, want %s", generation.AuthStoreVolume, home.Locator())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := antigravityReviewApproval(t, dbPath, id); err != nil {
		t.Fatalf("recording studio's sign-in ended the daemon host's approval: %v", err)
	}
}
