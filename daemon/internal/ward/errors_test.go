package ward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"syscall"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestFailwCauseDoesNotReclassify(t *testing.T) {
	t.Parallel()
	causes := map[string]error{
		"operational":        fmt.Errorf("%w: journal", ErrCodexReviewOperational),
		"content evidence":   evidencef(CheckExportVerification, "digest mismatch"),
		"canceled":           context.Canceled,
		"memory limit":       ErrMemoryLimit,
		"path error":         &fs.PathError{Op: "open", Path: "/run/ward/x", Err: syscall.EIO},
		"wrapped path error": fmt.Errorf("stat: %w", &fs.PathError{Op: "stat", Path: "/x", Err: syscall.EIO}),
	}
	sentinels := map[string]error{
		"ErrCodexReviewOperational": ErrCodexReviewOperational,
		"errContentEvidence":        errContentEvidence,
		"context.Canceled":          context.Canceled,
		"ErrMemoryLimit":            ErrMemoryLimit,
	}
	for name, cause := range causes {
		t.Run(name, func(t *testing.T) {
			const format = "observe: %v"
			withCause := failw(CheckRecovery, cause, format, cause)
			without := failf(CheckRecovery, format, cause)

			for sentinelName, sentinel := range sentinels {
				if errors.Is(withCause, sentinel) {
					t.Errorf("errors.Is(failure, %s) = true, want false", sentinelName)
				}
			}
			var pathErr *fs.PathError
			if errors.As(withCause, &pathErr) {
				t.Error("errors.As(failure, *fs.PathError) = true, want false")
			}

			if got, want := classifyCodexLaunchFailure(withCause), classifyCodexLaunchFailure(without); got != want {
				t.Errorf("classifyCodexLaunchFailure = %q, want %q", got, want)
			}
			if got, want := classifyCodexObservationFailure(withCause), classifyCodexObservationFailure(without); got != want {
				t.Errorf("classifyCodexObservationFailure = %q, want %q", got, want)
			}
			if got, want := classifyCodexInstructionMaterializationFailure(withCause),
				classifyCodexInstructionMaterializationFailure(without); got != want {
				t.Errorf("classifyCodexInstructionMaterializationFailure = %q, want %q", got, want)
			}
			openFailureClass := func(openErr error) domain.ReviewFailureClass {
				_, class, err := ReconstructReviewInstructions(t.Context(), testReviewInstructionArtifactsFunc(
					func(domain.Digest) (io.ReadCloser, error) { return nil, openErr },
				), testReviewInstructionBinding())
				if err == nil {
					t.Fatal("a failed instruction open reconstructed instructions")
				}
				return class
			}
			if got, want := openFailureClass(withCause), openFailureClass(without); got != want {
				t.Errorf("instruction open failure class = %q, want %q", got, want)
			}
		})
	}
}
