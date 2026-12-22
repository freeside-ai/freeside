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
