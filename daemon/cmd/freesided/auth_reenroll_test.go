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

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func authReEnrollTestDeps(terminal antigravityTerminalFunc) authReEnrollDeps {
	return authReEnrollDeps{
		attachedRuntime: func(string) ward.AttachedRuntime { return unavailableAttachedRuntime{} },
		terminal:        terminal,
	}
}

func authReEnrollArgs(dbPath string) []string {
	return []string{
		"-db", dbPath, "-client", "antigravity_cli", "-auth-identity", "google-main",
		"-account", "acct-fixture-0003",
		"-agent-image", "example.test/agy@sha256:" + strings.Repeat("2", 64),
		"-approve-calls", "review,model_list",
	}
}

// Refused flags, and a run without a terminal, leave the store unopened.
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
	for name, tc := range map[string]struct {
		args     []string
		terminal antigravityTerminalFunc
		want     error
		message  string
	}{
		"claude client":   {args: replaced("-client", "claude_code"), want: errAuthReEnrollClientUnsupported},
		"codex client":    {args: replaced("-client", "codex_cli"), want: errAuthReEnrollClientUnsupported},
		"no account":      {args: without("-account"), message: "-account is required"},
		"no agent image":  {args: without("-agent-image"), message: "-agent-image is required"},
		"tag-only image":  {args: replaced("-agent-image", "example.test/agy:latest"), message: "digest-pinned"},
		"no terminal":     {args: args, terminal: noTerminal, want: errAntigravityNeedsTerminal},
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
				io.Discard, io.Discard, authReEnrollTestDeps(terminal))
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

// Re-enrolling an identity with no Antigravity enrollment fails in the
// store, and the terminal is still restored.
func TestAuthReEnrollRefusesAMissingEnrollment(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	terminal := &fakeTerminal{}
	err := runAuthReEnrollCommand(context.Background(), authReEnrollArgs(dbPath), strings.NewReader(""),
		io.Discard, io.Discard, authReEnrollTestDeps(terminal.claim))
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

type missingVolumeAttachedRuntime struct{ unavailableAttachedRuntime }

func (missingVolumeAttachedRuntime) InspectVolume(context.Context, string) (ward.VolumeSummary, error) {
	return ward.VolumeSummary{}, errors.New("volume not found")
}

func missingVolumeReEnrollDeps() authReEnrollDeps {
	return authReEnrollDeps{
		attachedRuntime: func(string) ward.AttachedRuntime { return missingVolumeAttachedRuntime{} },
		terminal:        (&fakeTerminal{}).claim,
	}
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
		_, err := tx.AntigravityCallApproved(t.Context(), id, domain.AntigravityCallReview)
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
		io.Discard, io.Discard, missingVolumeReEnrollDeps())
	if err == nil || errors.Is(err, store.ErrNotFound) {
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
		io.Discard, io.Discard, missingVolumeReEnrollDeps())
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
