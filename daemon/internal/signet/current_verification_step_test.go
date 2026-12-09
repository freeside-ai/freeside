package signet_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

func TestRunTimelineServesTheCurrentVerificationStepOnlyFromTheOption(t *testing.T) {
	t.Parallel()
	runID := domain.RunID("run-verifying")
	step := signet.CurrentVerificationStep{
		Ordinal: 1, StepCount: 3, Argv: []string{"go", "test", "./..."},
		StartedAt: time.Date(2026, 8, 12, 12, 30, 0, 0, time.UTC),
	}
	for _, test := range []struct {
		name string
		opts []signet.Option
		want *signet.CurrentVerificationStep
	}{
		{name: "with the option", want: &step, opts: []signet.Option{
			signet.WithVerificationProgress(func(id domain.RunID) *signet.CurrentVerificationStep {
				if id != runID {
					return nil
				}
				served := step
				return &served
			}),
		}},
		{name: "without the option"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newCorpusFixture(t, test.opts...)
			f.seedAuthIdentity(t)
			f.seedPublishedRun(t, runID, "inv-verifying-attempt")
			timeline, err := f.service.GetRunTimeline(t.Context(), runID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(timeline.CurrentVerificationStep, test.want) {
				t.Errorf("current verification step = %+v, want %+v", timeline.CurrentVerificationStep, test.want)
			}
		})
	}
}
