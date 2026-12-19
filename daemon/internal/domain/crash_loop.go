package domain

import "time"

const (
	CrashLoopStartCount = 3
	CrashLoopWindow     = 10 * time.Minute
	CrashLoopCode       = "daemon_crash_loop"
)

type DaemonStart struct {
	StartedAt      time.Time
	StoppedCleanly bool
}

func CrashLoop(newestFirst []DaemonStart) bool {
	if len(newestFirst) < CrashLoopStartCount {
		return false
	}
	first, last := newestFirst[0].StartedAt, newestFirst[0].StartedAt
	for _, start := range newestFirst[1:CrashLoopStartCount] {
		if start.StoppedCleanly {
			return false
		}
		if start.StartedAt.Before(first) {
			first = start.StartedAt
		}
		if start.StartedAt.After(last) {
			last = start.StartedAt
		}
	}
	return last.Sub(first) <= CrashLoopWindow
}
