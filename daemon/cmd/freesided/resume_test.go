package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/observe"
	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func openSeededResumeStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	seedTemplateStore(t, dbPath)
	st, _, err := openStoreWithTopicKey(t.Context(), dbPath, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: seedfixture.AdmissionCapabilities,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seedfixture.Seed(t.Context(), st, seedfixture.Representative); err != nil {
		t.Fatal(err)
	}
	return st, dbPath
}

func countRuns(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		runs, err := tx.ListRuns(t.Context())
		count = len(runs)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestResumeTargetsExactLiveRunAndRefusesTerminal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, dbPath := openSeededResumeStore(t)
	now := time.Now().UTC()
	liveID := domain.RunID("run-live")
	terminalID := domain.RunID(fixtureActiveRunID)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: liveID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		}); err != nil {
			return err
		}
		liveInvocation := domain.InvocationID("inv-live")
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: liveID, Kind: domain.MilestoneRunSubmitted,
			InvocationID: &liveInvocation, RecordedAt: now,
		})
	}); err != nil {
		t.Fatal(err)
	}
	runCount := countRuns(t, st)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err := runResumeCommand(ctx, []string{"-db", dbPath, "-run", string(terminalID), "-once"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), `terminal in state "failed"`) ||
		!strings.Contains(err.Error(), "freesided reattempt") {
		t.Fatalf("terminal resume = %v, want state and reattempt refusal", err)
	}
	stdout.Reset()
	err = runResumeCommand(ctx, []string{"-db", dbPath, "-run", string(liveID), "-once"}, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), string(liveID)) || !strings.Contains(stdout.String(), "outcome  pending") {
		t.Fatalf("live resume output = %q, want exact run pending snapshot", stdout.String())
	}

	st, _, err = openStoreWithTopicKey(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if got := countRuns(t, st); got != runCount {
		t.Fatalf("resume changed run count to %d, want %d", got, runCount)
	}
}

func TestResumeSelectorsFailBeforeOpeningStore(t *testing.T) {
	t.Parallel()
	for _, selectors := range [][]string{nil, {"-task", "task-1", "-run", "run-1"}} {
		dbPath := filepath.Join(t.TempDir(), "state.db")
		args := append([]string{"-db", dbPath}, selectors...)
		err := runResumeCommand(t.Context(), args, io.Discard, io.Discard)
		if !errors.Is(err, observe.ErrUsage) || !strings.Contains(err.Error(), "exactly one") {
			t.Fatalf("selectors %v = %v, want usage error", selectors, err)
		}
		if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid command created database: %v", err)
		}
	}
}
