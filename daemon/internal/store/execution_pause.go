package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *ReadTx) ExecutionPause(ctx context.Context) (*domain.ExecutionPauseSettings, error) {
	record, err := tx.InstanceSettingsRecord(ctx)
	if err != nil {
		return nil, err
	}
	pause, err := record.ExecutionPause()
	if err != nil {
		return nil, fmt.Errorf("execution pause: %w", err)
	}
	return pause, nil
}

var ErrExecutionPauseInForce = errors.New("an execution pause is in force")

func (tx *ReadTx) RequireNewWorkOpen(ctx context.Context) error {
	held, err := tx.CrashLoopHoldInForce(ctx)
	if err != nil {
		return err
	}
	if held {
		return ErrCrashLoopHoldInForce
	}
	if err := tx.RequireNoUpdateDrain(ctx); err != nil {
		return err
	}
	pause, err := tx.ExecutionPause(ctx)
	if err != nil {
		return err
	}
	if pause != nil {
		return ErrExecutionPauseInForce
	}
	adoption, found, err := tx.ActiveCordonAdoption(ctx)
	if err != nil {
		return err
	}
	if found && adoption.State.HoldsNewWork() {
		return ErrCordonAdoptionInForce
	}
	return nil
}

func NewWorkClosed(err error) bool {
	return errors.Is(err, ErrUpdateDrainInForce) || errors.Is(err, ErrExecutionPauseInForce)
}
