package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func markerAbsentRead(t *testing.T, st *Store, attempt domain.ProductionAttempt) error {
	t.Helper()
	ctx := context.Background()
	return st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetProductionAttempt(ctx, attempt.CampaignID, attempt.AttemptNumber)
		return err
	})
}

func markerAbsentStartRun(t *testing.T, st *Store, runID domain.RunID) {
	t.Helper()
	ctx := context.Background()
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.PutRun(ctx, domain.Run{
			ID: runID, ProjectID: "proj-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		})
	}); err != nil {
		t.Fatalf("put run: %v", err)
	}
}

func requireMarkerAbsentReadOnlyBeforeStart(t *testing.T, st *Store, attempt domain.ProductionAttempt) {
	t.Helper()
	if err := markerAbsentRead(t, st, attempt); err != nil {
		t.Fatalf("read before the implementation run exists = %v", err)
	}
	markerAbsentStartRun(t, st, attempt.ImplementationRunID)
	if err := markerAbsentRead(t, st, attempt); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("read after the implementation run exists = %v, want %v", err, domain.ErrParentKeyMismatch)
	}
}

func TestInitialAttemptWithoutDispatchMarkerReadsOnlyUntilItsImplementationRunExists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	attempt := testInitialProductionAttempt()
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutProductionAttempt(ctx, attempt) }); err != nil {
		t.Fatal(err)
	}
	requireMarkerAbsentReadOnlyBeforeStart(t, st, attempt)
}

func TestRevisionAttemptWithoutDispatchMarkerReadsOnlyUntilItsImplementationRunExists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	blocked := testInitialProductionAttempt()
	invocation := domain.InvocationID("inv-1")
	blockedStatus := domain.ObservedStatusBlocked
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutProductionAttempt(ctx, blocked); err != nil {
			return err
		}
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: blocked.ImplementationRunID, Kind: domain.MilestoneTerminalRecorded,
			InvocationID: &invocation, Terminal: &blockedStatus, RecordedAt: time.Unix(1, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	implRun := domain.RunID("run-rev")
	revises := blocked.ImplementationRunID
	command := "cmd-answer"
	revision := domain.ProductionAttempt{
		CampaignID: derivedInitialCampaignID(implRun), AttemptNumber: 1, Kind: domain.ProductionAttemptInitial,
		SourceDigest: "sha256:source", PublicationDigest: "sha256:publication",
		SpecificationRunID:  domain.SpecificationRunIDForImplementation(implRun),
		ImplementationRunID: implRun,
		RevisesRunID:        &revises, RevisionCommandID: &command,
	}
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutProductionAttempt(ctx, revision) }); err != nil {
		t.Fatal(err)
	}
	requireMarkerAbsentReadOnlyBeforeStart(t, st, revision)
}
