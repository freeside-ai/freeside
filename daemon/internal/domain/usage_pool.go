package domain

import "fmt"

type UsagePoolID string

const UnlimitedLaunches = -1

func ValidLaunchLimit(limit int) bool {
	return limit == UnlimitedLaunches || limit > 0
}

func RestrictiveLaunchLimit(a, b int) int {
	if a == UnlimitedLaunches {
		return b
	}
	if b == UnlimitedLaunches {
		return a
	}
	return min(a, b)
}

func (p UsagePool) LaunchesExhausted(active int) bool {
	return p.MaxParallelExecutions != UnlimitedLaunches && active >= p.MaxParallelExecutions
}

type UsagePool struct {
	ID                    UsagePoolID  `json:"id"`
	Provider              AuthProvider `json:"provider"`
	MaxParallelExecutions int          `json:"max_parallel_executions"`
	MaxCallsPerSite       int          `json:"max_calls_per_site"`
}

func (p UsagePool) Validate() error {
	if p.ID == "" {
		return fmt.Errorf("usage pool id: %w", ErrEmptyID)
	}
	if !p.Provider.valid() {
		return fmt.Errorf("usage pool %s provider %q: %w", p.ID, p.Provider, ErrInvalidAuthProvider)
	}
	if !ValidLaunchLimit(p.MaxParallelExecutions) {
		return fmt.Errorf("usage pool %s max_parallel_executions %d: %w",
			p.ID, p.MaxParallelExecutions, ErrNonPositive)
	}
	if p.MaxCallsPerSite < 1 {
		return fmt.Errorf("usage pool %s max_calls_per_site %d: %w",
			p.ID, p.MaxCallsPerSite, ErrNonPositive)
	}
	return nil
}

type UsagePoolExhaustedError struct {
	Pool   UsagePoolID
	Active int
	Limit  int
}

func (e *UsagePoolExhaustedError) Error() string {
	return fmt.Sprintf("usage pool %q has %d active launches at limit %d: %s",
		e.Pool, e.Active, e.Limit, ErrUsagePoolExhausted)
}

func (e *UsagePoolExhaustedError) Is(target error) bool { return target == ErrUsagePoolExhausted }

func ValidateUsagePoolTransition(old, updated UsagePool) error {
	if updated.ID != old.ID {
		return fmt.Errorf("usage pool %s: id would change from %s: %w",
			updated.ID, old.ID, ErrImmutableTransition)
	}
	if updated.Provider != old.Provider {
		return fmt.Errorf("usage pool %s: provider would change from %q: %w",
			updated.ID, old.Provider, ErrImmutableTransition)
	}
	return nil
}
