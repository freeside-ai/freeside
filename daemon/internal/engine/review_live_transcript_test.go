package engine

import (
	"context"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type liveReadingReviewSource struct{ immediateShadowSource }

func (*liveReadingReviewSource) ReadLiveReviewTranscript(context.Context, domain.InvocationID, int64, int) ([]byte, error) {
	return nil, nil
}

type recordedReviewTails struct {
	open map[domain.InvocationID]bool
}

func (r *recordedReviewTails) Track(id domain.InvocationID, _ LiveReviewTranscriptReader) {
	r.open[id] = true
}

func (r *recordedReviewTails) End(id domain.InvocationID) { delete(r.open, id) }

func TestReviewObservationTailsOnlyARunningReviewWithAReadingSource(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		source   exec.ReviewSource
		statuses []exec.Status
		wantLive []bool
	}{
		{
			name:     "reading source",
			source:   &liveReadingReviewSource{},
			statuses: []exec.Status{exec.StatusRunning, exec.StatusCompleted},
			wantLive: []bool{true, false},
		},
		{
			name:     "source without a live read",
			source:   &immediateShadowSource{},
			statuses: []exec.Status{exec.StatusRunning},
			wantLive: []bool{false},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, run, attempt := usageEngineFixture(t, true)
			id := attempt.InvocationID
			tails := &recordedReviewTails{open: map[domain.InvocationID]bool{}}
			at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
			w := &productionPublicationWorkflow{
				store: e.store, reviewSource: tc.source, reviewLive: tails,
				now: func() time.Time { return at },
			}
			for i, status := range tc.statuses {
				at = at.Add(time.Second)
				if err := w.observeReviewInvocation(t.Context(), run.ID, id, status); err != nil {
					t.Fatal(err)
				}
				if tails.open[id] != tc.wantLive[i] {
					t.Fatalf("after %s: tail open = %v, want %v", status, tails.open[id], tc.wantLive[i])
				}
				var observations []domain.InvocationObservation
				if err := e.store.Read(t.Context(), func(tx *store.ReadTx) error {
					var err error
					observations, err = tx.ListInvocationObservations(t.Context(), run.ID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				last := observations[len(observations)-1]
				if last.InvocationID != id || last.Live != tc.wantLive[i] {
					t.Fatalf("after %s: observation = %+v, want live %v", status, last, tc.wantLive[i])
				}
			}
		})
	}
}
