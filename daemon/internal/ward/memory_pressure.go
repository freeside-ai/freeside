package ward

import (
	"context"
	"log/slog"
	"time"
)

const (
	memoryPressureSampleInterval = 30 * time.Second
	memoryPressureNoticeWindow   = 5 * time.Minute
	MemoryPressureEndWindow      = 10 * time.Minute
	memoryPressureRereadMultiple = 4
	writerEndOutputCap           = 4 << 10
)

type MemoryPressure struct {
	Size               ContainerSize
	ReadBytesPerMinute uint64
	Held               time.Duration
}

type memorySample struct {
	at    time.Time
	reads uint64
}

type cpuSample struct {
	at   time.Time
	usec uint64
}

type thrashWatch struct {
	rt     Runtime
	id     string
	size   ContainerSize
	now    func() time.Time
	logger *slog.Logger
	runID  string

	lastPoll        time.Time
	baseline        *memorySample
	cpu             *cpuSample
	pressureSince   time.Time
	pressured       bool
	lastRate        uint64
	ended           bool
	endedRate       uint64
	readErrorLogged bool
	endErrorLogged  bool
}

func newThrashWatch(rt Runtime, cfg Config, hs HandoffSpec, id string) *thrashWatch {
	return &thrashWatch{
		rt: rt, id: id, size: hs.Size, now: cfg.Now, logger: cfg.Logger, runID: hs.RunID,
		lastPoll: cfg.Now(),
	}
}

func (w *thrashWatch) poll(ctx context.Context) *MemoryPressure {
	if w == nil || w.ended {
		return nil
	}
	now := w.now()
	if now.Sub(w.lastPoll) < memoryPressureSampleInterval {
		return w.pressure(now)
	}
	w.lastPoll = now
	w.observe(ctx, now)
	if w.pressured && now.Sub(w.pressureSince) >= MemoryPressureEndWindow {
		w.end(ctx, now)
		return nil
	}
	return w.pressure(now)
}

func (w *thrashWatch) pressure(now time.Time) *MemoryPressure {
	if !w.pressured {
		return nil
	}
	held := now.Sub(w.pressureSince)
	if held < memoryPressureNoticeWindow {
		return nil
	}
	return &MemoryPressure{Size: w.size, ReadBytesPerMinute: w.lastRate, Held: held}
}

func (w *thrashWatch) observe(ctx context.Context, now time.Time) {
	stats, err := w.rt.Stats(ctx, w.id)
	if err != nil {
		w.reset(nil)
		if !w.readErrorLogged && w.logger != nil {
			w.logger.Warn("ward memory pressure read failed", "run", w.runID, "error", err.Error())
			w.readErrorLogged = true
		}
		return
	}
	if stats.CPUUsageObserved {
		w.cpu = &cpuSample{at: now, usec: stats.CPUUsageUsec}
	}
	if w.size.MemoryMiB <= 0 || !stats.MemoryUsageObserved || !stats.MemoryLimitObserved || !stats.BlockReadObserved {
		w.reset(nil)
		return
	}
	declared := uint64(w.size.MemoryMiB) << 20
	if stats.MemoryLimitBytes != declared {
		w.reset(nil)
		return
	}
	current := &memorySample{at: now, reads: stats.BlockReadBytes}
	previous := w.baseline
	if previous == nil || current.reads < previous.reads || !now.After(previous.at) {
		w.reset(current)
		return
	}
	rate := readsPerMinute(current.reads-previous.reads, now.Sub(previous.at))
	atLimit := stats.MemoryUsageBytes >= declared-declared/10
	if !atLimit || rate < memoryPressureRereadMultiple*declared {
		w.reset(current)
		return
	}
	if !w.pressured {
		w.pressured, w.pressureSince = true, previous.at
	}
	w.baseline, w.lastRate = current, rate
}

func readsPerMinute(bytes uint64, elapsed time.Duration) uint64 {
	return uint64(float64(bytes) / elapsed.Minutes())
}

func (w *thrashWatch) reset(baseline *memorySample) {
	w.baseline, w.pressured, w.pressureSince, w.lastRate = baseline, false, time.Time{}, 0
}

func (w *thrashWatch) end(ctx context.Context, now time.Time) {
	_, err := w.rt.ExecRead(ctx, w.id, writerEndCommand(), writerEndOutputCap)
	if err != nil {
		if !w.endErrorLogged && w.logger != nil {
			w.logger.Warn("ward could not end a writer under memory pressure", "run", w.runID, "error", err.Error())
			w.endErrorLogged = true
		}
		return
	}
	w.ended, w.endedRate = true, w.lastRate
	if w.logger != nil {
		w.logger.Warn("ward ended a writer under memory pressure",
			"run", w.runID, "memory_mib", w.size.MemoryMiB,
			"read_bytes_per_minute", w.lastRate, "held", now.Sub(w.pressureSince).String())
	}
}

func (w *thrashWatch) latestCPU() *cpuSample {
	if w == nil || w.ended {
		return nil
	}
	return w.cpu
}

func (w *thrashWatch) endedWriter() (bool, uint64) {
	if w == nil {
		return false, 0
	}
	return w.ended, w.endedRate
}

const killAgentProcessesScript = `n=0; for s in /proc/[0-9]*/status; do p=${s#/proc/}; p=${p%/status}; ` +
	`[ "$p" = "$$" ] && continue; { while read -r k v _; do if [ "$k" = Uid: ]; then ` +
	`[ "$v" = ` + WriterAgentUID + ` ] && kill -KILL "$p" && n=$((n+1)); break; fi; done < "$s"; } 2>/dev/null; done; ` +
	`kill -KILL -1 2>/dev/null; [ "$n" -gt 0 ]`

func writerEndCommand() []string {
	return []string{
		"setpriv", "--reuid=" + WriterAgentUID, "--regid=" + WriterAgentGID, "--clear-groups",
		"/bin/sh", "-c", killAgentProcessesScript,
	}
}
