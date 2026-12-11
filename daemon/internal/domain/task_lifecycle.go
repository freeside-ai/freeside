package domain

type TaskLifecycle string

const (
	TaskActive     TaskLifecycle = "active"
	TaskCompleting TaskLifecycle = "completing"
	TaskFinished   TaskLifecycle = "finished"
	TaskStopped    TaskLifecycle = "stopped"
	TaskAbandoned  TaskLifecycle = "abandoned"
	TaskDeleting   TaskLifecycle = "deleting"
)

var AllTaskLifecycles = []TaskLifecycle{TaskActive, TaskCompleting, TaskFinished, TaskStopped, TaskAbandoned, TaskDeleting}

func (v TaskLifecycle) valid() bool {
	switch v {
	case TaskActive, TaskCompleting, TaskFinished, TaskStopped, TaskAbandoned, TaskDeleting:
		return true
	default:
		return false
	}
}
