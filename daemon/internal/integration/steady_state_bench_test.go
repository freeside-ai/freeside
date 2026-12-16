package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	fakeforge "github.com/freeside-ai/freeside/daemon/internal/exec/fake/forge"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func steadyCheck(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func steadyHarness(b *testing.B) *benchWorkflowHarness {
	root := b.TempDir()
	st := storetest.Open(b, filepath.Join(root, "steady.db"), store.Options{ExclusiveLocking: true})
	blobs, err := signet.NewBlobStore(filepath.Join(root, "blobs"))
	steadyCheck(b, err)
	notify := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })))
	b.Cleanup(notify.Close)
	s := signet.NewService(st, signet.WithBlobStore(blobs), signet.WithNtfy(signet.NtfyConfig{
		BaseURL: notify.URL, Client: notify.Client(), TopicKey: make([]byte, 32),
	}))
	driver, err := fake.NewStageDriverAt(filepath.Join(root, "driver"))
	steadyCheck(b, err)
	e, err := engine.New(st, s, driver, engine.WithProductionPublication(engine.ProductionPublicationConfig{
		WorkDir: filepath.Join(root, "publish"), VerifyScratchDir: filepath.Join(root, "verify-scratch"),
		Transport: &fakeforge.Transport{}, Publisher: &publish.Publisher{}, Artifacts: blobs, HoldOnly: true,
		ReviewRecovery: func(context.Context) error { return nil },
		NewRoom: func(domain.ProjectImage, runnerio.ContainerSize) (engine.ProductionVerificationRoom, error) {
			return nil, errors.New("unexpected verification")
		},
	}))
	steadyCheck(b, err)
	h := &benchWorkflowHarness{store: st, signet: s, driver: driver, engine: e}
	h.seedDevices(b)
	return h
}

func steadyApproval(ctx context.Context, h *benchWorkflowHarness, id domain.RunID) error {
	snap, err := h.signet.GetAttentionItem(ctx, domain.ItemID("approval-"+id))
	if err != nil {
		return err
	}
	_, err = h.signet.Submit(ctx, signet.ClientCommand{
		CommandID:             "approve-" + string(id),
		DeviceID:              benchLifecycleDeviceA,
		ExpectedEntityVersion: snap.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID:      snap.Item.ID,
			ItemVersion: snap.Item.ItemVersion, Action: domain.ActionApprove,
		},
	})
	return err
}

func seedClosedHistory(ctx context.Context, tx *store.WriteTx, run domain.Run, count int) error {
	now := time.Now().UTC()
	for i := 1; i <= count; i++ {
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(fmt.Sprintf("production-marker-quarantined-%d-%s", i, run.ID)), ProjectID: run.ProjectID,
			Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &run.ID},
			Type:    domain.AttentionExecutionFailure, Priority: domain.PriorityHigh, Reason: "A stored production marker could not be authenticated.",
			RequestedDecision: []domain.Action{domain.ActionStop},
			ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
			CreatedAt: &now,
			Status:    domain.StatusOpen,
		}, nil)
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		if i%10 == 0 {
			if err := tx.PutAttentionDelivery(ctx, domain.AttentionDelivery{
				ItemID:   item.ID,
				DeviceID: benchLifecycleDeviceA,
				Channel:  "ntfy", Attempt: 1,
				SubmittedAt: now,
				Status:      domain.DeliveryChannelAccepted, ChannelAcceptedAt: &now,
			}); err != nil {
				return err
			}
		}
		item.ItemVersion++
		item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, now, "Superseded when the hold this notice reported on ended.", nil)
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
	}
	if _, err := tx.AbandonTask(ctx, run.TaskID, now); err != nil {
		return err
	}
	_, _, err := tx.CloseTaskWorkflow(ctx, run.TaskID, 1, now)
	return err
}

