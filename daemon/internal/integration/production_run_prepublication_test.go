package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/advisory"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	inferencefake "github.com/freeside-ai/freeside/daemon/internal/inference/fake"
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

func setupPrePublicationFeedbackHarness(
	t *testing.T, issue int,
) (*productionPublicationHarness, domain.DeviceID) {
	t.Helper()
	p := newProductionPublicationHarnessWithBoundIssue(t, "", issue)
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
		return tx.PutDevice(p.ctx, domain.Device{
			ID: deviceID, DisplayName: "Pre-publication device", Status: domain.DeviceActive,
			PairedAt: p.now, Scope: domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatal(err)
	}
	return p, deviceID
}

func exportPrePublicationFeedbackAttempt(
	t *testing.T, p *productionPublicationHarness, invocation domain.InvocationID, content string,
) (domain.ExecutionAdmission, domain.ExecutionExport, engine.ProductionReplay) {
	t.Helper()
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
		content)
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
	return admission, exported, replay
}

func TestPrePublicationFeedbackExport(t *testing.T) {
	t.Parallel()
	t.Run("unattended", func(t *testing.T) {
		t.Parallel()
		p, deviceID := setupPrePublicationFeedbackHarness(t, 79)
		invocation := answerFeedbackQuestion(t, p, p.invocation, "pre-publication-answer", deviceID)
		admission, exported, replay := exportPrePublicationFeedbackAttempt(
			t, p, invocation, "production change\nanswered implementation\n",
		)
		if admission.OperatingMode != domain.ModeUnattended {
			t.Fatalf("feedback admission mode = %q, want %q", admission.OperatingMode, domain.ModeUnattended)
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
		if pending := p.productionExportRecordClaimsPending(t); pending != 1 {
			t.Fatalf("pending publication tasks = %d, want 1", pending)
		}
		p.replay = replay
		p.reviewer.Script(engine.ProductionReviewInvocationID(p.runID, 1), fake.ReviewScript{
			Outcome: fake.OutcomeComplete,
			Result: exec.ReviewResult{
				BaseSHA: p.baseSHA, HeadSHA: replay.HeadSHA,
				CompletedAt: p.now, CompletionEvidence: productionDigest([]byte("clean pre-PR feedback review")),
			},
		})
		result, err := p.reconcileLanes()
		if err != nil || result.ReadyItemsCreated != 1 {
			t.Fatalf("publish pre-PR feedback: %#v, %v", result, err)
		}
		var binding domain.ReadyItemPRBinding
		if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
			var err error
			binding, err = tx.GetReadyItemPRBinding(p.ctx, domain.ProductionReadyItemID(p.runID))
			return err
		}); err != nil {
			t.Fatalf("read ready binding: %v", err)
		}
		if binding.ProducingInvocationID != invocation ||
			binding.PublicationInvocationID != domain.ProductionPublicationInvocationID(p.runID) {
			t.Fatalf("ready binding = %#v, want producer %q and first publication %q",
				binding, invocation, domain.ProductionPublicationInvocationID(p.runID))
		}
		assertRealRunCheckpoint(t, p, true, "ready")
	})

	t.Run("attended", func(t *testing.T) {
		t.Parallel()
		p, deviceID := setupPrePublicationFeedbackHarness(t, 80)
		invocation := answerFeedbackQuestion(t, p, p.invocation, "pre-publication-attended-answer", deviceID)
		p.workflow = p.newEngineForMode(
			t, productionCrashSeams{}, true, map[domain.Digest]bool{p.recipeD: true}, domain.ModeAttendedDev, false,
		)
		admission, exported, replay := exportPrePublicationFeedbackAttempt(
			t, p, invocation, "production change\nanswered attended implementation\n",
		)
		if admission.OperatingMode != domain.ModeAttendedDev {
			t.Fatalf("feedback admission mode = %q, want %q", admission.OperatingMode, domain.ModeAttendedDev)
		}
		if err := engine.RecordExecutionExport(p.ctx, p.store, exported, replay, nil, nil); err != nil {
			t.Fatalf("an attended pre-publication feedback export was refused: %v", err)
		}
		if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
			_, err := tx.GetExecutionExport(p.ctx, invocation)
			return err
		}); err != nil {
			t.Fatalf("the attended feedback export was not kept: %v", err)
		}
		if pending := p.productionExportRecordClaimsPending(t); pending != 0 {
			t.Fatalf("an attended pre-publication feedback export minted %d publication tasks", pending)
		}
	})
}

