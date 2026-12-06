package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRevisionAttemptRequiresTheRevisedRunsConcludedTerminal(t *testing.T) {
	t.Parallel()
	for status, want := range map[domain.ObservedInvocationStatus]error{
		domain.ObservedStatusGone:    domain.ErrParentKeyMismatch,
		domain.ObservedStatusBlocked: nil,
	} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
			revised := testInitialProductionAttempt()
			invocation := domain.InvocationID("inv-1")
			if err := st.Write(ctx, func(tx *WriteTx) error {
				if err := tx.PutProductionAttempt(ctx, revised); err != nil {
					return err
				}
				return tx.AppendRunMilestone(ctx, domain.RunMilestone{
					RunID: revised.ImplementationRunID, Kind: domain.MilestoneTerminalRecorded,
					InvocationID: &invocation, Terminal: &status, RecordedAt: time.Unix(1, 0).UTC(),
				})
			}); err != nil {
				t.Fatal(err)
			}
			implRun := domain.RunID("run-rev")
			revises := revised.ImplementationRunID
			command := "cmd-answer"
			err := st.Write(ctx, func(tx *WriteTx) error {
				return tx.PutProductionAttempt(ctx, domain.ProductionAttempt{
					CampaignID: derivedInitialCampaignID(implRun), AttemptNumber: 1, Kind: domain.ProductionAttemptInitial,
					SourceDigest: "sha256:source", PublicationDigest: "sha256:publication",
					SpecificationRunID:  domain.SpecificationRunIDForImplementation(implRun),
					ImplementationRunID: implRun,
					RevisesRunID:        &revises, RevisionCommandID: &command,
				})
			})
			if !errors.Is(err, want) || (want == nil) != (err == nil) {
				t.Fatalf("put revision of a run whose terminal is %s = %v, want %v", status, err, want)
			}
		})
	}
}
