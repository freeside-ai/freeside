package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func validMilestone(kind RunMilestoneKind) RunMilestone {
	inv := InvocationID("inv-1")
	m := RunMilestone{
		RunID: "run-1", Kind: kind, InvocationID: &inv,
		RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	switch kind {
	case MilestoneTerminalRecorded:
		terminal := ObservedStatusCompleted
		m.Terminal = &terminal
	case MilestoneExecutionOutcomeRecorded:
		outcome := ExecutionOutcomeLost
		m.Outcome = &outcome
	case MilestonePublicationBlocked:
		reason := HoldTrustBlocked
		m.Reason = &reason
	case MilestoneRunSubmitted, MilestoneInvocationAdmitted,
		MilestoneInvocationStarted, MilestoneExecutionExportRecorded,
		MilestonePublicationReady, MilestoneWorkUnitCompleted,
		MilestoneVerificationStarted, MilestoneVerificationPassed,
		MilestoneVerificationFailed:
	}
	return m
}

func TestRunOutcomeRegistrationAndConclusion(t *testing.T) {
	for _, outcome := range AllRunOutcomes {
		if !outcome.valid() {
			t.Errorf("registered run outcome %q is invalid", outcome)
		}
	}
	if RunOutcome("").valid() || RunOutcome("shipped").valid() {
		t.Error("an unregistered run outcome validates")
	}

	reason := HoldVerificationFindings
	conclusion := ConcludeRun(RunObservation{
		RunID: "run-1",
		Milestones: []RunMilestone{{
			RunID: "run-1", Kind: MilestonePublicationBlocked,
			InvocationID: ptr(InvocationID("inv-1")), Reason: &reason,
			RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		}},
	})
	if conclusion.Outcome != RunOutcomeBlocked || conclusion.Reason == nil ||
		*conclusion.Reason != reason || !conclusion.Final {
		t.Fatalf("ConcludeRun() = %+v, want final verification block", conclusion)
	}
	if err := conclusion.Validate(); err != nil {
		t.Fatalf("ConcludeRun().Validate() = %v", err)
	}
}

func TestConcludeRunWorkUnitCompletedOutranksPublication(t *testing.T) {
	inv := InvocationID("publish-production-run-1")
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	reason := HoldBaseAdvanced
	milestones := []RunMilestone{
		{
			RunID: "run-1", Kind: MilestonePublicationBlocked, InvocationID: &inv,
			Reason: &reason, RecordedAt: base,
		},
		{
			RunID: "run-1", Kind: MilestonePublicationReady, InvocationID: &inv,
			RecordedAt: base.Add(time.Minute),
		},
		{
			RunID: "run-1", Kind: MilestoneWorkUnitCompleted, InvocationID: &inv,
			RecordedAt: base.Add(2 * time.Minute),
		},
	}
	got := ConcludeRun(RunObservation{RunID: "run-1", Milestones: milestones})
	want := RunConclusion{Outcome: RunOutcomeCompleted, Final: true}
	if got != want {
		t.Fatalf("ConcludeRun(completed) = %+v, want %+v", got, want)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("ConcludeRun(completed).Validate() = %v", err)
	}
	reordered := []RunMilestone{milestones[2], milestones[0], milestones[1]}
	if got := ConcludeRun(RunObservation{RunID: "run-1", Milestones: reordered}); got != want {
		t.Fatalf("ConcludeRun(completed first) = %+v, want %+v", got, want)
	}
	concludedAt, ok := RunObservation{RunID: "run-1", Milestones: milestones}.ConcludedAt()
	if !ok || !concludedAt.Equal(base.Add(2*time.Minute)) {
		t.Fatalf("ConcludedAt() = %v, %v, want the completion instant", concludedAt, ok)
	}
}

func TestPublicationReadyStands(t *testing.T) {
	inv := InvocationID("publish-production-run-1")
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	reason := HoldBaseAdvanced
	ready := RunMilestone{RunID: "run-1", Kind: MilestonePublicationReady, InvocationID: &inv, RecordedAt: at}
	blocked := RunMilestone{RunID: "run-1", Kind: MilestonePublicationBlocked, InvocationID: &inv, Reason: &reason, RecordedAt: at}
	submitted := RunMilestone{RunID: "run-1", Kind: MilestoneRunSubmitted, InvocationID: &inv, RecordedAt: at}
	for _, tc := range []struct {
		name       string
		milestones []RunMilestone
		want       bool
	}{
		{"no milestones", nil, false},
		{"no ready", []RunMilestone{submitted, blocked}, false},
		{"ready alone", []RunMilestone{submitted, ready}, true},
		{"ready after block", []RunMilestone{blocked, ready}, true},
		{"ready before block", []RunMilestone{ready, blocked}, false},
	} {
		if got := PublicationReadyStands(RunObservation{RunID: "run-1", Milestones: tc.milestones}); got != tc.want {
			t.Errorf("%s: PublicationReadyStands() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRunConclusionValidateCompletedShape(t *testing.T) {
	if err := (RunConclusion{Outcome: RunOutcomeCompleted, Final: true}).Validate(); err != nil {
		t.Fatalf("completed final: Validate() = %v", err)
	}
	reason := HoldBaseAdvanced
	terminal := ObservedStatusCompleted
	for _, tc := range []struct {
		name string
		c    RunConclusion
	}{
		{"not final", RunConclusion{Outcome: RunOutcomeCompleted}},
		{"with reason", RunConclusion{Outcome: RunOutcomeCompleted, Reason: &reason, Final: true}},
		{"with terminal", RunConclusion{Outcome: RunOutcomeCompleted, Terminal: &terminal, Final: true}},
	} {
		if err := tc.c.Validate(); !errors.Is(err, ErrRunOutcomeDetailMismatch) {
			t.Errorf("%s: Validate() = %v, want %v", tc.name, err, ErrRunOutcomeDetailMismatch)
		}
	}
}

func TestRunConclusionValidateSettledShape(t *testing.T) {
	reason := HoldBaseAdvanced
	terminal := ObservedStatusCanceled
	for _, outcome := range []RunOutcome{RunOutcomeHandedOff, RunOutcomeStopped, RunOutcomeAbandoned} {
		if err := (RunConclusion{Outcome: outcome, Final: true}).Validate(); err != nil {
			t.Errorf("%s final: Validate() = %v", outcome, err)
		}
		for _, tc := range []struct {
			name string
			c    RunConclusion
		}{
			{"not final", RunConclusion{Outcome: outcome}},
			{"with reason", RunConclusion{Outcome: outcome, Reason: &reason, Final: true}},
			{"with terminal", RunConclusion{Outcome: outcome, Terminal: &terminal, Final: true}},
		} {
			if err := tc.c.Validate(); !errors.Is(err, ErrRunOutcomeDetailMismatch) {
				t.Errorf("%s %s: Validate() = %v, want %v", outcome, tc.name, err, ErrRunOutcomeDetailMismatch)
			}
		}
	}
}

func TestSettleRunConclusion(t *testing.T) {
	pending := RunConclusion{Outcome: RunOutcomePending}
	unobserved := RunConclusion{Outcome: RunOutcomeUnobserved}
	reason := HoldVerificationFindings
	terminal := ObservedStatusFailed
	ended := RunObservation{RunID: "run-1", Invocations: []InvocationObservation{{
		InvocationID: "inv-1", RunID: "run-1", Status: ObservedStatusCompleted,
		ObservedAt: time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC),
	}}}
	inFlight := func(status ObservedInvocationStatus) RunObservation {
		o := ended
		o.Invocations = append(append([]InvocationObservation{}, ended.Invocations...), InvocationObservation{
			InvocationID: "inv-2", RunID: "run-1", Status: status, Live: true,
			ObservedAt: time.Date(2026, 11, 10, 12, 1, 0, 0, time.UTC),
		})
		return o
	}
	reviewing := ended
	reviewing.Invocations = append(append([]InvocationObservation{}, ended.Invocations...), InvocationObservation{
		InvocationID: "inv-review", RunID: "run-1", Status: ObservedStatusRunning,
		ObservedAt: time.Date(2026, 11, 10, 12, 1, 0, 0, time.UTC),
	})
	run := Run{ID: "run-1", Stages: []Stage{{ID: "stage-1", RunID: "run-1", Attempts: []Attempt{
		{ID: "attempt-1", StageID: "stage-1", Number: 1, InvocationID: "inv-1"},
		{ID: "attempt-2", StageID: "stage-1", Number: 2, InvocationID: "inv-2"},
	}}}}
	settled := func(outcome RunOutcome) RunConclusion { return RunConclusion{Outcome: outcome, Final: true} }
	all := RunEnding{HandedOff: true, Stopped: true, Abandoned: true}
	for _, tc := range []struct {
		name        string
		conclusion  RunConclusion
		observation RunObservation
		ending      RunEnding
		want        RunConclusion
	}{
		{"no ending", pending, ended, RunEnding{}, pending},
		{"handed off", pending, ended, RunEnding{HandedOff: true}, settled(RunOutcomeHandedOff)},
		{"stopped", pending, ended, RunEnding{Stopped: true}, settled(RunOutcomeStopped)},
		{"abandoned", pending, ended, RunEnding{Abandoned: true}, settled(RunOutcomeAbandoned)},
		{
			"unobserved abandoned", unobserved,
			RunObservation{RunID: "run-1"},
			RunEnding{Abandoned: true},
			settled(RunOutcomeAbandoned),
		},
		{"hand-off outranks stop", pending, ended, all, settled(RunOutcomeHandedOff)},
		{
			"stop outranks abandonment", pending, ended,
			RunEnding{Stopped: true, Abandoned: true},
			settled(RunOutcomeStopped),
		},
		{"abandoned while running", pending, inFlight(ObservedStatusRunning), RunEnding{Abandoned: true}, pending},
		{"abandoned while pending", pending, inFlight(ObservedStatusPending), RunEnding{Abandoned: true}, pending},
		{
			"abandoned while a review row runs", pending, reviewing,
			RunEnding{Abandoned: true},
			settled(RunOutcomeAbandoned),
		},
		{
			"stopped while running", pending, inFlight(ObservedStatusRunning),
			RunEnding{Stopped: true},
			settled(RunOutcomeStopped),
		},
		{
			"handed off while running", pending, inFlight(ObservedStatusRunning),
			RunEnding{HandedOff: true},
			settled(RunOutcomeHandedOff),
		},
		{"completed kept", settled(RunOutcomeCompleted), ended, all, settled(RunOutcomeCompleted)},
		{"published kept", settled(RunOutcomePublished), ended, all, settled(RunOutcomePublished)},
		{
			"blocked kept",
			RunConclusion{Outcome: RunOutcomeBlocked, Reason: &reason, Final: true},
			ended, all,
			RunConclusion{Outcome: RunOutcomeBlocked, Reason: &reason, Final: true},
		},
		{
			"failed kept",
			RunConclusion{Outcome: RunOutcomeFailed, Terminal: &terminal, Final: true},
			ended, all,
			RunConclusion{Outcome: RunOutcomeFailed, Terminal: &terminal, Final: true},
		},
	} {
		got := SettleRunConclusion(run, tc.conclusion, tc.observation, tc.ending)
		if got.Outcome != tc.want.Outcome || got.Final != tc.want.Final ||
			got.Reason != tc.want.Reason || got.Terminal != tc.want.Terminal {
			t.Errorf("%s: SettleRunConclusion() = %+v, want %+v", tc.name, got, tc.want)
		}
		if err := got.Validate(); err != nil {
			t.Errorf("%s: settled conclusion Validate() = %v", tc.name, err)
		}
	}
}

func TestConcludeRunNeverSettles(t *testing.T) {
	settled := map[RunOutcome]bool{
		RunOutcomeHandedOff: true, RunOutcomeStopped: true, RunOutcomeAbandoned: true,
	}
	observations := []RunObservation{{RunID: "run-1"}}
	for _, kind := range AllRunMilestoneKinds {
		observations = append(observations, RunObservation{
			RunID: "run-1", Milestones: []RunMilestone{validMilestone(kind)},
		})
	}
	for _, status := range AllObservedInvocationStatuses {
		milestone := validMilestone(MilestoneTerminalRecorded)
		milestone.Terminal = &status
		observations = append(observations,
			RunObservation{RunID: "run-1", Milestones: []RunMilestone{milestone}},
			RunObservation{RunID: "run-1", Invocations: []InvocationObservation{{
				InvocationID: "inv-1", RunID: "run-1", Status: status,
				ObservedAt: time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC),
			}}},
		)
	}
	for _, observation := range observations {
		if got := ConcludeRun(observation); settled[got.Outcome] {
			t.Errorf("ConcludeRun(%+v) = %s, a settled outcome", observation, got.Outcome)
		}
	}
}

func TestLifecycleOf(t *testing.T) {
	for _, lifecycle := range AllRunLifecycles {
		if !lifecycle.valid() {
			t.Errorf("registered lifecycle %q is invalid", lifecycle)
		}
	}
	if RunLifecycle("").valid() || RunLifecycle("done").valid() {
		t.Error("an unregistered lifecycle validates")
	}
	wantAlone := map[RunOutcome]RunLifecycle{
		RunOutcomeUnobserved: RunLifecycleFinished,
		RunOutcomePending:    RunLifecycleActive,
		RunOutcomePublished:  RunLifecycleActive,
		RunOutcomeBlocked:    RunLifecycleActive,
		RunOutcomeFailed:     RunLifecycleFinished,
		RunOutcomeLost:       RunLifecycleFinished,
		RunOutcomeCompleted:  RunLifecycleFinished,
		RunOutcomeHandedOff:  RunLifecycleFinished,
		RunOutcomeStopped:    RunLifecycleFinished,
		RunOutcomeAbandoned:  RunLifecycleFinished,
	}
	if len(wantAlone) != len(AllRunOutcomes) {
		t.Fatalf("lifecycle table covers %d outcomes, registry has %d", len(wantAlone), len(AllRunOutcomes))
	}
	for _, outcome := range AllRunOutcomes {
		conclusion := RunConclusion{Outcome: outcome}
		if got := LifecycleOf(conclusion, false); got != wantAlone[outcome] {
			t.Errorf("LifecycleOf(%s, alone) = %s, want %s", outcome, got, wantAlone[outcome])
		}
		if got := LifecycleOf(conclusion, true); got != RunLifecycleFinished {
			t.Errorf("LifecycleOf(%s, superseded) = %s, want finished", outcome, got)
		}
	}
	if got := LifecycleOf(RunConclusion{}, false); got != RunLifecycleFinished {
		t.Errorf("LifecycleOf(zero outcome) = %s, want finished", got)
	}
}

func TestConcludeRunClearsPriorTerminalWhenAnotherAttemptMakesProgress(t *testing.T) {
	failed := ObservedStatusFailed
	first := InvocationID("inv-1")
	second := InvocationID("inv-2")
	observation := RunObservation{
		RunID: "run-1",
		Milestones: []RunMilestone{
			{RunID: "run-1", Kind: MilestoneTerminalRecorded, InvocationID: &first, Terminal: &failed},
			{RunID: "run-1", Kind: MilestoneInvocationAdmitted, InvocationID: &second},
		},
	}
	if got := ConcludeRun(observation); got.Outcome != RunOutcomePending || got.Final {
		t.Fatalf("ConcludeRun() = %+v, want pending retry", got)
	}

	observation.Milestones[1].InvocationID = &first
	if got := ConcludeRun(observation); got.Outcome != RunOutcomeFailed || !got.Final {
		t.Fatalf("ConcludeRun() after same-attempt replay = %+v, want failed final", got)
	}
}

func TestConcludeRunEmptyHistoryIsUnobserved(t *testing.T) {
	got := ConcludeRun(RunObservation{RunID: "run-1"})
	if got.Outcome != RunOutcomeUnobserved || got.Final ||
		got.Reason != nil || got.Terminal != nil {
		t.Fatalf("ConcludeRun(empty) = %+v, want non-final unobserved", got)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("ConcludeRun(empty).Validate() = %v", err)
	}

	boundary := ConcludeRun(RunObservation{
		RunID:      "run-1",
		Milestones: []RunMilestone{validMilestone(MilestoneRunSubmitted)},
	})
	if boundary.Outcome != RunOutcomePending || boundary.Final {
		t.Fatalf("ConcludeRun(one milestone) = %+v, want pending", boundary)
	}

	live := ConcludeRun(RunObservation{
		RunID: "run-1",
		Invocations: []InvocationObservation{{
			InvocationID: "inv-1", RunID: "run-1",
			Status: ObservedStatusRunning, Live: true,
			ObservedAt: time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC),
		}},
	})
	if live.Outcome != RunOutcomePending || live.Final {
		t.Fatalf("ConcludeRun(live invocation, no milestone) = %+v, want pending", live)
	}

	terminalObs := ConcludeRun(RunObservation{
		RunID: "run-1",
		Invocations: []InvocationObservation{{
			InvocationID: "inv-1", RunID: "run-1",
			Status: ObservedStatusFailed, Live: false,
			ObservedAt: time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC),
		}},
	})
	if terminalObs.Outcome != RunOutcomeUnobserved || terminalObs.Final {
		t.Fatalf("ConcludeRun(terminal invocation, no milestone) = %+v, want unobserved", terminalObs)
	}
}

