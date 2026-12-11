package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/trace"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/observe"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func startPerfControlTest(t *testing.T, ctrl *perfController) (*pairingControl, *controlClient) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	p, err := newPairingControl(dbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	p.configure("http://127.0.0.1:7331", nil)
	p.registerPerfRoutesWith(p.mux, ctrl)
	served := make(chan error, 1)
	go func() { served <- p.Serve() }()
	t.Cleanup(func() {
		_ = p.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	if err := p.publish(); err != nil {
		t.Fatal(err)
	}
	client, err := newControlClient(p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return p, client
}

func TestPerfControlRoutesRuntimeAndHeap(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.ServerState(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ctrl := newPerfController(st, nil, nil)
	_, client := startPerfControlTest(t, ctrl)

	var report perfRuntimeReport
	if err := client.get(t.Context(), perfRuntimeRoute, nil, &report); err != nil {
		t.Fatal(err)
	}
	if report.Version != perfRuntimeVersion {
		t.Fatalf("version = %q, want %q", report.Version, perfRuntimeVersion)
	}
	if len(report.Metrics) == 0 {
		t.Fatal("metrics slice is empty")
	}
	if report.DBStats.MaxOpenConnections != 1 {
		t.Fatalf("db_stats.max_open_connections = %d, want 1", report.DBStats.MaxOpenConnections)
	}
	readCount := int64(0)
	for _, k := range report.TxStats.Kinds {
		if k.Kind == store.TxKindRead {
			readCount = k.Count
		}
	}
	if readCount == 0 {
		t.Fatalf("tx_stats read count = 0, want > 0: %+v", report.TxStats)
	}

	var heap perfCapture
	if err := client.get(t.Context(), perfProfileRoute, url.Values{"kind": {"heap"}}, &heap); err != nil {
		t.Fatal(err)
	}
	if heap.Version != perfCaptureVersion || heap.Kind != "heap" || heap.Seconds != 0 || heap.Bytes == 0 || len(heap.Data) != heap.Bytes {
		t.Fatalf("heap capture = %+v (data len %d)", heap, len(heap.Data))
	}

	var invalid perfCapture
	if err := client.get(t.Context(), perfProfileRoute, url.Values{"kind": {"cpu"}, "seconds": {"61"}}, &invalid); !errors.Is(err, observe.ErrUsage) {
		t.Fatalf("oversized seconds = %v, want ErrUsage", err)
	}
}

//nolint:paralleltest // Serial: starts CPU profiling and modifies process-wide mutex and block profile rates
func TestPerfControlRoutesWindowedCaptures(t *testing.T) {
	t.Run("short cpu capture and concurrent rejection", func(t *testing.T) {
		started := make(chan struct{}, 1)
		release := make(chan time.Time, 1)
		ctrl := newPerfController(nil, nil, nil)
		ctrl.after = func(time.Duration) <-chan time.Time {
			select {
			case started <- struct{}{}:
			default:
			}
			return release
		}
		_, client := startPerfControlTest(t, ctrl)

		type result struct {
			cap perfCapture
			err error
		}
		firstDone := make(chan result, 1)
		go func() {
			var cap perfCapture
			err := client.get(t.Context(), perfProfileRoute, url.Values{"kind": {"cpu"}, "seconds": {"1"}}, &cap)
			firstDone <- result{cap: cap, err: err}
		}()

		<-started
		var busy perfCapture
		err := client.get(t.Context(), perfProfileRoute, url.Values{"kind": {"mutex"}, "seconds": {"1"}}, &busy)
		if !errors.Is(err, errPerfCaptureBusy) {
			t.Fatalf("concurrent capture = %v, want %v", err, errPerfCaptureBusy)
		}

		release <- time.Now()
		first := <-firstDone
		if first.err != nil {
			t.Fatalf("cpu capture = %v", first.err)
		}
		if first.cap.Version != perfCaptureVersion || first.cap.Kind != "cpu" || first.cap.Seconds != 1 || first.cap.Bytes == 0 {
			t.Fatalf("cpu capture = %+v", first.cap)
		}
	})

	t.Run("context cancel aborts and releases busy gate", func(t *testing.T) {
		started := make(chan struct{}, 1)
		never := make(chan time.Time)
		ctrl := newPerfController(nil, nil, nil)
		ctrl.after = func(time.Duration) <-chan time.Time {
			select {
			case started <- struct{}{}:
			default:
			}
			return never
		}
		_, client := startPerfControlTest(t, ctrl)

		reqCtx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			var cap perfCapture
			done <- client.get(reqCtx, perfProfileRoute, url.Values{"kind": {"cpu"}, "seconds": {"5"}}, &cap)
		}()
		<-started
		cancel()
		if err := <-done; err == nil {
			t.Fatal("canceled cpu capture succeeded, want error")
		}

		ready := make(chan time.Time, 1)
		ready <- time.Now()
		ctrl.windowMu.Lock()
		ctrl.after = func(time.Duration) <-chan time.Time { return ready }
		ctrl.windowMu.Unlock()
		var afterCancel perfCapture
		if err := client.get(t.Context(), perfProfileRoute, url.Values{"kind": {"cpu"}, "seconds": {"1"}}, &afterCancel); err != nil {
			t.Fatalf("capture after cancel failed (busy gate leaked?): %v", err)
		}
	})

	t.Run("mid-capture daemon shutdown returns promptly", func(t *testing.T) {
		started := make(chan struct{}, 1)
		never := make(chan time.Time)
		shutdown := make(chan struct{})
		ctrl := newPerfController(nil, shutdown, nil)
		ctrl.after = func(time.Duration) <-chan time.Time {
			select {
			case started <- struct{}{}:
			default:
			}
			return never
		}
		_, client := startPerfControlTest(t, ctrl)

		done := make(chan error, 1)
		go func() {
			var cap perfCapture
			done <- client.get(t.Context(), perfProfileRoute, url.Values{"kind": {"cpu"}, "seconds": {"30"}}, &cap)
		}()
		<-started
		close(shutdown)
		if err := <-done; !errors.Is(err, errPerfShutdown) {
			t.Fatalf("shutdown capture = %v, want %v", err, errPerfShutdown)
		}
	})

	t.Run("mutex fraction and block rate restore after capture", func(t *testing.T) {
		origMutex := runtime.SetMutexProfileFraction(7)
		t.Cleanup(func() {
			runtime.SetMutexProfileFraction(origMutex)
			runtime.SetBlockProfileRate(0)
		})

		ctrl := newPerfController(nil, nil, nil)
		ctrl.after = func(time.Duration) <-chan time.Time {
			ch := make(chan time.Time, 1)
			ch <- time.Now()
			return ch
		}
		_, client := startPerfControlTest(t, ctrl)

		var mutexCap perfCapture
		if err := client.get(t.Context(), perfProfileRoute, url.Values{"kind": {"mutex"}, "seconds": {"1"}}, &mutexCap); err != nil {
			t.Fatalf("mutex capture = %v", err)
		}
		if got := runtime.SetMutexProfileFraction(-1); got != 7 {
			t.Fatalf("mutex profile fraction after capture = %d, want 7", got)
		}
		if mutexCap.Kind != "mutex" || mutexCap.Bytes == 0 {
			t.Fatalf("mutex capture = %+v", mutexCap)
		}

		var blockCap perfCapture
		if err := client.get(t.Context(), perfProfileRoute, url.Values{"kind": {"block"}, "seconds": {"1"}}, &blockCap); err != nil {
			t.Fatalf("block capture = %v", err)
		}
		if blockCap.Kind != "block" || blockCap.Bytes == 0 {
			t.Fatalf("block capture = %+v", blockCap)
		}
	})
}

//nolint:paralleltest // Serial: starts the process-wide runtime/trace.FlightRecorder
func TestPerfControlRoutesTraceAndLimits(t *testing.T) {
	t.Run("recorder off", func(t *testing.T) {
		ctrl := newPerfController(nil, nil, nil)
		_, client := startPerfControlTest(t, ctrl)
		var cap perfCapture
		err := client.get(t.Context(), perfTraceRoute, nil, &cap)
		if !errors.Is(err, errPerfFlightRecorderOff) || !strings.Contains(err.Error(), "-flight-recorder") || strings.HasPrefix(err.Error(), "perf:") {
			t.Fatalf("trace when off = %v, want errPerfFlightRecorderOff naming -flight-recorder without perf: prefix", err)
		}
	})

	t.Run("trace dump and oversize rejection", func(t *testing.T) {
		fr := trace.NewFlightRecorder(trace.FlightRecorderConfig{
			MinAge:   time.Second,
			MaxBytes: 1 << 20,
		})
		if err := fr.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(fr.Stop)

		ctrl := newPerfController(nil, nil, fr)
		_, client := startPerfControlTest(t, ctrl)

		var dumped perfCapture
		if err := client.get(t.Context(), perfTraceRoute, nil, &dumped); err != nil {
			t.Fatalf("trace dump = %v", err)
		}
		if dumped.Version != perfCaptureVersion || dumped.Kind != "trace" || dumped.Bytes == 0 || len(dumped.Data) != dumped.Bytes {
			t.Fatalf("trace dump = %+v (data len %d)", dumped, len(dumped.Data))
		}

		ctrl.maxBytes = 16
		var oversizeTrace perfCapture
		if err := client.get(t.Context(), perfTraceRoute, nil, &oversizeTrace); !errors.Is(err, errPerfOversize) {
			t.Fatalf("oversize trace = %v, want %v", err, errPerfOversize)
		}
		var oversizeHeap perfCapture
		if err := client.get(t.Context(), perfProfileRoute, url.Values{"kind": {"heap"}}, &oversizeHeap); !errors.Is(err, errPerfOversize) {
			t.Fatalf("oversize heap = %v, want %v", err, errPerfOversize)
		}
	})
}

func TestPerfRoutesAbsentFromDefaultMuxAndSignet(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "http://example.invalid/debug/pprof/", nil)
	if _, pattern := http.DefaultServeMux.Handler(req); pattern != "" {
		t.Fatalf("http.DefaultServeMux serves /debug/pprof/ with pattern %q", pattern)
	}

	st := storetest.Open(t, filepath.Join(t.TempDir(), "signet.db"), store.Options{})
	svc := signet.NewService(st)
	handler := signet.NewHTTPHandler(svc, signet.NewRequestAuthorizer(st), signet.HealthResponse{
		Status: "ok", Version: "test", StartedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	})

	baseline := httptest.NewRecorder()
	handler.ServeHTTP(baseline, httptest.NewRequest(http.MethodGet, "http://signet.invalid/nonexistent-route", nil))

	for _, path := range []string{perfRuntimeRoute, perfProfileRoute + "?kind=heap", perfTraceRoute} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://signet.invalid"+path, nil))
		if rec.Code != baseline.Code || rec.Body.String() != baseline.Body.String() {
			t.Errorf("Signet %s = (%d, %q), want nonexistent baseline (%d, %q)",
				path, rec.Code, rec.Body.String(), baseline.Code, baseline.Body.String())
		}
	}
}

func TestFlightRecorderTierDefaultsAndFlagOverride(t *testing.T) {
	t.Parallel()
	cases := []struct {
		env       environment
		flagValue bool
		flagSet   bool
		want      bool
	}{
		{environmentProd, false, false, false},
		{environmentProd, true, true, true},
		{environmentProd, false, true, false},
		{environmentDev, false, false, true},
		{environmentDev, false, true, false},
		{environmentEphemeral, false, false, true},
		{environmentEphemeral, false, true, false},
	}
	for _, tc := range cases {
		if got := resolveFlightRecorderEnabled(tc.env, tc.flagValue, tc.flagSet); got != tc.want {
			t.Errorf("resolveFlightRecorderEnabled(%s, %t, %t) = %t, want %t",
				tc.env, tc.flagValue, tc.flagSet, got, tc.want)
		}
	}
}

func assertNoMapFields(t *testing.T, typ reflect.Type, path string) {
	t.Helper()
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
		typ = typ.Elem()
	}
	if typ.Kind() == reflect.Map {
		t.Fatalf("wire type has map field at %s", path)
	}
	if typ.Kind() != reflect.Struct {
		return
	}
	for i := range typ.NumField() {
		field := typ.Field(i)
		assertNoMapFields(t, field.Type, path+"."+field.Name)
	}
}