func seedSteady(b *testing.B, h *benchWorkflowHarness) []domain.Run {
	ctx := b.Context()
	var open []domain.Run
	for i, count := range []int{2243, 257, 0, 0, 0, 0, 0, 0} {
		run, err := h.engine.StartFakeRun(ctx, engine.FakeRunSpec{
			RunID: domain.RunID(fmt.Sprintf("steady-%d", i)), ProjectID: benchLifecycleProjectID,
			SpecDigest: benchLifecycleSpecDigest, PolicyDigest: benchLifecyclePolicyDigest,
		})
		steadyCheck(b, err)
		steadyCheck(b, h.store.Write(ctx, func(tx *store.WriteTx) error { return tx.RecordTaskStart(ctx, run.ID, time.Now().UTC()) }))
		if count == 0 {
			open = append(open, run)
			continue
		}
		steadyCheck(b, steadyApproval(ctx, h, run.ID))
		steadyCheck(b, h.store.Write(ctx, func(tx *store.WriteTx) error { return seedClosedHistory(ctx, tx, run, count) }))
	}
	steadyCheck(b, h.store.Read(ctx, func(tx *store.ReadTx) error {
		closures, err := tx.ListTaskWorkflowClosures(ctx)
		if err != nil {
			return err
		}
		if len(closures) != 2 {
			return fmt.Errorf("closures: %d", len(closures))
		}
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		counts := map[domain.TaskID]int{}
		for _, row := range items {
			item := row.Value
			if item.Type == domain.AttentionExecutionFailure && item.Status == domain.StatusSuperseded {
				counts[*item.Subject.TaskID]++
			}
		}
		if counts[closures[0].TaskID] != 2243 || counts[closures[1].TaskID] != 257 {
			return fmt.Errorf("superseded: %v", counts)
		}
		return nil
	}))
	return open
}

type steadyClient struct {
	URL      string
	Task     domain.TaskID
	Start    time.Time
	Duration time.Duration
	Inputs   []time.Duration
}
type steadyReport struct {
	Polls, Missed, Bootstraps, Completed, Peak int
	Latency, Lag, Drain                        time.Duration
	Revision                                   int64
}

func TestSteadyClient(t *testing.T) {
	t.Parallel()
	if os.Getenv("FREESIDE_STEADY_CLIENT") != "1" {
		return
	}
	var c steadyClient
	steadyCheck(t, json.NewDecoder(os.Stdin).Decode(&c))
	client := &http.Client{Timeout: time.Minute}
	get := func(path string, dst any) {
		resp, err := client.Get(c.URL + path)
		steadyCheck(t, err)
		defer func() { steadyCheck(t, resp.Body.Close()) }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %s", path, resp.Status)
		}
		steadyCheck(t, json.NewDecoder(resp.Body).Decode(dst))
	}
	var report steadyReport
	var last signet.ServerRevision
	for tick := time.Duration(0); tick < c.Duration; tick += time.Second {
		due := c.Start.Add(tick)
		time.Sleep(time.Until(due))
		if tick > 0 && time.Since(due) >= time.Second {
			report.Missed++
			continue
		}
		if tick > 0 {
			var heartbeat signet.ServerRevision
			get("/sync/revision", &heartbeat)
			report.Polls++
			if heartbeat.Projects == nil {
				heartbeat.Projects = last.Projects
			}
			if reflect.DeepEqual(heartbeat, last) {
				continue
			}
		}
		start := time.Now()
		var snap signet.BootstrapSnapshot
		get("/sync/bootstrap", &snap)
		report.Latency += time.Since(start)
		report.Bootstraps++
		var timeline signet.TaskTimeline
		get("/tasks/"+string(c.Task)+"/timeline", &timeline)
		if timeline.TaskID != c.Task || timeline.AsOfRevision < snap.Revision || len(snap.AttentionItems) < 2508 {
			t.Fatal("incomplete snapshot")
		}
		last = signet.ServerRevision{
			Revision: snap.Revision, SyncEpoch: snap.SyncEpoch,
			UnattendedOperation: snap.UnattendedOperation,
			LineupRevision:      snap.AgentCatalog.LineupRevision, Projects: snap.Projects,
		}
		report.Revision = snap.Revision
		seen := map[domain.ItemID]bool{}
		for _, item := range snap.AttentionItems {
			seen[item.Item.ID] = true
		}
		for report.Completed < len(c.Inputs) && seen[domain.ItemID(fmt.Sprintf("feedback-steady-%d", 2+report.Completed))] {
			now := time.Since(c.Start)
			outstanding := 0
			for _, off := range c.Inputs[report.Completed:] {
				if off <= now {
					outstanding++
				}
			}
			report.Peak = max(report.Peak, outstanding)
			report.Drain = now - c.Inputs[report.Completed]
			report.Lag = max(report.Lag, report.Drain)
			report.Completed++
		}
	}
	steadyCheck(t, json.NewEncoder(os.Stdout).Encode(report))
}

func steadyCPU(b *testing.B) float64 {
	var usage syscall.Rusage
	steadyCheck(b, syscall.Getrusage(syscall.RUSAGE_SELF, &usage))
	return float64(usage.Utime.Nano()+usage.Stime.Nano()) / 1e9
}

