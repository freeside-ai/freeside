package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRealRunPrePublicationCheckpoint(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		checkpoint, err := readRealRunCheckpoint(p.ctx, tx, p.runID, true)
		if err != nil {
			return err
		}
		if checkpoint.State != "pre-publication" || checkpoint.Binding != (domain.ReadyItemPRBinding{}) ||
			checkpoint.Review != nil || checkpoint.Completion != nil {
			t.Fatalf("unpublished run checkpoint = %#v, want an empty pre-publication checkpoint", checkpoint)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertRealRunCheckpoint(t, p, false, "")

	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("publish original: %#v, %v", result, err)
	}
	assertRealRunCheckpoint(t, p, true, "ready")
}

func TestRealRunPrePublicationCheckpointRejectsPublishedRun(t *testing.T) {
	t.Parallel()
	for _, damage := range []struct {
		name    string
		queries []string
	}{
		{"missing-binding", []string{"DELETE FROM ready_item_pr_bindings WHERE item_id = ?"}},
		{"no-ready-item", []string{
			"DELETE FROM ready_item_pr_bindings WHERE item_id = ?",
			"DELETE FROM attention_items WHERE id = ?",
		}},
	} {
		t.Run(damage.name, func(t *testing.T) {
			p := newProductionPublicationHarness(t, "")
			p.startAndRecordExport(t)
			if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
				t.Fatalf("publish original: %#v, %v", result, err)
			}
			raw, err := sql.Open("sqlite", p.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := raw.Close(); err != nil {
					t.Error(err)
				}
			}()
			for _, query := range damage.queries {
				if _, err := raw.ExecContext(p.ctx, query, string(domain.ProductionReadyItemID(p.runID))); err != nil {
					t.Fatal(err)
				}
			}
			assertRealRunCheckpoint(t, p, true, "")
		})
	}
}

func TestRealRunPrePublicationCheckpointRejectsFreeSlot(t *testing.T) {
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	reservation, err := publish.NewReservation(domain.ProductionPublicationInvocationID(p.runID), p.runID)
	if err != nil {
		t.Fatal(err)
	}
	key, err := reservation.Key()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	}()
	if result, err := raw.ExecContext(p.ctx, "DELETE FROM outbox WHERE idempotency_key = ? AND kind = ?", key, publish.IntentKindReservation); err != nil {
		t.Fatal(err)
	} else if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("deleted %d reservation rows, %v; want 1", n, err)
	}
	assertRealRunCheckpoint(t, p, true, "")
}

type productionExportRecordClaimsSink struct {
	st       *store.Store
	id       domain.InvocationID
	mu       sync.Mutex
	calls    int
	exported []bool
}

func (s *productionExportRecordClaimsSink) ClaudeUsageCaptured(
	ctx context.Context, _ domain.UsagePoolID, _ domain.ClientEnrollmentID, _ int, _ exec.ClaudeUsageCapture,
) error {
	err := s.st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionExport(ctx, s.id)
		return err
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.exported = append(s.exported, err == nil)
	return nil
}

func (p *productionPublicationHarness) productionExportRecordClaimsPending(t *testing.T) int {
	t.Helper()
	var pending []store.QueueEntry
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		pending, err = tx.ListPendingOutbox(p.ctx, engine.KindProductionPublicationRequested)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return len(pending)
}

