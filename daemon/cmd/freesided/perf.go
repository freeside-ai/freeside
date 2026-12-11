package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"runtime/trace"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/observe"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	perfRuntimeRoute              = "/perf/runtime"
	perfProfileRoute              = "/perf/profile"
	perfTraceRoute                = "/perf/trace"
	perfRuntimeVersion            = "freeside-perf-runtime-v1"
	perfCaptureVersion            = "freeside-perf-capture-v1"
	perfCaptureOutputVersion      = "freeside-perf-capture-output-v1"
	maxPerfCaptureSeconds         = 60
	maxPerfCaptureBytes           = 12 << 20
	defaultFlightRecorderAge      = 10 * time.Second
	defaultFlightRecorderMaxBytes = 8 << 20
	defaultMutexProfileRate       = 1
	defaultBlockProfileRateNS     = 1
)

var (
	errPerfCaptureBusy       = errors.New("a windowed profile capture is already running")
	errPerfOversize          = errors.New("capture exceeds 12 MiB limit")
	errPerfFlightRecorderOff = errors.New("flight recorder is off; start freesided with -flight-recorder")
	errPerfShutdown          = errors.New("daemon is shutting down")
	errPerfCanceled          = errors.New("capture canceled")
)

type perfProfileKind string

const (
	perfProfileCPU       perfProfileKind = "cpu"
	perfProfileHeap      perfProfileKind = "heap"
	perfProfileAllocs    perfProfileKind = "allocs"
	perfProfileMutex     perfProfileKind = "mutex"
	perfProfileBlock     perfProfileKind = "block"
	perfProfileGoroutine perfProfileKind = "goroutine"
)

var AllPerfProfileKinds = []perfProfileKind{
	perfProfileCPU,
	perfProfileHeap,
	perfProfileAllocs,
	perfProfileMutex,
	perfProfileBlock,
	perfProfileGoroutine,
}

func (k perfProfileKind) valid() bool {
	switch k {
	case perfProfileCPU, perfProfileHeap, perfProfileAllocs, perfProfileMutex, perfProfileBlock, perfProfileGoroutine:
		return true
	default:
		return false
	}
}

func (k perfProfileKind) windowed() bool {
	switch k {
	case perfProfileCPU, perfProfileMutex, perfProfileBlock:
		return true
	case perfProfileHeap, perfProfileAllocs, perfProfileGoroutine:
		return false
	}
	return false
}

var perfRuntimeMetricAllowlist = []string{
	"/cpu/classes/gc/total:cpu-seconds",
	"/cpu/classes/total:cpu-seconds",
	"/cpu/classes/user:cpu-seconds",
	"/gc/cycles/total:gc-cycles",
	"/gc/heap/allocs:bytes",
	"/gc/heap/allocs:objects",
	"/gc/heap/goal:bytes",
	"/gc/heap/live:bytes",
	"/gc/heap/objects:objects",
	"/gc/pauses:seconds",
	"/memory/classes/heap/free:bytes",
	"/memory/classes/heap/objects:bytes",
	"/memory/classes/heap/released:bytes",
	"/memory/classes/heap/stacks:bytes",
	"/memory/classes/heap/unused:bytes",
	"/memory/classes/total:bytes",
	"/sched/gomaxprocs:threads",
	"/sched/goroutines:goroutines",
	"/sched/latencies:seconds",
	"/sched/threads/total:threads",
	"/sync/mutex/wait/total:seconds",
}

type perfRuntimeReport struct {
	Version    string                `json:"version"`
	GoVersion  string                `json:"go_version"`
	GOMAXPROCS int                   `json:"gomaxprocs"`
	NumCPU     int                   `json:"num_cpu"`
	Metrics    []perfRuntimeMetric   `json:"metrics"`
	DBStats    perfDBStats           `json:"db_stats"`
	TxStats    store.TxStatsSnapshot `json:"tx_stats"`
}

type perfRuntimeMetric struct {
	Name       string               `json:"name"`
	Kind       string               `json:"kind"`
	Uint64     *uint64              `json:"uint64"`
	Float64    *float64             `json:"float64"`
	Quantiles  []perfMetricQuantile `json:"quantiles"`
	TotalCount *uint64              `json:"total_count"`
}

type perfMetricQuantile struct {
	Quantile float64 `json:"quantile"`
	Value    float64 `json:"value"`
}

type perfDBStats struct {
	MaxOpenConnections int   `json:"max_open_connections"`
	OpenConnections    int   `json:"open_connections"`
	InUse              int   `json:"in_use"`
	Idle               int   `json:"idle"`
	WaitCount          int64 `json:"wait_count"`
	WaitDurationNS     int64 `json:"wait_duration_ns"`
}

