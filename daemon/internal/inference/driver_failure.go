package inference

type DriverFailureCause string

const (
	DriverCauseRequestRefused    DriverFailureCause = "request_refused"
	DriverCauseInputTooLarge     DriverFailureCause = "input_too_large"
	DriverCauseSlotBusy          DriverFailureCause = "slot_busy"
	DriverCauseLaunchSetupFailed DriverFailureCause = "launch_setup_failed"

	DriverCauseCLIExitFailed           DriverFailureCause = "cli_exit_failed"
	DriverCauseCallCanceled            DriverFailureCause = "call_canceled"
	DriverCauseOutputTooLarge          DriverFailureCause = "output_too_large"
	DriverCauseProcessNotConfirmedGone DriverFailureCause = "process_not_confirmed_gone"
	DriverCauseCleanupFailed           DriverFailureCause = "cleanup_failed"

	DriverCauseCompletionMalformed     DriverFailureCause = "completion_malformed"
	DriverCauseCompletionReportedError DriverFailureCause = "completion_reported_error"
	DriverCauseCompletionTurns         DriverFailureCause = "completion_turns"
	DriverCauseCompletionStopReason    DriverFailureCause = "completion_stop_reason"
	DriverCauseCompletionToolUse       DriverFailureCause = "completion_tool_use"
	DriverCauseCompletionUsage         DriverFailureCause = "completion_usage"
	DriverCauseCompletionModelMismatch DriverFailureCause = "completion_model_mismatch"
	DriverCauseAnswerTooLarge          DriverFailureCause = "answer_too_large"
	DriverCauseAnswerNotFound          DriverFailureCause = "answer_not_found"
)

var AllDriverFailureCauses = []DriverFailureCause{
	DriverCauseRequestRefused, DriverCauseInputTooLarge, DriverCauseSlotBusy, DriverCauseLaunchSetupFailed,
	DriverCauseCLIExitFailed, DriverCauseCallCanceled, DriverCauseOutputTooLarge,
	DriverCauseProcessNotConfirmedGone, DriverCauseCleanupFailed,
	DriverCauseCompletionMalformed, DriverCauseCompletionReportedError, DriverCauseCompletionTurns,
	DriverCauseCompletionStopReason, DriverCauseCompletionToolUse, DriverCauseCompletionUsage,
	DriverCauseCompletionModelMismatch, DriverCauseAnswerTooLarge, DriverCauseAnswerNotFound,
}

func (c DriverFailureCause) valid() bool {
	switch c {
	case DriverCauseRequestRefused, DriverCauseInputTooLarge, DriverCauseSlotBusy, DriverCauseLaunchSetupFailed,
		DriverCauseCLIExitFailed, DriverCauseCallCanceled, DriverCauseOutputTooLarge,
		DriverCauseProcessNotConfirmedGone, DriverCauseCleanupFailed,
		DriverCauseCompletionMalformed, DriverCauseCompletionReportedError, DriverCauseCompletionTurns,
		DriverCauseCompletionStopReason, DriverCauseCompletionToolUse, DriverCauseCompletionUsage,
		DriverCauseCompletionModelMismatch, DriverCauseAnswerTooLarge, DriverCauseAnswerNotFound:
		return true
	default:
		return false
	}
}

type DriverFailure struct {
	Cause DriverFailureCause
	Err   error
}

func (e *DriverFailure) Error() string { return e.Err.Error() }

func (e *DriverFailure) Unwrap() error { return e.Err }