func TestPerfRuntimeGolden(t *testing.T) {
	t.Parallel()
	assertNoMapFields(t, reflect.TypeFor[perfRuntimeReport](), "perfRuntimeReport")

	uint64Val := func(v uint64) *uint64 { return &v }
	float64Val := func(v float64) *float64 { return &v }

	fixture := perfRuntimeReport{
		Version:    perfRuntimeVersion,
		GoVersion:  "go1.27.5",
		GOMAXPROCS: 8,
		NumCPU:     8,
		Metrics: []perfRuntimeMetric{
			{
				Name:   "/gc/heap/live:bytes",
				Kind:   "uint64",
				Uint64: uint64Val(16_777_216),
			},
			{
				Name:    "/cpu/classes/user:cpu-seconds",
				Kind:    "float64",
				Float64: float64Val(12.5),
			},
			{
				Name: "/gc/pauses:seconds",
				Kind: "float64_histogram",
				Quantiles: []perfMetricQuantile{
					{Quantile: 0.5, Value: 0.0001},
					{Quantile: 0.9, Value: 0.0005},
					{Quantile: 0.99, Value: 0.002},
				},
				TotalCount: uint64Val(42),
			},
		},
		DBStats: perfDBStats{
			MaxOpenConnections: 1,
			OpenConnections:    1,
			InUse:              0,
			Idle:               1,
			WaitCount:          3,
			WaitDurationNS:     150_000,
		},
		TxStats: store.TxStatsSnapshot{
			Kinds: []store.TxKindStats{
				{
					Kind:    store.TxKindWrite,
					Count:   10,
					Commits: 9, Rollbacks: 1,
					Wait: store.TxDurationStats{
						Count:   10,
						TotalNS: 500_000,
						MaxNS:   120_000,
						Quantiles: []store.TxQuantile{
							{Quantile: 0.5, UpperBoundNS: 64_000},
							{Quantile: 0.9, UpperBoundNS: 128_000},
							{Quantile: 0.99, UpperBoundNS: 128_000},
						},
					},
					Hold: store.TxDurationStats{
						Count:   10,
						TotalNS: 2_000_000,
						MaxNS:   400_000,
						Quantiles: []store.TxQuantile{
							{Quantile: 0.5, UpperBoundNS: 256_000},
							{Quantile: 0.9, UpperBoundNS: 512_000},
							{Quantile: 0.99, UpperBoundNS: 512_000},
						},
					},
				},
				{
					Kind: store.TxKindRead,
					Wait: store.TxDurationStats{Quantiles: []store.TxQuantile{}},
					Hold: store.TxDurationStats{Quantiles: []store.TxQuantile{}},
				},
			},
			TopCallers: []store.TxCallerStats{
				{
					Function:    "github.com/freeside-ai/freeside/daemon/internal/engine.(*Engine).Reconcile",
					File:        "daemon/internal/engine/engine.go",
					Line:        120,
					Count:       10,
					Commits:     9,
					Rollbacks:   1,
					WaitTotalNS: 500_000,
					WaitMaxNS:   120_000,
					HoldTotalNS: 2_000_000,
					HoldMaxNS:   400_000,
				},
			},
			CallerOverflow: &store.TxCallerOverflow{
				Count:       2,
				Commits:     2,
				WaitTotalNS: 20_000,
				WaitMaxNS:   12_000,
				HoldTotalNS: 80_000,
				HoldMaxNS:   50_000,
			},
		},
	}

	got, err := formatPerfRuntimeReport(fixture)
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "perf_runtime", got)
}

