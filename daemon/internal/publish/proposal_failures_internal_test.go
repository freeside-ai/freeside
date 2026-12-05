package publish

import (
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestProposalFailuresCountsConcurrentListingFailuresExactly(t *testing.T) {
	t.Parallel()
	failures := newProposalFailures()
	const goroutines, each = 16, 20000
	start := make(chan struct{})
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			id := domain.ProposalInstanceID("proposal-" + string(rune('a'+g%2)))
			for range each {
				failures.listingFailed(id)
			}
		}()
	}
	close(start)
	wg.Wait()
	for _, id := range []domain.ProposalInstanceID{"proposal-a", "proposal-b"} {
		if got := failures.listingFailed(id); got != goroutines/2*each+1 {
			t.Errorf("%s count = %d, want %d", id, got, goroutines/2*each+1)
		}
	}
}

func TestProposalFailuresKeepsTheStartOfARunOfFailedPasses(t *testing.T) {
	t.Parallel()
	failures := newProposalFailures()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, failing := failures.failing("p", start); failing {
		t.Fatal("a first failure reported a run already failing")
	}
	since, failing := failures.failing("p", start.Add(time.Hour))
	if !failing || !since.Equal(start) {
		t.Fatalf("second failure = %v, %t; want the run's start %v", since, failing, start)
	}
	if since, _ := failures.failing("p", start.Add(90*time.Minute)); !since.Equal(start) {
		t.Fatalf("third failure moved the run's start to %v", since)
	}
	failures.passed("p")
	if _, failing := failures.failing("p", start.Add(2*time.Hour)); failing {
		t.Fatal("a pass did not end the run of failed passes")
	}
}
