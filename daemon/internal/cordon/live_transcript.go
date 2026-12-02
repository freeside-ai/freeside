package cordon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// ReadLiveTranscript returns up to maxBytes of runID's ctl/transcript from
// byte offset, for the daemon's live view of a running writer (#3709). The
// bytes are the agent's stdout as its supervisor wrote it, untrusted and
// unscanned: the daemon's tailer scans them before any leave the daemon.
//
// Tier A: it reads a file beside a credential-bearing run. It reads only
// the run's fixed ctl/transcript, which sits outside RUN_ROOT, so the
// launch never sees the read; it refuses a symlink or anything but a
// regular file there, and a check's or probe's run, since only a writer's
// transcript is a live view. It touches no record and signals nothing.
//
// A run whose request or transcript doesn't exist yet returns no bytes, so
// a read that arrives before the supervisor starts reads as nothing new. A
// run with no directory returns ErrNoRun. It doesn't check the writer is
// still running: an ended run's transcript reads the same. The caller
// bounds when it reads, as the stage driver's tailer does by existing only
// while the launch runs.
func (b *Backend) ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error) {
	if offset < 0 || maxBytes < 1 {
		return nil, fmt.Errorf("cordon: live transcript read of %d bytes at %d", maxBytes, offset)
	}
	l, err := b.existingRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	kind, err := readRequestKind(l, runID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if kind != kindWriter {
		return nil, fmt.Errorf("cordon: %s is a %s launch, not a writer's", runID, kind)
	}
	// O_NONBLOCK keeps a FIFO planted there from blocking the open; the
	// type check below refuses it.
	f, err := os.OpenFile(l.transcript, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cordon: open the live transcript: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("cordon: inspect the live transcript: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("cordon: the live transcript of %s is not a regular file", runID)
	}
	buf := make([]byte, min(int64(maxBytes), max(0, info.Size()-offset)))
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("cordon: read the live transcript: %w", err)
	}
	return buf[:n], nil
}
