package cordon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

func (b *Backend) ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error) {
	if offset < 0 || maxBytes < 1 {
		return nil, fmt.Errorf("cordon: live transcript read of %d bytes at %d", maxBytes, offset)
	}
	l, err := b.existingRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	meta, err := readLaunchMeta(l, runID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if meta.Kind != kindWriter {
		return nil, fmt.Errorf("cordon: %s is a %s launch, not a writer's", runID, meta.Kind)
	}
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
