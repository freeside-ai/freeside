package integration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	benchLifecycleRunID     domain.RunID     = "run-bench"
	benchLifecycleProjectID domain.ProjectID = "project-bench"
	benchLifecycleDeviceA   domain.DeviceID  = "device-a"
	benchLifecycleDeviceB   domain.DeviceID  = "device-b"
)

var (
	benchLifecycleSpecDigest   = domain.Digest("sha256:" + strings.Repeat("1", 64))
	benchLifecyclePolicyDigest = domain.Digest("sha256:" + strings.Repeat("2", 64))
	benchLifecyclePairedAt     = time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
)

type benchWorkflowHarness struct {
	store  *store.Store
	signet *signet.Service
	driver *fake.StageDriver
	engine *engine.Engine
}

func openBenchWorkflowHarness(b *testing.B, root string) *benchWorkflowHarness {
	b.Helper()
	st := storetest.Open(b, filepath.Join(root, "freeside.db"), store.Options{})
	blobs, err := signet.NewBlobStore(filepath.Join(root, "blobs"))
	if err != nil {
		b.Fatalf("signet.NewBlobStore: %v", err)
	}
	attention := signet.NewService(st, signet.WithBlobStore(blobs))
	driver, err := fake.NewStageDriverAt(filepath.Join(root, "driver"))
	if err != nil {
		b.Fatalf("fake.NewStageDriverAt: %v", err)
	}
	wf, err := engine.New(st, attention, driver)
	if err != nil {
		b.Fatalf("engine.New: %v", err)
	}
	return &benchWorkflowHarness{
		store:  st,
		signet: attention,
		driver: driver,
		engine: wf,
	}
}