func TestPrePublicationFeedbackExportChainedQuestions(t *testing.T) {
	t.Parallel()
	p, deviceID := setupPrePublicationFeedbackHarness(t, 81)
	firstFeedback := answerFeedbackQuestion(t, p, p.invocation, "pre-pub-chain-1", deviceID)
	secondFeedback := answerFeedbackQuestion(t, p, firstFeedback, "pre-pub-chain-2", deviceID)
	admission, exported, replay := exportPrePublicationFeedbackAttempt(
		t, p, secondFeedback, "production change\nchained pre-PR feedback implementation\n",
	)
	if admission.OperatingMode != domain.ModeUnattended {
		t.Fatalf("chained feedback admission mode = %q, want %q", admission.OperatingMode, domain.ModeUnattended)
	}
	if err := engine.RecordExecutionExport(p.ctx, p.store, exported, replay, nil, nil); err != nil {
		t.Fatalf("record chained pre-PR feedback export: %v", err)
	}
	if pending := p.productionExportRecordClaimsPending(t); pending != 1 {
		t.Fatalf("pending publication tasks after chained pre-PR feedback = %d, want 1", pending)
	}
	p.replay = replay
	p.reviewer.Script(engine.ProductionReviewInvocationID(p.runID, 1), fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.ReviewResult{
			BaseSHA: p.baseSHA, HeadSHA: replay.HeadSHA,
			CompletedAt: p.now, CompletionEvidence: productionDigest([]byte("clean chained pre-PR review")),
		},
	})
	result, err := p.reconcileLanes()
	if err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("publish chained pre-PR feedback: %#v, %v", result, err)
	}
	var binding domain.ReadyItemPRBinding
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		binding, err = tx.GetReadyItemPRBinding(p.ctx, domain.ProductionReadyItemID(p.runID))
		return err
	}); err != nil {
		t.Fatalf("read chained ready binding: %v", err)
	}
	if binding.ProducingInvocationID != secondFeedback ||
		binding.PublicationInvocationID != domain.ProductionPublicationInvocationID(p.runID) {
		t.Fatalf("chained ready binding = %#v, want producer %q and first publication %q",
			binding, secondFeedback, domain.ProductionPublicationInvocationID(p.runID))
	}
	assertRealRunCheckpoint(t, p, true, "ready")
}

