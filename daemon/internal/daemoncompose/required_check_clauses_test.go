package daemoncompose

import (
	"context"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func infrastructureFailureOfRuns(runs ...publish.CheckRun) publish.RequiredCheckObservation {
	infrastructure := domain.CheckFailureInfrastructure
	observation := publish.RequiredCheckObservation{
		State: domain.RequiredCheckFailed, FailureClass: &infrastructure, FailedRuns: runs,
	}
	for i, run := range runs {
		observation.FailedJobs = append(observation.FailedJobs, publish.FailedCheckJob{
			ID: int64(20 + i), RunID: run.ID, RunAttempt: run.Attempt, Name: "daemon / job " + strconv.Itoa(i),
		})
	}
	return observation
}

func convergeOnReadyItem(
	t *testing.T, r *ActiveResourceReconciler, item domain.AttentionItem, check publish.RequiredCheckObservation,
) error {
	t.Helper()
	binding := domain.ReadyItemPRBinding{Repo: "owner/repo", PRNumber: 450, BaseRef: "main", HeadSHA: item.PRHeadSHA}
	return r.convergeRequiredCheck(context.Background(), item.ID, binding, check, false, activeResourceTestTime)
}

func TestConvergeRequiredCheckEnqueuesARerunForEachFailedRunAttempt(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := activeReadyItem(t, st)
	r := &ActiveResourceReconciler{Store: st}
	check := infrastructureFailureOfRuns(publish.CheckRun{ID: 7, Attempt: 1}, publish.CheckRun{ID: 8, Attempt: 1})
	if err := convergeOnReadyItem(t, r, item, check); err != nil {
		t.Fatal(err)
	}
	want := []string{publish.CheckRerunKey(item.ID, 7, 1), publish.CheckRerunKey(item.ID, 8, 1)}
	if got := pendingReruns(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("intents %q, want %q", got, want)
	}
	if got := readActiveItem(t, st, item.ID); got.RequiredCheck == nil || got.RequiredCheck.Reruns != 1 {
		t.Fatalf("reading %+v, want one rerun counted for the failure", got.RequiredCheck)
	}
}

func TestConvergeRequiredCheckEnqueuesNoRerunWhenAnyAttemptAlreadyHasOne(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := activeReadyItem(t, st)
	r := &ActiveResourceReconciler{Store: st}
	if err := convergeOnReadyItem(t, r, item, infrastructureFailureOfRuns(publish.CheckRun{ID: 7, Attempt: 1})); err != nil {
		t.Fatal(err)
	}
	both := infrastructureFailureOfRuns(publish.CheckRun{ID: 7, Attempt: 1}, publish.CheckRun{ID: 8, Attempt: 1})
	if err := convergeOnReadyItem(t, r, item, both); err != nil {
		t.Fatal(err)
	}
	if got, want := pendingReruns(t, st), []string{publish.CheckRerunKey(item.ID, 7, 1)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("intents %q, want only the first failure's %q", got, want)
	}
	if got := readActiveItem(t, st, item.ID); got.RequiredCheck == nil || got.RequiredCheck.Reruns != 1 {
		t.Fatalf("reading %+v, want the count left at one", got.RequiredCheck)
	}
}

func TestConvergeRequiredCheckKeepsNoRerunIntentWhenTheCardWriteFails(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := activeReadyItem(t, st)
	r := &ActiveResourceReconciler{Store: st}
	check := infrastructureFailureOfRuns(publish.CheckRun{ID: 7, Attempt: 1})
	for i := range domain.MaxRequiredCheckFailedJobs {
		check.FailedJobs = append(check.FailedJobs, publish.FailedCheckJob{
			ID: int64(40 + i), RunID: 7, RunAttempt: 1, Name: "daemon / extra " + strconv.Itoa(i),
		})
	}
	if err := convergeOnReadyItem(t, r, item, check); err == nil {
		t.Fatal("a reading the card refuses was written")
	}
	if got := pendingReruns(t, st); len(got) != 0 {
		t.Fatalf("intents %q survived the refused card write, want none", got)
	}
	if got := readActiveItem(t, st, item.ID); got.RequiredCheck != nil || got.ItemVersion != item.ItemVersion {
		t.Fatalf("item = reading %+v at version %d, want it untouched", got.RequiredCheck, got.ItemVersion)
	}
}

func TestSameRequiredCheckReadingComparesEveryShownField(t *testing.T) {
	t.Parallel()
	infrastructure, code := domain.CheckFailureInfrastructure, domain.CheckFailureCode
	stored := domain.RequiredCheck{
		State: domain.RequiredCheckFailed, FailureClass: &infrastructure, HeadSHA: "cafed00d",
		FailedJobs: []string{"daemon / a"}, Reruns: 1, ObservedAt: activeResourceTestTime,
	}
	for name, change := range map[string]func(*domain.RequiredCheck){
		"state":          func(c *domain.RequiredCheck) { c.State = domain.RequiredCheckPending },
		"class":          func(c *domain.RequiredCheck) { c.FailureClass = &code },
		"class cleared":  func(c *domain.RequiredCheck) { c.FailureClass = nil },
		"head":           func(c *domain.RequiredCheck) { c.HeadSHA = "beefcafe" },
		"reruns":         func(c *domain.RequiredCheck) { c.Reruns = 2 },
		"failed job set": func(c *domain.RequiredCheck) { c.FailedJobs = []string{"daemon / b"} },
	} {
		next := stored
		change(&next)
		if sameRequiredCheckReading(&stored, next) {
			t.Errorf("%s changed and the reading compared equal", name)
		}
	}
	later := stored
	later.ObservedAt = activeResourceTestTime.Add(time.Hour)
	if !sameRequiredCheckReading(&stored, later) {
		t.Error("a later read of the same reading compared unequal")
	}
	if sameRequiredCheckReading(nil, stored) {
		t.Error("a first reading compared equal to no reading")
	}
}
