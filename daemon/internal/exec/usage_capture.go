package exec

import (
	"fmt"
	"time"
)

type ClaudeUsageCapture struct {
	ObservedAt time.Time              `json:"observed_at"`
	Windows    []ClaudeUsageWindow    `json:"windows"`
	Events     []ClaudeRateLimitEvent `json:"events"`
}

type ClaudeUsageWindow struct {
	Window      string     `json:"window"`
	UsedPercent int        `json:"used_percent"`
	ResetsAt    *time.Time `json:"resets_at"`
}

type ClaudeRateLimitEvent struct {
	Window   string     `json:"window"`
	Status   string     `json:"status"`
	ResetsAt *time.Time `json:"resets_at"`
}

const maxClaudeUsageWindows = 16

const maxClaudeUsageTokenBytes = 64

func (c ClaudeUsageCapture) Validate() error {
	if c.ObservedAt.IsZero() || c.ObservedAt.Location() != time.UTC {
		return fmt.Errorf("claude usage observed_at must be a non-zero UTC instant: %w", ErrInvalidClaudeUsage)
	}
	if len(c.Windows) == 0 && len(c.Events) == 0 {
		return fmt.Errorf("claude usage carries no window or event: %w", ErrInvalidClaudeUsage)
	}
	if len(c.Windows) > maxClaudeUsageWindows || len(c.Events) > maxClaudeUsageWindows {
		return fmt.Errorf("claude usage carries %d windows and %d events, more than %d: %w",
			len(c.Windows), len(c.Events), maxClaudeUsageWindows, ErrInvalidClaudeUsage)
	}
	for i, w := range c.Windows {
		if err := checkUsageToken(fmt.Sprintf("windows[%d] window", i), w.Window); err != nil {
			return err
		}
		if i > 0 && c.Windows[i-1].Window >= w.Window {
			return fmt.Errorf("claude usage windows[%d] %q is not after %q: %w",
				i, w.Window, c.Windows[i-1].Window, ErrInvalidClaudeUsage)
		}
		if w.UsedPercent < 0 || w.UsedPercent > 100 {
			return fmt.Errorf("claude usage windows[%d] used_percent %d: %w", i, w.UsedPercent, ErrInvalidClaudeUsage)
		}
		if !resetValid(w.ResetsAt) {
			return fmt.Errorf("claude usage windows[%d] resets_at is not an encodable UTC instant: %w", i, ErrInvalidClaudeUsage)
		}
	}
	for i, e := range c.Events {
		if err := checkUsageToken(fmt.Sprintf("events[%d] window", i), e.Window); err != nil {
			return err
		}
		if err := checkUsageToken(fmt.Sprintf("events[%d] status", i), e.Status); err != nil {
			return err
		}
		if i > 0 && c.Events[i-1].Window >= e.Window {
			return fmt.Errorf("claude usage events[%d] %q is not after %q: %w",
				i, e.Window, c.Events[i-1].Window, ErrInvalidClaudeUsage)
		}
		if !resetValid(e.ResetsAt) {
			return fmt.Errorf("claude usage events[%d] resets_at is not an encodable UTC instant: %w", i, ErrInvalidClaudeUsage)
		}
	}
	return nil
}

func checkUsageToken(field, value string) error {
	if len(value) > maxClaudeUsageTokenBytes {
		return fmt.Errorf("claude usage %s is %d bytes, more than %d: %w",
			field, len(value), maxClaudeUsageTokenBytes, ErrInvalidClaudeUsage)
	}
	if !usageToken(value) {
		return fmt.Errorf("claude usage %s %q: %w", field, value, ErrInvalidClaudeUsage)
	}
	return nil
}

func usageToken(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func resetValid(at *time.Time) bool {
	return at == nil || (!at.IsZero() && at.Location() == time.UTC && at.Year() >= 0 && at.Year() <= 9999)
}
