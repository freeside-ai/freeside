package main

import (
	"context"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
)

const mintHoldClockRecheck = time.Minute

var errMintHoldRecovery = errors.New("retrying the start once the installation janitor's mint hold ends")

type servingAttempt struct {
	daemon  *daemon
	serve   func() error
	retry   func()
	retryAt time.Time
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
		daemon: h,
		serve: func() error {
			return daemonshell.Serve(ctx, func() {
				stop()
				if !errors.Is(context.Cause(ctx), errMintHoldRecovery) {
					stopProcess()
				}
			}, h.Shell)
		},
		retry:   func() { cancelAttempt(errMintHoldRecovery) },
		retryAt: h.mintHoldRetryAt,
	}, nil
}

func serveRecoveringFromMintHolds(
	process context.Context, attempt servingAttempt, next func() (servingAttempt, error),
) error {
	var waited time.Time
	for {
		served := make(chan error, 1)
		serve := attempt.serve
		go func() { served <- serve() }()
		if !attempt.retryAt.After(waited) {
			return <-served
		}
		waited = attempt.retryAt
		if err, ended := awaitMintHoldEnd(attempt.retryAt, served); ended {
			return err
		}
		attempt.retry()
		if err := <-served; err != nil || process.Err() != nil {
			return err
		}
		var err error
		if attempt, err = next(); err != nil {
			return err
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
