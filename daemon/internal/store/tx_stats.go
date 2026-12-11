package store

import (
	"cmp"
	"context"
	"database/sql"
	"math"
	"math/bits"
	"runtime"
	"slices"
	"sync"
	"time"
)

type TxKind string

const (
	TxKindWrite               TxKind = "write"
	TxKindWriteInternal       TxKind = "write_internal"
	TxKindRead                TxKind = "read"
	TxKindReadWithRecipeScope TxKind = "read_with_recipe_scope"
	TxKindReadUsage           TxKind = "read_usage"
	TxKindDirectRead          TxKind = "direct_read"
)

var AllTxKinds = []TxKind{
	TxKindWrite,
	TxKindWriteInternal,
	TxKindRead,
	TxKindReadWithRecipeScope,
	TxKindReadUsage,
	TxKindDirectRead,
}

func (k TxKind) valid() bool {
	switch k {
	case TxKindWrite, TxKindWriteInternal, TxKindRead, TxKindReadWithRecipeScope, TxKindReadUsage, TxKindDirectRead:
		return true
	default:
		return false
	}
}

func (k TxKind) index() int {
	switch k {
	case TxKindWrite:
		return 0
	case TxKindWriteInternal:
		return 1
	case TxKindRead:
		return 2
	case TxKindReadWithRecipeScope:
		return 3
	case TxKindReadUsage:
		return 4
	case TxKindDirectRead:
		return 5
	}
	return -1
}

const (
	txKindCount            = 6
	txHistMinNS      int64 = 1_000
	txHistBuckets          = 28
	txMaxCallers           = 256
	txSnapshotTopK         = 32
	txBaseCallerSkip       = 3
)

type TxQuantile struct {
	Quantile     float64 `json:"quantile"`
	UpperBoundNS int64   `json:"upper_bound_ns"`
}

type TxDurationStats struct {
	Count     int64        `json:"count"`
	TotalNS   int64        `json:"total_ns"`
	MaxNS     int64        `json:"max_ns"`
	Quantiles []TxQuantile `json:"quantiles"`
}

type TxKindStats struct {
	Kind        TxKind          `json:"kind"`
	Count       int64           `json:"count"`
	BeginErrors int64           `json:"begin_errors"`
	Commits     int64           `json:"commits"`
	Rollbacks   int64           `json:"rollbacks"`
	Wait        TxDurationStats `json:"wait"`
	Hold        TxDurationStats `json:"hold"`
}

