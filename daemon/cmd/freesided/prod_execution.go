package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

const prodExecutionProbeTimeout = 5 * time.Second

var errProdExecutionUnanswered = fmt.Errorf("prod did not answer the execution read within %s: %w",
	prodExecutionProbeTimeout, context.DeadlineExceeded)

func probeProdExecution(ctx context.Context, dbPath string) (executionMode, bool, error) {
	canonical, err := canonicalDatabasePath(dbPath)
	if err != nil {
		return "", false, err
	}
	client, err := newControlClient(canonical)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read prod's control advertisement for %q: %w", canonical, err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeoutCause(ctx, prodExecutionProbeTimeout, errProdExecutionUnanswered)
	defer cancel()
	var report executionReport
	if err := client.get(ctx, "/execution", nil, &report); err != nil {
		return "", true, prodExecutionReadError(ctx, canonical, err)
	}
	if report.Version != executionReportVersion || !report.Execution.valid() {
		return "", true, fmt.Errorf("prod answered an unrecognized execution report (version %q, execution %q)",
			report.Version, report.Execution)
	}
	return report.Execution, true, nil
}

func prodExecutionReadError(probeCtx context.Context, canonical string, err error) error {
	if errors.Is(context.Cause(probeCtx), errProdExecutionUnanswered) && !errors.Is(err, errProdExecutionUnanswered) {
		err = fmt.Errorf("%w: %w", errProdExecutionUnanswered, err)
	}
	return fmt.Errorf("read prod's execution mode for %q: %w", canonical, err)
}