type perfCapture struct {
	Version string `json:"version"`
	Kind    string `json:"kind"`
	Seconds int    `json:"seconds"`
	Bytes   int    `json:"bytes"`
	Data    []byte `json:"data"`
}

type perfCaptureMetadata struct {
	Version   string `json:"version"`
	Kind      string `json:"kind"`
	Seconds   int    `json:"seconds"`
	Bytes     int    `json:"bytes"`
	Out       string `json:"out"`
	Suggested string `json:"suggested"`
}

type perfController struct {
	store    *store.Store
	shutdown <-chan struct{}
	flight   *trace.FlightRecorder
	after    func(time.Duration) <-chan time.Time
	maxBytes int
	windowMu sync.Mutex
	traceMu  sync.Mutex
}

func newPerfController(st *store.Store, shutdown <-chan struct{}, flight *trace.FlightRecorder) *perfController {
	return &perfController{
		store:    st,
		shutdown: shutdown,
		flight:   flight,
		after:    time.After,
		maxBytes: maxPerfCaptureBytes,
	}
}

func (p *pairingControl) registerPerfRoutes(
	mux *http.ServeMux, st *store.Store, shutdown <-chan struct{}, flight *trace.FlightRecorder,
) {
	p.registerPerfRoutesWith(mux, newPerfController(st, shutdown, flight))
}

func (p *pairingControl) registerPerfRoutesWith(mux *http.ServeMux, ctrl *perfController) {
	p.handleGet(mux, perfRuntimeRoute, func(context.Context, *http.Request) (any, error) {
		return ctrl.runtimeReport(), nil
	})
	p.handleGet(mux, perfProfileRoute, func(ctx context.Context, r *http.Request) (any, error) {
		kind := perfProfileKind(r.URL.Query().Get("kind"))
		seconds, err := parsePerfSecondsQuery(kind, r.URL.Query().Get("seconds"))
		if err != nil {
			return nil, err
		}
		return ctrl.captureProfile(ctx, kind, seconds)
	})
	p.handleGet(mux, perfTraceRoute, func(context.Context, *http.Request) (any, error) {
		return ctrl.captureTrace()
	})
}

func perfProfileKindList() string {
	names := make([]string, len(AllPerfProfileKinds))
	for i, kind := range AllPerfProfileKinds {
		names[i] = string(kind)
	}
	return strings.Join(names[:len(names)-1], ", ") + ", or " + names[len(names)-1]
}

func validatePerfProfileSeconds(kind perfProfileKind, seconds int, set bool) (int, error) {
	if !kind.valid() {
		return 0, fmt.Errorf("%w: -kind %q is not %s", observe.ErrUsage, kind, perfProfileKindList())
	}
	if !kind.windowed() {
		if !set || seconds == 0 {
			return 0, nil
		}
		return 0, fmt.Errorf("%w: -seconds applies only to cpu, mutex, and block profiles", observe.ErrUsage)
	}
	if !set {
		return 0, fmt.Errorf("%w: -seconds is required for %s profiles (1 to %d)", observe.ErrUsage, kind, maxPerfCaptureSeconds)
	}
	if seconds < 1 || seconds > maxPerfCaptureSeconds {
		return 0, fmt.Errorf("%w: -seconds must be an integer from 1 to %d", observe.ErrUsage, maxPerfCaptureSeconds)
	}
	return seconds, nil
}

func parsePerfSecondsQuery(kind perfProfileKind, raw string) (int, error) {
	if raw == "" {
		return validatePerfProfileSeconds(kind, 0, false)
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%w: -seconds must be an integer from 1 to %d", observe.ErrUsage, maxPerfCaptureSeconds)
	}
	return validatePerfProfileSeconds(kind, seconds, true)
}

func (c *perfController) runtimeReport() perfRuntimeReport {
	raw := c.store.DBStats()
	return perfRuntimeReport{
		Version:    perfRuntimeVersion,
		GoVersion:  runtime.Version(),
		GOMAXPROCS: runtime.GOMAXPROCS(0),
		NumCPU:     runtime.NumCPU(),
		Metrics:    readAllowlistedRuntimeMetrics(),
		DBStats: perfDBStats{
			MaxOpenConnections: raw.MaxOpenConnections,
			OpenConnections:    raw.OpenConnections,
			InUse:              raw.InUse,
			Idle:               raw.Idle,
			WaitCount:          raw.WaitCount,
			WaitDurationNS:     raw.WaitDuration.Nanoseconds(),
		},
		TxStats: c.store.TxStats(),
	}
}

