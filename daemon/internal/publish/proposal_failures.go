package publish

import (
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type proposalFailures struct {
	mu      sync.Mutex
	listing map[domain.ProposalInstanceID]int
	since   map[domain.ProposalInstanceID]time.Time
}

func newProposalFailures() *proposalFailures {
	return &proposalFailures{
		listing: map[domain.ProposalInstanceID]int{},
		since:   map[domain.ProposalInstanceID]time.Time{},
	}
}

func (p *proposalFailures) listingFailed(id domain.ProposalInstanceID) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.listing[id]++
	return p.listing[id]
}

func (p *proposalFailures) listingSettled(id domain.ProposalInstanceID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.listing, id)
}

func (p *proposalFailures) failing(id domain.ProposalInstanceID, now time.Time) (since time.Time, failing bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	since, failing = p.since[id]
	if !failing {
		p.since[id] = now
	}
	return since, failing
}

func (p *proposalFailures) passed(id domain.ProposalInstanceID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.since, id)
}
