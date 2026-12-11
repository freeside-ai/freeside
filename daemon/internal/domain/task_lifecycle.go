package domain

type TaskLifecycle string

const (
	TaskActive     TaskLifecycle = "active"
	TaskCompleting TaskLifecycle = "completing"
	TaskFinished   TaskLifecycle = "finished"
	TaskStopped    TaskLifecycle = "stopped"
	TaskAbandoned  TaskLifecycle = "abandoned"
)

var AllTaskLifecycles = []TaskLifecycle{TaskActive, TaskCompleting, TaskFinished, TaskStopped, TaskAbandoned}

func (v TaskLifecycle) valid() bool {
	switch v {
	case TaskActive, TaskCompleting, TaskFinished, TaskStopped, TaskAbandoned:
		return true
	default:
		return false
	}
}
