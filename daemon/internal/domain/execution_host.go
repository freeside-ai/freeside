package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

type ExecutionHostCondition string

const (
	ExecutionHostNoDesktopSession    ExecutionHostCondition = "no_desktop_session"
	ExecutionHostUnreachable         ExecutionHostCondition = "unreachable"
	ExecutionHostProofNotCurrent     ExecutionHostCondition = "proof_not_current"
	ExecutionHostOtherBuild          ExecutionHostCondition = "other_build"
	ExecutionHostLost                ExecutionHostCondition = "lost"
	ExecutionHostCordonedCountFull   ExecutionHostCondition = "cordoned_count_full"
	ExecutionHostMemoryPressure      ExecutionHostCondition = "memory_pressure"
	ExecutionHostNoDesktopControl    ExecutionHostCondition = "no_desktop_control"
	ExecutionHostNoSimulator         ExecutionHostCondition = "no_simulator"
	ExecutionHostNoAntigravitySignIn ExecutionHostCondition = "no_antigravity_sign_in"
)

var AllExecutionHostConditions = []ExecutionHostCondition{
	ExecutionHostNoDesktopSession,
	ExecutionHostUnreachable,
	ExecutionHostProofNotCurrent,
	ExecutionHostOtherBuild,
	ExecutionHostLost,
	ExecutionHostCordonedCountFull,
	ExecutionHostMemoryPressure,
	ExecutionHostNoDesktopControl,
	ExecutionHostNoSimulator,
	ExecutionHostNoAntigravitySignIn,
}

func (c ExecutionHostCondition) valid() bool {
	switch c {
	case ExecutionHostNoDesktopSession, ExecutionHostUnreachable, ExecutionHostProofNotCurrent,
		ExecutionHostOtherBuild, ExecutionHostLost, ExecutionHostCordonedCountFull,
		ExecutionHostMemoryPressure, ExecutionHostNoDesktopControl, ExecutionHostNoSimulator,
		ExecutionHostNoAntigravitySignIn:
		return true
	default:
		return false
	}
}

func (c ExecutionHostCondition) ClosesEveryLaunch() bool {
	switch c {
	case ExecutionHostNoDesktopSession, ExecutionHostUnreachable, ExecutionHostProofNotCurrent,
		ExecutionHostOtherBuild, ExecutionHostLost:
		return true
	case ExecutionHostCordonedCountFull, ExecutionHostMemoryPressure, ExecutionHostNoDesktopControl,
		ExecutionHostNoSimulator, ExecutionHostNoAntigravitySignIn:
		return false
	}
	return false
}

type HostRunAccount struct {
	Name        *string `json:"name"`
	DaemonOwner bool    `json:"daemon_owner"`
}

type HostReach struct {
	Address string `json:"address"`
	HostKey string `json:"host_key"`
}

type HostObservedCondition struct {
	Condition ExecutionHostCondition `json:"condition"`
	Since     time.Time              `json:"since"`
}

type ExecutionHost struct {
	ID                    ExecutionHostID         `json:"id"`
	Name                  string                  `json:"name"`
	RunAccount            HostRunAccount          `json:"run_account"`
	Reach                 *HostReach              `json:"reach"`
	CordonedCountOverride *int                    `json:"cordoned_count_override"`
	Conditions            []HostObservedCondition `json:"conditions"`
}

const DefaultCordonedCount = 4

func (h ExecutionHost) CordonedCount() int {
	if h.CordonedCountOverride != nil {
		return *h.CordonedCountOverride
	}
	return DefaultCordonedCount
}

func (h ExecutionHost) Carries(condition ExecutionHostCondition) bool {
	return slices.ContainsFunc(h.Conditions, func(observed HostObservedCondition) bool {
		return observed.Condition == condition
	})
}

func (h ExecutionHost) Validate() error {
	if h.ID == "" {
		return fmt.Errorf("execution host id: %w", ErrEmptyID)
	}
	if !singleLine(h.Name) {
		return fmt.Errorf("execution host %q name %q: %w", h.ID, h.Name, ErrInvalidExecutionHost)
	}
	daemonHost := h.ID == DaemonHostID
	switch {
	case daemonHost && h.Reach != nil:
		return fmt.Errorf("execution host %q: the daemon's host has no reach: %w", h.ID, ErrInvalidExecutionHost)
	case !daemonHost && h.Reach == nil:
		return fmt.Errorf("execution host %q: a host other than the daemon's needs a reach: %w", h.ID, ErrInvalidExecutionHost)
	case h.Reach != nil:
		if h.Reach.Address == "" || strings.ContainsFunc(h.Reach.Address, unicode.IsSpace) {
			return fmt.Errorf("execution host %q address %q: %w", h.ID, h.Reach.Address, ErrInvalidExecutionHost)
		}
		if !singleLine(h.Reach.HostKey) {
			return fmt.Errorf("execution host %q host key: %w", h.ID, ErrInvalidExecutionHost)
		}
	}
	account := h.RunAccount
	switch {
	case daemonHost && (!account.DaemonOwner || account.Name != nil):
		return fmt.Errorf("execution host %q: the daemon's host runs as the daemon owner with no account name: %w",
			h.ID, ErrInvalidExecutionHost)
	case !daemonHost && (account.Name == nil || *account.Name == "" || strings.ContainsFunc(*account.Name, unicode.IsSpace)):
		return fmt.Errorf("execution host %q: a host other than the daemon's names its run account: %w",
			h.ID, ErrInvalidExecutionHost)
	}
	if h.CordonedCountOverride != nil && *h.CordonedCountOverride < 1 {
		return fmt.Errorf("execution host %q cordoned count override %d: %w",
			h.ID, *h.CordonedCountOverride, ErrInvalidExecutionHost)
	}
	last := -1
	for _, observed := range h.Conditions {
		if err := observed.Condition.Validate(); err != nil {
			return fmt.Errorf("execution host %q: %w", h.ID, err)
		}
		position := slices.Index(AllExecutionHostConditions, observed.Condition)
		if position <= last {
			return fmt.Errorf("execution host %q condition %q repeated or out of order: %w",
				h.ID, observed.Condition, ErrInvalidExecutionHost)
		}
		last = position
		if observed.Since.IsZero() {
			return fmt.Errorf("execution host %q condition %q since: %w", h.ID, observed.Condition, ErrMissingTimestamp)
		}
		if observed.Since.Location() != time.UTC {
			return fmt.Errorf("execution host %q condition %q since: %w", h.ID, observed.Condition, ErrTimestampNotUTC)
		}
	}
	return nil
}

func (c ExecutionHostCondition) Validate() error {
	if !c.valid() {
		return fmt.Errorf("execution host condition %q: %w", c, ErrInvalidExecutionHostCondition)
	}
	return nil
}

func singleLine(s string) bool {
	return s != "" && s == strings.TrimSpace(s) && !strings.ContainsAny(s, "\r\n")
}
