package publish_test

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestStoreRecorderRecordsOnlyARegisteredInstallationMintOutcome(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	rec, err := publish.NewStoreRecorder(s)
	if err != nil {
		t.Fatal(err)
	}
	record := func(outcome publish.InstallationMintOutcome) error {
		return rec.RecordInstallationMint(publish.InstallationMintRecord{
			MintedAt: fixtureTime, RegistrationID: 501, InstallationID: 701, Outcome: outcome,
		})
	}
	for _, outcome := range []publish.InstallationMintOutcome{"", "accepted_anyway"} {
		if err := record(outcome); err == nil {
			t.Errorf("outcome %q recorded, want a refusal", outcome)
		}
	}
	for _, outcome := range publish.AllInstallationMintOutcomes {
		if err := record(outcome); err != nil {
			t.Fatalf("outcome %q: %v", outcome, err)
		}
	}
	var audits []store.InstallationMintAudit
	if err := s.Read(context.Background(), func(tx *store.ReadTx) (err error) {
		audits, err = tx.ListInstallationMintAudits(context.Background())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(audits) != len(publish.AllInstallationMintOutcomes) {
		t.Fatalf("recorded %d audits, want one per registered outcome", len(audits))
	}
	for i, audit := range audits {
		if audit.Outcome != string(publish.AllInstallationMintOutcomes[i]) {
			t.Fatalf("audit %d outcome = %q, want %q", i, audit.Outcome, publish.AllInstallationMintOutcomes[i])
		}
	}
}