func TestLateUnattendedExportKeepsItsUsageWithoutPublicationAuthority(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	bindProductionWriters(t, p)
	record := p.startExecutionExport(t, p.replay.HeadSHA)
	now := time.Now().UTC()
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		run, err := tx.GetRun(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if _, err := tx.AbandonTask(p.ctx, run.TaskID, now); err != nil {
			return err
		}
		task, err := tx.GetTask(p.ctx, run.TaskID)
		if err != nil {
			return err
		}
		_, _, err = tx.CloseTaskWorkflow(p.ctx, task.ID, task.CurrentStart().Ordinal, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	replay := p.replay
	replay.Usage = []exec.UsageMeasurement{{
		Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementBillableCost,
		Metric: "total_cost", Unit: "usd_micros", Quantity: 1_445_768,
		Sequence: 1, ObservedAt: record.RecordedAt,
	}}
	if err := engine.RecordProductionExecutionExport(p.ctx, p.store, record, replay); err != nil {
		t.Fatalf("a late export was refused: %v", err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionExport(p.ctx, record.InvocationID)
		return err
	}); err != nil {
		t.Fatalf("the late export was not kept: %v", err)
	}
	if got := runUsageByInvocation(t, p)[p.invocation]; len(got) != 1 || got[0].Quantity != 1_445_768 {
		t.Fatalf("late export usage = %#v, want the writer's spend", got)
	}
	if pending := p.productionExportRecordClaimsPending(t); pending != 0 {
		t.Fatalf("a late export minted %d publication tasks", pending)
	}
}

func TestProductionExportReportsUsageOnlyAfterItsWriteCommits(t *testing.T) {
	t.Parallel()
	for name, committed := range map[string]bool{"committed": true, "refused": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarness(t, "")
			bindProductionWriters(t, p)
			record := p.startExecutionExport(t, p.replay.HeadSHA)
			replay := p.replay
			replay.ClaudeUsage = loopbackClaudeUsageAt(t, record.RecordedAt)
			if !committed {
				replay.HeadSHA = strings.Repeat("e", 40)
			}
			sink := &productionExportRecordClaimsSink{st: p.store, id: record.InvocationID}
			err := engine.RecordExecutionExport(p.ctx, p.store, record, replay, sink, p.logger)
			if committed != (err == nil) {
				t.Fatalf("record export = %v, want committed %v", err, committed)
			}
			sink.mu.Lock()
			defer sink.mu.Unlock()
			if !committed {
				if sink.calls != 0 {
					t.Fatalf("a refused export reported usage %d times", sink.calls)
				}
				return
			}
			if sink.calls != 1 || !sink.exported[0] {
				t.Fatalf("usage reports = %d, export visible = %v; want one after the commit", sink.calls, sink.exported)
			}
		})
	}
}

func TestPrePublicationFeedbackExportRecordsExportOnly(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarnessWithBoundIssue(t, "", 79)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		policy, err := tx.GetResolvedPolicy(p.ctx, p.runID)
		if err != nil {
			return err
		}
		body, err := json.Marshal(policy.Keys)
		if err != nil {
			return err
		}
		_, err = p.blobs.Put(policy.Digest, bytes.NewReader(body))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const deviceID domain.DeviceID = "pre-publication-device"
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(p.ctx, domain.Device{ID: deviceID, DisplayName: "Pre-publication device", Status: domain.DeviceActive, PairedAt: p.now, Scope: domain.DeviceScopeOperator})
	}); err != nil {
		t.Fatal(err)
	}
	invocation := answerFeedbackQuestion(t, p, p.invocation, "pre-publication-answer", deviceID)
	p.driver.Script(invocation, fake.StageScript{
		PendingInspects: 1, Outcome: fake.OutcomeComplete,
		Result: exec.StageResult{Summary: "Answered implementation exported."},
	})
	if result, err := p.workflow.Reconcile(p.ctx); err != nil || result.InvocationsStarted != 1 {
		t.Fatalf("feedback dispatch: %#v, %v", result, err)
	}
	var admission domain.ExecutionAdmission
	var run domain.Run
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		if admission, err = tx.GetExecutionAdmissionRecord(p.ctx, invocation); err != nil {
			return err
		}
		run, err = tx.GetRun(p.ctx, p.runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	replay := buildProductionReplayWithContentAt(t, p.publicationHarness, p.runID, run.SpecDigest,
		submissionSpecification(string(p.runID)), p.declaration.BoundIssue, invocation, fakePublicationTime.Add(time.Minute),
		"production change\nanswered implementation\n")
	completedAt := replay.ImportOptions.CommitDate.Add(30 * time.Second)
	p.now = completedAt.Add(time.Second)
	exported, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: invocation, AdmissionID: admission.ID, ObservedBaseSHA: p.baseSHA,
		HeadSHA: replay.HeadSHA, ManifestDigest: replay.ManifestDigest, RecordedAt: completedAt,
		EvidenceManifestDigest: replay.EvidenceManifestDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RecordExecutionExport(p.ctx, p.store, exported, replay, nil, nil); err != nil {
		t.Fatalf("a pre-publication feedback export was refused: %v", err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionExport(p.ctx, invocation)
		return err
	}); err != nil {
		t.Fatalf("the feedback export was not kept: %v", err)
	}
	if pending := p.productionExportRecordClaimsPending(t); pending != 0 {
		t.Fatalf("a pre-publication feedback export minted %d publication tasks", pending)
	}
}
