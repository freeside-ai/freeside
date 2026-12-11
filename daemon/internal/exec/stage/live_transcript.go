package stage

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const (
	liveTranscriptPullInterval  = 2 * time.Second
	liveTranscriptReadWait      = time.Second
	liveTranscriptPullBytes     = 1 << 20
	liveTranscriptCatchUpPulls  = liveTranscriptWindowBytes / liveTranscriptPullBytes
	liveTranscriptRecordBytes   = 1 << 20
	liveTranscriptWindowBytes   = 8 << 20
	liveTranscriptWindowRecords = 1 << 16
	liveTranscriptScanOverlap   = 4 << 10
)

var ErrLiveTranscriptOffset = errors.New("live transcript offset is not a record boundary")

type LiveTranscriptState string

const (
	LiveTranscriptLive     LiveTranscriptState = "live"
	LiveTranscriptWithheld LiveTranscriptState = "withheld"
)

var AllLiveTranscriptStates = []LiveTranscriptState{LiveTranscriptLive, LiveTranscriptWithheld}

func (s LiveTranscriptState) valid() bool {
	switch s {
	case LiveTranscriptLive, LiveTranscriptWithheld:
		return true
	default:
		return false
	}
}

type LiveTranscript struct {
	State             LiveTranscriptState
	Start, End        int64
	Records           []byte
	OmittedBefore     bool
	UnreadableRecords int
}

type liveRecord struct {
	start int64
	line  []byte
}

type LiveTranscriptRead func(ctx context.Context, offset int64, maxBytes int) ([]byte, error)

func (d *Driver) wardLiveTranscript(runID string) LiveTranscriptRead {
	return func(ctx context.Context, offset int64, maxBytes int) ([]byte, error) {
		return d.gate.ReadLiveTranscript(ctx, runID, offset, maxBytes)
	}
}

func cordonLiveTranscript(port CordonGate, runID string) LiveTranscriptRead {
	return func(ctx context.Context, offset int64, maxBytes int) ([]byte, error) {
		return port.ReadLiveTranscript(ctx, runID, offset, maxBytes)
	}
}

type liveTailer struct {
	read   LiveTranscriptRead
	ended  context.Context
	cancel context.CancelFunc

	mu          sync.Mutex
	closed      bool
	withheld    bool
	pulling     bool
	lastPull    time.Time
	failing     bool
	offset      int64
	carry       []byte
	pending     []byte
	oversize    bool
	records     []liveRecord
	windowStart int64
	windowBytes int
	completeEnd int64
	unreadable  int
}

type LiveTranscripts struct {
	now      func() time.Time
	logger   *slog.Logger
	readWait time.Duration

	mu      sync.Mutex
	tailers map[domain.InvocationID]*liveTailer
}

func NewLiveTranscripts(now func() time.Time, logger *slog.Logger) *LiveTranscripts {
	return &LiveTranscripts{
		now:      now,
		logger:   logger,
		readWait: liveTranscriptReadWait,
		tailers:  map[domain.InvocationID]*liveTailer{},
	}
}

func (r *LiveTranscripts) Open(id domain.InvocationID, read LiveTranscriptRead) func() {
	ended, cancel := context.WithCancel(context.Background())
	t := &liveTailer{read: read, ended: ended, cancel: cancel}
	r.mu.Lock()
	if old := r.tailers[id]; old != nil {
		old.close()
	}
	r.tailers[id] = t
	r.mu.Unlock()
	return func() {
		t.close()
		r.mu.Lock()
		if r.tailers[id] == t {
			delete(r.tailers, id)
		}
		r.mu.Unlock()
	}
}

func (d *Driver) openLiveTranscript(id domain.InvocationID, read LiveTranscriptRead) func() {
	return d.live.Open(id, read)
}

func (d *Driver) LiveTranscript(
	ctx context.Context, id domain.InvocationID, after int64,
) (LiveTranscript, bool, error) {
	return d.live.Read(ctx, id, after)
}

func (t *liveTailer) close() {
	t.cancel()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	t.drop()
}

func (t *liveTailer) drop() {
	t.carry, t.pending, t.records = nil, nil, nil
	t.windowBytes = 0
}

func (r *LiveTranscripts) Read(
	ctx context.Context, id domain.InvocationID, after int64,
) (out LiveTranscript, found bool, err error) {
	if after < 0 {
		return LiveTranscript{}, false, ErrLiveTranscriptOffset
	}
	r.mu.Lock()
	t := r.tailers[id]
	r.mu.Unlock()
	if t == nil {
		return LiveTranscript{}, false, nil
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return LiveTranscript{}, false, nil
	}
	var done chan struct{}
	if !t.withheld && !t.pulling && (t.lastPull.IsZero() || r.now().Sub(t.lastPull) >= liveTranscriptPullInterval) {
		t.pulling, t.lastPull = true, r.now()
		done = make(chan struct{})
		go r.catchUp(id, t, done)
	}
	t.mu.Unlock()

	var wait time.Duration
	if done != nil {
		waitStart := time.Now()
		timer := time.NewTimer(r.readWait)
		select {
		case <-done:
		case <-timer.C:
		case <-ctx.Done():
		case <-t.ended.Done():
		}
		timer.Stop()
		wait = time.Since(waitStart)
	}

	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return LiveTranscript{}, false, nil
	}
	if t.withheld {
		t.mu.Unlock()
		r.logger.Debug("live transcript read", "invocation", string(id), "wait", wait, "bytes", 0)
		return LiveTranscript{State: LiveTranscriptWithheld}, true, nil
	}
	out, err = t.serve(after)
	t.mu.Unlock()
	r.logger.Debug("live transcript read", "invocation", string(id), "wait", wait, "bytes", len(out.Records))
	return out, err == nil, err
}

