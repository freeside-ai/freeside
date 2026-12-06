package daemoncompose

import (
	"context"
	"errors"
	"testing"
)

type recordingSessionCloser struct {
	calls int
	err   error
}

func (c *recordingSessionCloser) Close(context.Context) error {
	c.calls++
	return c.err
}

func TestStartupSessionCleanupTransfersOnlyAfterSuccess(t *testing.T) {
	t.Parallel()
	closeErr := errors.New("session close failed")
	failed := &recordingSessionCloser{err: closeErr}
	stopped := 0
	stop := func() { stopped++ }
	if err := closeStartupSessions(false, failed, stop); !errors.Is(err, closeErr) {
		t.Fatalf("failed-start cleanup = %v, want %v", err, closeErr)
	}
	if failed.calls != 1 {
		t.Fatalf("failed-start close calls = %d, want 1", failed.calls)
	}
	if stopped != 1 {
		t.Fatalf("failed-start signal restore calls = %d, want 1", stopped)
	}

	succeeded := &recordingSessionCloser{}
	if err := closeStartupSessions(true, succeeded, stop); err != nil {
		t.Fatalf("successful-start cleanup = %v", err)
	}
	if succeeded.calls != 0 {
		t.Fatalf("successful-start close calls = %d, want daemon ownership", succeeded.calls)
	}
	if stopped != 1 {
		t.Fatalf("successful-start signal restore calls = %d, want no additional restore", stopped)
	}

	if err := closeStartupSessions(false, nil, stop); err != nil {
		t.Fatalf("failed-start with no closer = %v", err)
	}
	if stopped != 1 {
		t.Fatalf("no-closer signal restore calls = %d, want no restore", stopped)
	}
}
