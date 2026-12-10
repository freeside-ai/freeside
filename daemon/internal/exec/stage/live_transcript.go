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
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	liveTranscriptPullInterval  = 2 * time.Second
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
	now    func() time.Time
	logger *slog.Logger

	mu      sync.Mutex
	tailers map[domain.InvocationID]*liveTailer
}

func NewLiveTranscripts(now func() time.Time, logger *slog.Logger) *LiveTranscripts {
	return &LiveTranscripts{now: now, logger: logger, tailers: map[domain.InvocationID]*liveTailer{}}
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
	defer t.mu.Unlock()
	if t.closed {
		return LiveTranscript{}, false, nil
	}
	if !t.withheld && !t.pulling && (t.lastPull.IsZero() || r.now().Sub(t.lastPull) >= liveTranscriptPullInterval) {
		t.pulling, t.lastPull = true, r.now()
		for range liveTranscriptCatchUpPulls {
			if !r.pull(ctx, id, t) {
				break
			}
		}
		t.pulling = false
	}
	if t.closed {
		return LiveTranscript{}, false, nil
	}
	if t.withheld {
		return LiveTranscript{State: LiveTranscriptWithheld}, true, nil
	}
	out, err = t.serve(after)
	return out, err == nil, err
}

func (r *LiveTranscripts) pull(ctx context.Context, id domain.InvocationID, t *liveTailer) bool {
	offset := t.offset
	t.mu.Unlock()
	readCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(t.ended, cancel)
	data, pullErr := t.read(readCtx, offset, liveTranscriptPullBytes)
	stop()
	cancel()
	t.mu.Lock()
	switch {
	case t.closed || t.withheld:
		return false
	case pullErr == nil:
		t.failing = false
		t.ingest(data)
		return len(data) == liveTranscriptPullBytes && !t.withheld
	case errors.Is(pullErr, ward.ErrNoLiveWriter), errors.Is(pullErr, ErrCordonNoRun):
		return false
	default:
		if !t.failing {
			r.logger.Warn("live transcript pull failed", "invocation", string(id), "error", pullErr)
		}
		t.failing = true
		return false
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