func readAllowlistedRuntimeMetrics() []perfRuntimeMetric {
	supported := make(map[string]struct{}, len(perfRuntimeMetricAllowlist))
	for _, desc := range metrics.All() {
		supported[desc.Name] = struct{}{}
	}
	samples := make([]metrics.Sample, 0, len(perfRuntimeMetricAllowlist))
	for _, name := range perfRuntimeMetricAllowlist {
		if _, ok := supported[name]; ok {
			samples = append(samples, metrics.Sample{Name: name})
		}
	}
	if len(samples) == 0 {
		return []perfRuntimeMetric{}
	}
	metrics.Read(samples)
	out := make([]perfRuntimeMetric, 0, len(samples))
	for _, sample := range samples {
		switch sample.Value.Kind() {
		case metrics.KindBad:
			continue
		case metrics.KindUint64:
			v := sample.Value.Uint64()
			out = append(out, perfRuntimeMetric{
				Name:   sample.Name,
				Kind:   "uint64",
				Uint64: &v,
			})
		case metrics.KindFloat64:
			v := finiteFloat64(sample.Value.Float64())
			out = append(out, perfRuntimeMetric{
				Name:    sample.Name,
				Kind:    "float64",
				Float64: &v,
			})
		case metrics.KindFloat64Histogram:
			quantiles, total := histogramQuantiles(sample.Value.Float64Histogram())
			out = append(out, perfRuntimeMetric{
				Name:       sample.Name,
				Kind:       "float64_histogram",
				Quantiles:  quantiles,
				TotalCount: &total,
			})
		}
	}
	return out
}

