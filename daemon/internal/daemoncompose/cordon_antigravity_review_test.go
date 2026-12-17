package daemoncompose

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/contract"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (h *cordonedReviewHarness) signInAgain(t *testing.T) error {
	t.Helper()
	return h.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.AcquireCLIHeldHomeLease(t.Context(), antigravityTestEnrollment, domain.DaemonHostID,
			cordon.NewAntigravityHome().Locator(), "sign-in", cordonedReviewTestNow, cordonedReviewTestNow.Add(time.Minute))
		return err
	})
}

func (h *cordonedReviewHarness) withdraw(t *testing.T) {
	t.Helper()
	if err := h.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.EndAntigravityCallApprovals(t.Context(), antigravityTestEnrollment, cordonedReviewTestNow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCordonedAntigravityReviewHoldsTheHomeUntilItsRunIsReleased(t *testing.T) {
	t.Parallel()
	h := newCordonedAntigravityReviewHarness(t).(*cordonedReviewHarness)
	id := domain.InvocationID("review-held")
	if err := h.source.RequestReview(t.Context(), id, h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeComplete})); err != nil {
		t.Fatal(err)
	}
	h.AwaitReady(t, id)
	var held *store.HomeReadHeldError
	if err := h.signInAgain(t); !errors.As(err, &held) {
		t.Fatalf("a sign-in beside the review = %v, want it refused", err)
	}
	h.Finish(t, id)
	result, err := h.source.Poll(t.Context(), id)
	if err != nil || len(result.Findings) != 0 || len(result.Usage) == 0 {
		t.Fatalf("result = %+v, %v; want a clean review with its usage", result, err)
	}
	if err := h.signInAgain(t); err != nil {
		t.Fatalf("the finished review still holds the home: %v", err)
	}
}

func TestCordonedAntigravityReviewRefusesBeforeItLaunches(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setup func(*testing.T, *cordonedReviewHarness, *exec.ReviewRequest)
		want  domain.ReviewFailureClass
	}{
		"no pinned CLI": {
			setup: func(_ *testing.T, h *cordonedReviewHarness, _ *exec.ReviewRequest) { h.cordon.noAntigravityCLI = true },
			want:  domain.ReviewFailureConfiguration,
		},
		"a private repository": {
			setup: func(_ *testing.T, h *cordonedReviewHarness, _ *exec.ReviewRequest) {
				h.publicErr = errAntigravityPrivateContent
			},
			want: domain.ReviewFailureConfiguration,
		},
		"a repository nobody could check": {
			setup: func(_ *testing.T, h *cordonedReviewHarness, _ *exec.ReviewRequest) {
				h.publicErr = errors.New("GitHub is unwell")
			},
			want: domain.ReviewFailureTransient,
		},
		"approval withdrawn": {
			setup: func(t *testing.T, h *cordonedReviewHarness, _ *exec.ReviewRequest) { h.withdraw(t) },
			want:  domain.ReviewFailureConfiguration,
		},
		"another identity's admission": {
			setup: func(_ *testing.T, _ *cordonedReviewHarness, req *exec.ReviewRequest) {
				req.Admission.AuthIdentityID = "another-identity"
			},
			want: domain.ReviewFailureConfiguration,
		},
		"an effort the model doesn't run at": {
			setup: func(_ *testing.T, _ *cordonedReviewHarness, req *exec.ReviewRequest) {
				req.Admission.AgentBinding.NativeEffort = "low"
			},
			want: domain.ReviewFailureConfiguration,
		},
		"a sign-in under way": {
			setup: func(t *testing.T, h *cordonedReviewHarness, _ *exec.ReviewRequest) {
				if err := h.signInAgain(t); err != nil {
					t.Fatal(err)
				}
			},
			want: domain.ReviewFailureConfiguration,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newCordonedAntigravityReviewHarness(t).(*cordonedReviewHarness)
			id := domain.InvocationID("review-refused")
			req := h.Prepare(t, id, contract.Scenario{})
			tc.setup(t, h, &req)
			h.admissions.put(req.Admission)
			err := h.source.RequestReview(t.Context(), id, req)
			if got := exec.ClassifyReviewSourceFailure(err); got != tc.want {
				t.Fatalf("request = %v (%s), want a %s failure", err, got, tc.want)
			}
			if len(h.cordon.antigravityHomes) != 0 {
				t.Fatal("the refused review reached the cordon")
			}
		})
	}
}