func TestRunMilestoneValidatePerKind(t *testing.T) {
	for _, kind := range AllRunMilestoneKinds {
		m := validMilestone(kind)
		if err := m.Validate(); err != nil {
			t.Errorf("kind %s: valid fixture rejected: %v", kind, err)
		}
	}

	terminal := ObservedStatusCompleted
	outcome := ExecutionOutcomeFailed
	reason := HoldRecipeRevoked
	mutations := []struct {
		name   string
		mutate func(*RunMilestone)
		want   error
	}{
		{"missing run id", func(m *RunMilestone) { m.RunID = "" }, ErrEmptyID},
		{"invalid kind", func(m *RunMilestone) { m.Kind = "sideways" }, ErrInvalidRunMilestoneKind},
		{"zero kind", func(m *RunMilestone) { m.Kind = "" }, ErrInvalidRunMilestoneKind},
		{"empty invocation id", func(m *RunMilestone) { empty := InvocationID(""); m.InvocationID = &empty }, ErrEmptyID},
		{"missing invocation id", func(m *RunMilestone) { m.InvocationID = nil }, ErrMilestoneDetailMismatch},
		{"zero recorded_at", func(m *RunMilestone) { m.RecordedAt = time.Time{} }, ErrMissingTimestamp},
		{"non-UTC recorded_at", func(m *RunMilestone) {
			m.RecordedAt = m.RecordedAt.In(time.FixedZone("PST", -8*3600))
		}, ErrTimestampNotUTC},
		{"terminal on submitted", func(m *RunMilestone) { m.Terminal = &terminal }, ErrMilestoneDetailMismatch},
		{"outcome on submitted", func(m *RunMilestone) { m.Outcome = &outcome }, ErrMilestoneDetailMismatch},
		{"reason on submitted", func(m *RunMilestone) { m.Reason = &reason }, ErrMilestoneDetailMismatch},
	}
	for _, tc := range mutations {
		m := validMilestone(MilestoneRunSubmitted)
		tc.mutate(&m)
		if err := m.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate() = %v, want %v", tc.name, err, tc.want)
		}
	}

	detail := []struct {
		name   string
		mutate func(*RunMilestone)
		want   error
	}{
		{"terminal without status", func(m *RunMilestone) { m.Terminal = nil }, ErrMilestoneDetailMismatch},
		{"terminal live status", func(m *RunMilestone) { running := ObservedStatusRunning; m.Terminal = &running }, ErrInvalidObservedStatus},
		{"terminal invalid status", func(m *RunMilestone) { bad := ObservedInvocationStatus("done"); m.Terminal = &bad }, ErrInvalidObservedStatus},
	}
	for _, tc := range detail {
		m := validMilestone(MilestoneTerminalRecorded)
		tc.mutate(&m)
		if err := m.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate() = %v, want %v", tc.name, err, tc.want)
		}
	}
	{
		m := validMilestone(MilestoneTerminalRecorded)
		gone := ObservedStatusGone
		m.Terminal = &gone
		if err := m.Validate(); err != nil {
			t.Errorf("terminal gone: Validate() = %v, want nil (a lost session is a recordable terminal class)", err)
		}
	}
	{
		m := validMilestone(MilestoneExecutionOutcomeRecorded)
		bad := ExecutionOutcomeStatus("crashed")
		m.Outcome = &bad
		if err := m.Validate(); !errors.Is(err, ErrInvalidExecOutcome) {
			t.Errorf("invalid outcome: Validate() = %v, want %v", err, ErrInvalidExecOutcome)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*RunMilestone)
	}{
		{"terminal", func(m *RunMilestone) { m.Terminal = &terminal }},
		{"outcome", func(m *RunMilestone) { m.Outcome = &outcome }},
		{"reason", func(m *RunMilestone) { m.Reason = &reason }},
		{"no invocation", func(m *RunMilestone) { m.InvocationID = nil }},
	} {
		m := validMilestone(MilestoneWorkUnitCompleted)
		tc.mutate(&m)
		if err := m.Validate(); !errors.Is(err, ErrMilestoneDetailMismatch) {
			t.Errorf("work_unit_completed with %s: Validate() = %v, want %v",
				tc.name, err, ErrMilestoneDetailMismatch)
		}
	}
	{
		m := validMilestone(MilestonePublicationBlocked)
		bad := RunHoldReason("because")
		m.Reason = &bad
		if err := m.Validate(); !errors.Is(err, ErrInvalidRunHoldReason) {
			t.Errorf("invalid reason: Validate() = %v, want %v", err, ErrInvalidRunHoldReason)
		}
		m.Reason = nil
		if err := m.Validate(); !errors.Is(err, ErrMilestoneDetailMismatch) {
			t.Errorf("blocked without reason: Validate() = %v, want %v", err, ErrMilestoneDetailMismatch)
		}
	}
}

