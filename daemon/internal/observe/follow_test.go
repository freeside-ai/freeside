package observe

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	fixtureRun                   domain.RunID        = "run-follow"
	fixtureInvocation            domain.InvocationID = "inv-1"
	fixturePublicationInvocation domain.InvocationID = "publish-production-run-follow"
	testInterval                                     = time.Millisecond
)

var fixtureBase = time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)

func at(seconds int) time.Time {
	return fixtureBase.Add(time.Duration(seconds) * time.Second)
}

func invocationMilestone(kind domain.RunMilestoneKind, seconds int) domain.RunMilestone {
	return ownedInvocationMilestone(kind, seconds, fixtureInvocation)
}

func ownedInvocationMilestone(
	kind domain.RunMilestoneKind, seconds int, invocation domain.InvocationID,
) domain.RunMilestone {
	return domain.RunMilestone{
		RunID: fixtureRun, Kind: kind, InvocationID: &invocation, RecordedAt: at(seconds),
	}
}

func terminalMilestone(seconds int, terminal domain.ObservedInvocationStatus) domain.RunMilestone {
	m := invocationMilestone(domain.MilestoneTerminalRecorded, seconds)
	m.Terminal = &terminal
	return m
}

func blockedMilestone(seconds int, reason domain.RunHoldReason) domain.RunMilestone {
	m := invocationMilestone(domain.MilestonePublicationBlocked, seconds)
	m.Reason = &reason
	return m
}

func invocationObservation(
	status domain.ObservedInvocationStatus, live bool, seconds int,
) domain.InvocationObservation {
	return domain.InvocationObservation{
		InvocationID: fixtureInvocation, RunID: fixtureRun,
		Status: status, Live: live, ObservedAt: at(seconds),
	}
}

func hold(reason domain.RunHoldReason, first, last int) *domain.RunHoldObservation {
	invocation := fixtureInvocation
	return &domain.RunHoldObservation{
		RunID: fixtureRun, InvocationID: &invocation, Reason: reason,
		FirstObservedAt: at(first), LastObservedAt: at(last),
	}
}

func snapshot(
	t *testing.T,
	milestones []domain.RunMilestone,
	held *domain.RunHoldObservation,
	observations ...domain.InvocationObservation,
) domain.RunObservation {
	t.Helper()
	o := domain.RunObservation{
		RunID: fixtureRun, Milestones: milestones, Hold: held, Invocations: observations,
	}
	if err := o.Validate(); err != nil {
		t.Fatalf("fixture aggregate is invalid: %v", err)
	}
	return o
}

type scriptedObserver struct {
	t         *testing.T
	snapshots []domain.RunObservation
	stop      context.CancelFunc
	err       error
	calls     int
	runID     domain.RunID
}

type authenticatedScriptedObserver struct {
	*scriptedObserver
	conclusion Conclusion
}

func (o *authenticatedScriptedObserver) ObserveConclusion(
	ctx context.Context, runID domain.RunID,
) (domain.RunObservation, domain.RunConclusion, error) {
	observation, err := o.ObserveRun(ctx, runID)
	if err != nil {
		return domain.RunObservation{}, domain.RunConclusion{}, err
	}
	return observation, o.conclusion, nil
}

func (o *scriptedObserver) ObserveRun(
	_ context.Context, runID domain.RunID,
) (domain.RunObservation, error) {
	o.t.Helper()
	want := o.runID
	if want == "" {
		want = fixtureRun
	}
	if runID != want {
		o.t.Fatalf("followed run %q, want %q", runID, want)
	}
	if o.err != nil {
		return domain.RunObservation{}, o.err
	}
	index := min(o.calls, len(o.snapshots)-1)
	o.calls++
	if index == len(o.snapshots)-1 && o.stop != nil {
		o.stop()
	}
	return o.snapshots[index], nil
}

type stepClock struct {
	times []time.Time
	calls int
}

func (c *stepClock) now() time.Time {
	at := c.times[min(c.calls, len(c.times)-1)]
	c.calls++
	return at
}

type followResult struct {
	output string
	err    error
}

