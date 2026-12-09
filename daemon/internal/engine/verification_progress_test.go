package engine

import (
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestVerificationProgressFollowsTheRunningStepUntilVerificationEnds(t *testing.T) {
	t.Parallel()
	progress := NewVerificationProgress()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("east", 3600))
	report, end := progress.begin("run-1", func() time.Time { return at })
	if _, ok := progress.Current("run-1"); ok {
		t.Fatal("a step is current before verification reported one")
	}

	argv := []string{"go", "test", "./..."}
	report(verify.StepProgress{Ordinal: 0, StepCount: 3, Argv: argv})
	argv[0] = "rm"
	want := VerificationStep{Ordinal: 0, StepCount: 3, Argv: []string{"go", "test", "./..."}, StartedAt: at.UTC()}
	if got, ok := progress.Current("run-1"); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("first step = %+v, %v; want %+v", got, ok, want)
	}

	at = at.Add(time.Minute)
	report(verify.StepProgress{Ordinal: 2, StepCount: 3, Argv: []string{"bash", "check.sh"}})
	want = VerificationStep{Ordinal: 2, StepCount: 3, Argv: []string{"bash", "check.sh"}, StartedAt: at.UTC()}
	if got, ok := progress.Current("run-1"); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("next step = %+v, %v; want %+v", got, ok, want)
	}
	if _, ok := progress.Current(domain.RunID("run-2")); ok {
		t.Error("another run has a current step")
	}

	end()
	if got, ok := progress.Current("run-1"); ok {
		t.Errorf("step after verification ended = %+v, want none", got)
	}
}
