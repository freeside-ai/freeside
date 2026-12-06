package domain

type InterpretationFailureCause string

const (
	InterpretationFailureResearchURLRefused   InterpretationFailureCause = "research_url_refused"
	InterpretationFailureResearchTooLarge     InterpretationFailureCause = "research_too_large"
	InterpretationFailureResearchFetchFailed  InterpretationFailureCause = "research_fetch_failed"
	InterpretationFailureIterationsExhausted  InterpretationFailureCause = "iterations_exhausted"
	InterpretationFailureInvalidOutput        InterpretationFailureCause = "invalid_output"
	InterpretationFailureTranscriptUnreadable InterpretationFailureCause = "transcript_unreadable"
	InterpretationFailureInputUndeliverable   InterpretationFailureCause = "input_undeliverable"
)

var AllInterpretationFailureCauses = []InterpretationFailureCause{
	InterpretationFailureResearchURLRefused,
	InterpretationFailureResearchTooLarge,
	InterpretationFailureResearchFetchFailed,
	InterpretationFailureIterationsExhausted,
	InterpretationFailureInvalidOutput,
	InterpretationFailureTranscriptUnreadable,
	InterpretationFailureInputUndeliverable,
}

func (c InterpretationFailureCause) valid() bool {
	switch c {
	case InterpretationFailureResearchURLRefused, InterpretationFailureResearchTooLarge,
		InterpretationFailureResearchFetchFailed, InterpretationFailureIterationsExhausted,
		InterpretationFailureInvalidOutput, InterpretationFailureTranscriptUnreadable,
		InterpretationFailureInputUndeliverable:
		return true
	default:
		return false
	}
}
