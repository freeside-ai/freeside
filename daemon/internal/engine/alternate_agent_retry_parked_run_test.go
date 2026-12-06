package engine

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func alternateAgentRetryParkedRunFound(t *testing.T, f failedImplementationFixture) (domain.Run, bool) {
	t.Helper()
	var (
		run   domain.Run
		found bool
	)
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		run, _, found, err = parkedRun(t.Context(), tx, f.run.TaskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return run, found
}

func newAlternateAgentRetryParkedFixture(t *testing.T) (failedImplementationFixture, domain.Run, time.Time) {
	t.Helper()
	resetsAt := time.Now().UTC().Add(time.Hour)
	f := newFailedImplementationCampaignFixtureScript(t, quotaRefusalScript(domain.FailureCauseQuota,
		&domain.QuotaRefusal{Window: quotaTestWindow, ResetsAt: &resetsAt}))
	enrollQuotaPool(t, f)
	if _, err := f.engine.acceptProductionAttempt(t.Context(), f.run, f.attempt); err != nil {
		t.Fatal(err)
	}
	parked, found := alternateAgentRetryParkedRunFound(t, f)
	if !found {
		t.Fatal("the quota refusal parked no attempt")
	}
	return f, parked, resetsAt
}

func TestAParkedAttemptStopsBeingMovableOnceStoppedSupersededClosedOrAdmitted(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(*testing.T, failedImplementationFixture, domain.Run, time.Time){
		"stopped": func(t *testing.T, f failedImplementationFixture, parked domain.Run, _ time.Time) {
			stopRunTask(t, f.store, parked.ID)
		},
		"superseded": func(t *testing.T, f failedImplementationFixture, _ domain.Run, _ time.Time) {
			if _, err := ReattemptProductionRun(t.Context(), f.store, ProductionReattemptSpec{
				ParentRunID: f.run.ID, Reason: "try again",
			}); err != nil {
				t.Fatal(err)
			}
		},
		"closed": func(t *testing.T, f failedImplementationFixture, parked domain.Run, _ time.Time) {
			closeWorkflowForTest(t, f.store, parked.ID, false)
		},
		"admitted": func(t *testing.T, f failedImplementationFixture, parked domain.Run, resetsAt time.Time) {
			f.driver.Script(productionInvocationID(parked.ID), execfake.StageScript{Outcome: execfake.OutcomeComplete})
			time.Sleep(time.Until(resetsAt))
			if err := dispatchParked(t, f, parked); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, parked, resetsAt := newAlternateAgentRetryParkedFixture(t)
				leave(t, f, parked, resetsAt)
				if run, found := alternateAgentRetryParkedRunFound(t, f); found {
					t.Errorf("parkedRun found %s, want none", run.ID)
				}
			})
		})
	}
}

func TestOnlyAnAttemptWithTheParksReasonOverAQuotaRefusalIsParked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		script execfake.StageScript
		reason string
	}{
		"another reason over a quota refusal": {
			quotaRefusalScript(domain.FailureCauseQuota, &domain.QuotaRefusal{Window: quotaTestWindow}), "try again",
		},
		"the park's reason over no quota refusal": {
			quotaRefusalScript(domain.FailureCauseServiceCapacity, nil), quotaParkReattemptReason,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFailedImplementationCampaignFixtureScript(t, tc.script)
				enrollQuotaPool(t, f)
				if _, err := f.engine.acceptProductionAttempt(t.Context(), f.run, f.attempt); err != nil {
					t.Fatal(err)
				}
				next, err := ReattemptProductionRun(t.Context(), f.store, ProductionReattemptSpec{
					ParentRunID: f.run.ID, Reason: tc.reason,
				})
				if err != nil {
					t.Fatal(err)
				}
				if run, found := alternateAgentRetryParkedRunFound(t, f); found {
					t.Errorf("parkedRun found %s over reattempt %s, want none", run.ID, next.Run.Run.ID)
				}
			})
		})
	}
}
