package ward

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"
)

const WriterTranscriptPath = "/var/lib/freeside-launch/agent-transcript.jsonl"

const liveReadTimeout = 5 * time.Second

var ErrNoLiveWriter = errors.New("no running writer is registered for this run")

type liveWriter struct {
	container string
	claim     objectClaim
	owner     Label
	ctx       context.Context
	cancel    context.CancelFunc
}

type liveWriters struct {
	mu      sync.Mutex
	writers map[string]*liveWriter
}

func (r *liveWriters) register(runID, container string, claim objectClaim, owner Label) func() {
	ctx, cancel := context.WithCancel(context.Background())
	w := &liveWriter{container: container, claim: claim, owner: owner, ctx: ctx, cancel: cancel}
	r.mu.Lock()
	if r.writers == nil {
		r.writers = map[string]*liveWriter{}
	}
	if old := r.writers[runID]; old != nil {
		old.cancel()
	}
	r.writers[runID] = w
	r.mu.Unlock()
	return func() {
		cancel()
		r.mu.Lock()
		if r.writers[runID] == w {
			delete(r.writers, runID)
		}
		r.mu.Unlock()
	}
}

func (r *liveWriters) lookup(runID string) *liveWriter {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.writers[runID]
}

func (b *Backend) ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error) {
	if offset < 0 || maxBytes <= 0 {
		return nil, fmt.Errorf("live transcript read: offset %d, cap %d", offset, maxBytes)
	}
	w := b.live.lookup(runID)
	if w == nil {
		return nil, ErrNoLiveWriter
	}
	ctx, cancel := context.WithTimeout(ctx, liveReadTimeout)
	defer cancel()
	stop := context.AfterFunc(w.ctx, cancel)
	defer stop()
	ended := func(err error) error {
		if w.ctx.Err() != nil {
			return ErrNoLiveWriter
		}
		return err
	}
	rep, err := b.rt.Inspect(ctx, w.container)
	if err != nil {
		return nil, ended(fmt.Errorf("live transcript read: inspect writer: %w", err))
	}
	if rep.ID != w.container {
		return nil, ended(errors.New("live transcript read: inspect returned a report for the wrong container"))
	}
	if classifyEvidence(w.claim, w.owner, rep.CreationDate, rep.Labels, rep.LabelsObserved) != evidenceOurs {
		return nil, ErrNoLiveWriter
	}
	if rep.State != StateRunning {
		return nil, ErrNoLiveWriter
	}
	out, err := b.rt.ExecRead(ctx, w.container, writerLiveReadArgv(WriterTranscriptPath, offset, maxBytes), maxBytes)
	if err != nil {
		return nil, ended(fmt.Errorf("live transcript read: %w", err))
	}
	return out, nil
}

func writerLiveReadArgv(path string, offset int64, maxBytes int) []string {
	return []string{
		LiveReadBinaryPath, "live-read", path,
		strconv.FormatInt(offset, 10), strconv.Itoa(maxBytes),
	}
}

const liveTranscriptReadScript = `p=$1
if [ -L "$p" ]; then exit 3; fi
if [ ! -e "$p" ]; then exit 0; fi
if [ ! -f "$p" ]; then exit 4; fi
tail -c +"$2" -- "$p" | head -c "$3"`

func liveTranscriptReadArgv(path string, offset int64, maxBytes int) []string {
	return []string{
		"sh", "-c", liveTranscriptReadScript, "sh",
		path, strconv.FormatInt(offset+1, 10), strconv.Itoa(maxBytes),
	}
}

func (b *CodexReviewLifecycle) ReadLiveCodexReview(
	ctx context.Context, cfg CodexReviewConfig, runID string, offset int64, maxBytes int,
) ([]byte, error) {
	if offset < 0 || maxBytes <= 0 {
		return nil, fmt.Errorf("live review read: offset %d, cap %d", offset, maxBytes)
	}
	ctx, cancel := context.WithTimeout(ctx, liveReadTimeout)
	defer cancel()
	intent, binding, report, err := b.authenticateCodexReviewContainer(ctx, cfg, runID)
	if err != nil {
		return nil, fmt.Errorf("live review read: %w", err)
	}
	if intent.State != CodexReviewIntentStarted || binding.RunID != runID || report.State != StateRunning {
		return nil, ErrNoLiveWriter
	}
	out, err := b.rt.ExecRead(ctx, report.ID, liveTranscriptReadArgv(codexReviewEventsPath, offset, maxBytes), maxBytes)
	if err != nil {
		return nil, fmt.Errorf("live review read: %w", err)
	}
	return out, nil
}
