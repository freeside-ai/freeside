package storetest

import (
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func GuidanceBase(t testing.TB, tx *store.InternalTx, h domain.AutomationHolder) domain.AutomationSnapshot {
	t.Helper()
	d, err := domain.AutomationDigest("approved")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	grant := domain.AutomationGrant{
		Holder: h, Action: domain.MergePR, ValidFrom: now, ValidUntil: now.Add(time.Hour), Uses: 2, Concurrency: 1, Attempts: 2, Backoff: time.Minute,
		Bounds: domain.AutomationBounds{Mode: domain.ModeUnattended, Policy: d, Trust: d, Profile: d, Lineage: d, Capabilities: d, Constructor: 1},
	}
	if h.Scope.Role == domain.MergeCleanup {
		grant.Action = domain.EditTracker
	}
	if err := tx.RecordAutomationGrant(t.Context(), grant); err != nil {
		t.Fatal(err)
	}
	id, err := grant.ID()
	if err != nil {
		t.Fatal(err)
	}
	base := domain.AutomationSnapshot{Holder: h, Revision: 1, Build: d, Lineage: d, Evaluator: d, Facts: d, Capabilities: d, Grants: []domain.AutomationGrantID{id}}
	if err := tx.AcceptAutomationSnapshot(t.Context(), base); err != nil {
		t.Fatal(err)
	}
	return base
}
