package daemoncompose

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type retiredWardGate struct{ store *store.Store }

func (g retiredWardGate) HandoffStarted(ctx context.Context, runID string) (bool, error) {
	_, err := g.journalRecord(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (g retiredWardGate) AuthenticateReleasedExport(ctx context.Context, runID string, exportDir string) error {
	rec, err := g.journalRecord(ctx, runID)
	if err != nil {
		return fmt.Errorf("authenticate export of ended Ward run %q: %w", runID, err)
	}
	if rec.Outcome == nil || *rec.Outcome != store.HandoffCompleted {
		return fmt.Errorf("authenticate export of ended Ward run %q: its journal records no completed handoff", runID)
	}
	if rec.ExportDir == "" || rec.ExportDir != exportDir {
		return fmt.Errorf("authenticate export of ended Ward run %q: its journal names another export directory", runID)
	}
	return nil
}

func (g retiredWardGate) journalRecord(ctx context.Context, runID string) (store.HandoffJournalRecord, error) {
	var rec store.HandoffJournalRecord
	err := g.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		rec, err = tx.GetHandoffJournal(ctx, runID)
		return err
	})
	if err != nil {
		return store.HandoffJournalRecord{}, err
	}
	if err := rec.Validate(); err != nil {
		return store.HandoffJournalRecord{}, err
	}
	if rec.RunID != runID {
		return store.HandoffJournalRecord{}, fmt.Errorf("handoff journal of run %q names run %q", runID, rec.RunID)
	}
	return rec, nil
}

func (retiredWardGate) RequestCancellation(_ context.Context, runID string) error {
	return refuseWardRun("cancel", runID)
}

func (retiredWardGate) Recover(_ context.Context, runID string, _ runnerio.HandoffSpec) (*runnerio.RecoveryResult, error) {
	return nil, refuseWardRun("recover", runID)
}

func (retiredWardGate) ReadLiveTranscript(_ context.Context, runID string, _ int64, _ int) ([]byte, error) {
	return nil, refuseWardRun("read the transcript of", runID)
}

func (retiredWardGate) ReleaseFinishedHandoffs(context.Context, []string) {}

func refuseWardRun(action string, runID string) error {
	return fmt.Errorf("%w: this build can't %s run %q", domain.ErrWardRetired, action, runID)
}
