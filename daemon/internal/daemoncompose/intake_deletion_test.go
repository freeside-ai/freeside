package daemoncompose

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestIntakeStartsANewTaskAfterADelete(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	first := f.latestOccurrence(t, 7)
	deleted := runTask(t, f.store, first.Admission.Subject.SpecificationRunID)
	deleteTestTask(t, f.store, "delete-intake", deleted.ID, init.ProjectID, f.now)

	r.reconcile(t.Context(), nil)
	second := f.latestOccurrence(t, 7)
	if second.Ordinal != first.Ordinal+1 || second.Admission == nil {
		t.Fatalf("occurrence after the delete = %+v, want an admitted ordinal %d", second, first.Ordinal+1)
	}
	task := runTask(t, f.store, second.Admission.Subject.SpecificationRunID)
	if task.ID == deleted.ID {
		t.Fatalf("intake reused the deleted task %s", task.ID)
	}
	if open := openItems(t, f.store); len(open) != 1 || open[0] != domain.ItemID(second.Admission.ProposalInstanceID) {
		t.Fatalf("open items = %v, want only the new proposal", open)
	}
}

func TestIntakePassOverlappingADeleteAttachesNothing(t *testing.T) {
	t.Parallel()
	for _, admitted := range []bool{false, true} {
		name := "before admission"
		if admitted {
			name = "between admission and start"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newIntakeFixture(t)
			init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)
			r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
			var stale domain.IntakeOccurrence
			var taskID domain.TaskID
			if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
				var err error
				stale, _, err = tx.AllocateNextIntakeOccurrence(ctx, init.Repo, init.RepositoryID, 7, init.Label, f.now)
				if err != nil {
					return err
				}
				task, err := tx.GetOrCreateTask(ctx, init.ProjectID, domain.SpecificationSource{
					Kind: domain.SpecificationSourceIssueSubject,
					IssueSubject: &domain.IssueSubjectRef{
						Repo: init.Repo, RepositoryID: init.RepositoryID, IssueNumber: 7,
					},
				})
				taskID = task.ID
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if admitted {
				var err error
				if stale, err = r.admit(ctx, init, stale); err != nil {
					t.Fatal(err)
				}
				if got := runTask(t, f.store, stale.Admission.Subject.SpecificationRunID).ID; got != taskID {
					t.Fatalf("admission bound task %s, want %s", got, taskID)
				}
			}
			deleteTestTask(t, f.store, "delete-overlap", taskID, init.ProjectID, f.now)

			passErr := r.advancePresent(ctx, init, stale)
			if passErr == nil {
				t.Fatal("a pass holding a released occurrence went through")
			}
			if err := r.unlessReleased(ctx, stale, passErr); err != nil {
				t.Fatalf("pass after the delete = %v, want it to start over", err)
			}
			other := errors.New("forge unavailable")
			if err := r.unlessReleased(ctx, f.allocated(t, 8), other); !errors.Is(err, other) {
				t.Fatalf("a present occurrence's failure = %v, want it reported", err)
			}
			if current := f.latestOccurrence(t, 7); current.State != domain.IntakeOccurrenceReleased {
				t.Fatalf("occurrence state = %s, want released", current.State)
			}
			if open := openItems(t, f.store); len(open) != 0 {
				t.Fatalf("the overlapping pass opened items %v", open)
			}
			if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
				task, err := tx.GetTask(ctx, taskID)
				if err == nil && len(task.LifecycleFacts) != 0 {
					t.Errorf("the overlapping pass started the deleted task: %+v", task.LifecycleFacts)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func (f intakeFixture) allocated(t *testing.T, issue int) domain.IntakeOccurrence {
	t.Helper()
	var occurrence domain.IntakeOccurrence
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		var err error
		occurrence, _, err = tx.AllocateNextIntakeOccurrence(t.Context(), intakeTestRepo, intakeTestRepoID, issue, intakeTestLabel, f.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return occurrence
}
