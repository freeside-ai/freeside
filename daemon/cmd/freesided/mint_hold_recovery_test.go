package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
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
				err := serveRecovering(process, attempt(tc.steps[0]), recheckBackoff{}, func() (servingAttempt, error) {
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

func TestContainerCLIRecoveryBacksOffAcrossFlaps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		probes    []bool
		attempts  int
		stopAfter time.Duration
		want      []string
	}{
		{
			name:      "the CLI returns on the third check",
			probes:    []bool{false, false, true},
			attempts:  2,
			stopAfter: time.Hour,
			want:      []string{"probe 10s", "probe 30s", "probe 1m10s", "start 1m10s", "stop 1h0m0s"},
		},
		{
			name:      "a flapping path waits longer each time and never past the cap",
			probes:    []bool{true, true, true, true},
			attempts:  5,
			stopAfter: 3 * time.Minute,
			want: []string{
				"probe 10s", "start 10s", "probe 30s", "start 30s", "probe 1m10s", "start 1m10s",
				"probe 2m10s", "start 2m10s", "stop 3m0s",
			},
		},
		{
			name:      "a stop while waiting starts nothing",
			probes:    []bool{false},
			attempts:  1,
			stopAfter: 15 * time.Second,
			want:      []string{"probe 10s", "stop 15s"},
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
				probes := tc.probes
				attempt := func(missing bool) servingAttempt {
					ctx, cancel := context.WithCancel(process)
					attempt := servingAttempt{
						serve: func() error {
							<-ctx.Done()
							if process.Err() != nil {
								record("stop")
							}
							return nil
						},
						retry: cancel,
					}
					if missing {
						attempt.containerCLIBack = func(context.Context) bool {
							record("probe")
							back := probes[0]
							probes = probes[1:]
							return back
						}
					}
					return attempt
				}
				time.AfterFunc(tc.stopAfter, stopProcess)
				started := 1
				err := serveRecovering(process, attempt(true), recheckBackoff{next: 10 * time.Second, limit: time.Minute},
					func() (servingAttempt, error) {
						if started == tc.attempts {
							return servingAttempt{}, errors.New("started more often than the case allows")
						}
						record("start")
						started++
						return attempt(len(probes) != 0), nil
					})
				if err != nil {
					t.Fatalf("serve = %v", err)
				}
				if !slices.Equal(events, tc.want) {
					t.Fatalf("events = %q, want %q", events, tc.want)
				}
			})
		})
	}
}

func TestRecoveryRestartWaitsOutABriefDatabaseLockHolder(t *testing.T) {
	t.Parallel()
	busy := fmt.Errorf("acquire database daemon lock: %w", daemonlock.ErrAlreadyRunning)
	other := errors.New("open the store")
	for name, tc := range map[string]struct {
		errs      []error
		wantCalls int
		want      error
	}{
		"freed":     {errs: []error{busy, busy, busy}, wantCalls: 4},
		"held":      {errs: slices.Repeat([]error{busy}, restartLockTries+1), wantCalls: restartLockTries, want: busy},
		"other err": {errs: []error{other, busy}, wantCalls: 1, want: other},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				_, err := restartAttempt(t.Context(), func() (servingAttempt, error) {
					calls++
					if calls <= len(tc.errs) {
						return servingAttempt{}, tc.errs[calls-1]
					}
					return servingAttempt{}, nil
				})
				if !errors.Is(err, tc.want) || calls != tc.wantCalls {
					t.Fatalf("restart = %v after %d tries, want %v after %d", err, calls, tc.want, tc.wantCalls)
				}
			})
		})
	}
}
