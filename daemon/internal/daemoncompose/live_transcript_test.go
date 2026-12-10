package daemoncompose

import (
	"context"
	"log/slog"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

type countingReviewRead struct {
	body []byte
}

func (r *countingReviewRead) ReadLiveReviewTranscript(_ context.Context, _ domain.InvocationID, offset int64, maxBytes int) ([]byte, error) {
	if offset >= int64(len(r.body)) {
		return nil, nil
	}
	return r.body[offset:min(int64(len(r.body)), offset+int64(maxBytes))], nil
}

func TestReviewTailServesUntilItsReviewEnds(t *testing.T) {
	t.Parallel()
	const id = domain.InvocationID("review-run-1-1")
	reviews := newReviewLiveTranscripts(slog.New(slog.DiscardHandler))
	source := &countingReviewRead{body: []byte("{\"type\":\"turn.started\"}\n")}
	reader := liveTranscriptReader{reviews: reviews}

	reviews.Track(id, source)
	state, live, err := reader.LiveTranscript(t.Context(), id, 0)
	if err != nil || state != signet.InvocationTranscriptLive || live == nil || string(live.Records) != string(source.body) {
		t.Fatalf("live read = %q %+v %v", state, live, err)
	}
	end := live.End
	reviews.Track(id, &countingReviewRead{})
	if _, again, err := reader.LiveTranscript(t.Context(), id, end); err != nil || again == nil || again.Start != end {
		t.Fatalf("re-tracking restarted the tail: %+v %v", again, err)
	}

	reviews.End(id)
	if state, _, err := reader.LiveTranscript(t.Context(), id, 0); err != nil || state != signet.InvocationTranscriptUnavailable {
		t.Fatalf("ended review read = %q %v", state, err)
	}
}