func finiteFloat64(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func histogramQuantiles(h *metrics.Float64Histogram) ([]perfMetricQuantile, uint64) {
	var total uint64
	for _, count := range h.Counts {
		total += count
	}
	if total == 0 {
		return []perfMetricQuantile{}, 0
	}
	targets := []float64{0.50, 0.90, 0.99}
	out := make([]perfMetricQuantile, 0, len(targets))
	for _, q := range targets {
		rank := uint64(math.Ceil(q * float64(total)))
		if rank < 1 {
			rank = 1
		}
		if rank > total {
			rank = total
		}
		var acc uint64
		val := 0.0
		for i, count := range h.Counts {
			acc += count
			if acc >= rank {
				upper := h.Buckets[i+1]
				if math.IsInf(upper, 1) {
					upper = h.Buckets[i]
				}
				val = finiteFloat64(upper)
				break
			}
		}
		out = append(out, perfMetricQuantile{Quantile: q, Value: val})
	}
	return out, total
}

type cappedBuffer struct {
	limit      int
	buf        bytes.Buffer
	overflowed bool
}

func newCappedBuffer(limit int) *cappedBuffer {
	return &cappedBuffer{limit: limit}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.overflowed || b.buf.Len()+len(p) > b.limit {
		b.overflowed = true
		return 0, errPerfOversize
	}
	return b.buf.Write(p)
}

func (c *perfController) waitWindow(ctx context.Context, d time.Duration) error {
	select {
	case <-c.after(d):
		return nil
	case <-c.shutdown:
		return errPerfShutdown
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", errPerfCanceled, ctx.Err())
	}
}

func (c *perfController) runWindowed(ctx context.Context, fn func() (perfCapture, error)) (perfCapture, error) {
	if !c.windowMu.TryLock() {
		return perfCapture{}, errPerfCaptureBusy
	}
	defer c.windowMu.Unlock()
	select {
	case <-c.shutdown:
		return perfCapture{}, errPerfShutdown
	default:
	}
	select {
	case <-ctx.Done():
		return perfCapture{}, fmt.Errorf("%w: %w", errPerfCanceled, ctx.Err())
	default:
	}
	return fn()
}

func (c *perfController) captureProfile(ctx context.Context, kind perfProfileKind, seconds int) (perfCapture, error) {
	window := time.Duration(seconds) * time.Second
	switch kind {
	case perfProfileHeap, perfProfileAllocs, perfProfileGoroutine:
		return c.captureNamedProfile(kind, 0)
	case perfProfileCPU:
		return c.runWindowed(ctx, func() (perfCapture, error) {
			buf := newCappedBuffer(c.maxBytes)
			if err := pprof.StartCPUProfile(buf); err != nil {
				return perfCapture{}, fmt.Errorf("start cpu profile: %w", err)
			}
			waitErr := c.waitWindow(ctx, window)
			pprof.StopCPUProfile()
			if waitErr != nil {
				return perfCapture{}, waitErr
			}
			if buf.overflowed {
				return perfCapture{}, errPerfOversize
			}
			data := buf.buf.Bytes()
			return perfCapture{
				Version: perfCaptureVersion,
				Kind:    string(kind),
				Seconds: seconds,
				Bytes:   len(data),
				Data:    data,
			}, nil
		})
	case perfProfileMutex:
		return c.runWindowed(ctx, func() (perfCapture, error) {
			prev := runtime.SetMutexProfileFraction(defaultMutexProfileRate)
			defer runtime.SetMutexProfileFraction(prev)
			if err := c.waitWindow(ctx, window); err != nil {
				return perfCapture{}, err
			}
			return c.captureNamedProfile(kind, seconds)
		})
	case perfProfileBlock:
		return c.runWindowed(ctx, func() (perfCapture, error) {
			runtime.SetBlockProfileRate(defaultBlockProfileRateNS)
			defer runtime.SetBlockProfileRate(0)
			if err := c.waitWindow(ctx, window); err != nil {
				return perfCapture{}, err
			}
			return c.captureNamedProfile(kind, seconds)
		})
	}
	return perfCapture{}, fmt.Errorf("%w: invalid profile kind %q", observe.ErrUsage, kind)
}

func (c *perfController) captureNamedProfile(kind perfProfileKind, seconds int) (perfCapture, error) {
	profile := pprof.Lookup(string(kind))
	if profile == nil {
		return perfCapture{}, fmt.Errorf("profile %q is unavailable", kind)
	}
	buf := newCappedBuffer(c.maxBytes)
	if err := profile.WriteTo(buf, 0); err != nil {
		if buf.overflowed || errors.Is(err, errPerfOversize) {
			return perfCapture{}, errPerfOversize
		}
		return perfCapture{}, fmt.Errorf("write %s profile: %w", kind, err)
	}
	if buf.overflowed {
		return perfCapture{}, errPerfOversize
	}
	data := buf.buf.Bytes()
	return perfCapture{
		Version: perfCaptureVersion,
		Kind:    string(kind),
		Seconds: seconds,
		Bytes:   len(data),
		Data:    data,
	}, nil
}

func (c *perfController) captureTrace() (perfCapture, error) {
	if c.flight == nil {
		return perfCapture{}, errPerfFlightRecorderOff
	}
	c.traceMu.Lock()
	defer c.traceMu.Unlock()
	buf := newCappedBuffer(c.maxBytes)
	if _, err := c.flight.WriteTo(buf); err != nil {
		if buf.overflowed || errors.Is(err, errPerfOversize) {
			return perfCapture{}, errPerfOversize
		}
		return perfCapture{}, fmt.Errorf("write flight recorder trace: %w", err)
	}
	if buf.overflowed {
		return perfCapture{}, errPerfOversize
	}
	data := buf.buf.Bytes()
	return perfCapture{
		Version: perfCaptureVersion,
		Kind:    "trace",
		Seconds: 0,
		Bytes:   len(data),
		Data:    data,
	}, nil
}

func resolveFlightRecorderEnabled(env environment, flagValue, flagSet bool) bool {
	if flagSet {
		return flagValue
	}
	switch env {
	case environmentDev, environmentEphemeral:
		return true
	case environmentProd:
		return false
	}
	return false
}

func formatPerfRuntimeReport(report perfRuntimeReport) ([]byte, error) {
	body, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func runPerfMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runPerfCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided perf:", err)
		if errors.Is(err, observe.ErrUsage) || errors.Is(err, flag.ErrHelp) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func runPerfCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: subcommand is required (runtime, profile, or trace)", observe.ErrUsage)
	}
	switch args[0] {
	case "runtime":
		return runPerfRuntimeCommand(ctx, args[1:], stdout, stderr)
	case "profile":
		return runPerfProfileCommand(ctx, args[1:], stdout, stderr)
	case "trace":
		return runPerfTraceCommand(ctx, args[1:], stdout, stderr)
	default:
		return fmt.Errorf("%w: unknown subcommand %q (want runtime, profile, or trace)", observe.ErrUsage, args[0])
	}
}

func openPerfControl(dbPath string) (storeAccess, error) {
	if dbPath == "" {
		return storeAccess{}, fmt.Errorf("%w: -db is required", observe.ErrUsage)
	}
	access, err := openStoreOrControl(dbPath)
	if err != nil {
		return storeAccess{}, err
	}
	if access.client == nil {
		_ = access.Close()
		return storeAccess{}, fmt.Errorf("no daemon is running on %s; perf reads only a running daemon", dbPath)
	}
	return access, nil
}