func TestInvocationObservationValidate(t *testing.T) {
	valid := InvocationObservation{
		InvocationID: "inv-1", RunID: "run-1",
		Status: ObservedStatusRunning, Live: true,
		ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid observation rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*InvocationObservation)
		want   error
	}{
		{"missing invocation id", func(o *InvocationObservation) { o.InvocationID = "" }, ErrEmptyID},
		{"missing run id", func(o *InvocationObservation) { o.RunID = "" }, ErrEmptyID},
		{"invalid status", func(o *InvocationObservation) { o.Status = "paused" }, ErrInvalidObservedStatus},
		{"zero status", func(o *InvocationObservation) { o.Status = "" }, ErrInvalidObservedStatus},
		{"zero observed_at", func(o *InvocationObservation) { o.ObservedAt = time.Time{} }, ErrMissingTimestamp},
		{"non-UTC observed_at", func(o *InvocationObservation) {
			o.ObservedAt = o.ObservedAt.In(time.FixedZone("PST", -8*3600))
		}, ErrTimestampNotUTC},
		{"live concluded", func(o *InvocationObservation) {
			o.Status = ObservedStatusCompleted
			o.Live = true
		}, ErrObservationInconsistent},
		{"live gone", func(o *InvocationObservation) {
			o.Status = ObservedStatusGone
			o.Live = true
		}, ErrObservationInconsistent},
	}
	for _, tc := range cases {
		o := valid
		tc.mutate(&o)
		if err := o.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate() = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestRunHoldObservationValidate(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	inv := InvocationID("inv-1")
	valid := RunHoldObservation{
		RunID: "run-1", InvocationID: &inv, Reason: HoldOperationStopped,
		FirstObservedAt: ts, LastObservedAt: ts.Add(time.Minute),
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid hold rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*RunHoldObservation)
		want   error
	}{
		{"missing run id", func(h *RunHoldObservation) { h.RunID = "" }, ErrEmptyID},
		{"empty invocation id", func(h *RunHoldObservation) { empty := InvocationID(""); h.InvocationID = &empty }, ErrEmptyID},
		{"invalid reason", func(h *RunHoldObservation) { h.Reason = "vibes" }, ErrInvalidRunHoldReason},
		{"zero reason", func(h *RunHoldObservation) { h.Reason = "" }, ErrInvalidRunHoldReason},
		{"zero first", func(h *RunHoldObservation) { h.FirstObservedAt = time.Time{} }, ErrMissingTimestamp},
		{"non-UTC last", func(h *RunHoldObservation) {
			h.LastObservedAt = h.LastObservedAt.In(time.FixedZone("PST", -8*3600))
		}, ErrTimestampNotUTC},
		{"backwards span", func(h *RunHoldObservation) {
			h.LastObservedAt = h.FirstObservedAt.Add(-time.Second)
		}, ErrTimestampOutOfOrder},
		{"detail beside another reason", func(h *RunHoldObservation) {
			h.Detail = &AdmissionRefusal{Check: AdmissionCheckAgentGate}
		}, ErrHoldDetailMismatch},
		{"unknown check", func(h *RunHoldObservation) {
			h.Reason, h.Detail = HoldAdmissionPolicyRefused, &AdmissionRefusal{Check: "vibes"}
		}, ErrInvalidAdmissionCheck},
		{"zero check", func(h *RunHoldObservation) {
			h.Reason, h.Detail = HoldAdmissionPolicyRefused, &AdmissionRefusal{}
		}, ErrInvalidAdmissionCheck},
		{"empty agent", func(h *RunHoldObservation) {
			empty := ""
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{Check: AdmissionCheckAgentPrompt, Agent: &empty}
		}, ErrEmptyField},
		{"launch stage without its digest", func(h *RunHoldObservation) {
			stage := StageNameSpecification
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{Check: AdmissionCheckAgentLaunchCoverage, LaunchStage: &stage}
		}, ErrHoldDetailMismatch},
		{"launch digest without its stage", func(h *RunHoldObservation) {
			digest := Digest("sha256:launch")
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{Check: AdmissionCheckAgentLaunchCoverage, LaunchDigest: &digest}
		}, ErrHoldDetailMismatch},
		{"invalid launch stage", func(h *RunHoldObservation) {
			stage, digest := StageName("vibes"), Digest("sha256:launch")
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{
				Check: AdmissionCheckAgentLaunchCoverage, LaunchStage: &stage, LaunchDigest: &digest,
			}
		}, ErrInvalidStageName},
		{"empty launch digest", func(h *RunHoldObservation) {
			stage, digest := StageNameSpecification, Digest("")
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{
				Check: AdmissionCheckAgentLaunchCoverage, LaunchStage: &stage, LaunchDigest: &digest,
			}
		}, ErrEmptyField},
		{"unserved beside another check", func(h *RunHoldObservation) {
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{
				Check: AdmissionCheckAgentPrompt, Unserved: &AdmissionUnserved{Part: AgentSelectionPartEnrollment},
			}
		}, ErrHoldDetailMismatch},
		{"unknown unserved part", func(h *RunHoldObservation) {
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{
				Check: AdmissionCheckAgentResolution, Unserved: &AdmissionUnserved{Part: "vibes"},
			}
		}, ErrInvalidAgentSelectionPart},
		{"unserved enrollment with an id", func(h *RunHoldObservation) {
			enrollment := ClientEnrollmentID("claude-ig")
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{Check: AdmissionCheckAgentResolution, Unserved: &AdmissionUnserved{
				Part: AgentSelectionPartEnrollment, EnrollmentID: &enrollment,
			}}
		}, ErrHoldDetailMismatch},
		{"unserved model without an id", func(h *RunHoldObservation) {
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{
				Check: AdmissionCheckAgentResolution, Unserved: &AdmissionUnserved{Part: AgentSelectionPartModel},
			}
		}, ErrHoldDetailMismatch},
		{"unserved effort without an id", func(h *RunHoldObservation) {
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{
				Check: AdmissionCheckAgentResolution, Unserved: &AdmissionUnserved{Part: AgentSelectionPartEffort},
			}
		}, ErrHoldDetailMismatch},
		{"unserved model with an empty id", func(h *RunHoldObservation) {
			enrollment := ClientEnrollmentID("")
			h.Reason = HoldAdmissionPolicyRefused
			h.Detail = &AdmissionRefusal{Check: AdmissionCheckAgentResolution, Unserved: &AdmissionUnserved{
				Part: AgentSelectionPartModel, EnrollmentID: &enrollment,
			}}
		}, ErrEmptyField},
		{"image upkeep beside another reason", func(h *RunHoldObservation) {
			h.ImageUpkeep = &ImageUpkeepHold{Pending: ImageUpkeepPendingRebuild}
		}, ErrHoldDetailMismatch},
		{"image upkeep reason without its fact", func(h *RunHoldObservation) {
			h.Reason = HoldImageUpkeepPending
		}, ErrHoldDetailMismatch},
		{"unknown upkeep pending", func(h *RunHoldObservation) {
			h.Reason, h.ImageUpkeep = HoldImageUpkeepPending, &ImageUpkeepHold{Pending: "vibes"}
		}, ErrInvalidImageUpkeepPending},
		{"quota window beside another reason", func(h *RunHoldObservation) {
			h.QuotaWindow = new(validQuotaWindowHold())
		}, ErrHoldDetailMismatch},
		{"quota window reason without its fact", func(h *RunHoldObservation) {
			h.Reason = HoldQuotaWindowExhausted
		}, ErrHoldDetailMismatch},
		{"quota window without a reset", func(h *RunHoldObservation) {
			hold := validQuotaWindowHold()
			hold.ResetsAt = nil
			h.Reason, h.QuotaWindow = HoldQuotaWindowExhausted, &hold
		}, ErrMissingTimestamp},
	}
	for _, tc := range cases {
		h := valid
		tc.mutate(&h)
		if err := h.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate() = %v, want %v", tc.name, err, tc.want)
		}
	}
	unscoped := valid
	unscoped.InvocationID = nil
	if err := unscoped.Validate(); err != nil {
		t.Errorf("unscoped hold rejected: %v", err)
	}
	refused := valid
	refused.Reason = HoldAdmissionPolicyRefused
	if err := refused.Validate(); err != nil {
		t.Errorf("detail-less admission hold rejected: %v", err)
	}
	refused.Detail = &AdmissionRefusal{Check: AdmissionCheckCapabilityBelowFloor}
	if err := refused.Validate(); err != nil {
		t.Errorf("check-only admission hold rejected: %v", err)
	}
}

