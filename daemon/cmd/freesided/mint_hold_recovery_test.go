package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

type recoveryStep struct {
	retryAt  time.Duration
	closeErr error
}

func TestMintHoldRecoveryRetriesOnceEachHoldEnds(t *testing.T) {
	t.Parallel()
	closeFailed := errors.New("store close failed")
	for _, tc := range []struct {
		name      string
		steps     []recoveryStep
		stopAfter time.Duration
		want      []string
		wantErr   error
	}{
		{
			name:      "the hold ends and the start runs",
			steps:     []recoveryStep{{retryAt: 69 * time.Minute}, {}},
			stopAfter: 2 * time.Hour,
			want:      []string{"retry 1h9m0s", "start 1h9m0s", "stop 2h0m0s"},
		},
		{
			name:      "a later hold waits again",
			steps:     []recoveryStep{{retryAt: 69 * time.Minute}, {retryAt: 140 * time.Minute}, {}},
			stopAfter: 3 * time.Hour,
			want: []string{
				"retry 1h9m0s", "start 1h9m0s", "retry 2h20m0s", "start 2h20m0s", "stop 3h0m0s",
			},
		},
		{
			name:      "the same deadline again does not loop",
			steps:     []recoveryStep{{retryAt: 69 * time.Minute}, {retryAt: 69 * time.Minute}},
			stopAfter: 2 * time.Hour,
			want:      []string{"retry 1h9m0s", "start 1h9m0s", "stop 2h0m0s"},
		},
		{
			name:      "a stop while waiting cancels the retry",
			steps:     []recoveryStep{{retryAt: 69 * time.Minute}},
			stopAfter: 30 * time.Minute,
			want:      []string{"stop 30m0s"},
		},
		{
			name:      "another failure never retries",
			steps:     []recoveryStep{{}},
			stopAfter: 3 * time.Hour,
			want:      []string{"stop 3h0m0s"},
		},
		{
			name:    "a close failure ends serving",
			steps:   []recoveryStep{{retryAt: 69 * time.Minute, closeErr: closeFailed}, {}},
			want:    []string{"retry 1h9m0s"},
			wantErr: closeFailed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				process, stopProcess := context.WithCancel(t.Context())
				defer stopProcess()
				var events []string
				record := func(event string) {
					events = append(events, fmt.Sprintf("%s %s", event, time.Since(start)))
				}
				attempt := func(step recoveryStep) servingAttempt {
					ctx, cancel := context.WithCancel(process)
					var retryAt time.Time
					if step.retryAt != 0 {
						retryAt = start.Add(step.retryAt)
					}
					return servingAttempt{
						serve: func() error {
							<-ctx.Done()
							if process.Err() != nil {
								record("stop")
							}
							return step.closeErr
						},
						retry:   func() { record("retry"); cancel() },
						retryAt: retryAt,
					}
				}
				if tc.stopAfter != 0 {
					time.AfterFunc(tc.stopAfter, stopProcess)
				}
				next := 1
				err := serveRecoveringFromMintHolds(process, attempt(tc.steps[0]), func() (servingAttempt, error) {
					if next == len(tc.steps) {
						return servingAttempt{}, errors.New("started more often than the steps allow")
					}
					record("start")
					next++
					return attempt(tc.steps[next-1]), nil
				})
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("serve = %v, want %v", err, tc.wantErr)
				}
				if !slices.Equal(events, tc.want) {
					t.Fatalf("events = %q, want %q", events, tc.want)
				}
			})
		})
	}
}
