package store

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	insertLaunchPromptBindingSQL = `
INSERT INTO execution_launch_prompts (invocation_id, prompt_digest, bound_at)
VALUES (?1, ?2, ?3)
ON CONFLICT (invocation_id) DO NOTHING`
	replaceLaunchPromptBindingSQL = `
INSERT INTO execution_launch_prompts (invocation_id, prompt_digest, bound_at)
VALUES (?1, ?2, ?3)
ON CONFLICT (invocation_id) DO UPDATE SET
    prompt_digest = excluded.prompt_digest,
    bound_at = excluded.bound_at`
	getLaunchPromptBindingSQL = `
SELECT invocation_id, prompt_digest, bound_at
FROM execution_launch_prompts
WHERE invocation_id = ?1`
)

func (tx *InternalTx) RecordLaunchPromptBinding(
	ctx context.Context, binding domain.LaunchPromptBinding,
) error {
	if err := binding.Validate(); err != nil {
		return fmt.Errorf("record launch prompt binding %q: %w", binding.InvocationID, err)
	}
	if _, err := tx.GetExecutionAdmissionRecord(ctx, binding.InvocationID); err != nil {
		return fmt.Errorf("record launch prompt binding %q: %w", binding.InvocationID, err)
	}
	res, err := tx.tx.ExecContext(ctx, insertLaunchPromptBindingSQL,
		binding.InvocationID, binding.PromptDigest, formatTime(binding.BoundAt))
	if err != nil {
		return fmt.Errorf("record launch prompt binding %q: %w", binding.InvocationID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("record launch prompt binding %q: %w", binding.InvocationID, err)
	}
	if affected == 1 {
		return nil
	}
	existing, err := tx.GetLaunchPromptBinding(ctx, binding.InvocationID)
	if err != nil {
		return fmt.Errorf("record launch prompt binding %q: %w", binding.InvocationID, err)
	}
	if existing.PromptDigest == binding.PromptDigest {
		return nil
	}
	return fmt.Errorf("record launch prompt binding %q: %w", binding.InvocationID, ErrImmutableConflict)
}

func (tx *InternalTx) ReplaceLaunchPromptBinding(
	ctx context.Context, binding domain.LaunchPromptBinding,
) error {
	if err := binding.Validate(); err != nil {
		return fmt.Errorf("replace launch prompt binding %q: %w", binding.InvocationID, err)
	}
	if _, err := tx.GetExecutionAdmissionRecord(ctx, binding.InvocationID); err != nil {
		return fmt.Errorf("replace launch prompt binding %q: %w", binding.InvocationID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, replaceLaunchPromptBindingSQL,
		binding.InvocationID, binding.PromptDigest, formatTime(binding.BoundAt)); err != nil {
		return fmt.Errorf("replace launch prompt binding %q: %w", binding.InvocationID, err)
	}
	return nil
}

func (tx *ReadTx) GetLaunchPromptBinding(
	ctx context.Context, id domain.InvocationID,
) (domain.LaunchPromptBinding, error) {
	var invocationID, digest, boundAt string
	err := tx.tx.QueryRowContext(ctx, getLaunchPromptBindingSQL, id).
		Scan(&invocationID, &digest, &boundAt)
	if err != nil {
		return domain.LaunchPromptBinding{}, fmt.Errorf(
			"get launch prompt binding %q: %w", id, notFoundOr(err))
	}
	at, err := parseTime(boundAt)
	if err != nil {
		return domain.LaunchPromptBinding{}, fmt.Errorf(
			"get launch prompt binding %q bound_at: %w", id, err)
	}
	binding := domain.LaunchPromptBinding{
		InvocationID: domain.InvocationID(invocationID),
		PromptDigest: domain.Digest(digest),
		BoundAt:      at,
	}
	if err := binding.Validate(); err != nil {
		return domain.LaunchPromptBinding{}, fmt.Errorf(
			"get launch prompt binding %q: %w", id, err)
	}
	return binding, nil
}