func TestRunHoldSpanValidate(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	inv := InvocationID("inv-1")
	cleared := ts.Add(2 * time.Minute)
	valid := RunHoldSpan{
		RunID: "run-1", InvocationID: &inv, Reason: HoldOperationStopped,
		FirstObservedAt: ts, LastObservedAt: ts.Add(time.Minute), ClearedAt: &cleared,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid span rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*RunHoldSpan)
		want   error
	}{
		{"missing run id", func(s *RunHoldSpan) { s.RunID = "" }, ErrEmptyID},
		{"empty invocation id", func(s *RunHoldSpan) { empty := InvocationID(""); s.InvocationID = &empty }, ErrEmptyID},
		{"invalid reason", func(s *RunHoldSpan) { s.Reason = "vibes" }, ErrInvalidRunHoldReason},
		{"zero reason", func(s *RunHoldSpan) { s.Reason = "" }, ErrInvalidRunHoldReason},
		{"zero first", func(s *RunHoldSpan) { s.FirstObservedAt = time.Time{} }, ErrMissingTimestamp},
		{"zero last", func(s *RunHoldSpan) { s.LastObservedAt = time.Time{} }, ErrMissingTimestamp},
		{"zero cleared", func(s *RunHoldSpan) { s.ClearedAt = &time.Time{} }, ErrMissingTimestamp},
		{"non-UTC first", func(s *RunHoldSpan) {
			s.FirstObservedAt = s.FirstObservedAt.In(time.FixedZone("PST", -8*3600))
		}, ErrTimestampNotUTC},
		{"non-UTC cleared", func(s *RunHoldSpan) {
			local := s.ClearedAt.In(time.FixedZone("PST", -8*3600))
			s.ClearedAt = &local
		}, ErrTimestampNotUTC},
		{"backwards observation", func(s *RunHoldSpan) {
			s.LastObservedAt = s.FirstObservedAt.Add(-time.Second)
		}, ErrTimestampOutOfOrder},
		{"cleared before last observation", func(s *RunHoldSpan) {
			early := s.LastObservedAt.Add(-time.Nanosecond)
			s.ClearedAt = &early
		}, ErrTimestampOutOfOrder},
	}
	for _, tc := range cases {
		s := valid
		tc.mutate(&s)
		if err := s.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate() = %v, want %v", tc.name, err, tc.want)
		}
	}
	open := valid
	open.ClearedAt = nil
	open.InvocationID = nil
	if err := open.Validate(); err != nil {
		t.Errorf("open span rejected: %v", err)
	}
	atLast := valid
	atLast.ClearedAt = &atLast.LastObservedAt
	if err := atLast.Validate(); err != nil {
		t.Errorf("span cleared at its last observation rejected: %v", err)
	}
}