func (r *LiveTranscripts) catchUp(id domain.InvocationID, t *liveTailer, done chan struct{}) {
	defer close(done)
	start := time.Now()
	var pulls int
	var totalBytes int
	var slowest time.Duration
	defer func() {
		t.mu.Lock()
		t.pulling = false
		t.mu.Unlock()
		r.logger.Debug(
			"live transcript catch-up",
			"invocation", string(id),
			"pulls", pulls,
			"bytes", totalBytes,
			"duration", time.Since(start),
			"slowest_pull", slowest,
		)
	}()

	for range liveTranscriptCatchUpPulls {
		pulled, n, elapsed, more := r.pull(id, t)
		if pulled {
			pulls++
			totalBytes += n
			if elapsed > slowest {
				slowest = elapsed
			}
		}
		if !more {
			return
		}
	}
}

func (r *LiveTranscripts) pull(id domain.InvocationID, t *liveTailer) (pulled bool, n int, elapsed time.Duration, more bool) {
	t.mu.Lock()
	if t.closed || t.withheld {
		t.mu.Unlock()
		return false, 0, 0, false
	}
	offset := t.offset
	t.mu.Unlock()

	pullStart := time.Now()
	data, pullErr := t.read(t.ended, offset, liveTranscriptPullBytes)
	elapsed = time.Since(pullStart)

	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.closed || t.withheld:
		return true, 0, elapsed, false
	case pullErr == nil:
		t.failing = false
		t.ingest(data)
		return true, len(data), elapsed, len(data) == liveTranscriptPullBytes && !t.withheld
	case errors.Is(pullErr, runnerio.ErrNoLiveWriter), errors.Is(pullErr, ErrCordonNoRun):
		return true, 0, elapsed, false
	default:
		if !t.failing {
			r.logger.Warn("live transcript pull failed", "invocation", string(id), "error", pullErr)
		}
		t.failing = true
		return true, 0, elapsed, false
	}
}

func (t *liveTailer) ingest(data []byte) {
	if len(data) == 0 {
		return
	}
	scanned := make([]byte, 0, len(t.carry)+len(data))
	scanned = append(append(scanned, t.carry...), data...)
	if credentialpattern.Match(scanned) {
		t.withheld = true
		t.drop()
		return
	}
	t.carry = append(t.carry[:0:0], scanned[max(0, len(scanned)-liveTranscriptScanOverlap):]...)
	t.offset += int64(len(data))
	end := t.offset - int64(len(data))
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			t.extend(data)
			return
		}
		t.extend(data[:i+1])
		end += int64(i + 1)
		t.complete(end)
		data = data[i+1:]
	}
}

func (t *liveTailer) extend(part []byte) {
	if t.oversize {
		return
	}
	if len(t.pending)+len(part) > liveTranscriptRecordBytes {
		t.oversize, t.pending = true, nil
		return
	}
	t.pending = append(t.pending, part...)
}

func (t *liveTailer) complete(end int64) {
	rec := liveRecord{start: t.completeEnd}
	if !t.oversize && utf8.Valid(t.pending) {
		rec.line = t.pending
	} else {
		t.unreadable++
	}
	t.pending, t.oversize = nil, false
	t.completeEnd = end
	t.records = append(t.records, rec)
	t.windowBytes += len(rec.line)
	for len(t.records) > 0 &&
		(t.windowBytes > liveTranscriptWindowBytes || len(t.records) > liveTranscriptWindowRecords) {
		t.windowBytes -= len(t.records[0].line)
		t.records = t.records[1:]
	}
	if len(t.records) > 0 {
		t.windowStart = t.records[0].start
	} else {
		t.windowStart = t.completeEnd
	}
}

func (t *liveTailer) serve(after int64) (LiveTranscript, error) {
	if after > t.completeEnd {
		return LiveTranscript{}, ErrLiveTranscriptOffset
	}
	start, omitted := after, after < t.windowStart
	if omitted {
		start = t.windowStart
	}
	i := sort.Search(len(t.records), func(i int) bool { return t.records[i].start >= start })
	if start != t.completeEnd && (i == len(t.records) || t.records[i].start != start) {
		return LiveTranscript{}, ErrLiveTranscriptOffset
	}
	var records []byte
	for _, rec := range t.records[i:] {
		records = append(records, rec.line...)
	}
	return LiveTranscript{
		State: LiveTranscriptLive, Start: start, End: t.completeEnd, Records: records,
		OmittedBefore: omitted, UnreadableRecords: t.unreadable,
	}, nil
}
