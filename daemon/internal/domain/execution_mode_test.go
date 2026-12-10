package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func wardTask() *domain.TaskExecutionMode {
	return &domain.TaskExecutionMode{
		TaskID: "task-1", Mode: domain.ExecutionModeWard,
		SetBy: "cli:operator", SetAt: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC),
	}
}

func TestResolveExecutionMode(t *testing.T) {
	cordoned, ward := domain.ExecutionModeCordoned, domain.ExecutionModeWard
	for _, tc := range []struct {
		name    string
		project *domain.ExecutionMode
		task    *domain.TaskExecutionMode
		want    domain.ExecutionMode
	}{
		{"neither setting", nil, nil, domain.ExecutionModeCordoned},
		{"project in cordoned mode", &cordoned, nil, domain.ExecutionModeCordoned},
		{"project in ward mode", &ward, nil, domain.ExecutionModeWard},
		{"task in ward mode under an unset project", nil, wardTask(), domain.ExecutionModeWard},
		{"task in ward mode under a cordoned project", &cordoned, wardTask(), domain.ExecutionModeWard},
	} {
		got, err := domain.ResolveExecutionMode(tc.project, tc.task, true)
		if err != nil || got != tc.want {
			t.Errorf("%s: ResolveExecutionMode = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestResolveExecutionModeRefusesWardWithoutProjectImage(t *testing.T) {
	cordoned, ward := domain.ExecutionModeCordoned, domain.ExecutionModeWard
	if got, err := domain.ResolveExecutionMode(&cordoned, nil, false); err != nil || got != cordoned {
		t.Errorf("cordoned project with no image: ResolveExecutionMode = %q, %v; want %q", got, err, cordoned)
	}
	for name, tc := range map[string]struct {
		project *domain.ExecutionMode
		task    *domain.TaskExecutionMode
	}{
		"project in ward mode": {&ward, nil},
		"task in ward mode":    {nil, wardTask()},
	} {
		_, err := domain.ResolveExecutionMode(tc.project, tc.task, false)
		if !errors.Is(err, domain.ErrWardModeWithoutProjectImage) {
			t.Errorf("%s: err = %v, want ErrWardModeWithoutProjectImage", name, err)
		}
	}
}

func TestResolveExecutionModeRefusesWhatTheGatesRefuse(t *testing.T) {
	class := domain.ExecutionMode(domain.BackendFreshVMReadOnlyVolumeHandoff)
	if _, err := domain.ResolveExecutionMode(&class, nil, true); !errors.Is(err, domain.ErrInvalidExecutionMode) {
		t.Errorf("project naming a runner class: err = %v, want ErrInvalidExecutionMode", err)
	}
	task := wardTask()
	task.Mode = domain.ExecutionModeCordoned
	if _, err := domain.ResolveExecutionMode(nil, task, true); !errors.Is(err, domain.ErrTaskExecutionModeNotWard) {
		t.Errorf("task naming cordoned mode: err = %v, want ErrTaskExecutionModeNotWard", err)
	}
}

func TestExecutionModeValidateAndWriterBackend(t *testing.T) {
	want := map[domain.ExecutionMode]domain.RunnerBackendClass{
		domain.ExecutionModeCordoned: domain.BackendCordonedHostProcess,
		domain.ExecutionModeWard:     domain.BackendFreshVMReadOnlyVolumeHandoff,
	}
	for _, mode := range domain.AllExecutionModes {
		if err := mode.Validate(); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", mode, err)
		}
		if got := mode.WriterBackend(); got == "" || got != want[mode] {
			t.Errorf("WriterBackend(%q) = %q, want %q", mode, got, want[mode])
		}
	}
	for _, class := range domain.AllRunnerBackendClasses {
		if err := domain.ExecutionMode(class).Validate(); !errors.Is(err, domain.ErrInvalidExecutionMode) {
			t.Errorf("Validate(%q) = %v, want ErrInvalidExecutionMode", class, err)
		}
	}
	if err := domain.ExecutionMode("").Validate(); !errors.Is(err, domain.ErrInvalidExecutionMode) {
		t.Errorf("empty mode: err = %v, want ErrInvalidExecutionMode", err)
	}
}

func TestTaskExecutionModeValidate(t *testing.T) {
	if err := wardTask().Validate(); err != nil {
		t.Fatalf("ward-mode setting: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*domain.TaskExecutionMode)
	}{
		{"no task", func(r *domain.TaskExecutionMode) { r.TaskID = "" }},
		{"cordoned mode", func(r *domain.TaskExecutionMode) { r.Mode = domain.ExecutionModeCordoned }},
		{"unknown mode", func(r *domain.TaskExecutionMode) { r.Mode = "warded" }},
		{"no setter", func(r *domain.TaskExecutionMode) { r.SetBy = "" }},
		{"non-UTC time", func(r *domain.TaskExecutionMode) { r.SetAt = r.SetAt.In(time.FixedZone("x", 3600)) }},
	} {
		r := wardTask()
		tc.mutate(r)
		if r.Validate() == nil {
			t.Errorf("%s: Validate accepted %+v", tc.name, *r)
		}
	}
}
