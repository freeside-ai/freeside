package domain

import (
	"fmt"
	"slices"
)

type CordonedLaunchHold struct {
	Hosts []CordonedLaunchHost `json:"hosts"`
	Ahead int                  `json:"ahead"`
}

type CordonedLaunchHost struct {
	HostID        ExecutionHostID          `json:"host_id"`
	Conditions    []ExecutionHostCondition `json:"conditions"`
	CordonedCount *CordonedLaunchCount     `json:"cordoned_count"`
}

type CordonedLaunchCount struct {
	Running int `json:"running"`
	Limit   int `json:"limit"`
}

func (h CordonedLaunchHold) Validate() error {
	if len(h.Hosts) == 0 {
		return fmt.Errorf("cordoned launch hold names no host: %w", ErrInvalidCordonedLaunchHold)
	}
	if h.Ahead < 0 {
		return fmt.Errorf("cordoned launch hold ahead %d: %w", h.Ahead, ErrNegativeSize)
	}
	everyHostClosed := true
	for i, host := range h.Hosts {
		if host.HostID == "" {
			return fmt.Errorf("cordoned launch hold host_id: %w", ErrEmptyID)
		}
		if i > 0 && host.HostID <= h.Hosts[i-1].HostID {
			return fmt.Errorf("cordoned launch hold host %q repeated or out of order: %w",
				host.HostID, ErrInvalidCordonedLaunchHold)
		}
		if err := host.validate(); err != nil {
			return err
		}
		everyHostClosed = everyHostClosed && len(host.Conditions) > 0
	}
	if h.Ahead == 0 && !everyHostClosed {
		return fmt.Errorf("cordoned launch hold has an open host and none ahead: %w", ErrHoldDetailMismatch)
	}
	return nil
}

func (h CordonedLaunchHost) validate() error {
	if h.Conditions == nil {
		return fmt.Errorf("cordoned launch hold host %q conditions: null, want a list: %w",
			h.HostID, ErrInvalidCordonedLaunchHold)
	}
	last := -1
	for _, condition := range h.Conditions {
		if err := condition.Validate(); err != nil {
			return fmt.Errorf("cordoned launch hold host %q: %w", h.HostID, err)
		}
		position := slices.Index(AllExecutionHostConditions, condition)
		if position <= last {
			return fmt.Errorf("cordoned launch hold host %q condition %q repeated or out of order: %w",
				h.HostID, condition, ErrInvalidCordonedLaunchHold)
		}
		last = position
	}
	full := slices.Contains(h.Conditions, ExecutionHostCordonedCountFull)
	if full != (h.CordonedCount != nil) {
		return fmt.Errorf("cordoned launch hold host %q cordoned_count present=%t beside full=%t: %w",
			h.HostID, h.CordonedCount != nil, full, ErrHoldDetailMismatch)
	}
	if count := h.CordonedCount; count != nil {
		switch {
		case count.Running < 0 || count.Limit < 0:
			return fmt.Errorf("cordoned launch hold host %q count %d of %d: %w",
				h.HostID, count.Running, count.Limit, ErrNegativeSize)
		case count.Running < count.Limit:
			return fmt.Errorf("cordoned launch hold host %q count %d of %d is not full: %w",
				h.HostID, count.Running, count.Limit, ErrHoldDetailMismatch)
		}
	}
	return nil
}

type CordonedLaunchCapError struct {
	Hold CordonedLaunchHold
}

func (e *CordonedLaunchCapError) Error() string {
	return fmt.Sprintf("%s: %d hosts considered, %d launches ahead",
		ErrCordonedLaunchCap, len(e.Hold.Hosts), e.Hold.Ahead)
}

func (e *CordonedLaunchCapError) Is(target error) bool { return target == ErrCordonedLaunchCap }
