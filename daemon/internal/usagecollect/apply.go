package usagecollect

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func applyCollection(
	record domain.PoolUsageObservation, result runnerio.UsageCollection, callErr error, at time.Time,
) domain.PoolUsageObservation {
	answer, detail := result.Availability, result.Detail
	switch {
	case callErr != nil:
		answer, detail = domain.AvailabilityFailed, callErr.Error()
	case !slices.Contains(domain.AllAvailabilityAnswers, answer):
		answer, detail = domain.AvailabilityFailed, fmt.Sprintf("collector returned availability %q", answer)
	}
	var status domain.CollectionAttemptStatus
	switch answer {
	case domain.AvailabilitySupported:
		status = domain.CollectionAttemptSucceeded
		record.Plan = result.Plan
		record.Windows = slices.SortedFunc(slices.Values(result.Windows), func(left, right domain.WindowReading) int {
			return cmp.Compare(left.Window, right.Window)
		})
		record.ModelWindows = slices.SortedFunc(slices.Values(result.ModelWindows), func(left, right domain.ModelWindow) int {
			return cmp.Or(cmp.Compare(left.RouteModelID, right.RouteModelID), cmp.Compare(left.Window, right.Window))
		})
	case domain.AvailabilityUnsupported:
		status = domain.CollectionAttemptUnsupported
		record.Windows = nil
	case domain.AvailabilityFailed:
		status = domain.CollectionAttemptFailed
	}
	record.LastAttempt = &domain.CollectionAttempt{Status: status, At: at, Detail: boundedDetail(detail)}
	record.Enrollments = withAvailability(record.Enrollments, domain.EnrollmentAvailability{
		EnrollmentID: record.Collector, Answer: answer, ObservedAt: at,
	})
	return record
}

const maxCollectionDetailBytes = 512

const collectionDetailHeadBytes = 128

const collectionDetailMarker = " … "

func boundedDetail(detail string) string {
	if len(detail) <= maxCollectionDetailBytes {
		return detail
	}
	head := collectionDetailHeadBytes
	for head > 0 && continuationByte(detail[head]) {
		head--
	}
	tail := len(detail) - (maxCollectionDetailBytes - collectionDetailHeadBytes - len(collectionDetailMarker))
	for tail < len(detail) && continuationByte(detail[tail]) {
		tail++
	}
	return detail[:head] + collectionDetailMarker + detail[tail:]
}

func continuationByte(b byte) bool {
	return b&0xC0 == 0x80
}

func withAvailability(
	entries []domain.EnrollmentAvailability, entry domain.EnrollmentAvailability,
) []domain.EnrollmentAvailability {
	entries = slices.DeleteFunc(slices.Clone(entries), func(held domain.EnrollmentAvailability) bool {
		return held.EnrollmentID == entry.EnrollmentID
	})
	entries = append(entries, entry)
	slices.SortFunc(entries, func(left, right domain.EnrollmentAvailability) int {
		return cmp.Compare(left.EnrollmentID, right.EnrollmentID)
	})
	return entries
}

func applyPartial(
	record domain.PoolUsageObservation, reading domain.WindowReading, harness domain.HarnessClientKind,
) (domain.PoolUsageObservation, bool) {
	if reading.EnrollmentID != record.Collector || record.LastAttempt == nil ||
		record.LastAttempt.Status != domain.CollectionAttemptSucceeded {
		return record, false
	}
	if harness == domain.HarnessClientCodexCLI {
		idx := slices.IndexFunc(record.Windows, func(held domain.WindowReading) bool {
			return held.Window == reading.Window && held.EnrollmentID == reading.EnrollmentID && held.Generation == reading.Generation
		})
		if idx < 0 {
			return record, false
		}
		prior := record.Windows[idx]
		if reading.Length == nil {
			reading.Length = prior.Length
		}
		if reading.ResetsAt == nil && prior.ResetsAt != nil && prior.ResetsAt.After(reading.ObservedAt) {
			reading.ResetsAt = prior.ResetsAt
		}
		if active, ok := record.ExhaustedWindowMark(reading.Window, reading.ObservedAt); ok && reading.Status == domain.WindowStatusAllowed {
			reading.Status = domain.WindowStatusExhausted
			reading.ResetsAt = active.ResetsAt
		}
	}
	windows := slices.DeleteFunc(slices.Clone(record.Windows), func(held domain.WindowReading) bool {
		return held.Window == reading.Window
	})
	windows = append(windows, reading)
	slices.SortFunc(windows, func(left, right domain.WindowReading) int {
		return cmp.Compare(left.Window, right.Window)
	})
	record.Windows = windows
	return record, true
}

func reassigned(record domain.PoolUsageObservation, collector domain.ClientEnrollmentID) domain.PoolUsageObservation {
	record.Collector = collector
	record.Plan = nil
	record.LastAttempt = nil
	record.ModelWindows = nil
	record.Windows = nil
	return record
}

func nextReset(record domain.PoolUsageObservation, now time.Time) (time.Time, bool) {
	var resets []time.Time
	for _, reading := range record.Windows {
		if reading.ResetsAt != nil && reading.ResetsAt.After(now) {
			resets = append(resets, *reading.ResetsAt)
		}
	}
	for _, mark := range record.RefusalMarks {
		if mark.ResetsAt != nil && mark.ResetsAt.After(now) {
			resets = append(resets, *mark.ResetsAt)
		}
	}
	if len(resets) == 0 {
		return time.Time{}, false
	}
	return slices.MinFunc(resets, time.Time.Compare), true
}

func resetMissed(record domain.PoolUsageObservation, now time.Time) bool {
	for _, reading := range record.Windows {
		if reading.ResetsAt != nil && !reading.ResetsAt.After(now) && reading.ObservedAt.Before(*reading.ResetsAt) {
			return true
		}
	}
	last := record.LastAttempt
	for _, mark := range record.RefusalMarks {
		if mark.ResetsAt != nil && !mark.ResetsAt.After(now) &&
			(last == nil || last.At.Before(*mark.ResetsAt) || last.Status == domain.CollectionAttemptFailed) {
			return true
		}
	}
	return false
}