func TestCordonedAntigravityReviewNeverReportsACleanReviewItCannotTrust(t *testing.T) {
	t.Parallel()
	complete := func(t *testing.T, h *cordonedReviewHarness, id domain.InvocationID) { h.Finish(t, id) }
	for name, tc := range map[string]struct {
		finish func(*testing.T, *cordonedReviewHarness, domain.InvocationID)
		want   domain.ReviewFailureClass
		lapsed bool
	}{
		"its approval ended during the run": {
			finish: func(t *testing.T, h *cordonedReviewHarness, id domain.InvocationID) {
				h.AwaitReady(t, id)
				h.withdraw(t)
				complete(t, h, id)
			},
			want: domain.ReviewFailureConfiguration,
		},
		"the CLI was signed out": {
			finish: func(t *testing.T, h *cordonedReviewHarness, id domain.InvocationID) {
				h.AwaitReady(t, id)
				h.endWith(t, id, 1, "Please sign in to view available models")
			},
			want: domain.ReviewFailureConfiguration, lapsed: true,
		},
		"a success with no findings document": {
			finish: func(t *testing.T, h *cordonedReviewHarness, id domain.InvocationID) {
				h.AwaitReady(t, id)
				h.endWith(t, id, 0, `{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","structured_output":null}}`)
			},
		},
		"no result event": {
			finish: func(t *testing.T, h *cordonedReviewHarness, id domain.InvocationID) {
				h.AwaitReady(t, id)
				h.endWith(t, id, 0, `{"event":"init","conversation_id":"c","init":{}}`)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newCordonedAntigravityReviewHarness(t).(*cordonedReviewHarness)
			id := domain.InvocationID("review-untrusted")
			if err := h.source.RequestReview(t.Context(), id, h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeComplete})); err != nil {
				t.Fatal(err)
			}
			tc.finish(t, h, id)
			h.awaitOutcome(t, id)
			outcome, _, err := h.journal.GetCodexReviewOutcome(t.Context(), string(id))
			if err != nil || outcome.FailureClass == "" || (tc.want != "" && outcome.FailureClass != tc.want) {
				t.Fatalf("outcome = %+v, %v; want a %s failure", outcome, err, tc.want)
			}
			err = h.st.Read(t.Context(), func(tx *store.ReadTx) error {
				_, err := tx.GetSignInLapse(t.Context(), antigravityTestEnrollment, 1)
				return err
			})
			if (err == nil) != tc.lapsed {
				t.Fatalf("recorded lapse = %v, want lapsed %t", err, tc.lapsed)
			}
		})
	}
}

func TestCordonedAntigravityReviewTakesOverAHoldACrashLeft(t *testing.T) {
	t.Parallel()
	h := newCordonedAntigravityReviewHarness(t).(*cordonedReviewHarness)
	id := domain.InvocationID("review-crashed")
	req := h.Prepare(t, id, contract.Scenario{})
	if err := h.journal.PutCodexReviewRequest(t.Context(), string(id), req); err != nil {
		t.Fatal(err)
	}
	if _, err := h.source.cfg.antigravity.acquire(t.Context(), req.Admission, domain.InvocationID(cordonedReviewRunID(id))); err != nil {
		t.Fatal(err)
	}
	h.Restart(t)
	if status, err := h.source.Inspect(t.Context(), id); err != nil || status != exec.StatusRunning {
		t.Fatalf("relaunch after a crash = %s, %v; want running", status, err)
	}
	h.AwaitReady(t, id)
}

func TestAnAntigravityReviewWithNoHoldLeftEndsWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	h := newCordonedAntigravityReviewHarness(t).(*cordonedReviewHarness)
	if _, _, err := h.journal.GetCodexReviewOutcome(t.Context(), "review-none"); !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound) {
		t.Fatal(err)
	}
	if err := h.source.cfg.antigravity.confirm(t.Context(), "review-none", cordon.LaunchResult{EndedBy: cordon.EndedByCanceled}); exec.ClassifyReviewSourceFailure(err) != domain.ReviewFailureTransient {
		t.Fatalf("confirm with no admission = %v, want a transient failure", err)
	}
}

func TestAReviewerOfAnotherVendorReleasesTheHoldAnAntigravityReviewLeft(t *testing.T) {
	t.Parallel()
	h := newCordonedAntigravityReviewHarness(t).(*cordonedReviewHarness)
	id := domain.InvocationID("review-vendor-changed")
	if err := h.source.RequestReview(t.Context(), id, h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeComplete})); err != nil {
		t.Fatal(err)
	}
	h.AwaitReady(t, id)
	h.source.cfg.vendor = claudeCordonedReview
	h.Finish(t, id)
	h.awaitOutcome(t, id)
	if err := h.signInAgain(t); err != nil {
		t.Fatalf("the ended review still holds the home: %v", err)
	}
}
