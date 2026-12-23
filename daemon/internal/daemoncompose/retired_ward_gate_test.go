package daemoncompose

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestTheRetiredWardGateAuthenticatesOnlyACompletedExport(t *testing.T) {
	t.Parallel()
	const runID = "ward-run"
	completed, lost := store.HandoffCompleted, store.HandoffLoss
	exported := filepath.Join(t.TempDir(), "export")
	for name, tc := range map[string]struct {
		recorded bool
		outcome  *store.HandoffJournalOutcome
		dir      string
		wantErr  bool
	}{
		"completed":                {recorded: true, outcome: &completed, dir: exported},
		"another export directory": {recorded: true, outcome: &completed, dir: exported + "-other", wantErr: true},
		"no export directory":      {recorded: true, outcome: &completed, wantErr: true},
		"unfinished":               {recorded: true, dir: exported, wantErr: true},
		"lost":                     {recorded: true, outcome: &lost, dir: exported, wantErr: true},
		"no record":                {dir: exported, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			if tc.recorded {
				if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					if err := tx.BeginHandoffJournal(ctx, store.HandoffJournalRecord{
						RunID: runID, OwnershipToken: "owner", SpecDigest: "sha256:spec", OpenedAt: activeResourceTestTime,
					}); err != nil {
						return err
					}
					if err := tx.MarkHandoffWriterComplete(ctx, runID); err != nil {
						return err
					}
					if err := tx.MarkHandoffExportMaterialized(ctx, runID, exported); err != nil {
						return err
					}
					if tc.outcome == nil {
						return nil
					}
					return tx.CloseHandoffJournal(ctx, runID, *tc.outcome)
				}); err != nil {
					t.Fatal(err)
				}
			}
			gate := retiredWardGate{store: st}
			if err := gate.AuthenticateReleasedExport(ctx, runID, tc.dir); (err != nil) != tc.wantErr {
				t.Fatalf("authenticate = %v, want refused %t", err, tc.wantErr)
			}
			if started, err := gate.HandoffStarted(ctx, runID); err != nil || started != tc.recorded {
				t.Fatalf("handoff started = %t, %v; want %t", started, err, tc.recorded)
			}
		})
	}
}

func TestTheRetiredWardGateRunsNothing(t *testing.T) {
	t.Parallel()
	gate := retiredWardGate{}
	result, recoverErr := gate.Recover(t.Context(), "ward-run", runnerio.HandoffSpec{})
	transcript, readErr := gate.ReadLiveTranscript(t.Context(), "ward-run", 0, 1)
	if result != nil || transcript != nil {
		t.Fatalf("recovered %+v and read %q from a retired run", result, transcript)
	}
	for call, err := range map[string]error{
		"cancel": gate.RequestCancellation(t.Context(), "ward-run"), "recover": recoverErr, "read transcript": readErr,
	} {
		if !errors.Is(err, domain.ErrWardRetired) {
			t.Errorf("%s = %v, want ErrWardRetired", call, err)
		}
	}
}
