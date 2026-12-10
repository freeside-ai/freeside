package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

type reviewLiveTranscripts struct {
	tails  *stage.LiveTranscripts
	mu     sync.Mutex
	closes map[domain.InvocationID]func()
}

func newReviewLiveTranscripts(logger *slog.Logger) *reviewLiveTranscripts {
	return &reviewLiveTranscripts{
		tails:  stage.NewLiveTranscripts(time.Now, logger),
		closes: make(map[domain.InvocationID]func()),
	}
}

func (r *reviewLiveTranscripts) Track(id domain.InvocationID, reader engine.LiveReviewTranscriptReader) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, open := r.closes[id]; open {
		return
	}
	r.closes[id] = r.tails.Open(id, func(ctx context.Context, offset int64, maxBytes int) ([]byte, error) {
		return reader.ReadLiveReviewTranscript(ctx, id, offset, maxBytes)
	})
}

func (r *reviewLiveTranscripts) End(id domain.InvocationID) {
	r.mu.Lock()
	closeTail := r.closes[id]
	delete(r.closes, id)
	r.mu.Unlock()
	if closeTail != nil {
		closeTail()
	}
}

type liveTranscriptReader struct {
	driver  *stage.Driver
	reviews *reviewLiveTranscripts
}

func (r liveTranscriptReader) read(ctx context.Context, id domain.InvocationID, after int64) (stage.LiveTranscript, bool, error) {
	if r.driver != nil {
		out, found, err := r.driver.LiveTranscript(ctx, id, after)
		if err != nil || found {
			return out, found, err
		}
	}
	if r.reviews != nil {
		return r.reviews.tails.Read(ctx, id, after)
	}
	return stage.LiveTranscript{}, false, nil
}

func (r liveTranscriptReader) LiveTranscript(ctx context.Context, id domain.InvocationID, after int64) (
	signet.InvocationTranscriptAvailability, *signet.LiveTranscript, error,
) {
	out, found, err := r.read(ctx, id, after)
	if errors.Is(err, stage.ErrLiveTranscriptOffset) {
		return "", nil, fmt.Errorf("%w: %w", signet.ErrLiveTranscriptOffset, err)
	}
	if err != nil {
		return "", nil, err
	}
	if !found {
		return signet.InvocationTranscriptUnavailable, nil, nil
	}
	switch out.State {
	case stage.LiveTranscriptLive:
		return signet.InvocationTranscriptLive, &signet.LiveTranscript{
			Start: out.Start, End: out.End, Records: out.Records,
			OmittedBefore: out.OmittedBefore, UnreadableRecords: out.UnreadableRecords,
		}, nil
	case stage.LiveTranscriptWithheld:
		return signet.InvocationTranscriptWithheld, nil, nil
	}
	return "", nil, fmt.Errorf("live transcript state %q", out.State)
}
