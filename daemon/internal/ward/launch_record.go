package ward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

var ErrMemoryLimit = errors.New("container killed at its memory limit")

type MemoryLimitError struct {
	Class LaunchClass
	Size  ContainerSize
	Cause error
}

func (e *MemoryLimitError) Error() string {
	return fmt.Sprintf("%s container killed at its memory limit (%s): %v", e.Class, e.Size, e.Cause)
}

func (e *MemoryLimitError) Is(target error) bool { return target == ErrMemoryLimit }

func (e *MemoryLimitError) Unwrap() error { return e.Cause }

const memoryLimitKillMarker = "oom-kill:constraint=CONSTRAINT_MEMCG"

func bootLogReportsMemoryLimitKill(log []byte, id string) bool {
	want := "oom_memcg=/container/" + id
	for line := range bytes.Lines(log) {
		_, report, found := bytes.Cut(line, []byte(memoryLimitKillMarker))
		if !found {
			continue
		}
		for field := range strings.SplitSeq(strings.TrimSpace(string(report)), ",") {
			if field == want {
				return true
			}
		}
	}
	return false
}

const bootLogReadTimeout = 30 * time.Second

var errBootLogNotRead = errors.New("boot log not read: the container did not reach a clean stop")

func (b runtimeOps) memoryLimitKilled(ctx context.Context, id string) launchObservation {
	log, err := b.rt.BootLog(ctx, id)
	if err != nil {
		return launchObservation{bootLogErr: fmt.Errorf("read boot log of %q: %w", id, err)}
	}
	return launchObservation{memoryLimitKill: bootLogReportsMemoryLimitKill(log, id)}
}

func (b runtimeOps) helperStopped(ctx context.Context, class LaunchClass, size ContainerSize, id string) error {
	if !b.memoryLimitKilled(ctx, id).memoryLimitKill {
		return nil
	}
	return &MemoryLimitError{Class: class, Size: size, Cause: fmt.Errorf("helper %s", id)}
}

type LaunchEnd string

const (
	LaunchSucceeded   LaunchEnd = "succeeded"
	LaunchFailed      LaunchEnd = "failed"
	LaunchMemoryLimit LaunchEnd = "memory_limit"
	LaunchCanceled    LaunchEnd = "canceled"
)

var AllLaunchEnds = []LaunchEnd{LaunchSucceeded, LaunchFailed, LaunchMemoryLimit, LaunchCanceled}

func (e LaunchEnd) valid() bool {
	switch e {
	case LaunchSucceeded, LaunchFailed, LaunchMemoryLimit, LaunchCanceled:
		return true
	default:
		return false
	}
}

func launchEndFor(err error) LaunchEnd {
	switch {
	case err == nil:
		return LaunchSucceeded
	case errors.Is(err, ErrMemoryLimit):
		return LaunchMemoryLimit
	case errors.Is(err, ErrHandoffCanceled), errors.Is(err, context.Canceled):
		return LaunchCanceled
	default:
		return LaunchFailed
	}
}

type launchObservation struct {
	memoryLimitKill          bool
	thrashReadBytesPerMinute uint64
	bootLogErr               error
}

func (o launchObservation) nameFailure(class LaunchClass, size ContainerSize, err error) error {
	if err == nil || !o.memoryLimitKill {
		return err
	}
	return &MemoryLimitError{Class: class, Size: size, Cause: err}
}

func recordLaunch(
	logger *slog.Logger, runID string, class LaunchClass, size ContainerSize,
	err error, observed launchObservation,
) {
	if logger == nil {
		return
	}
	attrs := []any{
		"run", runID, "class", string(class),
		"cpus", size.CPUs, "memory_mib", size.MemoryMiB,
		"ended", string(launchEndFor(err)),
		"memory_limit_kill", observed.memoryLimitKill,
	}
	if observed.thrashReadBytesPerMinute > 0 {
		attrs = append(attrs, "thrash_read_bytes_per_minute", observed.thrashReadBytesPerMinute)
	}
	if observed.bootLogErr != nil {
		attrs = append(attrs, "boot_log_error", observed.bootLogErr.Error())
	}
	logger.Info("ward launch", attrs...)
}
