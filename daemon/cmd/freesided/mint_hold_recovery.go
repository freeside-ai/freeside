package main

import (
	"context"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
)

const mintHoldClockRecheck = time.Minute

type servingAttempt struct {
	ctx              context.Context
	daemon           *daemon
	serve            func() error
	retry            func()
	retryAt          time.Time
	containerCLIBack func(context.Context) bool
}

func startServingAttempt(process context.Context, stopProcess func(), cfg config) (servingAttempt, error) {
	var cancel context.CancelCauseFunc
	h, ctx, stop, err := runWithDriverlessRetry(func() (context.Context, func()) {
		var ctx context.Context
		ctx, cancel = context.WithCancelCause(process)
		return ctx, func() { cancel(nil) }
	}, cfg)
	if err != nil {
		stop()
		return servingAttempt{}, err
	}
	cancelAttempt := cancel
	return servingAttempt{
		ctx:    ctx,
		daemon: h,
		serve: func() error {
			return daemonshell.Serve(ctx, func() {
				stop()
				if !errors.Is(context.Cause(ctx), daemonshell.ErrStartRecovery) {
					stopProcess()
				}
			}, h.Shell)
		},
		retry:            func() { cancelAttempt(daemonshell.ErrStartRecovery) },
		retryAt:          h.mintHoldRetryAt,
		containerCLIBack: containerCLIProbe(h, cfg.Logger),
	}, nil
}

func serveRecovering(
	process context.Context, attempt servingAttempt, backoff recheckBackoff, next func() (servingAttempt, error),
) error {
	var waited time.Time
	for {
		served := make(chan error, 1)
		serve := attempt.serve
		go func() { served <- serve() }()
		var (
			err   error
			ended bool
		)
		switch {
		case attempt.daemon != nil && attempt.daemon.CrashLoopResume != nil:
			select {
			case err := <-served:
				return err
			case <-attempt.daemon.CrashLoopResume:
			}
		case attempt.containerCLIBack != nil:
			err, ended = awaitContainerCLI(process, attempt.containerCLIBack, &backoff, served)
		case attempt.retryAt.After(waited):
			waited = attempt.retryAt
			err, ended = awaitMintHoldEnd(attempt.retryAt, served)
		default:
			return <-served
		}
		if ended {
			return err
		}
		attempt.retry()
		if err := <-served; err != nil || process.Err() != nil {
			return err
		}
		if attempt, err = restartAttempt(process, next); err != nil {
			return err
		}
	}
}

const (
	restartLockTries = 50
	restartLockWait  = 100 * time.Millisecond
)

func restartAttempt(process context.Context, next func() (servingAttempt, error)) (servingAttempt, error) {
	for tries := 1; ; tries++ {
		attempt, err := next()
		if !errors.Is(err, daemonlock.ErrAlreadyRunning) || tries == restartLockTries {
			return attempt, err
		}
		select {
		case <-process.Done():
			return attempt, err
		case <-time.After(restartLockWait):
		}
	}
}

func awaitMintHoldEnd(at time.Time, served <-chan error) (error, bool) {
	for {
		timer := time.NewTimer(min(time.Until(at), mintHoldClockRecheck))
		select {
		case err := <-served:
			timer.Stop()
			return err, true
		case <-timer.C:
		}
		if !time.Now().Before(at) {
			return nil, false
		}
	}
}