func ensurePerfOutAbsent(outPath string) error {
	if outPath == "" {
		return nil
	}
	_, err := os.Lstat(outPath)
	if err == nil {
		return fmt.Errorf("output path %q already exists", outPath)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat output path %q: %w", outPath, err)
	}
	return nil
}

func writePerfOutputFile(outPath string, data []byte) error {
	file, err := os.OpenFile(outPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // operator-selected output path
	if err != nil {
		return fmt.Errorf("create output path %q: %w", outPath, err)
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return fmt.Errorf("write output path %q: %w", outPath, err)
	}
	return nil
}

func runPerfRuntimeCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("freesided perf runtime", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "SQLite database path of the running daemon (required)")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", observe.ErrUsage, err)
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("%w: unexpected positional arguments: %v", observe.ErrUsage, flags.Args())
	}
	access, err := openPerfControl(*dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = access.Close() }()

	var report perfRuntimeReport
	if err := access.client.get(ctx, perfRuntimeRoute, nil, &report); err != nil {
		return err
	}
	body, err := formatPerfRuntimeReport(report)
	if err != nil {
		return err
	}
	_, err = stdout.Write(body)
	return err
}

func runPerfProfileCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("freesided perf profile", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "SQLite database path of the running daemon (required)")
	kindFlag := flags.String("kind", "", "profile kind: "+perfProfileKindList()+" (required)")
	seconds := flags.Int("seconds", 0, "capture window in seconds for cpu, mutex, or block profiles (1 to 60)")
	outPath := flags.String("out", "", "optional path to write raw profile bytes (mode 0600, refuses overwrite)")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", observe.ErrUsage, err)
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("%w: unexpected positional arguments: %v", observe.ErrUsage, flags.Args())
	}
	kind := perfProfileKind(*kindFlag)
	secondsSet := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "seconds" {
			secondsSet = true
		}
	})
	parsedSeconds, err := validatePerfProfileSeconds(kind, *seconds, secondsSet)
	if err != nil {
		return err
	}
	if *dbPath == "" {
		return fmt.Errorf("%w: -db is required", observe.ErrUsage)
	}
	if err := ensurePerfOutAbsent(*outPath); err != nil {
		return err
	}
	access, err := openPerfControl(*dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = access.Close() }()

	query := url.Values{}
	query.Set("kind", string(kind))
	if kind.windowed() {
		query.Set("seconds", strconv.Itoa(parsedSeconds))
	}
	var capture perfCapture
	if err := access.client.get(ctx, perfProfileRoute, query, &capture); err != nil {
		return err
	}
	if *outPath != "" {
		if err := writePerfOutputFile(*outPath, capture.Data); err != nil {
			return err
		}
	}
	suggested := "rerun with -out <path> to save profile bytes for go tool pprof -top -lines"
	if *outPath != "" {
		suggested = fmt.Sprintf("go tool pprof -top -lines %s", *outPath)
	}
	return writePerfMetadata(stdout, perfCaptureMetadata{
		Version:   perfCaptureOutputVersion,
		Kind:      capture.Kind,
		Seconds:   capture.Seconds,
		Bytes:     capture.Bytes,
		Out:       *outPath,
		Suggested: suggested,
	})
}

func runPerfTraceCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("freesided perf trace", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "SQLite database path of the running daemon (required)")
	outPath := flags.String("out", "", "optional path to write raw trace bytes (mode 0600, refuses overwrite)")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", observe.ErrUsage, err)
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("%w: unexpected positional arguments: %v", observe.ErrUsage, flags.Args())
	}
	if *dbPath == "" {
		return fmt.Errorf("%w: -db is required", observe.ErrUsage)
	}
	if err := ensurePerfOutAbsent(*outPath); err != nil {
		return err
	}
	access, err := openPerfControl(*dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = access.Close() }()

	var capture perfCapture
	if err := access.client.get(ctx, perfTraceRoute, nil, &capture); err != nil {
		return err
	}
	if *outPath != "" {
		if err := writePerfOutputFile(*outPath, capture.Data); err != nil {
			return err
		}
	}
	suggested := "rerun with -out <path> to save trace bytes for go tool trace"
	if *outPath != "" {
		suggested = fmt.Sprintf("go tool trace %s", *outPath)
	}
	return writePerfMetadata(stdout, perfCaptureMetadata{
		Version:   perfCaptureOutputVersion,
		Kind:      capture.Kind,
		Seconds:   capture.Seconds,
		Bytes:     capture.Bytes,
		Out:       *outPath,
		Suggested: suggested,
	})
}

func writePerfMetadata(w io.Writer, meta perfCaptureMetadata) error {
	body, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	_, err = w.Write(append(body, '\n'))
	return err
}
