package observe

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/observe/observedb"
)

func untilMilestone(kind domain.RunMilestoneKind, invocation domain.InvocationID) domain.RunMilestone {
	return domain.RunMilestone{RunID: followRun, Kind: kind, InvocationID: &invocation, RecordedAt: followAt(1)}
}

func mustParseUntil(t *testing.T, text string) Until {
	t.Helper()
	until, err := ParseUntil(text)
	if err != nil {
		t.Fatalf("ParseUntil(%q): %v", text, err)
	}
	return until
}

func TestUntilConditionsHoldOnlyOnTheirCheckpoint(t *testing.T) {
	t.Parallel()
	const (
		spec domain.InvocationID = "inv-spec"
		impl domain.InvocationID = "inv-impl"
	)
	admissions := []observedb.Admission{
		{InvocationID: spec, Stage: string(domain.StageNameSpecification)},
		{InvocationID: impl, Stage: "implement"},
	}
	snap := func(milestones []domain.RunMilestone, items ...observedb.AttentionItem) observedb.Snapshot {
		return observedb.Snapshot{
			Observation:    domain.RunObservation{RunID: followRun, Milestones: milestones},
			Admissions:     admissions,
			AttentionItems: items,
		}
	}
	decision := []domain.Action{domain.ActionApprove}
	for _, tc := range []struct {
		name     string
		until    string
		snapshot observedb.Snapshot
		want     bool
	}{
		{
			name: "card requesting a decision", until: "card=spec_approval", want: true,
			snapshot: snap(nil, observedb.AttentionItem{Type: domain.AttentionSpecApproval, RequestedDecision: decision}),
		},
		{
			name: "card requesting nothing", until: "card=spec_approval",
			snapshot: snap(nil, observedb.AttentionItem{Type: domain.AttentionSpecApproval}),
		},
		{
			name: "implementation started", until: "stage-started=implementation", want: true,
			snapshot: snap([]domain.RunMilestone{untilMilestone(domain.MilestoneInvocationStarted, impl)}),
		},
		{
			name: "implementation finished", until: "stage-finished=implementation", want: true,
			snapshot: snap([]domain.RunMilestone{
				untilMilestone(domain.MilestoneInvocationStarted, impl),
				untilMilestone(domain.MilestoneTerminalRecorded, impl),
			}),
		},
		{
			name: "park ended by an admission", until: "park-ended", want: true,
			snapshot: snap([]domain.RunMilestone{untilMilestone(domain.MilestoneInvocationAdmitted, impl)}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mustParseUntil(t, tc.until).Holds(tc.snapshot); got != tc.want {
				t.Fatalf("%s holds = %v, want %v", tc.until, got, tc.want)
			}
		})
	}
}

type scriptedSnapshots struct {
	snapshots []observedb.Snapshot
	reads     int
}

func (s *scriptedSnapshots) ObserveSnapshot(context.Context, domain.RunID) (observedb.Snapshot, error) {
	s.reads++
	return s.snapshots[min(s.reads, len(s.snapshots))-1], nil
}

func parkedSnapshot(milestones ...domain.RunMilestone) observedb.Snapshot {
	return observedb.Snapshot{Observation: domain.RunObservation{
		RunID: followRun,
		Milestones: append([]domain.RunMilestone{
			{RunID: followRun, Kind: domain.MilestoneRunSubmitted, RecordedAt: followAt(0)},
		}, milestones...),
	}}
}

func lastLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	return lines[len(lines)-1]
}

func TestWaitEndsWhenTheConditionHolds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		source := &scriptedSnapshots{snapshots: []observedb.Snapshot{
			parkedSnapshot(),
			parkedSnapshot(untilMilestone(domain.MilestoneInvocationAdmitted, followInvocation)),
		}}
		var out bytes.Buffer
		err := Wait(context.Background(), source, &out, WaitConfig{
			RunID: followRun, Until: mustParseUntil(t, "park-ended"), Timeout: time.Minute, Interval: time.Second,
		})
		if err != nil || ExitCode(err) != 0 {
			t.Fatalf("Wait = %v, want met", err)
		}
		if got := lastLine(out.String()); got != "until  park-ended  met" {
			t.Errorf("last line = %q", got)
		}
	})
}

func TestWaitTimesOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		source := &scriptedSnapshots{snapshots: []observedb.Snapshot{parkedSnapshot()}}
		var out bytes.Buffer
		err := Wait(context.Background(), source, &out, WaitConfig{
			RunID: followRun, Until: mustParseUntil(t, "park-ended"),
			Timeout: 10 * time.Second, Interval: 3 * time.Second,
		})
		if !errors.Is(err, ErrUntilTimeout) || ExitCode(err) != 1 {
			t.Fatalf("Wait = %v (exit %d), want %v and exit 1", err, ExitCode(err), ErrUntilTimeout)
		}
		if got := lastLine(out.String()); got != "until  park-ended  timed out" {
			t.Errorf("last line = %q", got)
		}
	})
}
