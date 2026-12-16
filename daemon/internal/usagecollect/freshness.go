package usagecollect

import (
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type Freshness string

const (
	FreshnessFresh      Freshness = "fresh"
	FreshnessStaleReset Freshness = "stale_reset_passed"
	FreshnessStaleAge   Freshness = "stale_refresh_age"
)

var AllFreshness = []Freshness{FreshnessFresh, FreshnessStaleReset, FreshnessStaleAge}

func (f Freshness) valid() bool {
	switch f {
	case FreshnessFresh, FreshnessStaleReset, FreshnessStaleAge:
		return true
	default:
		return false
	}
}

type WindowFreshness struct {
	Window     string     `json:"window"`
	Freshness  Freshness  `json:"freshness"`
	ObservedAt time.Time  `json:"observed_at"`
	ResetsAt   *time.Time `json:"resets_at"`
}

func readingFreshness(reading domain.WindowReading, now time.Time, refreshAge time.Duration) Freshness {
	switch {
	case reading.ResetsAt != nil && !reading.ResetsAt.After(now):
		return FreshnessStaleReset
	case now.Sub(reading.ObservedAt) > refreshAge:
		return FreshnessStaleAge
	default:
		return FreshnessFresh
	}
}

func windowsFreshness(record domain.PoolUsageObservation, now time.Time, refreshAge time.Duration) []WindowFreshness {
	windows := make([]WindowFreshness, 0, len(record.Windows))
	for _, reading := range record.Windows {
		windows = append(windows, WindowFreshness{
			Window: reading.Window, Freshness: readingFreshness(reading, now, refreshAge),
			ObservedAt: reading.ObservedAt, ResetsAt: reading.ResetsAt,
		})
	}
	return windows
}

func readingsDueAt(record domain.PoolUsageObservation, refreshAge time.Duration) time.Time {
	var earliest time.Time
	for i, reading := range record.Windows {
		dueAt := reading.ObservedAt.Add(min(PeriodicReadAge, refreshAge))
		if reading.ResetsAt != nil && reading.ResetsAt.Before(dueAt) {
			dueAt = *reading.ResetsAt
		}
		if i == 0 || dueAt.Before(earliest) {
			earliest = dueAt
		}
	}
	return earliest
}
