package credential

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type ClaudeUsageCollector struct {
	mu   sync.Mutex
	held map[domain.ClientEnrollmentID]heldClaudeUsage
}

type heldClaudeUsage struct {
	generation int
	capture    exec.ClaudeUsageCapture
}

var claudeUsageWindowLengths = map[string]time.Duration{
	"five_hour":       5 * time.Hour,
	"seven_day":       7 * 24 * time.Hour,
	claudeFableWindow: 7 * 24 * time.Hour,
}

const claudeFableWindow = "seven_day_overage_included"

var claudeFableRouteModelIDs = []string{"claude-fable-5", "claude-fable-5-1", "claude-fable-5-2", "fable"}

func NewClaudeUsageCollector() *ClaudeUsageCollector {
	return &ClaudeUsageCollector{held: map[domain.ClientEnrollmentID]heldClaudeUsage{}}
}

func (c *ClaudeUsageCollector) Record(
	enrollment domain.ClientEnrollmentID, generation int, capture exec.ClaudeUsageCapture,
) bool {
	if enrollment == "" || generation < 1 || len(capture.Windows) == 0 || capture.Validate() != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if held, ok := c.held[enrollment]; ok {
		if held.generation > generation ||
			(held.generation == generation && !capture.ObservedAt.After(held.capture.ObservedAt)) {
			return false
		}
	}
	c.held[enrollment] = heldClaudeUsage{generation: generation, capture: capture}
	return true
}

func (c *ClaudeUsageCollector) CollectUsage(_ context.Context, request runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
	c.mu.Lock()
	held, ok := c.held[request.Enrollment.ID]
	c.mu.Unlock()
	if !ok || held.generation != request.Generation {
		return runnerio.UsageCollection{}, fmt.Errorf(
			"no writer turn has reported usage under enrollment %s generation %d since the daemon started",
			request.Enrollment.ID, request.Generation)
	}
	return claudeUsageCollection(held.capture, request.Enrollment.ID, request.Generation)
}

func claudeUsageCollection(
	capture exec.ClaudeUsageCapture, enrollment domain.ClientEnrollmentID, generation int,
) (runnerio.UsageCollection, error) {
	readings := map[string]*domain.WindowReading{}
	reading := func(window string) *domain.WindowReading {
		if held := readings[window]; held != nil {
			return held
		}
		length := claudeUsageWindowLengths[window]
		held := &domain.WindowReading{
			Window: window, EnrollmentID: enrollment, Generation: generation,
			Status: domain.WindowStatusAllowed, Length: &length, ObservedAt: capture.ObservedAt,
		}
		readings[window] = held
		return held
	}
	var unknownWindows, ignoredEvents []string
	for _, window := range capture.Windows {
		if _, known := claudeUsageWindowLengths[window.Window]; !known {
			unknownWindows = append(unknownWindows, window.Window)
			continue
		}
		held := reading(window.Window)
		used := window.UsedPercent
		held.UsedPercent = &used
		held.ResetsAt = cloneTime(window.ResetsAt)
	}
	for _, event := range capture.Events {
		if _, known := claudeUsageWindowLengths[event.Window]; !known {
			unknownWindows = append(unknownWindows, event.Window)
			continue
		}
		status, known := claudeEventStatus(event.Status)
		if !known {
			ignoredEvents = append(ignoredEvents, event.Window+" status "+event.Status)
			continue
		}
		held := reading(event.Window)
		held.Status = status
		if event.ResetsAt != nil {
			held.ResetsAt = cloneTime(event.ResetsAt)
		}
	}
	slices.Sort(unknownWindows)
	unknownWindows = slices.Compact(unknownWindows)
	var notes []string
	if len(unknownWindows) > 0 {
		notes = append(notes, "left out unknown windows "+strings.Join(unknownWindows, ", "))
	}
	if len(ignoredEvents) > 0 {
		notes = append(notes, "ignored rate-limit events "+strings.Join(ignoredEvents, ", "))
	}
	if len(readings) == 0 {
		return runnerio.UsageCollection{}, fmt.Errorf("writer turn's usage answer named no known window: %s",
			strings.Join(notes, "; "))
	}
	windows := make([]domain.WindowReading, 0, len(readings))
	for _, window := range slices.Sorted(maps.Keys(readings)) {
		windows = append(windows, *readings[window])
	}
	modelWindows := make([]domain.ModelWindow, 0, len(claudeFableRouteModelIDs))
	for _, model := range claudeFableRouteModelIDs {
		modelWindows = append(modelWindows, domain.ModelWindow{RouteModelID: model, Window: claudeFableWindow})
	}
	detail := fmt.Sprintf("from the last writer turn under enrollment %s generation %d, observed at %s; "+
		"a newer reading needs another writer turn under it", enrollment, generation, capture.ObservedAt.Format(time.RFC3339))
	if len(notes) > 0 {
		detail += "; " + strings.Join(notes, "; ")
	}
	return runnerio.UsageCollection{
		Availability: domain.AvailabilitySupported, Windows: windows, ModelWindows: modelWindows, Detail: detail,
	}, nil
}

func claudeEventStatus(status string) (domain.WindowStatus, bool) {
	switch status {
	case "rejected":
		return domain.WindowStatusExhausted, true
	case "allowed", "allowed_warning":
		return domain.WindowStatusAllowed, true
	default:
		return "", false
	}
}

func cloneTime(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	clone := *at
	return &clone
}
