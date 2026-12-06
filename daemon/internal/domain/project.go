package domain

import (
	"fmt"
	"strings"
)

type Project struct {
	ID           ProjectID `json:"id"`
	Repo         string    `json:"repo"`
	RepositoryID int64     `json:"repository_id"`
}

func NewProject(id ProjectID, repo string, repositoryID int64) (Project, error) {
	p := Project{ID: id, Repo: repo, RepositoryID: repositoryID}
	if err := p.Validate(); err != nil {
		return Project{}, err
	}
	return p, nil
}

func (p Project) Validate() error {
	if p.ID == "" {
		return fmt.Errorf("project id: %w", ErrEmptyID)
	}
	if !projectRepositoryPattern.MatchString(p.Repo) || strings.Contains(p.Repo, "..") {
		return fmt.Errorf("project repo %q: %w", p.Repo, ErrProjectInvalid)
	}
	if p.RepositoryID <= 0 {
		return fmt.Errorf("project repository_id %d: %w", p.RepositoryID, ErrNonPositive)
	}
	return nil
}