func (h *benchWorkflowHarness) seedDevices(b *testing.B) {
	b.Helper()
	ctx := b.Context()
	if err := h.store.Write(ctx, func(tx *store.WriteTx) error {
		for _, id := range []domain.DeviceID{benchLifecycleDeviceA, benchLifecycleDeviceB} {
			if err := tx.PutDevice(ctx, domain.Device{
				ID:          id,
				DisplayName: string(id),
				Status:      domain.DeviceActive,
				PairedAt:    benchLifecyclePairedAt,
				Scope:       domain.DeviceScopeOperator,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("seed devices: %v", err)
	}
}

type lifecycleSummary struct {
	passes         int
	txDelta        int64
	stageCount     int
	attemptCount   int
	approvalStatus domain.ItemStatus
	feedbackStatus domain.ItemStatus
	messageCount   int
	convStatus     domain.ConversationStatus
}

func runLifecyclePass(b *testing.B, root string, timed bool) lifecycleSummary {
	b.Helper()
	ctx := b.Context()
	iterDir, err := os.MkdirTemp(root, "iter-")
	if err != nil {
		b.Fatal(err)
	}
	h := openBenchWorkflowHarness(b, iterDir)
	h.seedDevices(b)
	before, err := h.signet.Bootstrap(ctx)
	if err != nil {
		b.Fatalf("Bootstrap before: %v", err)
	}

	if timed {
		b.StartTimer()
	}
	if _, err := h.engine.StartFakeRun(ctx, engine.FakeRunSpec{
		RunID:        benchLifecycleRunID,
		ProjectID:    benchLifecycleProjectID,
		SpecDigest:   benchLifecycleSpecDigest,
		PolicyDigest: benchLifecyclePolicyDigest,
	}); err != nil {
		b.Fatalf("StartFakeRun: %v", err)
	}
	approval, err := h.signet.GetAttentionItem(ctx, domain.ItemID("approval-"+string(benchLifecycleRunID)))
	if err != nil {
		b.Fatalf("get approval: %v", err)
	}
	if _, err := h.signet.Submit(ctx, signet.ClientCommand{
		CommandID:             "approve-bench",
		DeviceID:              benchLifecycleDeviceA,
		ExpectedEntityVersion: approval.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID:          approval.Item.ID,
			Action:          domain.ActionApprove,
			ItemVersion:     approval.Item.ItemVersion,
			PRHeadSHA:       approval.Item.PRHeadSHA,
			ArtifactDigests: approval.Item.ArtifactDigests,
		},
	}); err != nil {
		b.Fatalf("approve: %v", err)
	}
	passes := 0
	if _, err := h.engine.Reconcile(ctx); err != nil {
		b.Fatalf("Reconcile after approve: %v", err)
	}
	passes++
	feedback, err := h.signet.GetAttentionItem(ctx, domain.ItemID("feedback-"+string(benchLifecycleRunID)))
	if err != nil {
		b.Fatalf("get feedback: %v", err)
	}
	const discussCommandID = "discuss-bench"
	invocationID := domain.InvocationID("inv-" + discussCommandID)
	h.driver.Script(invocationID, fake.StageScript{
		Outcome: fake.OutcomeComplete,
		Result:  exec.StageResult{Summary: "The accepted feedback advances the fake workflow."},
	})
	if _, err := h.signet.Submit(ctx, signet.ClientCommand{
		CommandID:             discussCommandID,
		DeviceID:              benchLifecycleDeviceA,
		ExpectedEntityVersion: feedback.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID:          feedback.Item.ID,
			Action:          domain.ActionDiscuss,
			ItemVersion:     feedback.Item.ItemVersion,
			PRHeadSHA:       feedback.Item.PRHeadSHA,
			ArtifactDigests: feedback.Item.ArtifactDigests,
			Message:         "Why is this the next workflow state?",
		},
	}); err != nil {
		b.Fatalf("discuss: %v", err)
	}
	settled := false
	started := 0
	accepted := 0
	for range 20 {
		res, err := h.engine.Reconcile(ctx)
		if err != nil {
			b.Fatalf("Reconcile settle: %v", err)
		}
		passes++
		started += res.InvocationsStarted
		accepted += res.ResultsAccepted
		if res == (engine.ReconcileResult{}) {
			settled = true
			break
		}
	}
	if timed {
		b.StopTimer()
	}

	if !settled {
		b.Fatal("lifecycle Reconcile did not settle within 20 passes")
	}
	if started != 1 || accepted != 1 {
		b.Fatalf("started/accepted = %d/%d, want 1/1", started, accepted)
	}
	after, err := h.signet.Bootstrap(ctx)
	if err != nil {
		b.Fatalf("Bootstrap after: %v", err)
	}
	runSnap, err := h.signet.GetRun(ctx, benchLifecycleRunID)
	if err != nil {
		b.Fatalf("GetRun: %v", err)
	}
	approvalAfter, err := h.signet.GetAttentionItem(ctx, domain.ItemID("approval-"+string(benchLifecycleRunID)))
	if err != nil {
		b.Fatalf("get approval after: %v", err)
	}
	feedbackAfter, err := h.signet.GetAttentionItem(ctx, domain.ItemID("feedback-"+string(benchLifecycleRunID)))
	if err != nil {
		b.Fatalf("get feedback after: %v", err)
	}
	if feedbackAfter.Item.ConversationID == nil {
		b.Fatal("feedback has no conversation")
	}
	conv, err := h.signet.GetConversation(ctx, *feedbackAfter.Item.ConversationID)
	if err != nil {
		b.Fatalf("GetConversation: %v", err)
	}
	if len(runSnap.Run.Stages) != 1 || len(runSnap.Run.Stages[0].Attempts) != 1 ||
		runSnap.Run.Stages[0].Attempts[0].InvocationID != invocationID {
		b.Fatalf("run stages = %+v, want one stage with one attempt for %s", runSnap.Run.Stages, invocationID)
	}
	if approvalAfter.Item.Status != domain.StatusResolved || feedbackAfter.Item.Status != domain.StatusOpen {
		b.Fatalf("item statuses = approval:%s feedback:%s", approvalAfter.Item.Status, feedbackAfter.Item.Status)
	}
	if len(conv.Conversation.Messages) != 2 || conv.Conversation.Status != domain.ConversationIdle {
		b.Fatalf("conversation = %+v, want 2 messages and idle", conv.Conversation)
	}
	if err := h.store.Close(); err != nil {
		b.Fatal(err)
	}
	if err := os.RemoveAll(iterDir); err != nil {
		b.Fatal(err)
	}
	return lifecycleSummary{
		passes:         passes,
		txDelta:        after.Revision - before.Revision,
		stageCount:     len(runSnap.Run.Stages),
		attemptCount:   len(runSnap.Run.Stages[0].Attempts),
		approvalStatus: approvalAfter.Item.Status,
		feedbackStatus: feedbackAfter.Item.Status,
		messageCount:   len(conv.Conversation.Messages),
		convStatus:     conv.Conversation.Status,
	}
}

func BenchmarkFakeWorkflowLifecycle(b *testing.B) {
	root := b.TempDir()
	want := runLifecyclePass(b, root, false)
	if want.txDelta <= 0 {
		b.Fatalf("txDelta = %d, want > 0", want.txDelta)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		got := runLifecyclePass(b, root, true)
		if got != want {
			b.Fatalf("lifecycle summary = %+v, want %+v", got, want)
		}
	}
	b.ReportMetric(float64(want.passes), "reconciles/op")
	b.ReportMetric(float64(want.txDelta), "tx/op")
}

func BenchmarkSeededSteadyState(b *testing.B) {
	ctx := b.Context()
	root := b.TempDir()
	st := storetest.Open(b, filepath.Join(root, "freeside.db"), store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: seedfixture.AdmissionCapabilities,
		},
	})
	inventory, err := seedfixture.Seed(ctx, st, seedfixture.Representative)
	if err != nil {
		b.Fatalf("seedfixture.Seed: %v", err)
	}
	blobs, err := signet.NewBlobStore(filepath.Join(root, "blobs"))
	if err != nil {
		b.Fatalf("signet.NewBlobStore: %v", err)
	}
	attention := signet.NewService(st, signet.WithBlobStore(blobs))
	checkBootstrap := func() {
		b.Helper()
		snap, err := attention.Bootstrap(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if len(snap.Runs) != inventory.Runs || len(snap.Tasks) != inventory.Tasks || len(snap.AttentionItems) != inventory.AttentionItems {
			b.Fatalf("Bootstrap counts runs/tasks/items = %d/%d/%d, want %d/%d/%d",
				len(snap.Runs), len(snap.Tasks), len(snap.AttentionItems),
				inventory.Runs, inventory.Tasks, inventory.AttentionItems)
		}
	}
	checkBootstrap()
	b.ReportAllocs()
	for b.Loop() {
		checkBootstrap()
	}
	entities := inventory.Runs + inventory.Tasks + inventory.AttentionItems
	b.ReportMetric(float64(entities), "entities/op")
}
