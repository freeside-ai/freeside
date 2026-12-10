package domain

type ExecutionMode string

const (
	ExecutionModeCordoned ExecutionMode = "cordoned"
	ExecutionModeWard     ExecutionMode = "ward"
)

var AllExecutionModes = []ExecutionMode{ExecutionModeCordoned, ExecutionModeWard}

func (m ExecutionMode) valid() bool {
	switch m {
	case ExecutionModeCordoned, ExecutionModeWard:
		return true
	default:
		return false
	}
}
