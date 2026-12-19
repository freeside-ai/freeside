package stage

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var (
	ErrFreshInvocationRequired = errors.New("the predecessor session can't be resumed; a fresh invocation is required")
	ErrSessionStateMissing     = errors.New("the predecessor session's saved state is missing")
	ErrSessionStateCorrupt     = errors.New("the predecessor session's saved state is corrupt or another session's")
	ErrResumeAcrossInvocations = errors.New("a session resumes only within its own invocation")
	ErrResumeAcrossSelections  = errors.New("a session resumes only under its own selection")
	ErrResumeNotRelaunchable   = errors.New("recovery can't start an invocation that continues its own session")
)

type SessionAdapter interface {
	SessionContract(domain.AdapterFragment, domain.LaunchSpec) (domain.SessionContract, error)
	ResumeProof(context.Context, domain.SessionSide) (*domain.AdapterConformance, error)
	InspectSession(context.Context, SessionRef) (SessionObservation, error)
}

type SessionRef struct {
	InvocationID domain.InvocationID
	SessionID    string
}

type SessionObservation struct {
	State     domain.SessionState
	SessionID string
}

type SessionDecision struct {
	evidence domain.SessionContinuation
}

func (d SessionDecision) Evidence() domain.SessionContinuation {
	evidence := d.evidence
	evidence.PredecessorDigest = cloneDigest(evidence.PredecessorDigest)
	evidence.SuccessorDigest = cloneDigest(evidence.SuccessorDigest)
	return evidence
}

func (d SessionDecision) ResumePrecondition() error {
	e := d.evidence
	if err := e.Validate(); err != nil {
		return err
	}
	fail := func(cause error) error {
		return fmt.Errorf("invocation %s continuing %s (%s): %w",
			e.InvocationID, e.PredecessorInvocationID, e.Reason, cause)
	}
	if !e.SameInvocation() {
		return fail(ErrResumeAcrossInvocations)
	}
	if !e.SameSelection() {
		return fail(ErrResumeAcrossSelections)
	}
	switch e.Outcome {
	case domain.SessionResumeCompatible:
		return nil
	case domain.SessionInvalidMissingState:
		return fail(ErrSessionStateMissing)
	case domain.SessionInvalidCorruptState:
		return fail(ErrSessionStateCorrupt)
	case domain.SessionFreshInvocationRequired:
	}
	return fail(ErrFreshInvocationRequired)
}

func DecideSession(
	ctx context.Context, adapter SessionAdapter, predecessor, successor domain.SessionSide, sessionID string,
) (SessionDecision, error) {
	for _, side := range []domain.SessionSide{predecessor, successor} {
		if err := side.Validate(); err != nil {
			return SessionDecision{}, err
		}
	}
	in := domain.SessionComparisonInput{Predecessor: predecessor, Successor: successor}
	var err error
	if in.SuccessorContract, err = adapter.SessionContract(successor.Adapter, successor.Launch); err != nil {
		return SessionDecision{}, fmt.Errorf("successor session contract: %w", err)
	}
	if predecessor.SharesSessionAdapter(successor) {
		contract, err := adapter.SessionContract(predecessor.Adapter, predecessor.Launch)
		if err != nil {
			return SessionDecision{}, fmt.Errorf("predecessor session contract: %w", err)
		}
		in.PredecessorContract = &contract
		if in.ResumeProof, err = adapter.ResumeProof(ctx, successor); err != nil {
			return SessionDecision{}, fmt.Errorf("session resume proof: %w", err)
		}
	}
	comparison, err := domain.CompareSessions(in)
	if err != nil {
		return SessionDecision{}, err
	}
	var state domain.SessionState
	if comparison.NeedsState() {
		ref := SessionRef{InvocationID: predecessor.Admission.InvocationID, SessionID: sessionID}
		if state, err = inspectExactSession(ctx, adapter, ref); err != nil {
			return SessionDecision{}, err
		}
	}
	evidence, err := comparison.Decide(sessionID, state)
	if err != nil {
		return SessionDecision{}, err
	}
	return SessionDecision{evidence: evidence}, nil
}

func inspectExactSession(
	ctx context.Context, adapter SessionAdapter, ref SessionRef,
) (domain.SessionState, error) {
	if ref.SessionID == "" {
		return domain.SessionStateMissing, nil
	}
	if !domain.ValidSessionID(ref.SessionID) {
		return "", fmt.Errorf("journalled session ID of invocation %s: %w",
			ref.InvocationID, domain.ErrInvalidSessionContinuation)
	}
	observed, err := adapter.InspectSession(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("inspect session of invocation %s: %w", ref.InvocationID, err)
	}
	if observed.State == domain.SessionStateValid && observed.SessionID != ref.SessionID {
		return domain.SessionStateCorrupt, nil
	}
	return observed.State, nil
}

func (i intent) validateContinuation() error {
	if i.Continuation == nil {
		return nil
	}
	if err := i.Continuation.Validate(); err != nil {
		return fmt.Errorf("driver intent %q: %w", i.InvocationID, err)
	}
	if i.Continuation.InvocationID != i.InvocationID {
		return fmt.Errorf("driver intent %q continuation names invocation %q: %w",
			i.InvocationID, i.Continuation.InvocationID, domain.ErrParentKeyMismatch)
	}
	return nil
}

func (i intent) refuseResumeRelaunch() error {
	if i.Continuation == nil || !i.Continuation.SameInvocation() {
		return nil
	}
	return fmt.Errorf("%w: intent %s: %w", errRelaunchRefused, i.InvocationID, ErrResumeNotRelaunchable)
}