func TestImageUpkeepHoldValidate(t *testing.T) {
	refusal := Digest("sha256:" + strings.Repeat("ab", 32))
	item, task := ItemID("item-adopt"), TaskID("task-maintain")
	empty, emptyTask := ItemID(""), TaskID("")
	malformed := Digest("refusal")
	for _, tc := range []struct {
		name string
		hold ImageUpkeepHold
		want error
	}{
		{"rebuild", ImageUpkeepHold{Pending: ImageUpkeepPendingRebuild}, nil},
		{"adoption proposal", ImageUpkeepHold{
			Pending: ImageUpkeepPendingAdoptionProposal, RefusalRecordID: &refusal, ProposalItemID: &item,
		}, nil},
		{"maintenance task", ImageUpkeepHold{
			Pending: ImageUpkeepPendingMaintenanceTask, RefusalRecordID: &refusal, MaintenanceTaskID: &task,
		}, nil},
		{"zero pending", ImageUpkeepHold{}, ErrInvalidImageUpkeepPending},
		{"rebuild names a refusal", ImageUpkeepHold{
			Pending: ImageUpkeepPendingRebuild, RefusalRecordID: &refusal,
		}, ErrHoldDetailMismatch},
		{"adoption without its refusal", ImageUpkeepHold{
			Pending: ImageUpkeepPendingAdoptionProposal, ProposalItemID: &item,
		}, ErrHoldDetailMismatch},
		{"adoption without its card", ImageUpkeepHold{
			Pending: ImageUpkeepPendingAdoptionProposal, RefusalRecordID: &refusal,
		}, ErrHoldDetailMismatch},
		{"adoption names a task", ImageUpkeepHold{
			Pending: ImageUpkeepPendingAdoptionProposal, RefusalRecordID: &refusal,
			ProposalItemID: &item, MaintenanceTaskID: &task,
		}, ErrHoldDetailMismatch},
		{"maintenance without its task", ImageUpkeepHold{
			Pending: ImageUpkeepPendingMaintenanceTask, RefusalRecordID: &refusal,
		}, ErrHoldDetailMismatch},
		{"maintenance names a card", ImageUpkeepHold{
			Pending: ImageUpkeepPendingMaintenanceTask, RefusalRecordID: &refusal,
			MaintenanceTaskID: &task, ProposalItemID: &item,
		}, ErrHoldDetailMismatch},
		{"malformed refusal", ImageUpkeepHold{
			Pending: ImageUpkeepPendingMaintenanceTask, RefusalRecordID: &malformed, MaintenanceTaskID: &task,
		}, ErrHoldDetailMismatch},
		{"empty card", ImageUpkeepHold{
			Pending: ImageUpkeepPendingAdoptionProposal, RefusalRecordID: &refusal, ProposalItemID: &empty,
		}, ErrEmptyID},
		{"empty task", ImageUpkeepHold{
			Pending: ImageUpkeepPendingMaintenanceTask, RefusalRecordID: &refusal, MaintenanceTaskID: &emptyTask,
		}, ErrEmptyID},
	} {
		err := tc.hold.Validate()
		if (tc.want == nil && err != nil) || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: Validate() = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func validQuotaWindowHold() QuotaWindowHold {
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	return QuotaWindowHold{Pool: "claude-owner-subscription", ExhaustedMark: ExhaustedMark{
		Window: "five_hour", Source: ExhaustedMarkProviderRefusal, InvocationID: new(InvocationID("inv-1")),
		ResetsAt: new(at.Add(2 * time.Hour)), SetAt: at,
	}}
}

func TestQuotaWindowHoldValidate(t *testing.T) {
	t.Parallel()
	readAt := time.Date(2026, 11, 2, 9, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		mutate func(*QuotaWindowHold)
		want   error
	}{
		{"provider refusal", func(*QuotaWindowHold) {}, nil},
		{"usage reading", func(h *QuotaWindowHold) {
			h.Source, h.InvocationID, h.ReadingObservedAt = ExhaustedMarkUsageReading, nil, &readAt
		}, nil},
		{"empty pool", func(h *QuotaWindowHold) { h.Pool = "" }, ErrEmptyID},
		{"no reset", func(h *QuotaWindowHold) { h.ResetsAt = nil }, ErrMissingTimestamp},
		{"empty window", func(h *QuotaWindowHold) { h.Window = "" }, ErrEmptyField},
		{"unknown source", func(h *QuotaWindowHold) { h.Source = "vibes" }, ErrInvalidExhaustedMarkSource},
		{
			"refusal without its invocation", func(h *QuotaWindowHold) { h.InvocationID = nil },
			ErrExhaustedMarkInconsistent,
		},
		{
			"refusal naming a reading", func(h *QuotaWindowHold) { h.ReadingObservedAt = &readAt },
			ErrExhaustedMarkInconsistent,
		},
		{"non-UTC reset", func(h *QuotaWindowHold) {
			h.ResetsAt = new(h.ResetsAt.In(time.FixedZone("PST", -8*3600)))
		}, ErrTimestampNotUTC},
	} {
		hold := validQuotaWindowHold()
		tc.mutate(&hold)
		err := hold.Validate()
		if (tc.want == nil && err != nil) || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: Validate() = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestDefinitivePublicationBlockReason(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]RunHoldReason{
		PublicationBlockRecipeRevoked: HoldRecipeRevoked,
		PublicationBlockVerification:  HoldVerificationFindings,
		PublicationBlockTrust:         HoldTrustBlocked,
		PublicationBlockBaseAdvanced:  HoldBaseAdvanced,

		PublicationBlockHandoffConflict:         HoldBaseAdvanced,
		PublicationBlockHandoffVerification:     HoldBaseAdvanced,
		PublicationBlockVerificationMemoryLimit: HoldVerificationMemoryLimit,

		PublicationBlockBaseAdvancedConflict:     HoldBaseAdvanced,
		PublicationBlockBaseAdvancedVerification: HoldBaseAdvanced,
		PublicationBlockBaseAdvancedRoundLimit:   HoldBaseAdvanced,
	} {
		got, ok := DefinitivePublicationBlockReason(reason)
		if !ok || got != want {
			t.Errorf("DefinitivePublicationBlockReason(%q) = %q, %v; want %q, true",
				reason, got, ok, want)
		}
	}
	if got, ok := DefinitivePublicationBlockReason(
		"Publication is durably held while a transient retry remains possible.",
	); ok || got != "" {
		t.Errorf("transient reason = %q, %v; want empty, false", got, ok)
	}
}

func TestRunObservationValidate(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	valid := RunObservation{
		RunID:      "run-1",
		Milestones: []RunMilestone{validMilestone(MilestoneRunSubmitted)},
		Invocations: []InvocationObservation{{
			InvocationID: "inv-1", RunID: "run-1",
			Status: ObservedStatusPending, ObservedAt: ts,
		}},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid aggregate rejected: %v", err)
	}
	{
		o := valid
		o.Milestones = []RunMilestone{validMilestone(MilestoneRunSubmitted)}
		o.Milestones[0].RunID = "run-2"
		if err := o.Validate(); !errors.Is(err, ErrParentKeyMismatch) {
			t.Errorf("foreign milestone: Validate() = %v, want %v", err, ErrParentKeyMismatch)
		}
	}
	{
		o := valid
		inv := InvocationID("inv-1")
		o.Hold = &RunHoldObservation{
			RunID: "run-2", InvocationID: &inv, Reason: HoldOperationStopped,
			FirstObservedAt: ts, LastObservedAt: ts,
		}
		if err := o.Validate(); !errors.Is(err, ErrParentKeyMismatch) {
			t.Errorf("foreign hold: Validate() = %v, want %v", err, ErrParentKeyMismatch)
		}
	}
	{
		o := valid
		o.Invocations = []InvocationObservation{{
			InvocationID: "inv-1", RunID: "run-2",
			Status: ObservedStatusPending, ObservedAt: ts,
		}}
		if err := o.Validate(); !errors.Is(err, ErrParentKeyMismatch) {
			t.Errorf("foreign observation: Validate() = %v, want %v", err, ErrParentKeyMismatch)
		}
	}
}

func TestDeriveInvocationLiveness(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	asOf := ts.Add(10 * time.Second)
	window := DefaultObservationFreshnessWindow
	obs := func(status ObservedInvocationStatus, live bool, at time.Time) *InvocationObservation {
		return &InvocationObservation{
			InvocationID: "inv-1", RunID: "run-1",
			Status: status, Live: live, ObservedAt: at,
		}
	}
	cases := []struct {
		name string
		obs  *InvocationObservation
		want InvocationLiveness
	}{
		{"never observed", nil, LivenessUnobserved},
		{"fresh live running", obs(ObservedStatusRunning, true, ts), LivenessLive},
		{"fresh idle pending", obs(ObservedStatusPending, false, ts), LivenessIdle},
		{"fresh gone", obs(ObservedStatusGone, false, ts), LivenessIdle},
		{"stale running", obs(ObservedStatusRunning, true, asOf.Add(-window-time.Second)), LivenessGap},
		{"stale pending", obs(ObservedStatusPending, false, asOf.Add(-window-time.Second)), LivenessGap},
		{"future live running", obs(ObservedStatusRunning, true, asOf.Add(time.Minute)), LivenessGap},
		{"future pending", obs(ObservedStatusPending, false, asOf.Add(time.Hour)), LivenessGap},
		{"completed", obs(ObservedStatusCompleted, false, ts), LivenessTerminal},
		{"stale failed stays terminal", obs(ObservedStatusFailed, false, asOf.Add(-time.Hour)), LivenessTerminal},
	}
	for _, tc := range cases {
		if got := DeriveInvocationLiveness(tc.obs, asOf, window); got != tc.want {
			t.Errorf("%s: DeriveInvocationLiveness = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestRunObservationDerivations(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	inv := InvocationID("inv-1")
	submitted := RunMilestone{
		RunID: "run-1", Kind: MilestoneRunSubmitted, InvocationID: &inv, RecordedAt: ts,
	}
	started := RunMilestone{
		RunID: "run-1", Kind: MilestoneInvocationStarted, InvocationID: &inv,
		RecordedAt: ts.Add(time.Minute),
	}
	terminalStatus := ObservedStatusFailed
	terminal := RunMilestone{
		RunID: "run-1", Kind: MilestoneTerminalRecorded, InvocationID: &inv,
		Terminal: &terminalStatus, RecordedAt: ts.Add(10 * time.Minute),
	}

	open := RunObservation{RunID: "run-1", Milestones: []RunMilestone{submitted, started}}
	asOf := ts.Add(5 * time.Minute)
	if elapsed, ok := open.Elapsed(asOf); !ok || elapsed != 5*time.Minute {
		t.Errorf("open Elapsed = %v, %v; want 5m, true", elapsed, ok)
	}
	if last, ok := open.LastObservedAt(); !ok || !last.Equal(started.RecordedAt) {
		t.Errorf("open LastObservedAt = %v, %v; want %v, true", last, ok, started.RecordedAt)
	}

	concluded := RunObservation{RunID: "run-1", Milestones: []RunMilestone{submitted, started, terminal}}
	if elapsed, ok := concluded.Elapsed(ts.Add(time.Hour)); !ok || elapsed != 10*time.Minute {
		t.Errorf("concluded Elapsed = %v, %v; want 10m, true", elapsed, ok)
	}
	if at, ok := concluded.ConcludedAt(); !ok || !at.Equal(terminal.RecordedAt) {
		t.Errorf("ConcludedAt = %v, %v; want %v, true", at, ok, terminal.RecordedAt)
	}

	if _, ok := open.Elapsed(ts.Add(-time.Minute)); ok {
		t.Error("Elapsed reported ok with asOf before submission")
	}
	rolledBack := RunObservation{RunID: "run-1", Milestones: []RunMilestone{
		submitted, {
			RunID: "run-1", Kind: MilestoneTerminalRecorded, InvocationID: &inv,
			Terminal: &terminalStatus, RecordedAt: ts.Add(-time.Minute),
		},
	}}
	if _, ok := rolledBack.Elapsed(asOf); ok {
		t.Error("Elapsed reported ok with a conclusion before submission")
	}

	empty := RunObservation{RunID: "run-1"}
	if _, ok := empty.Elapsed(asOf); ok {
		t.Error("empty Elapsed reported ok before submission was observed")
	}
	if _, ok := empty.SubmittedAt(); ok {
		t.Error("empty SubmittedAt reported ok")
	}
	if _, ok := empty.LastObservedAt(); ok {
		t.Error("empty LastObservedAt reported ok")
	}

	withObs := open
	withObs.Invocations = []InvocationObservation{{
		InvocationID: "inv-1", RunID: "run-1",
		Status: ObservedStatusRunning, Live: true, ObservedAt: ts.Add(4 * time.Minute),
	}}
	if last, ok := withObs.LastObservedAt(); !ok || !last.Equal(ts.Add(4*time.Minute)) {
		t.Errorf("LastObservedAt with observation = %v, %v; want %v, true", last, ok, ts.Add(4*time.Minute))
	}
}

func TestObservationModelHasNoCompletionFraction(t *testing.T) {
	inv := InvocationID("inv-1")
	reason := HoldTrustBlocked
	values := []any{
		validMilestone(MilestoneRunSubmitted),
		InvocationObservation{
			InvocationID: "inv-1", RunID: "run-1",
			Status: ObservedStatusRunning, Live: true,
			ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		},
		RunHoldObservation{
			RunID: "run-1", InvocationID: &inv, Reason: reason,
			FirstObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			LastObservedAt:  time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		},
		RunObservation{RunID: "run-1"},
	}
	for _, v := range values {
		encoded, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %T: %v", v, err)
		}
		if key, ok := completionFractionKey(t, encoded); ok {
			t.Errorf("%T serializes a completion-fraction key (%q): %s", v, key, encoded)
		}
	}
	for _, banned := range []string{
		`{"percent_complete":1}`, `{"progress":1}`, `{"completion_fraction":1}`,
		`{"eta":1}`, `{"hold":{"eta_seconds":1}}`, `[{"percentage":1}]`,
	} {
		if _, ok := completionFractionKey(t, []byte(banned)); !ok {
			t.Errorf("completionFractionKey missed %s", banned)
		}
	}
}

func completionFractionKey(t *testing.T, encoded []byte) (string, bool) {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	var walk func(any) (string, bool)
	walk = func(v any) (string, bool) {
		switch v := v.(type) {
		case map[string]any:
			for key, child := range v {
				for _, word := range strings.Split(strings.ToLower(key), "_") {
					for _, banned := range []string{"percent", "progress", "fraction", "eta"} {
						if strings.HasPrefix(word, banned) {
							return key, true
						}
					}
				}
				if key, ok := walk(child); ok {
					return key, true
				}
			}
		case []any:
			for _, child := range v {
				if key, ok := walk(child); ok {
					return key, true
				}
			}
		}
		return "", false
	}
	return walk(decoded)
}

func TestVerificationMilestonesLeaveTheHoldStanding(t *testing.T) {
	verifying := map[RunMilestoneKind]bool{
		MilestoneVerificationStarted: true, MilestoneVerificationPassed: true, MilestoneVerificationFailed: true,
	}
	for _, kind := range AllRunMilestoneKinds {
		if got, want := kind.ClearsHold(), !verifying[kind]; got != want {
			t.Errorf("%s.ClearsHold() = %t, want %t", kind, got, want)
		}
	}
}

func TestObservedStatusConcludedIsACommittedOutcomeAndGoneIsNot(t *testing.T) {
	concluded := map[ObservedInvocationStatus]bool{
		ObservedStatusCompleted: true, ObservedStatusFailed: true,
		ObservedStatusCanceled: true, ObservedStatusBlocked: true,
	}
	for _, status := range AllObservedInvocationStatuses {
		if got, want := status.Concluded(), concluded[status]; got != want {
			t.Errorf("%s.Concluded() = %t, want %t", status, got, want)
		}
	}
}

func TestStoredPublicationBlockTextsKeepTheirWording(t *testing.T) {
	for stored, want := range map[string]string{
		"The target branch moved after admission, and the candidate conflicts with its current tip; Freeside cannot yet remediate at the current tip, so resolve the conflict and start a new run against the current base.":                                     PublicationBlockHandoffConflict,
		"The target branch moved after admission, and the candidate merged into its current tip did not pass verification; Freeside cannot yet remediate at the current tip, so inspect the verification evidence and start a new run against the current base.": PublicationBlockHandoffVerification,
		"The target base advanced after admission, and the candidate conflicts with the new base; resolve the conflict and start a new run against the current base.":                                                                                            PublicationBlockBaseAdvancedConflict,
		"The target base advanced after admission, and the candidate merged into the new base did not pass verification; inspect the verification evidence and start a new run against the current base.":                                                        PublicationBlockBaseAdvancedVerification,
		"The target base advanced after admission, and the review hard round limit leaves no round to re-review the candidate against the new base; start a new run against the current base.":                                                                   PublicationBlockBaseAdvancedRoundLimit,
	} {
		if stored != want {
			t.Errorf("constant text = %q, want the stored %q", want, stored)
		}
	}
}

func TestQuotaWindowHoldRefusesMalformedAlternateAgents(t *testing.T) {
	offer := func(enrollment ClientEnrollmentID) AlternateAgentOffer {
		return AlternateAgentOffer{
			Enrollment: enrollment, Pool: "pool-b", Harness: HarnessClientClaudeCode,
			Model: "claude-opus-4-1", Qualification: AlternateAgentDifferentPool,
		}
	}
	hold := validQuotaWindowHold()
	hold.AlternateAgents = []AlternateAgentOffer{offer("enr-a"), offer("enr-b")}
	if err := hold.Validate(); err != nil {
		t.Fatalf("sorted offers: Validate() = %v", err)
	}
	hold.AlternateAgents = []AlternateAgentOffer{offer("enr-b"), offer("enr-a")}
	if err := hold.Validate(); !errors.Is(err, ErrCardFactInconsistent) {
		t.Errorf("unsorted offers: Validate() = %v, want %v", err, ErrCardFactInconsistent)
	}
	hold.AlternateAgents = []AlternateAgentOffer{}
	if err := hold.Validate(); !errors.Is(err, ErrEmptyField) {
		t.Errorf("empty non-nil offers: Validate() = %v, want %v", err, ErrEmptyField)
	}
}

func TestExecutionOutcomeMilestoneRequiresItsOutcome(t *testing.T) {
	m := validMilestone(MilestoneExecutionOutcomeRecorded)
	m.Outcome = nil
	if err := m.Validate(); !errors.Is(err, ErrMilestoneDetailMismatch) {
		t.Fatalf("execution_outcome_recorded without outcome: Validate() = %v, want %v", err, ErrMilestoneDetailMismatch)
	}
}

func TestConcludedAtCountsEachPublicationAuthority(t *testing.T) {
	submitted := validMilestone(MilestoneRunSubmitted)
	for _, kind := range []RunMilestoneKind{MilestonePublicationReady, MilestonePublicationBlocked} {
		final := validMilestone(kind)
		final.RecordedAt = submitted.RecordedAt.Add(time.Hour)
		at, ok := RunObservation{RunID: "run-1", Milestones: []RunMilestone{submitted, final}}.ConcludedAt()
		if !ok || !at.Equal(final.RecordedAt) {
			t.Errorf("ConcludedAt with %s = %v, %t, want %v", kind, at, ok, final.RecordedAt)
		}
	}
}

func TestLastObservedAtCountsTheHold(t *testing.T) {
	submitted := validMilestone(MilestoneRunSubmitted)
	held := submitted.RecordedAt.Add(time.Hour)
	observation := RunObservation{
		RunID: "run-1", Milestones: []RunMilestone{submitted},
		Hold: &RunHoldObservation{
			RunID: "run-1", Reason: HoldTrustBlocked,
			FirstObservedAt: submitted.RecordedAt, LastObservedAt: held,
		},
	}
	if last, ok := observation.LastObservedAt(); !ok || !last.Equal(held) {
		t.Fatalf("LastObservedAt = %v, %t, want the hold's %v", last, ok, held)
	}
}

func TestConcludeRunBlockOutranksReadyInEitherOrder(t *testing.T) {
	ready := validMilestone(MilestonePublicationReady)
	blocked := validMilestone(MilestonePublicationBlocked)
	for name, milestones := range map[string][]RunMilestone{
		"ready then blocked": {ready, blocked},
		"blocked then ready": {blocked, ready},
	} {
		got := ConcludeRun(RunObservation{RunID: "run-1", Milestones: milestones})
		if got.Outcome != RunOutcomeBlocked || got.Reason == nil || *got.Reason != *blocked.Reason || !got.Final {
			t.Errorf("%s: ConcludeRun = %+v, want a final block", name, got)
		}
	}
}

func TestConcludeRunOverABlockedTerminalIsPendingAndNotFinal(t *testing.T) {
	terminal := validMilestone(MilestoneTerminalRecorded)
	blocked := ObservedStatusBlocked
	terminal.Terminal = &blocked
	got := ConcludeRun(RunObservation{RunID: "run-1", Milestones: []RunMilestone{terminal}})
	if got.Outcome != RunOutcomePending || got.Final {
		t.Fatalf("ConcludeRun(blocked terminal) = %+v, want pending and not final", got)
	}
}
