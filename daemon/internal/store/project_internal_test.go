package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestGetProjectRejectsTamperedRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		body := `{"id":"project-tamper","repo":"owner/repo","repository_id":1}`
		if _, err := tx.tx.ExecContext(ctx,
			`INSERT INTO projects (project_id, repository_id, body) VALUES (?, ?, ?)`,
			"project-tamper", 2, body); err != nil {
			return err
		}
		if _, err := tx.GetProject(ctx, "project-tamper"); !errors.Is(err, errRowInconsistent) {
			return errors.New("tampered projects row was not rejected as inconsistent")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGetProjectRejectsUndecodableRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		body := `{"id":"project-invalid","repo":"","repository_id":5}`
		if _, err := tx.tx.ExecContext(ctx,
			`INSERT INTO projects (project_id, repository_id, body) VALUES (?, ?, ?)`,
			"project-invalid", 5, body); err != nil {
			return err
		}
		if _, err := tx.GetProject(ctx, "project-invalid"); !errors.Is(err, errRowInconsistent) {
			return errors.New("undecodable projects row was not classified as durable corruption")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRegisterProjectRejectsReplayOverCorruptColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	err := st.Write(ctx, func(tx *WriteTx) error {
		project, err := domain.NewProject("project-x", "owner/repo", 5)
		if err != nil {
			return err
		}
		if err := tx.RegisterProject(ctx, project); err != nil {
			return err
		}
		if _, err := tx.tx.ExecContext(ctx,
			`UPDATE projects SET repository_id = repository_id + 1 WHERE project_id = ?`,
			"project-x"); err != nil {
			return err
		}
		if err := tx.RegisterProject(ctx, project); !errors.Is(err, errRowInconsistent) {
			return fmt.Errorf("replay over a corrupt column did not fail closed, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
