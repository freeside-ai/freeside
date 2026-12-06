package cordon

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrConformance = errors.New("cordon: denial unproven")

var ErrConformanceRecord = errors.New("cordon: conformance record not written")

var ErrBinaryReplaced = errors.New("cordon: the executable was replaced since this process started")

type ConformanceFailure struct {
	Check  string
	Reason string
}

func (e *ConformanceFailure) Error() string {
	return fmt.Sprintf("cordon: %s unproven: %s", e.Check, e.Reason)
}

func (e *ConformanceFailure) Unwrap() error { return ErrConformance }

func failure(check, format string, args ...any) error {
	return &ConformanceFailure{Check: check, Reason: fmt.Sprintf(format, args...)}
}

type ConformanceRecorder interface {
	RecordBackendConformance(ctx context.Context, record domain.BackendConformance) error
}
