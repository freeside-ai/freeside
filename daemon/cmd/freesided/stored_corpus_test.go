package main

import (
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	storedCorpusDatabase = "freeside.db.gz"
	storedCorpusManifest = "fixture.json"
)

var storedCorpusTrees = []string{"freeside.db.blobs", "scenario/stage-driver", "scenario/review-source"}

type storedCorpusFixture struct {
	BuildCommit   string        `json:"build_commit"`
	SchemaVersion int           `json:"schema_version"`
	Case          string        `json:"case"`
	ProducedAt    time.Time     `json:"produced_at"`
	ProducedBy    string        `json:"produced_by"`
	TaskID        domain.TaskID `json:"task_id"`
	RunID         domain.RunID  `json:"run_id"`
}

type storedCorpusCase struct {
	scenario func() daemoncompose.Scenario
	resume   func(t *testing.T, h *daemon, fixture storedCorpusFixture)
}

var storedCorpusCases = map[string]storedCorpusCase{
	"spec-approval": {
		scenario: daemoncompose.CleanScenario,
		resume: func(t *testing.T, h *daemon, fixture storedCorpusFixture) {
			t.Helper()
			approveScenarioSpecification(t, h, fixture.RunID)
			assertScenarioPublished(t, h.Attention, fixture.TaskID, fixture.RunID)
		},
	},
	"quota-park": {
		scenario: daemoncompose.QuotaParkScenario,
		resume: func(t *testing.T, h *daemon, fixture storedCorpusFixture) {
			t.Helper()
			var (
				hold  domain.RunHoldObservation
				found bool
			)
			if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
				var err error
				hold, found, err = tx.GetRunHold(t.Context(), fixture.RunID)
				return err
			}); err != nil {
				t.Fatalf("read hold on %s: %v", fixture.RunID, err)
			}
			if found && hold.QuotaWindow != nil {
				recordScenarioAllowedReading(t, h.Store, hold.QuotaWindow.Pool, hold.QuotaWindow.Window)
			}
			assertScenarioPublished(t, h.Attention, fixture.TaskID, fixture.RunID)
		},
	},
	"publication-pending": {
		scenario: daemoncompose.CleanScenario,
		resume: func(t *testing.T, h *daemon, fixture storedCorpusFixture) {
			t.Helper()
			assertScenarioPublished(t, h.Attention, fixture.TaskID, fixture.RunID)
		},
	},
}

func assertNoDurableStop(t *testing.T, h *daemon) {
	t.Helper()
	items, err := h.Attention.ListAttentionItems(t.Context())
	if err != nil {
		t.Fatalf("list attention items: %v", err)
	}
	for _, item := range items {
		if strings.HasPrefix(string(item.Item.ID), daemonshell.DurableStopItemPrefix) {
			t.Fatalf("daemon recorded a durable stop: %+v", item.Item.HealthDiagnostic)
		}
	}
}
