package daemoncompose

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestAWardedReviewIsRefusedForEveryVendor(t *testing.T) {
	t.Parallel()
	const id = domain.InvocationID("review-warded")
	for _, harness := range []domain.HarnessClientKind{
		domain.HarnessClientClaudeCode, domain.HarnessClientCodexCLI, domain.HarnessClientAntigravityCLI,
	} {
		t.Run(string(harness), func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			source := noWardedReview{harness: harness, intents: storedReviewIntents{store: st}}
			_, inspectErr := source.Inspect(t.Context(), id)
			for call, err := range map[string]error{
				"request":           source.RequestReview(t.Context(), id, exec.ReviewRequest{}),
				"inspect":           inspectErr,
				"request authority": source.VerifyRequestAuthority(t.Context(), id, ""),
			} {
				if exec.ClassifyReviewSourceFailure(err) != domain.ReviewFailureConfiguration ||
					!errors.Is(err, domain.ErrWardRetired) || !strings.Contains(err.Error(), string(harness)) {
					t.Errorf("%s = %v, want a configuration refusal naming the client and the retirement", call, err)
				}
			}
		})
	}
}

type reviewIntentStub struct {
	state string
	err   error
}

func (s reviewIntentStub) GetCodexReviewIntent(context.Context, string) (store.CodexReviewOpaqueRecord, error) {
	return store.CodexReviewOpaqueRecord{State: s.state}, s.err
}

func TestAnOpenWardReviewIsNeverReportedEnded(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		intents reviewIntentStub
		ended   bool
	}{
		"never launched": {reviewIntentStub{err: store.ErrNotFound}, true},
		"closed":         {reviewIntentStub{state: "closed"}, true},
		"started":        {reviewIntentStub{state: "started"}, false},
		"unreadable":     {reviewIntentStub{err: errors.New("read failed")}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := noWardedReview{harness: domain.HarnessClientClaudeCode, intents: test.intents}
			neverLaunched := errors.Is(test.intents.err, store.ErrNotFound)
			if _, err := source.Inspect(t.Context(), "review-warded"); errors.Is(err, domain.ErrWardRetired) != neverLaunched {
				t.Fatalf("inspect = %v, want ErrWardRetired only for a review that never launched", err)
			}
			for _, err := range []error{
				source.CancelReview(t.Context(), "review-warded"),
				source.AbortRecoveredReview(t.Context(), "review-warded"),
			} {
				if test.ended && err != nil {
					t.Fatalf("a review with nothing running = %v, want ended", err)
				}
				if !test.ended && exec.ClassifyReviewSourceFailure(err) != domain.ReviewFailureTransient {
					t.Fatalf("a review that may still run = %v, want a transient refusal", err)
				}
			}
		})
	}
}
