package acp

import (
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"
)

const MaxFailureBytes = 4 << 10

var ErrMalformedResult = errors.New("acp: malformed result")

var turnDetails = []string{
	DetailPromptError, DetailSignedOut, DetailStopReason, DetailUnaskedCancel, DetailRefusedCallRan, DetailUnapprovedCall,
	DetailSlashCommand, DetailUnsendableText, DetailRelayFailed, DetailAgentEnded,
}

func (r Result) Validate() error {
	if len(r.Turns) > MaxTurns {
		return fmt.Errorf("%w: %d turns, limit %d", ErrMalformedResult, len(r.Turns), MaxTurns)
	}
	if len(r.Failure) > MaxFailureBytes || !utf8.ValidString(r.Failure) {
		return fmt.Errorf("%w: the failure is not UTF-8 text of at most %d bytes", ErrMalformedResult, MaxFailureBytes)
	}
	for i, turn := range r.Turns {
		if turn.Ordinal != i+1 {
			return fmt.Errorf("%w: turn %d has ordinal %d", ErrMalformedResult, i+1, turn.Ordinal)
		}
		if err := turn.validate(); err != nil {
			return fmt.Errorf("%w: turn %d %w", ErrMalformedResult, i+1, err)
		}
	}
	return nil
}

func (t TurnResult) validate() error {
	switch {
	case !t.Outcome.Valid():
		return errors.New("has an unknown outcome")
	case t.StopReason != "" && t.StopReason != otherStopReason && !slices.Contains(stopReasons, t.StopReason):
		return errors.New("has an unknown stop reason")
	case t.Detail != "" && !slices.Contains(turnDetails, t.Detail):
		return errors.New("has an unknown detail")
	case t.Usage != nil && !t.Usage.valid():
		return errors.New("has a negative usage count")
	case t.Outcome == OutcomeCompleted && (t.StopReason != stopReasonEndTurn || t.Detail != ""):
		return errors.New("reads completed without an ordinary end")
	case t.Outcome == OutcomeSuperseded && (t.StopReason != "" || t.Detail != "" || t.Usage != nil):
		return errors.New("reads superseded and carries an end of its own")
	}
	return nil
}

func (r Result) Succeeded() bool {
	if r.Failure != "" || len(r.Turns) == 0 {
		return false
	}
	last := len(r.Turns) - 1
	for _, turn := range r.Turns[:last] {
		if turn.Outcome != OutcomeCompleted && turn.Outcome != OutcomeSuperseded {
			return false
		}
	}
	return r.Turns[last].Outcome == OutcomeCompleted
}

func (r Result) SignedOut() bool {
	return r.Failure == ErrSignedOut.Error() ||
		slices.ContainsFunc(r.Turns, func(t TurnResult) bool { return t.Detail == DetailSignedOut })
}
