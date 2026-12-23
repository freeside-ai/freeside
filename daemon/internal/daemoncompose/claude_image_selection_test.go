package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

var errProofFixture = errors.New("the egress probe failed")

func testAdapterProofOverran() error {
	return fmt.Errorf("adapter proof ran out its budget on every subscription it ran on: %w",
		&adapterProofOverranError{elapsed: adapterProofBudget, err: errors.New("container start: signal: killed")})
}

func TestConformanceFollowerRetriesAnOverranAdapterProof(t *testing.T) {
	t.Parallel()
	type proofRuns struct {
		mu          sync.Mutex
		start       time.Time
		ran         []time.Duration
		results     []error
		afterProofs int
	}
	compose := func(t *testing.T, r *proofRuns) *conformanceFollower {
		r.start = time.Now()
		follower := newConformanceFollower(followerConfig{
			Logger: slog.New(slog.DiscardHandler),
			ProveHeld: func(context.Context) (bool, error) {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.ran = append(r.ran, time.Since(r.start))
				if len(r.results) == 0 {
					return true, testAdapterProofOverran()
				}
				result := r.results[0]
				r.results = r.results[1:]
				return true, result
			},
			AfterProof: func(context.Context) {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.afterProofs++
			},
		})
		t.Cleanup(func() { _ = follower.Close(context.Background()) })
		return follower
	}
	schedule := func(t *testing.T, follower *conformanceFollower) {
		t.Helper()
		if err := follower.runScheduled(t.Context()); err != nil {
			t.Fatalf("scheduled round = %v, want a proof that didn't finish not to fail it", err)
		}
	}
	for name, tc := range map[string]struct {
		results         []error
		drive           func(*testing.T, *conformanceFollower)
		wantRan         []time.Duration
		wantAfterProofs int
	}{
		"an overrun backs off and stops at the bound": {
			drive:   func(_ *testing.T, f *conformanceFollower) { f.retryAdapterProof() },
			wantRan: []time.Duration{5 * time.Minute, 15 * time.Minute, 35 * time.Minute},
		},
		"a retry that passes ends the series": {
			results:         []error{testAdapterProofOverran(), nil},
			drive:           func(_ *testing.T, f *conformanceFollower) { f.retryAdapterProof() },
			wantRan:         []time.Duration{5 * time.Minute, 15 * time.Minute},
			wantAfterProofs: 1,
		},
		"a retry that fails on its merits ends the series": {
			results:         []error{errProofFixture},
			drive:           func(_ *testing.T, f *conformanceFollower) { f.retryAdapterProof() },
			wantRan:         []time.Duration{5 * time.Minute},
			wantAfterProofs: 1,
		},
		"a scheduled overrun starts a series": {
			results:         []error{testAdapterProofOverran(), nil},
			drive:           schedule,
			wantRan:         []time.Duration{0, 5 * time.Minute},
			wantAfterProofs: 2,
		},
		"a scheduled pass overtakes a waiting retry": {
			results: []error{nil},
			drive: func(t *testing.T, f *conformanceFollower) {
				f.retryAdapterProof()
				schedule(t, f)
			},
			wantRan:         []time.Duration{0},
			wantAfterProofs: 1,
		},
		"a scheduled pass after a spent series starts its own": {
			drive: func(t *testing.T, f *conformanceFollower) {
				f.retryAdapterProof()
				time.Sleep(time.Hour)
				schedule(t, f)
			},
			wantRan: []time.Duration{
				5 * time.Minute, 15 * time.Minute, 35 * time.Minute,
				time.Hour, time.Hour + 5*time.Minute, time.Hour + 15*time.Minute, time.Hour + 35*time.Minute,
			},
			wantAfterProofs: 1,
		},
		"Close stops a waiting retry": {
			drive: func(t *testing.T, f *conformanceFollower) {
				f.retryAdapterProof()
				if err := f.Close(t.Context()); err != nil {
					t.Fatalf("Close = %v, want the waiting retry stopped", err)
				}
				f.retryAdapterProof()
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := &proofRuns{results: tc.results}
				tc.drive(t, compose(t, r))
				time.Sleep(24 * time.Hour)
				r.mu.Lock()
				defer r.mu.Unlock()
				if !slices.Equal(r.ran, tc.wantRan) || r.afterProofs != tc.wantAfterProofs {
					t.Fatalf("proofs ran at %v with %d AfterProof calls, want %v and %d",
						r.ran, r.afterProofs, tc.wantRan, tc.wantAfterProofs)
				}
			})
		})
	}
}
