package engine

import (
	"context"
	"errors"
	"log/slog"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ClaudeUsageSink interface {
	ClaudeUsageCaptured(
		ctx context.Context, pool domain.UsagePoolID, enrollment domain.ClientEnrollmentID, generation int,
		capture exec.ClaudeUsageCapture,
	) error
}

func WithClaudeUsageSink(sink ClaudeUsageSink) Option {
	return func(e *Engine) error {
		if sink == nil {
			return errors.New("claude usage sink: nil sink")
		}
		e.claudeUsage = sink
		return nil
	}
}

func (e *Engine) reportClaudeUsage(
	ctx context.Context, invocationID domain.InvocationID, capture *exec.ClaudeUsageCapture,
) {
	reportClaudeUsageCapture(ctx, e.store, e.claudeUsage, e.logger, invocationID, capture)
}

func reportClaudeUsageCapture(
	ctx context.Context, st *store.Store, sink ClaudeUsageSink, logger *slog.Logger,
	invocationID domain.InvocationID, capture *exec.ClaudeUsageCapture,
) {
	if capture == nil {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	if sink == nil {
		logger.Warn("claude usage capture dropped: no usage sink installed", "invocation", invocationID)
		return
	}
	var (
		admission domain.ExecutionAdmission
		pool      domain.UsagePoolID
		found     bool
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, pool, found, err = admittedPool(ctx, tx, invocationID)
		return err
	}); err != nil {
		logger.Warn("claude usage capture dropped", "invocation", invocationID, "error", err)
		return
	}
	binding := admission.AgentBinding
	if !found || binding == nil {
		logger.Warn("claude usage capture dropped: no admitted enrollment and pool", "invocation", invocationID)
		return
	}
	if err := sink.ClaudeUsageCaptured(
		ctx, pool, binding.EnrollmentID, binding.EnrollmentGeneration, *capture,
	); err != nil {
		logger.Warn("claude usage capture not collected", "invocation", invocationID, "pool", pool, "error", err)
	}
}