func runFollow(
	t *testing.T, snapshots []domain.RunObservation, clock []time.Time, cfg Config,
) followResult {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observer := &scriptedObserver{t: t, snapshots: snapshots, stop: cancel}
	steps := &stepClock{times: clock}
	cfg.RunID, cfg.Interval, cfg.Now = fixtureRun, testInterval, steps.now
	var out bytes.Buffer
	err := Follow(ctx, observer, &out, cfg)
	return followResult{output: out.String(), err: err}
}

func TestFollowUsesAuthenticatedConclusion(t *testing.T) {
	t.Parallel()
	verification := domain.HoldVerificationFindings
	observation := snapshot(t, []domain.RunMilestone{
		blockedMilestone(10, verification),
		ownedInvocationMilestone(domain.MilestonePublicationReady, 20, fixturePublicationInvocation),
	}, nil)
	observer := &authenticatedScriptedObserver{
		scriptedObserver: &scriptedObserver{t: t, snapshots: []domain.RunObservation{observation}},
		conclusion:       Conclusion{Outcome: OutcomePublished, Final: true},
	}
	var out bytes.Buffer
	err := Follow(context.Background(), observer, &out, Config{
		RunID: fixtureRun, Once: true, Now: func() time.Time { return at(30) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "outcome  published") ||
		strings.Contains(out.String(), "outcome  blocked") {
		t.Fatalf("authenticated follow output = %q, want published", out.String())
	}
}

func assertOutput(t *testing.T, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	gotLines, wantLines := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range max(len(gotLines), len(wantLines)) {
		g, w := "", ""
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if g != w {
			t.Fatalf("output line %d:\n got %q\nwant %q\n\nfull output:\n%s", i+1, g, w, got)
		}
	}
	t.Fatalf("output = %q, want %q", got, want)
}

func assertNoCompletionFraction(t *testing.T, output string) {
	t.Helper()
	for _, invented := range []string{"%", "percent", "complete=", "progress"} {
		if strings.Contains(strings.ToLower(output), invented) {
			t.Errorf("output invents progress (%q):\n%s", invented, output)
		}
	}
}

func TestFollowNormalRunToPublishedOutcome(t *testing.T) {
	t.Parallel()
	submitted := invocationMilestone(domain.MilestoneRunSubmitted, 0)
	admitted := invocationMilestone(domain.MilestoneInvocationAdmitted, 1)
	started := invocationMilestone(domain.MilestoneInvocationStarted, 1)
	exported := invocationMilestone(domain.MilestoneExecutionExportRecorded, 12)
	published := invocationMilestone(domain.MilestonePublicationReady, 30)
	terminal := terminalMilestone(36, domain.ObservedStatusCompleted)

	got := runFollow(t, []domain.RunObservation{
		snapshot(t, []domain.RunMilestone{submitted}, nil,
			invocationObservation(domain.ObservedStatusPending, false, 0)),
		snapshot(t, []domain.RunMilestone{submitted, admitted, started}, nil,
			invocationObservation(domain.ObservedStatusRunning, true, 2)),
		snapshot(t, []domain.RunMilestone{submitted, admitted, started, exported}, nil,
			invocationObservation(domain.ObservedStatusRunning, true, 12)),
		snapshot(t, []domain.RunMilestone{submitted, admitted, started, exported, published}, nil,
			invocationObservation(domain.ObservedStatusCompleted, false, 30)),
		snapshot(t, []domain.RunMilestone{
			submitted, admitted, started, exported, published, terminal,
		}, nil, invocationObservation(domain.ObservedStatusCompleted, false, 30)),
		snapshot(t, []domain.RunMilestone{
			submitted, admitted, started, exported, published, terminal,
		}, nil, invocationObservation(domain.ObservedStatusCompleted, false, 30)),
	}, []time.Time{at(0), at(2), at(12), at(30), at(36), at(36)}, Config{})

	if got.err != nil {
		t.Fatalf("follow: %v", got.err)
	}
	assertOutput(t, got.output, `run run-follow
2026-08-01T12:00:00Z  run_submitted  invocation=inv-1
status  elapsed=0s  last-observed=2026-08-01T12:00:00Z
  hold  none
  invocation  inv-1  status=pending  liveness=observed_idle  observed-at=2026-08-01T12:00:00Z
2026-08-01T12:00:01Z  invocation_admitted  invocation=inv-1
2026-08-01T12:00:01Z  invocation_started  invocation=inv-1
status  elapsed=2s  last-observed=2026-08-01T12:00:02Z
  hold  none
  invocation  inv-1  status=running  liveness=observed_live  observed-at=2026-08-01T12:00:02Z
2026-08-01T12:00:12Z  execution_export_recorded  invocation=inv-1
status  elapsed=12s  last-observed=2026-08-01T12:00:12Z
  hold  none
  invocation  inv-1  status=running  liveness=observed_live  observed-at=2026-08-01T12:00:12Z
2026-08-01T12:00:30Z  publication_ready  invocation=inv-1
status  elapsed=30s  last-observed=2026-08-01T12:00:30Z
  hold  none
  invocation  inv-1  status=completed  liveness=terminal  observed-at=2026-08-01T12:00:30Z
2026-08-01T12:00:36Z  terminal_recorded  invocation=inv-1  terminal=completed
status  elapsed=36s  last-observed=2026-08-01T12:00:36Z
  hold  none
  invocation  inv-1  status=completed  liveness=terminal  observed-at=2026-08-01T12:00:30Z
outcome  published
`)
	assertNoCompletionFraction(t, got.output)
}

func TestFollowHeldRunShowsTheClosedReason(t *testing.T) {
	t.Parallel()
	submitted := invocationMilestone(domain.MilestoneRunSubmitted, 0)
	got := runFollow(t, []domain.RunObservation{
		snapshot(t, []domain.RunMilestone{submitted}, hold(domain.HoldOperationStopped, 0, 0)),
		snapshot(t, []domain.RunMilestone{submitted}, hold(domain.HoldOperationStopped, 0, 10)),
	}, []time.Time{at(0), at(10)}, Config{})

	if got.err != nil {
		t.Fatalf("follow: %v", got.err)
	}
	assertOutput(t, got.output, `run run-follow
2026-08-01T12:00:00Z  run_submitted  invocation=inv-1
status  elapsed=0s  last-observed=2026-08-01T12:00:00Z
  hold  operation_stopped  invocation=inv-1  first-observed=2026-08-01T12:00:00Z  last-observed=2026-08-01T12:00:00Z
  invocation  inv-1  liveness=never_observed
status  elapsed=10s  last-observed=2026-08-01T12:00:10Z
  hold  operation_stopped  invocation=inv-1  first-observed=2026-08-01T12:00:00Z  last-observed=2026-08-01T12:00:10Z
  invocation  inv-1  liveness=never_observed
outcome  pending
`)
	assertNoCompletionFraction(t, got.output)
}

func TestConcludeClassifiesTheTimeline(t *testing.T) {
	t.Parallel()
	for _, state := range AllSupervisionStates {
		if !state.valid() {
			t.Fatalf("supervision state %q is invalid", state)
		}
	}
	if SupervisionState("").valid() {
		t.Fatal("empty supervision state reported valid")
	}
	verification := domain.HoldVerificationFindings
	canceled := domain.ObservedStatusCanceled
	gone := domain.ObservedStatusGone
	for _, tc := range []struct {
		name       string
		milestones []domain.RunMilestone
		want       Conclusion
	}{
		{
			name: "nothing terminal is pending",
			milestones: []domain.RunMilestone{
				invocationMilestone(domain.MilestoneInvocationStarted, 1),
			},
			want: Conclusion{Outcome: OutcomePending},
		},
		{
			name: "a completed execution still awaits publication",
			milestones: []domain.RunMilestone{
				terminalMilestone(10, domain.ObservedStatusCompleted),
			},
			want: Conclusion{Outcome: OutcomePending},
		},
		{
			name: "a cancelled execution is a final failure",
			milestones: []domain.RunMilestone{
				terminalMilestone(10, domain.ObservedStatusCanceled),
			},
			want: Conclusion{Outcome: OutcomeFailed, Terminal: &canceled, Final: true},
		},
		{
			name:       "a lost session is final",
			milestones: []domain.RunMilestone{terminalMilestone(10, domain.ObservedStatusGone)},
			want:       Conclusion{Outcome: OutcomeLost, Terminal: &gone, Final: true},
		},
		{
			name: "publication readiness is the run's outcome",
			milestones: []domain.RunMilestone{
				terminalMilestone(10, domain.ObservedStatusCompleted),
				invocationMilestone(domain.MilestonePublicationReady, 20),
			},
			want: Conclusion{Outcome: OutcomePublished, Final: true},
		},
		{
			name: "a definitive block outranks a ready publication",
			milestones: []domain.RunMilestone{
				invocationMilestone(domain.MilestonePublicationReady, 20),
				blockedMilestone(30, domain.HoldVerificationFindings),
			},
			want: Conclusion{Outcome: OutcomeBlocked, Reason: &verification, Final: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Conclude(domain.RunObservation{RunID: fixtureRun, Milestones: tc.milestones})
			if got.Outcome != tc.want.Outcome || got.Final != tc.want.Final {
				t.Fatalf("conclude = %+v, want %+v", got, tc.want)
			}
			if err := got.Validate(); err != nil {
				t.Errorf("Conclude built an invalid conclusion: %v", err)
			}
			if !equalReason(got.Reason, tc.want.Reason) {
				t.Errorf("conclude reason = %v, want %v", got.Reason, tc.want.Reason)
			}
			if !equalTerminal(got.Terminal, tc.want.Terminal) {
				t.Errorf("conclude terminal = %v, want %v", got.Terminal, tc.want.Terminal)
			}
		})
	}
}

func equalReason(got, want *domain.RunHoldReason) bool {
	if got == nil || want == nil {
		return got == want
	}
	return *got == *want
}

func equalTerminal(got, want *domain.ObservedInvocationStatus) bool {
	if got == nil || want == nil {
		return got == want
	}
	return *got == *want
}

func TestFollowEscapesHostileIdentifiers(t *testing.T) {
	t.Parallel()
	const (
		hostileRun        domain.RunID        = "run-x\noutcome  published"
		hostileInvocation domain.InvocationID = "inv-\x1b[31mred\x1b[0m"
	)
	invocation := hostileInvocation
	milestone := domain.RunMilestone{
		RunID: hostileRun, Kind: domain.MilestoneRunSubmitted,
		InvocationID: &invocation, RecordedAt: at(0),
	}
	observation := domain.RunObservation{
		RunID: hostileRun, Milestones: []domain.RunMilestone{milestone},
		Hold: &domain.RunHoldObservation{
			RunID: hostileRun, InvocationID: &invocation,
			Reason:          domain.HoldOperationStopped,
			FirstObservedAt: at(0), LastObservedAt: at(0),
		},
	}
	if err := observation.Validate(); err != nil {
		t.Fatalf("hostile ids are rejected by the model, so this case cannot arise: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	steps := &stepClock{times: []time.Time{at(0)}}
	var out bytes.Buffer
	err := Follow(ctx, &scriptedObserver{
		t: t, snapshots: []domain.RunObservation{observation}, runID: hostileRun,
	}, &out, Config{RunID: hostileRun, Interval: testInterval, Once: true, Now: steps.now})
	if err != nil {
		t.Fatalf("follow: %v", err)
	}

	got := out.String()
	if strings.ContainsAny(got, "\x1b\r") {
		t.Errorf("terminal control bytes reached the display:\n%q", got)
	}
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	for i, line := range lines {
		if i < len(lines)-1 && strings.HasPrefix(line, "outcome  ") {
			t.Errorf("a hostile id forged an outcome line at %d:\n%q", i+1, got)
		}
		if line == "" {
			t.Errorf("a hostile id split the display across a blank line:\n%q", got)
		}
	}
	if lines[len(lines)-1] != "outcome  pending" {
		t.Errorf("the real outcome line is not last:\n%q", got)
	}
	if !strings.Contains(got, `run "run-x\noutcome  published"`) {
		t.Errorf("the run id was not quoted:\n%q", got)
	}
	if !strings.Contains(got, `invocation="inv-\x1b[31mred\x1b[0m"`) {
		t.Errorf("the invocation id was not quoted:\n%q", got)
	}
}