func BenchmarkDaemonSteadyState(b *testing.B) {
	mode := os.Getenv("FREESIDE_STEADY")
	if mode == "" {
		b.Skip("set FREESIDE_STEADY to idle, connected, or active")
	}
	b.StopTimer()
	duration := 60 * time.Second
	if v := os.Getenv("FREESIDE_STEADY_DURATION"); v != "" {
		var err error
		duration, err = time.ParseDuration(v)
		steadyCheck(b, err)
	}
	if duration < 10*time.Second || b.N != 1 {
		b.Fatal("use at least 10s and -benchtime=1x")
	}
	h := steadyHarness(b)
	open := seedSteady(b, h)
	ctx, cancel := context.WithCancel(b.Context())
	defer cancel()
	server := httptest.NewServer(strayrequest.Ignore(signet.NewHTTPHandler(h.signet, func(*http.Request) (signet.AuthorizedDevice, bool) {
		return signet.AuthorizedDevice{ID: benchLifecycleDeviceA, Scope: domain.DeviceScopeOperator}, true
	})))
	defer server.Close()
	c := steadyClient{URL: server.URL, Task: open[0].TaskID, Duration: duration}
	switch mode {
	case "idle":
	case "connected":
		c.Inputs = []time.Duration{duration / 2}
	case "active":
		for i := 1; i <= 5; i++ {
			c.Inputs = append(c.Inputs, time.Duration(i)*duration/7)
		}
	default:
		b.Fatal("unknown mode")
	}
	_, err := h.engine.Reconcile(ctx)
	steadyCheck(b, err)
	_, err = h.engine.ReconcileProductionPublications(ctx)
	steadyCheck(b, err)
	steadyCheck(b, h.engine.ReconcileTaskCancellations(ctx))
	steadyCheck(b, h.signet.DeliverOwed(ctx, func(err error) { b.Fatal(err) }))
	_, err = h.signet.Bootstrap(ctx)
	steadyCheck(b, err)
	retryID := domain.ItemID("approval-" + open[5].ID)
	if mode != "idle" {
		steadyCheck(b, h.store.Write(ctx, func(tx *store.WriteTx) error {
			if err := tx.SetDeviceNotificationPreference(ctx, domain.DeviceNotificationPreference{
				DeviceID: benchLifecycleDeviceA, Enabled: true,
				UpdatedAt: benchLifecyclePairedAt,
			}); err != nil {
				return err
			}
			for i, run := range open {
				now := time.Now().UTC()
				row := domain.AttentionDelivery{
					ItemID:      domain.ItemID("approval-" + run.ID),
					DeviceID:    benchLifecycleDeviceA,
					Channel:     "ntfy",
					SubmittedAt: now, ChannelAcceptedAt: &now,
					Status: domain.DeliveryChannelAccepted, Attempt: 1,
				}
				if i == 5 {
					row.Status = domain.DeliverySubmitted
					row.SubmittedAt = now.Add(duration/4 - time.Minute)
					row.ChannelAcceptedAt = nil
				}
				if err := tx.PutAttentionDelivery(ctx, row); err != nil {
					return err
				}
			}
			return nil
		}))
	}
	initial, err := h.signet.Revision(ctx)
	steadyCheck(b, err)
	var out bytes.Buffer
	var child *exec.Cmd
	c.Start = time.Now().Add(250 * time.Millisecond)
	if mode != "idle" {
		data, err := json.Marshal(c)
		steadyCheck(b, err)
		binary, err := os.Executable()
		steadyCheck(b, err)
		child = exec.CommandContext(ctx, binary, "-test.run=^TestSteadyClient$") //nolint:gosec // G204: this test binary with a fixed test name.
		child.Env = append(os.Environ(), "FREESIDE_STEADY_CLIENT=1")
		child.Stdin = bytes.NewReader(data)
		child.Stdout = &out
		child.Stderr = &out
		steadyCheck(b, child.Start())
	}
	time.Sleep(time.Until(c.Start))
	before := h.store.TxStats()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	cpu := steadyCPU(b)
	b.ResetTimer()
	b.StartTimer()
	start := time.Now()
	var loops sync.WaitGroup
	cadence := engine.LoopCadence{Busy: 100 * time.Millisecond, Idle: time.Second}
	for _, run := range []func(context.Context, engine.LoopCadence) error{h.engine.Run, h.engine.RunTaskCancellations, h.engine.RunProductionPublications} {
		loops.Go(func() {
			if err := run(ctx, cadence); err != nil && !errors.Is(err, context.Canceled) {
				b.Error(err)
			}
		})
	}
	loops.Go(func() {
		if err := h.signet.RunDeliveries(ctx, 5*time.Second, func(err error) { b.Error(err) }); err != nil {
			b.Error(err)
		}
	})
	var inputs sync.WaitGroup
	for i, offset := range c.Inputs {
		inputs.Go(func() {
			time.Sleep(time.Until(c.Start.Add(offset)))
			if err := steadyApproval(ctx, h, open[i].ID); err != nil {
				b.Error(err)
			}
		})
	}
	time.Sleep(time.Until(start.Add(duration)))
	inputs.Wait()
	var report steadyReport
	if child != nil {
		err := child.Wait()
		if err != nil {
			b.Fatalf("%s: %v", out.String(), err)
		}
		steadyCheck(b, json.NewDecoder(&out).Decode(&report))
	}
	cancel()
	loops.Wait()
	elapsed := time.Since(start).Seconds()
	b.StopTimer()
	cpu = steadyCPU(b) - cpu
	runtime.ReadMemStats(&m1)
	after := h.store.TxStats()
	var hold, wait, transactions int64
	for _, k := range before.Kinds {
		transactions -= k.Count
		hold -= k.Hold.TotalNS
		wait -= k.Wait.TotalNS
	}
	for _, k := range after.Kinds {
		transactions += k.Count
		hold += k.Hold.TotalNS
		wait += k.Wait.TotalNS
	}
	if transactions < int64(duration/time.Second)*3 {
		b.Fatalf("too few transactions for reconciliation: %d", transactions)
	}
	b.ReportMetric(float64(transactions), "transactions")
	b.ReportMetric(elapsed, "wall-s")
	b.ReportMetric(100*cpu/elapsed, "cpu-pct")
	b.ReportMetric(float64(hold)/1e7/elapsed, "hold-pct")
	b.ReportMetric(float64(wait)/1e6, "wait-ms")
	b.ReportMetric(float64(m1.TotalAlloc-m0.TotalAlloc)/1e6/elapsed, "MB/s-alloc")
	b.ReportMetric(float64(m1.NumGC-m0.NumGC), "GCs")
	if child != nil {
		b.ReportMetric(float64(report.Latency)/1e6/float64(report.Bootstraps), "bootstrap-ms")
		b.ReportMetric(float64(report.Bootstraps), "refreshes")
		b.ReportMetric(float64(report.Polls), "polls")
		b.ReportMetric(float64(report.Missed), "missed")
		b.ReportMetric(report.Lag.Seconds(), "lag-s")
		b.ReportMetric(float64(len(c.Inputs)), "offered")
		b.ReportMetric(float64(report.Completed), "completed")
		b.ReportMetric(float64(report.Peak), "peak-queue")
		b.ReportMetric(report.Drain.Seconds(), "drain-s")
	}
	if os.Getenv("FREESIDE_STEADY_DETAIL") != "" {
		for _, a := range after.TopCallers {
			matched := false
			for _, p := range before.TopCallers {
				if p.File == a.File && p.Line == a.Line {
					a.HoldTotalNS -= p.HoldTotalNS
					a.WaitTotalNS -= p.WaitTotalNS
					a.Count -= p.Count
					matched = true
				}
			}
			if matched && a.Count > 0 {
				b.Logf("%s:%d %d hold %.2fms wait %.2fms", a.Function, a.Line, a.Count, float64(a.HoldTotalNS)/1e6, float64(a.WaitTotalNS)/1e6)
			}
		}
	}
	final, err := h.signet.Revision(b.Context())
	steadyCheck(b, err)
	if mode == "idle" {
		if final.Revision != initial.Revision {
			b.Fatal("idle revision churn")
		}
		return
	}
	if report.Completed != len(c.Inputs) || report.Revision != final.Revision || report.Polls+report.Missed != int((duration-time.Nanosecond)/time.Second) {
		b.Fatalf("client %+v, final %d", report, final.Revision)
	}
	steadyCheck(b, h.store.Read(b.Context(), func(tx *store.ReadTx) error {
		d, err := tx.GetAttentionDelivery(b.Context(), retryID, benchLifecycleDeviceA, "ntfy", 2)
		if err != nil {
			return err
		}
		if d.Status != domain.DeliveryChannelAccepted {
			return fmt.Errorf("retry: %s", d.Status)
		}
		return nil
	}))
}