func TestPerfCLIProfileOutModeRefusesOverwriteAndStoppedDB(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	ctrl := newPerfController(st, nil, nil)
	p, _ := startPerfControlTest(t, ctrl)
	lock, err := daemonlock.Acquire(p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })

	outPath := filepath.Join(t.TempDir(), "heap.pb.gz")
	var stdout bytes.Buffer
	if err := runPerfCommand(t.Context(), []string{"profile", "-db", p.dbPath, "-kind", "heap", "-out", outPath}, &stdout, io.Discard); err != nil {
		t.Fatalf("perf profile -out: %v", err)
	}
	info, err := os.Stat(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("output file mode = %04o, want 0600", info.Mode().Perm())
	}
	written, err := os.ReadFile(outPath) //nolint:gosec // test-owned path under TempDir
	if err != nil {
		t.Fatal(err)
	}
	if len(written) == 0 {
		t.Fatal("written profile file is empty")
	}
	var meta perfCaptureMetadata
	if err := json.Unmarshal(stdout.Bytes(), &meta); err != nil {
		t.Fatalf("profile stdout is not valid metadata JSON: %v\n%s", err, stdout.String())
	}
	if meta.Version != perfCaptureOutputVersion || meta.Kind != "heap" || meta.Bytes != len(written) || meta.Out != outPath ||
		!strings.Contains(meta.Suggested, "go tool pprof -top -lines") {
		t.Fatalf("profile metadata = %+v", meta)
	}

	var overwriteOut bytes.Buffer
	if err := runPerfCommand(t.Context(), []string{"profile", "-db", p.dbPath, "-kind", "heap", "-out", outPath}, &overwriteOut, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "already exists") || strings.HasPrefix(err.Error(), "perf:") {
		t.Fatalf("overwrite attempt = %v, want already exists refusal without perf: prefix", err)
	}
	afterRefusal, err := os.ReadFile(outPath) //nolint:gosec // test-owned path under TempDir
	if err != nil || !bytes.Equal(written, afterRefusal) {
		t.Fatalf("existing output file changed after overwrite refusal: err=%v", err)
	}

	var metaOnly bytes.Buffer
	if err := runPerfCommand(t.Context(), []string{"profile", "-db", p.dbPath, "-kind", "heap", "-seconds", "0"}, &metaOnly, io.Discard); err != nil {
		t.Fatalf("perf profile without -out: %v", err)
	}
	var noOutMeta perfCaptureMetadata
	if err := json.Unmarshal(metaOnly.Bytes(), &noOutMeta); err != nil || noOutMeta.Out != "" || noOutMeta.Bytes == 0 {
		t.Fatalf("metadata-only output = %s, err = %v", metaOnly.String(), err)
	}
	for _, badArgs := range [][]string{
		{"profile", "-db", p.dbPath, "-kind", "heap", "-seconds", "1"},
		{"profile", "-db", p.dbPath, "-kind", "cpu"},
		{"profile", "-db", p.dbPath, "-kind", "cpu", "-seconds", "0"},
		{"profile", "-db", p.dbPath, "-kind", "cpu", "-seconds", "61"},
		{"profile", "-db", p.dbPath, "-kind", "bogus"},
	} {
		if err := runPerfCommand(t.Context(), badArgs, io.Discard, io.Discard); !errors.Is(err, observe.ErrUsage) {
			t.Fatalf("perf %v = %v, want ErrUsage", badArgs, err)
		}
	}

	var runtimeOut bytes.Buffer
	if err := runPerfCommand(t.Context(), []string{"runtime", "-db", p.dbPath}, &runtimeOut, io.Discard); err != nil {
		t.Fatalf("perf runtime: %v", err)
	}
	var runtimeReport perfRuntimeReport
	if err := json.Unmarshal(runtimeOut.Bytes(), &runtimeReport); err != nil || runtimeReport.Version != perfRuntimeVersion {
		t.Fatalf("runtime CLI output = %s, err = %v", runtimeOut.String(), err)
	}

	stoppedDB := filepath.Join(t.TempDir(), "stopped.db")
	for _, args := range [][]string{
		{"runtime", "-db", stoppedDB},
		{"profile", "-db", stoppedDB, "-kind", "heap"},
		{"trace", "-db", stoppedDB},
	} {
		err := runPerfCommand(t.Context(), args, io.Discard, io.Discard)
		if err == nil || !strings.HasPrefix(err.Error(), "no daemon is running on ") {
			t.Fatalf("stopped DB perf %v = %v, want live-daemon-required error without perf: prefix", args, err)
		}
	}
}
