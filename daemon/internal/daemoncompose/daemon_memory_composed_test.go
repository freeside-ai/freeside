package daemoncompose

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// taskLaunch is the invocation of the task launch that fills the memory
// budget (fillMemory).
const taskLaunch domain.InvocationID = "inv-task-launch"

// fillMemory gives a task launch of project the whole budget, so the daemon's
// own work finds no memory free until freeMemory.
func fillMemory(t *testing.T, st *store.Store, project domain.Project, budgetMiB int) {
	t.Helper()
	ctx := t.Context()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RegisterProject(ctx, project); err != nil {
			return err
		}
		task, err := tx.GetOrCreateTask(ctx, project.ID, domain.SpecificationSource{
			Kind: domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{
				Repo: project.Repo, RepositoryID: project.RepositoryID, IssueNumber: 1,
			},
		})
		if err != nil {
			return err
		}
		run := domain.Run{
			ID: "run-task-launch", ProjectID: project.ID, TaskID: task.ID,
			SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{},
		}
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.RequireMachineCapacity(ctx, budgetMiB, domain.LaunchReservation{
			InvocationID: taskLaunch, RunID: run.ID, Kind: domain.ReservationVerification, MemoryMiB: budgetMiB,
		}, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
}

// freeMemory ends the task launch's reservation.
func freeMemory(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.ReleaseVerificationReservation(t.Context(), taskLaunch, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
}

// requireWaiting lets the fake clock run long past the memory wait's poll and
// fails if the work that reports on done returned meanwhile.
func requireWaiting(t *testing.T, done <-chan error) {
	t.Helper()
	time.Sleep(10 * time.Minute)
	synctest.Wait()
	select {
	case err := <-done:
		t.Fatalf("returned %v while a task launch holds the whole budget, want it waiting", err)
	default:
	}
}

// requireNoDaemonReservation fails if the daemon's own finished work kept its
// reservation.
func requireNoDaemonReservation(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		open, err := tx.ListOpenDaemonReservations(t.Context())
		if err == nil && len(open) != 0 {
			t.Errorf("open daemon reservations = %+v, want the finished work's released", open)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestComposedScheduledProofPassWaitsForMemory: the Prove the daemon composes
// for its follower asks the work runner to wait, so a scheduled proof pass
// that finds the budget full runs nothing and is not refused, then runs under
// its own reservation once the task launch's memory frees. The prove stand-in
// hands its wait to the work runner as runClaudeConformance does.
func TestComposedScheduledProofPassWaitsForMemory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		budgetMiB := proofPassSize.MemoryMiB * proofPassVMs
		runner, _ := newWorkRunner(t, budgetMiB)
		image := domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64))
		var ran []domain.InvocationID
		prove := func(ctx context.Context, _ domain.ImageRef, wait bool) error {
			return runner.run(ctx, domain.RestartBlockerProofPass, passWork("pass"), wait,
				func(ctx context.Context) error {
					id, _ := ward.LaunchReservationFrom(ctx)
					ran = append(ran, id)
					return nil
				})
		}
		f := newConformanceFollower(followerConfig{
			Ledger: newFakeWard(image), Prove: followerProve(prove),
			Start: image, Now: time.Now, Logger: slog.New(slog.DiscardHandler),
		})
		fillMemory(t, runner.store, domain.Project{ID: "project", Repo: "owner/project", RepositoryID: 42}, budgetMiB)
		done := make(chan error, 1)
		go func() { done <- f.runScheduled(t.Context()) }()
		requireWaiting(t, done)
		if len(ran) != 0 {
			t.Fatalf("the pass ran under %q while a task launch holds the whole budget", ran)
		}
		freeMemory(t, runner.store)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ran, []domain.InvocationID{"pass"}) {
			t.Fatalf("passes ran under %q, want one under its own reservation", ran)
		}
		requireNoDaemonReservation(t, runner.store)
	})
}
