package domain

import (
	"fmt"
	"time"
)

type UnattendedOperationState string

const (
	UnattendedStopped UnattendedOperationState = "stopped"
	UnattendedResumed UnattendedOperationState = "resumed"
)

var AllUnattendedOperationStates = []UnattendedOperationState{
	UnattendedStopped,
	UnattendedResumed,
}

func (s UnattendedOperationState) valid() bool {
	switch s {
	case UnattendedStopped, UnattendedResumed:
		return true
	default:
		return false
	}
}

type UnattendedOperationTransition struct {
	State      UnattendedOperationState
	CommandID  *string
	Reason     string
	OccurredAt time.Time
}

func (s UnattendedOperationState) AuthorizingAction() (Action, bool) {
	switch s {
	case UnattendedStopped:
		return ActionStopUnattended, true
	case UnattendedResumed:
		return ActionResumeUnattended, true
	}
	return "", false
}

func (t UnattendedOperationTransition) Validate() error {
	if !t.State.valid() {
		return fmt.Errorf("unattended operation state %q: %w", t.State, ErrInvalidUnattendedOperationState)
	}
	if t.CommandID == nil || *t.CommandID == "" {
		return fmt.Errorf("unattended operation transition: %w", ErrTransitionUnbacked)
	}
	if t.OccurredAt.IsZero() {
		return fmt.Errorf("unattended operation transition occurred_at: %w", ErrMissingTimestamp)
	}
	if t.OccurredAt.Location() != time.UTC {
		return fmt.Errorf("unattended operation transition occurred_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

type UnattendedOperationGate struct {
	OperatorStop *UnattendedOperationTransition
	Blocking     []UnattendedBlockingItem
}

type UnattendedBlockingItem struct {
	Item AttentionItem
	Err  error
}

func (g UnattendedOperationGate) Err() error {
	if g.OperatorStop != nil {
		return ErrUnattendedOperationStopped
	}
	if len(g.Blocking) > 0 {
		return g.Blocking[0].Err
	}
	return nil
}

type UnattendedAdmission string

const (
	UnattendedAdmissionOpen    UnattendedAdmission = "open"
	UnattendedAdmissionStopped UnattendedAdmission = "stopped"
)

var AllUnattendedAdmissions = []UnattendedAdmission{
	UnattendedAdmissionOpen,
	UnattendedAdmissionStopped,
}

func (a UnattendedAdmission) valid() bool {
	switch a {
	case UnattendedAdmissionOpen, UnattendedAdmissionStopped:
		return true
	default:
		return false
	}
}

type UnattendedStopKind string

const (
	UnattendedStopOperator             UnattendedStopKind = "operator_stop"
	UnattendedStopBlockingSystemHealth UnattendedStopKind = "blocking_system_health"
	UnattendedStopUpdateDrain          UnattendedStopKind = "update_drain"
)

var AllUnattendedStopKinds = []UnattendedStopKind{
	UnattendedStopOperator,
	UnattendedStopBlockingSystemHealth,
	UnattendedStopUpdateDrain,
}

func (k UnattendedStopKind) valid() bool {
	switch k {
	case UnattendedStopOperator, UnattendedStopBlockingSystemHealth, UnattendedStopUpdateDrain:
		return true
	default:
		return false
	}
}
