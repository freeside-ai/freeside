package domain_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

func pendingDeleteTaskReceipt() domain.DeleteTaskReceipt {
	cancellation := "cancel-1"
	return domain.DeleteTaskReceipt{
		DeleteTaskRequest: domain.DeleteTaskRequest{
			CommandID: "delete-1", DeviceID: "device-1", TaskID: "task-1", ProjectID: "project-1",
			ExpectedSyncEpoch: "epoch-1", ExpectedEntityVersion: 4,
		},
		CancellationRequestID: &cancellation,
	}
}

func assertGoldenJSON(t *testing.T, name string, value interface{ Validate() error }) {
	t.Helper()
	if err := value.Validate(); err != nil {
		t.Fatalf("fixture is not valid: %v", err)
	}
	got, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, name, append(got, '\n'))
}

func TestDeleteTaskReceiptPendingGolden(t *testing.T) {
	assertGoldenJSON(t, "delete_task_receipt_pending", pendingDeleteTaskReceipt())
}

func TestTaskDeletionGolden(t *testing.T) {
	assertGoldenJSON(t, "task_deletion", domain.TaskDeletion{
		TaskID: "task-1", CommandID: "delete-1", DeletedAt: time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC),
	})
}

func TestDeleteTaskReceiptValidation(t *testing.T) {
	committed := pendingDeleteTaskReceipt()
	committed.CancellationRequestID = nil
	if err := committed.Validate(); err != nil {
		t.Fatalf("receipt with no cancellation rejected: %v", err)
	}
	for name, mutate := range map[string]func(*domain.DeleteTaskReceipt){
		"command":      func(r *domain.DeleteTaskReceipt) { r.CommandID = "" },
		"device":       func(r *domain.DeleteTaskReceipt) { r.DeviceID = "" },
		"task":         func(r *domain.DeleteTaskReceipt) { r.TaskID = "" },
		"project":      func(r *domain.DeleteTaskReceipt) { r.ProjectID = "" },
		"epoch":        func(r *domain.DeleteTaskReceipt) { r.ExpectedSyncEpoch = "" },
		"version":      func(r *domain.DeleteTaskReceipt) { r.ExpectedEntityVersion = 0 },
		"cancellation": func(r *domain.DeleteTaskReceipt) { empty := ""; r.CancellationRequestID = &empty },
	} {
		bad := pendingDeleteTaskReceipt()
		mutate(&bad)
		if bad.Validate() == nil {
			t.Errorf("accepted invalid receipt (%s): %+v", name, bad)
		}
	}
}

func TestTaskDeletionValidation(t *testing.T) {
	at := time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC)
	for name, bad := range map[string]domain.TaskDeletion{
		"task":    {CommandID: "delete-1", DeletedAt: at},
		"command": {TaskID: "task-1", DeletedAt: at},
		"zero":    {TaskID: "task-1", CommandID: "delete-1"},
		"not utc": {TaskID: "task-1", CommandID: "delete-1", DeletedAt: at.In(time.FixedZone("x", 3600))},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted invalid deletion (%s): %+v", name, bad)
		}
	}
}
