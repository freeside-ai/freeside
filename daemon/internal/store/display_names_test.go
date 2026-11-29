package store_test

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestDisplayNamesForFallsBackToStableIdentifiers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	runID := domain.RunID("run-missing")

	run := domain.Run{ID: runID, ProjectID: "project-missing", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{}}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.AssignTask(ctx, &run, nil); err != nil {
			return err
		}
		return tx.PutRun(ctx, run)
	}); err != nil {
		t.Fatal(err)
	}
	var got *domain.DisplayNames
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.DisplayNamesFor(ctx, "project-missing", domain.Subject{
			Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := &domain.DisplayNames{
		Project: domain.DisplayName{
			Text: "project-missing", Source: domain.DisplayNameSourceIdentifier,
		},
		Task: domain.DisplayName{
			Text: string(run.TaskID), Source: domain.DisplayNameSourceIdentifier,
		},
	}
	if got == nil || *got != *want {
		t.Fatalf("display names = %#v, want %#v", got, want)
	}
}

func TestProjectDisplayNameReadsBindingOrFallsBackToID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})

	bound, err := domain.NewProject("project-bound", "owner/repo", 42)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RegisterProject(ctx, bound)
	}); err != nil {
		t.Fatal(err)
	}

	var gotBound, gotUnbound domain.DisplayName
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if gotBound, err = tx.ProjectDisplayName(ctx, bound.ID); err != nil {
			return err
		}
		gotUnbound, err = tx.ProjectDisplayName(ctx, "project-unbound")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	wantBound := domain.DisplayName{Text: "owner/repo", Source: domain.DisplayNameSourceName}
	if gotBound != wantBound {
		t.Fatalf("bound project display name = %#v, want %#v", gotBound, wantBound)
	}
	wantUnbound := domain.DisplayName{Text: "project-unbound", Source: domain.DisplayNameSourceIdentifier}
	if gotUnbound != wantUnbound {
		t.Fatalf("unbound project display name = %#v, want %#v", gotUnbound, wantUnbound)
	}
}
