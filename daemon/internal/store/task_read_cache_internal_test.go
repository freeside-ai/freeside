package store

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestTaskReadCacheLifetimeAndFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	_, seeded := SeedApprovedCampaign(t, st, "project-1", "implementation-run")
	var taskID domain.TaskID
	if err := st.Read(ctx, func(tx *ReadTx) error {
		run, err := tx.GetRun(ctx, seeded.ID)
		if err != nil {
			return err
		}
		taskID = run.TaskID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var seededSnap Snapshotted[domain.Task]
	for range 2 {
		if err := st.Read(ctx, func(tx *ReadTx) error {
			if tx.taskReads == nil || len(tx.taskReads) != 0 {
				t.Fatal("read did not begin with an empty task cache")
			}
			for range 2 {
				if _, err := tx.GetTask(ctx, "missing-task"); !errors.Is(err, ErrNotFound) {
					t.Fatalf("missing task: %v", err)
				}
			}
			if len(tx.taskReads) != 0 {
				t.Fatal("failed task read was retained")
			}
			first, err := tx.GetTaskSnapshot(ctx, taskID)
			if err != nil {
				t.Fatalf("first read: %v", err)
			}
			second, err := tx.GetTaskSnapshot(ctx, taskID)
			if err != nil {
				t.Fatalf("second read: %v", err)
			}
			if len(tx.taskReads) != 1 {
				t.Fatalf("taskReads len = %d, want 1", len(tx.taskReads))
			}
			if !reflect.DeepEqual(first, second) {
				t.Fatalf("cached task read differed: first=%+v second=%+v", first, second)
			}
			seededSnap = first
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := tx.GetTask(cancelled, taskID); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled cached read = %v, want context.Canceled", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	cachedOnly := &ReadTx{
		taskReads: map[domain.TaskID]Snapshotted[domain.Task]{
			taskID: seededSnap,
		},
	}
	hit, err := cachedOnly.GetTaskSnapshot(ctx, taskID)
	if err != nil {
		t.Fatalf("cached hit with nil sql.Tx: %v", err)
	}
	if !reflect.DeepEqual(hit, seededSnap) {
		t.Fatalf("cached hit = %+v, want %+v", hit, seededSnap)
	}

	at := time.Date(2026, 9, 12, 12, 0, 0, 0, time.UTC)
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if tx.taskReads != nil {
			t.Fatal("write transaction can reuse stale task state")
		}
		before, err := tx.GetTaskSnapshot(ctx, taskID)
		if err != nil {
			return err
		}
		if err := tx.RecordTaskStart(ctx, seeded.ID, at); err != nil {
			return err
		}
		after, err := tx.GetTaskSnapshot(ctx, taskID)
		if err != nil {
			return err
		}
		if after.Snapshot.EntityVersion <= before.Snapshot.EntityVersion || len(after.Value.LifecycleFacts) <= len(before.Value.LifecycleFacts) {
			t.Fatalf("write transaction did not observe updated task: before=%+v after=%+v", before, after)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		if tx.taskReads != nil {
			t.Fatal("internal write transaction can reuse stale task state")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTaskReadCacheIsolatesMutation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	_, seeded := SeedApprovedCampaign(t, st, "project-1", "implementation-run")

	at := time.Date(2026, 9, 12, 12, 0, 0, 0, time.UTC)
	var campaignTaskID domain.TaskID
	var sourceTaskID domain.TaskID
	if err := st.Write(ctx, func(tx *WriteTx) error {
		run, err := tx.GetRun(ctx, seeded.ID)
		if err != nil {
			return err
		}
		campaignTaskID = run.TaskID
		if err := tx.RecordTaskStart(ctx, seeded.ID, at); err != nil {
			return err
		}
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		receipt, _, err := tx.StopTask(ctx, domain.StopTaskRequest{
			CommandID:             "cmd-stop-cache",
			DeviceID:              "device-1",
			TaskID:                campaignTaskID,
			ProjectID:             run.ProjectID,
			ExpectedSyncEpoch:     state.SyncEpoch,
			ExpectedEntityVersion: state.Revision,
		}, at.Add(time.Minute))
		if err != nil {
			return err
		}
		if _, err := tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
			ID:             "ack-stop-cache",
			RequestID:      receipt.Cancellation.RequestID,
			TargetDigest:   receipt.Cancellation.TargetDigest,
			State:          domain.TaskCancellationConfirmed,
			EvidenceDigest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
			RecordedAt:     at.Add(2 * time.Minute),
		}); err != nil {
			return err
		}
		sourceTask, err := tx.GetOrCreateTask(ctx, run.ProjectID, domain.SpecificationSource{
			Kind: domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{
				Repo:         "owner/repo",
				RepositoryID: 42,
				IssueNumber:  7,
			},
		})
		if err != nil {
			return err
		}
		sourceTaskID = sourceTask.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var want domain.Task
	var wantSrc domain.Task
	if err := st.Read(ctx, func(tx *ReadTx) error {
		var err error
		want, err = tx.GetTask(ctx, campaignTaskID)
		if err != nil {
			return err
		}
		wantSrc, err = tx.GetTask(ctx, sourceTaskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.Read(ctx, func(tx *ReadTx) error {
		first, err := tx.GetTask(ctx, campaignTaskID)
		if err != nil {
			t.Fatalf("first read: %v", err)
		}
		if len(first.CampaignIDs) == 0 || len(first.LifecycleFacts) == 0 || first.LifecycleFacts[0].CampaignID == nil ||
			first.Cancellation == nil || len(first.Cancellation.Target.Runs) == 0 ||
			first.Cancellation.Target.Runs[0].CampaignID == nil || first.Cancellation.Acknowledgement == nil {
			t.Fatalf("seeded campaign task missing expected fields: %+v", first)
		}

		first.CampaignIDs[0] = "mutated-campaign-1"
		first.LifecycleFacts[0].SourceID = "mutated-source-1"
		*first.LifecycleFacts[0].CampaignID = "mutated-fact-campaign-1"
		first.Cancellation.State = domain.TaskCancellationFailed
		first.Cancellation.Target.Runs[0].RunID = "mutated-run-1"
		*first.Cancellation.Target.Runs[0].CampaignID = "mutated-cancel-campaign-1"
		first.Cancellation.Acknowledgement.ID = "mutated-ack-1"

		second, err := tx.GetTask(ctx, campaignTaskID)
		if err != nil {
			t.Fatalf("second read: %v", err)
		}
		if !reflect.DeepEqual(second, want) {
			t.Fatalf("second read mutated: got %+v, want %+v", second, want)
		}

		second.CampaignIDs[0] = "mutated-campaign-2"
		second.LifecycleFacts[0].SourceID = "mutated-source-2"
		*second.LifecycleFacts[0].CampaignID = "mutated-fact-campaign-2"
		second.Cancellation.State = domain.TaskCancellationRequested
		second.Cancellation.Target.Runs[0].RunID = "mutated-run-2"
		*second.Cancellation.Target.Runs[0].CampaignID = "mutated-cancel-campaign-2"
		second.Cancellation.Acknowledgement.ID = "mutated-ack-2"

		third, err := tx.GetTask(ctx, campaignTaskID)
		if err != nil {
			t.Fatalf("third read: %v", err)
		}
		if !reflect.DeepEqual(third, want) {
			t.Fatalf("third read mutated: got %+v, want %+v", third, want)
		}

		srcFirst, err := tx.GetTask(ctx, sourceTaskID)
		if err != nil {
			t.Fatalf("source first read: %v", err)
		}
		if srcFirst.Source == nil || srcFirst.Source.IssueSubject == nil {
			t.Fatalf("seeded source task missing Source: %+v", srcFirst)
		}

		srcFirst.Source.Kind = domain.SpecificationSourceWorkItemArtifact
		srcFirst.Source.IssueSubject.Repo = "mutated/repo"
		srcFirst.Source.IssueSubject.IssueNumber = 999

		srcSecond, err := tx.GetTask(ctx, sourceTaskID)
		if err != nil {
			t.Fatalf("source second read: %v", err)
		}
		if !reflect.DeepEqual(srcSecond, wantSrc) {
			t.Fatalf("source second read mutated: got %+v, want %+v", srcSecond, wantSrc)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