type TxCallerStats struct {
	Function    string `json:"function"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Count       int64  `json:"count"`
	BeginErrors int64  `json:"begin_errors"`
	Commits     int64  `json:"commits"`
	Rollbacks   int64  `json:"rollbacks"`
	WaitTotalNS int64  `json:"wait_total_ns"`
	WaitMaxNS   int64  `json:"wait_max_ns"`
	HoldTotalNS int64  `json:"hold_total_ns"`
	HoldMaxNS   int64  `json:"hold_max_ns"`
}

type TxCallerOverflow struct {
	Count       int64 `json:"count"`
	BeginErrors int64 `json:"begin_errors"`
	Commits     int64 `json:"commits"`
	Rollbacks   int64 `json:"rollbacks"`
	WaitTotalNS int64 `json:"wait_total_ns"`
	WaitMaxNS   int64 `json:"wait_max_ns"`
	HoldTotalNS int64 `json:"hold_total_ns"`
	HoldMaxNS   int64 `json:"hold_max_ns"`
}

type TxStatsSnapshot struct {
	Kinds          []TxKindStats     `json:"kinds"`
	TopCallers     []TxCallerStats   `json:"top_callers"`
	CallerOverflow *TxCallerOverflow `json:"caller_overflow"`
}

type txHistogram struct {
	count   int64
	totalNS int64
	maxNS   int64
	buckets [txHistBuckets]int64
}

func (h *txHistogram) record(ns int64) {
	h.count++
	h.totalNS += ns
	if ns > h.maxNS {
		h.maxNS = ns
	}
	h.buckets[txHistogramBucket(ns)]++
}

func txHistogramBucket(ns int64) int {
	if ns <= txHistMinNS {
		return 0
	}
	idx := bits.Len64(uint64((ns - 1) / txHistMinNS))
	if idx >= txHistBuckets {
		return txHistBuckets - 1
	}
	return idx
}

func (h txHistogram) stats() TxDurationStats {
	quantiles := []TxQuantile{}
	if h.count > 0 {
		targets := []float64{0.50, 0.90, 0.99}
		quantiles = make([]TxQuantile, 0, len(targets))
		for _, q := range targets {
			quantiles = append(quantiles, TxQuantile{
				Quantile:     q,
				UpperBoundNS: h.quantileUpperBound(q),
			})
		}
	}
	return TxDurationStats{
		Count:     h.count,
		TotalNS:   h.totalNS,
		MaxNS:     h.maxNS,
		Quantiles: quantiles,
	}
}

func (h txHistogram) quantileUpperBound(q float64) int64 {
	rank := int64(math.Ceil(q * float64(h.count)))
	if rank < 1 {
		rank = 1
	}
	if rank > h.count {
		rank = h.count
	}
	var acc int64
	for i, n := range h.buckets {
		acc += n
		if acc >= rank {
			if i == txHistBuckets-1 {
				return h.maxNS
			}
			return txHistMinNS << i
		}
	}
	return h.maxNS
}

type txKindBucket struct {
	count       int64
	beginErrors int64
	commits     int64
	rollbacks   int64
	wait        txHistogram
	hold        txHistogram
}

type txCallerBucket struct {
	count       int64
	beginErrors int64
	commits     int64
	rollbacks   int64
	waitTotalNS int64
	waitMaxNS   int64
	holdTotalNS int64
	holdMaxNS   int64
}

func (b *txCallerBucket) recordBeginError(waitNS int64) {
	b.beginErrors++
	b.waitTotalNS += waitNS
	if waitNS > b.waitMaxNS {
		b.waitMaxNS = waitNS
	}
}

func (b *txCallerBucket) recordFinish(waitNS, holdNS int64, committed bool) {
	b.count++
	if committed {
		b.commits++
	} else {
		b.rollbacks++
	}
	b.waitTotalNS += waitNS
	if waitNS > b.waitMaxNS {
		b.waitMaxNS = waitNS
	}
	b.holdTotalNS += holdNS
	if holdNS > b.holdMaxNS {
		b.holdMaxNS = holdNS
	}
}

func (b *txCallerBucket) add(other txCallerBucket) {
	b.count += other.count
	b.beginErrors += other.beginErrors
	b.commits += other.commits
	b.rollbacks += other.rollbacks
	b.waitTotalNS += other.waitTotalNS
	if other.waitMaxNS > b.waitMaxNS {
		b.waitMaxNS = other.waitMaxNS
	}
	b.holdTotalNS += other.holdTotalNS
	if other.holdMaxNS > b.holdMaxNS {
		b.holdMaxNS = other.holdMaxNS
	}
}

type txStatsRecorder struct {
	mu         sync.Mutex
	maxCallers int
	topK       int
	kinds      [txKindCount]txKindBucket
	callers    map[uintptr]*txCallerBucket
	overflow   txCallerBucket
}

func newTxStatsRecorder() *txStatsRecorder {
	return &txStatsRecorder{
		maxCallers: txMaxCallers,
		topK:       txSnapshotTopK,
		callers:    make(map[uintptr]*txCallerBucket),
	}
}

func (r *txStatsRecorder) callerBucketLocked(pc uintptr) *txCallerBucket {
	if pc == 0 {
		return &r.overflow
	}
	if existing, ok := r.callers[pc]; ok {
		return existing
	}
	if len(r.callers) >= r.maxCallers {
		return &r.overflow
	}
	bucket := &txCallerBucket{}
	r.callers[pc] = bucket
	return bucket
}

func (r *txStatsRecorder) recordBeginError(kind TxKind, pc uintptr, waitNS int64) {
	idx := kind.index()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kinds[idx].beginErrors++
	r.kinds[idx].wait.record(waitNS)
	r.callerBucketLocked(pc).recordBeginError(waitNS)
}

func (r *txStatsRecorder) recordFinish(kind TxKind, pc uintptr, waitNS, holdNS int64, committed bool) {
	idx := kind.index()
	r.mu.Lock()
	defer r.mu.Unlock()
	kb := &r.kinds[idx]
	kb.count++
	if committed {
		kb.commits++
	} else {
		kb.rollbacks++
	}
	kb.wait.record(waitNS)
	kb.hold.record(holdNS)
	r.callerBucketLocked(pc).recordFinish(waitNS, holdNS, committed)
}

type rawCallerEntry struct {
	pc     uintptr
	bucket txCallerBucket
}

func (r *txStatsRecorder) snapshot() TxStatsSnapshot {
	r.mu.Lock()
	kindsCopy := r.kinds
	rawCallers := make([]rawCallerEntry, 0, len(r.callers))
	for pc, bucket := range r.callers {
		rawCallers = append(rawCallers, rawCallerEntry{pc: pc, bucket: *bucket})
	}
	overflow := r.overflow
	topK := r.topK
	r.mu.Unlock()

	kinds := make([]TxKindStats, 0, len(AllTxKinds))
	for _, kind := range AllTxKinds {
		kb := kindsCopy[kind.index()]
		kinds = append(kinds, TxKindStats{
			Kind:        kind,
			Count:       kb.count,
			BeginErrors: kb.beginErrors,
			Commits:     kb.commits,
			Rollbacks:   kb.rollbacks,
			Wait:        kb.wait.stats(),
			Hold:        kb.hold.stats(),
		})
	}

	resolved := make([]TxCallerStats, 0, len(rawCallers))
	for _, entry := range rawCallers {
		fn, file, line := resolveCallerPC(entry.pc)
		resolved = append(resolved, TxCallerStats{
			Function:    fn,
			File:        file,
			Line:        line,
			Count:       entry.bucket.count,
			BeginErrors: entry.bucket.beginErrors,
			Commits:     entry.bucket.commits,
			Rollbacks:   entry.bucket.rollbacks,
			WaitTotalNS: entry.bucket.waitTotalNS,
			WaitMaxNS:   entry.bucket.waitMaxNS,
			HoldTotalNS: entry.bucket.holdTotalNS,
			HoldMaxNS:   entry.bucket.holdMaxNS,
		})
	}

	slices.SortFunc(resolved, func(a, b TxCallerStats) int {
		if c := cmp.Compare(b.HoldTotalNS, a.HoldTotalNS); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Function, b.Function); c != 0 {
			return c
		}
		if c := cmp.Compare(a.File, b.File); c != 0 {
			return c
		}
		return cmp.Compare(a.Line, b.Line)
	})

	if len(resolved) > topK {
		for _, dropped := range resolved[topK:] {
			overflow.add(txCallerBucket{
				count:       dropped.Count,
				beginErrors: dropped.BeginErrors,
				commits:     dropped.Commits,
				rollbacks:   dropped.Rollbacks,
				waitTotalNS: dropped.WaitTotalNS,
				waitMaxNS:   dropped.WaitMaxNS,
				holdTotalNS: dropped.HoldTotalNS,
				holdMaxNS:   dropped.HoldMaxNS,
			})
		}
		resolved = resolved[:topK]
	}

	var callerOverflow *TxCallerOverflow
	if overflow.count > 0 || overflow.beginErrors > 0 {
		callerOverflow = &TxCallerOverflow{
			Count:       overflow.count,
			BeginErrors: overflow.beginErrors,
			Commits:     overflow.commits,
			Rollbacks:   overflow.rollbacks,
			WaitTotalNS: overflow.waitTotalNS,
			WaitMaxNS:   overflow.waitMaxNS,
			HoldTotalNS: overflow.holdTotalNS,
			HoldMaxNS:   overflow.holdMaxNS,
		}
	}

	return TxStatsSnapshot{
		Kinds:          kinds,
		TopCallers:     resolved,
		CallerOverflow: callerOverflow,
	}
}

func resolveCallerPC(pc uintptr) (fn, file string, line int) {
	frames := runtime.CallersFrames([]uintptr{pc})
	frame, _ := frames.Next()
	return frame.Function, frame.File, frame.Line
}

func (s *Store) begin(
	ctx context.Context, kind TxKind, opts *sql.TxOptions, extraSkip int,
) (*sql.Tx, func(committed bool), error) {
	var pcs [1]uintptr
	if s.txStats != nil {
		runtime.Callers(txBaseCallerSkip+extraSkip, pcs[:])
	}
	waitStart := time.Now()
	tx, err := s.db.BeginTx(ctx, opts)
	waitNS := time.Since(waitStart).Nanoseconds()
	if err != nil {
		if s.txStats != nil {
			s.txStats.recordBeginError(kind, pcs[0], waitNS)
		}
		return nil, nil, err
	}
	holdStart := time.Now()
	finish := func(committed bool) {
		if s.txStats != nil {
			s.txStats.recordFinish(kind, pcs[0], waitNS, time.Since(holdStart).Nanoseconds(), committed)
		}
	}
	return tx, finish, nil
}

func (s *Store) TxStats() TxStatsSnapshot {
	return s.txStats.snapshot()
}

func (s *Store) DBStats() sql.DBStats {
	return s.db.Stats()
}
