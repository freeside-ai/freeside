package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func mustProject(t *testing.T, id domain.ProjectID, repo string, repositoryID int64) domain.Project {
	t.Helper()
	project, err := domain.NewProject(id, repo, repositoryID)
	if err != nil {
		t.Fatalf("NewProject: %v", err)
	}
	return project
}

func TestRegisterProjectWriteOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})

	err := st.Write(ctx, func(tx *store.WriteTx) error {
		project := mustProject(t, "project-alpha", "owner/repo", 84958515)
		if err := tx.RegisterProject(ctx, project); err != nil {
			return err
		}
		if err := tx.RegisterProject(ctx, project); err != nil {
			return errors.New("identical replay did not converge")
		}
		rebind := mustProject(t, "project-alpha", "owner/other", 111)
		if err := tx.RegisterProject(ctx, rebind); !errors.Is(err, store.ErrImmutableConflict) {
			return errors.New("rebinding a project's repository was not refused")
		}
		got, err := tx.GetProject(ctx, "project-alpha")
		if err != nil {
			return err
		}
		if got != project {
			return errors.New("GetProject did not round-trip the registered binding")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRegisterProjectSharedRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})

	err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RegisterProject(ctx, mustProject(t, "project-a", "owner/repo", 84958515)); err != nil {
			return err
		}
		if err := tx.RegisterProject(ctx, mustProject(t, "project-b", "owner/repo", 84958515)); err != nil {
			return errors.New("second project on the same repository was refused")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGetProjectNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})

	err := st.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetProject(ctx, "project-absent"); !errors.Is(err, store.ErrNotFound) {
			return errors.New("absent project did not report ErrNotFound")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRegisterProjectFollowsRename(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})

	renamed := mustProject(t, "project-alpha", "owner/renamed", 84958515)
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RegisterProject(ctx, mustProject(t, "project-alpha", "owner/repo", 84958515)); err != nil {
			return err
		}
		if err := tx.RegisterProject(ctx, renamed); err != nil {
			return fmt.Errorf("same-id rename: %w", err)
		}
		if err := tx.RegisterProject(ctx, renamed); err != nil {
			return fmt.Errorf("replay of the current name: %w", err)
		}
		if err := tx.RegisterProject(ctx, mustProject(t, "project-alpha", "owner/renamed", 111)); !errors.Is(err, store.ErrImmutableConflict) {
			return fmt.Errorf("different id under the current name: err = %w, want ErrImmutableConflict", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = st.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetProject(ctx, "project-alpha")
		if err != nil {
			return err
		}
		if got != renamed {
			return fmt.Errorf("project = %+v, want %+v", got, renamed)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
