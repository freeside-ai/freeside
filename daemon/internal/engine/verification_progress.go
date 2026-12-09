package engine

import (
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type VerificationStep struct {
	Ordinal   int
	StepCount int
	Argv      []string
	StartedAt time.Time
}

type VerificationProgress struct {
	mu    sync.Mutex
	steps map[domain.RunID]VerificationStep
}

func NewVerificationProgress() *VerificationProgress {
	return &VerificationProgress{steps: make(map[domain.RunID]VerificationStep)}
}

func (p *VerificationProgress) Current(id domain.RunID) (VerificationStep, bool) {
	if p == nil {
		return VerificationStep{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	step, ok := p.steps[id]
	step.Argv = slices.Clone(step.Argv)
	return step, ok
}

func (p *VerificationProgress) begin(id domain.RunID, now func() time.Time) (report func(verify.StepProgress), end func()) {
	if p == nil {
		return nil, func() {}
	}
	report = func(step verify.StepProgress) {
		started := now().UTC()
		p.mu.Lock()
		p.steps[id] = VerificationStep{
			Ordinal: step.Ordinal, StepCount: step.StepCount, Argv: slices.Clone(step.Argv), StartedAt: started,
		}
		p.mu.Unlock()
	}
	end = func() {
		p.mu.Lock()
		delete(p.steps, id)
		p.mu.Unlock()
	}
	return report, end
}
