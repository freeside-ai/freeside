package acp

import (
	"errors"
	"strings"
	"testing"
)

func completedTurn(ordinal int) TurnResult {
	return TurnResult{Ordinal: ordinal, Outcome: OutcomeCompleted, StopReason: stopReasonEndTurn}
}

func TestACarriedResultSucceedsOnlyWhenItsLastTurnCompleted(t *testing.T) {
	t.Parallel()
	stopped := func(ordinal int, outcome Outcome) TurnResult {
		return TurnResult{Ordinal: ordinal, Outcome: outcome}
	}
	for name, tc := range map[string]struct {
		result Result
		want   bool
	}{
		"one completed turn":     {Result{Turns: []TurnResult{completedTurn(1)}}, true},
		"a steer, then complete": {Result{Turns: []TurnResult{stopped(1, OutcomeSuperseded), completedTurn(2)}}, true},
		"no turn":                {Result{}, false},
		"refused":                {Result{Turns: []TurnResult{stopped(1, OutcomeRefused)}}, false},
		"canceled":               {Result{Turns: []TurnResult{stopped(1, OutcomeCancelled)}}, false},
		"superseded last":        {Result{Turns: []TurnResult{completedTurn(1), stopped(2, OutcomeSuperseded)}}, false},
		"lost last":              {Result{Turns: []TurnResult{completedTurn(1), stopped(2, OutcomeLost)}}, false},
		"failed, then complete":  {Result{Turns: []TurnResult{stopped(1, OutcomeFailed), completedTurn(2)}}, false},
		"complete, relay failed": {Result{Turns: []TurnResult{completedTurn(1)}, Failure: "the pipe closed"}, false},
	} {
		if err := tc.result.Validate(); err != nil {
			t.Errorf("%s: Validate = %v", name, err)
		}
		if got := tc.result.Succeeded(); got != tc.want {
			t.Errorf("%s: Succeeded = %v, want %v", name, got, tc.want)
		}
	}
}

func TestACarriedResultRefusesWhatNoRelayReports(t *testing.T) {
	t.Parallel()
	turn := func(edit func(*TurnResult)) Result {
		one := completedTurn(1)
		edit(&one)
		return Result{Turns: []TurnResult{one}}
	}
	tooMany := Result{}
	for i := range MaxTurns + 1 {
		tooMany.Turns = append(tooMany.Turns, completedTurn(i+1))
	}
	for name, result := range map[string]Result{
		"too many turns":          tooMany,
		"turns out of order":      {Turns: []TurnResult{completedTurn(2), completedTurn(1)}},
		"an oversized failure":    {Failure: strings.Repeat("x", MaxFailureBytes+1)},
		"a failure not UTF-8":     {Failure: "\xff"},
		"an unknown outcome":      turn(func(r *TurnResult) { r.Outcome = "done" }),
		"an unknown stop reason":  turn(func(r *TurnResult) { r.Outcome, r.StopReason = OutcomeFailed, "bored" }),
		"an unknown detail":       turn(func(r *TurnResult) { r.Outcome, r.Detail = OutcomeFailed, "free text" }),
		"a negative count":        turn(func(r *TurnResult) { r.Usage = &Usage{OutputTokens: new(int64(-1))} }),
		"completed on a refusal":  turn(func(r *TurnResult) { r.StopReason = "refusal" }),
		"completed with a fault":  turn(func(r *TurnResult) { r.Detail = DetailRefusedCallRan }),
		"superseded, with a stop": turn(func(r *TurnResult) { r.Outcome = OutcomeSuperseded }),
		"superseded on a fault": turn(func(r *TurnResult) {
			r.Outcome, r.StopReason, r.Detail = OutcomeSuperseded, "", DetailUnapprovedCall
		}),
		"superseded, with usage": turn(func(r *TurnResult) {
			r.Outcome, r.StopReason, r.Usage = OutcomeSuperseded, "", &Usage{OutputTokens: new(int64(1))}
		}),
	} {
		if err := result.Validate(); !errors.Is(err, ErrMalformedResult) {
			t.Errorf("%s: Validate = %v, want ErrMalformedResult", name, err)
		}
	}
}
