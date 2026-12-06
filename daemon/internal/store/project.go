package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	registerProjectSQL = `
INSERT INTO projects (project_id, repository_id, body)
VALUES (?, ?, ?)
ON CONFLICT (project_id) DO NOTHING`
	renameProjectSQL = `UPDATE projects SET body = ? WHERE project_id = ? AND repository_id = ?`
	getProjectSQL    = `SELECT project_id, repository_id, body FROM projects WHERE project_id = ?`
)

func (tx *InternalTx) RegisterProject(ctx context.Context, project domain.Project) error {
	return tx.bindProject(ctx, project, true)
}

func (tx *InternalTx) registerAdmittedProject(
	ctx context.Context, projectID domain.ProjectID, base domain.BaseRevision, rename bool,
) error {
	project, err := domain.NewProject(projectID, base.Repo, base.RepositoryID)
	if err != nil {
		return fmt.Errorf("admitted project %q: %w", projectID, err)
	}
	return tx.bindProject(ctx, project, rename)
}

func (tx *InternalTx) bindProject(ctx context.Context, project domain.Project, rename bool) error {
	body, err := encode(project)
	if err != nil {
		return fmt.Errorf("register project %q: %w", project.ID, err)
	}
	res, err := tx.tx.ExecContext(ctx, registerProjectSQL, project.ID, project.RepositoryID, body)
	if err != nil {
		return fmt.Errorf("register project %q: %w", project.ID, err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("register project %q: %w", project.ID, err)
	}
	if inserted > 0 {
		return nil
	}
	stored, err := tx.GetProject(ctx, project.ID)
	if err != nil {
		return fmt.Errorf("register project %q verify: %w", project.ID, err)
	}
	if stored.RepositoryID != project.RepositoryID {
		return fmt.Errorf("register project %q: bound to repository %d, not %d: %w",
			project.ID, stored.RepositoryID, project.RepositoryID, ErrImmutableConflict)
	}
	if stored.Repo == project.Repo || !rename {
		return nil
	}
	res, err = tx.tx.ExecContext(ctx, renameProjectSQL, body, project.ID, project.RepositoryID)
	if err != nil {
		return fmt.Errorf("rename project %q: %w", project.ID, err)
	}
	renamed, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rename project %q: %w", project.ID, err)
	}
	if renamed != 1 {
		return fmt.Errorf("rename project %q: %d rows changed: %w", project.ID, renamed, errRowInconsistent)
	}
	return nil
}

func (tx *ReadTx) GetProject(ctx context.Context, id domain.ProjectID) (domain.Project, error) {
	project, err := scanProject(tx.tx.QueryRowContext(ctx, getProjectSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Project{}, fmt.Errorf("get project %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return domain.Project{}, fmt.Errorf("get project %q: %w", id, err)
	}
	if project.ID != id {
		return domain.Project{}, fmt.Errorf("get project %q: %w", id, errRowInconsistent)
	}
	return project, nil
}

func scanProject(row scanner) (domain.Project, error) {
	var (
		projectID    string
		repositoryID int64
		body         []byte
	)
	if err := row.Scan(&projectID, &repositoryID, &body); err != nil {
		return domain.Project{}, err
	}
	project, err := decode[domain.Project](body)
	if err != nil {
		return domain.Project{}, fmt.Errorf("%w: %w", errRowInconsistent, err)
	}
	if string(project.ID) != projectID || project.RepositoryID != repositoryID {
		return domain.Project{}, errRowInconsistent
	}
	return project, nil
}
