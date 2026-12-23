package daemoncompose

import "time"

const (
	DefaultWriterStopTimeout = 10 * time.Minute
	DefaultStallInterval     = 5 * time.Minute
	MemoryPressureEndWindow  = 10 * time.Minute

	attemptOverhead = 50 * time.Minute
)

func attemptBudget(writerStopTimeout time.Duration) time.Duration {
	if writerStopTimeout == 0 {
		writerStopTimeout = DefaultWriterStopTimeout
	}
	return writerStopTimeout + attemptOverhead
}