func TestPrePublicationFeedbackExportRemediationRound(t *testing.T) {
	t.Parallel()
	p, deviceID := setupPrePublicationFeedbackHarness(t, 82)
	classifier := inferencefake.New()
	classifier.Script(inference.ClassifierSiteID, inferencefake.Script{Response: inference.Response{
		Output:       []byte(`{"materiality":"high","confidence":"high","note":"actionable"}`),
		ComputeUnits: 3,
	}})
	advisoryStore, err := advisory.Open(
		filepath.Join(t.TempDir(), "advisory.json"), 20, 16<<10,
		advisory.WithClock(func() time.Time { return p.now }),
	)
	if err != nil {
		t.Fatal(err)
	}
	limits := inference.Limits{
		Calls: 10, ComputeUnits: 100_000, AttentionItems: 10, Starvation: time.Hour,
	}
	p.judgments, err = inference.New(inference.Config{
		StatePath: filepath.Join(t.TempDir(), "ledger.json"),
		Roles:     inferencefake.Roles{Provider: "fake", Model: "classifier", Driver: classifier},
		Sites: []inference.Site{inference.ClassifierSite(inference.Budget{
			Window: time.Hour, Site: limits, Project: limits, Global: limits,
			MaxCallsPerRoot: 10, MaxStarvationPerRoot: time.Hour,
		})},
		Advisory: advisoryStore, Now: func() time.Time { return p.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)

	feedbackID := answerFeedbackQuestion(t, p, p.invocation, "pre-pub-remediate-answer", deviceID)
	_, exported, replay := exportPrePublicationFeedbackAttempt(
		t, p, feedbackID, "production change\npre-PR feedback candidate\n",
	)
	if err := engine.RecordExecutionExport(p.ctx, p.store, exported, replay, nil, nil); err != nil {
		t.Fatalf("record pre-PR feedback export: %v", err)
	}
	p.replay = replay
	finding := domain.Finding{
		ID: "review-finding-pre-pub-remediate", RunID: p.runID,
		Source: "codex_local", Severity: domain.FindingSeverityP1,
		Location:  &domain.FindingLocation{Path: "README.md", StartLine: 1, EndLine: 1},
		Message:   "the pre-PR feedback candidate is incomplete",
		RawText:   "the pre-PR feedback candidate is incomplete",
		CreatedAt: p.now,
	}
	p.reviewer.Script(engine.ProductionReviewInvocationID(p.runID, 1), fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.ReviewResult{
			BaseSHA: p.baseSHA, HeadSHA: replay.HeadSHA,
			CompletedAt: p.now, CompletionEvidence: productionDigest([]byte("blocking pre-PR review findings")),
			Findings: []domain.Finding{finding},
		},
	})
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("blocking round 1 review = %#v, %v", result, err)
	}

	remediationID := domain.InvocationID("inv-remediate-1-" + string(p.runID))
	p.driver.Script(remediationID, fake.StageScript{
		PendingInspects: 1, Outcome: fake.OutcomeComplete,
		Result: exec.StageResult{Summary: "Remediation export completed."},
	})
	if result, err := p.workflow.Reconcile(p.ctx); err != nil || result.InvocationsStarted != 1 {
		t.Fatalf("remediation dispatch = %#v, %v", result, err)
	}
	var (
		run       domain.Run
		admission domain.ExecutionAdmission
	)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		if run, err = tx.GetRun(p.ctx, p.runID); err != nil {
			return err
		}
		admission, err = tx.GetExecutionAdmissionRecord(p.ctx, remediationID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	remediated := buildProductionReplayWithContentAt(
		t, p.publicationHarness, p.runID, run.SpecDigest,
		submissionSpecification(string(p.runID)), p.declaration.BoundIssue, remediationID,
		fakePublicationTime.Add(2*time.Minute),
		"production change\nremediated pre-PR feedback finding\n",
	)
	remediatedAt := remediated.ImportOptions.CommitDate.Add(30 * time.Second)
	p.now = remediatedAt.Add(time.Second)
	remediationExport, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: remediationID, AdmissionID: admission.ID,
		ObservedBaseSHA: p.baseSHA, HeadSHA: remediated.HeadSHA,
		ManifestDigest: remediated.ManifestDigest, RecordedAt: remediatedAt,
		EvidenceManifestDigest: remediated.EvidenceManifestDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RecordExecutionExport(p.ctx, p.store, remediationExport, remediated, nil, nil); err != nil {
		t.Fatalf("record remediation export superseding pre-PR feedback: %v", err)
	}
	p.replay = remediated
	p.now = p.now.Add(time.Minute)
	p.reviewer.Script(engine.ProductionReviewInvocationID(p.runID, 2), fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.ReviewResult{
			BaseSHA: p.baseSHA, HeadSHA: remediated.HeadSHA,
			CompletedAt: p.now, CompletionEvidence: productionDigest([]byte("clean remediated pre-PR review")),
		},
	})
	var completed engine.ReconcileResult
	for range 4 {
		result, err := p.reconcileLanes()
		if err != nil {
			t.Fatalf("reconcile remediated pre-PR feedback: %v", err)
		}
		completed.PublicationTasksCompleted += result.PublicationTasksCompleted
		completed.ReadyItemsCreated += result.ReadyItemsCreated
		if completed.PublicationTasksCompleted > 0 {
			break
		}
	}
	if completed.PublicationTasksCompleted != 1 || completed.ReadyItemsCreated != 1 {
		t.Fatalf("remediated pre-PR feedback convergence = %#v", completed)
	}
	var binding domain.ReadyItemPRBinding
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		binding, err = tx.GetReadyItemPRBinding(p.ctx, domain.ProductionReadyItemID(p.runID))
		return err
	}); err != nil {
		t.Fatalf("read remediated ready binding: %v", err)
	}
	if binding.ProducingInvocationID != remediationID ||
		binding.PublicationInvocationID != domain.ProductionPublicationInvocationID(p.runID) {
		t.Fatalf("remediated ready binding = %#v, want producer %q and first publication %q",
			binding, remediationID, domain.ProductionPublicationInvocationID(p.runID))
	}
	assertRealRunCheckpoint(t, p, true, "ready")
}
