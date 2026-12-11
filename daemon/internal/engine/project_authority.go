package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ProjectAuthority struct {
	ProjectID        domain.ProjectID
	SettingsRevision int
	Repo             string
	RepositoryID     int64
	BaseRef          string
	AllowedPaths     []string
	ApprovedRecipe   domain.Digest
	HandBackLabel    string
	ExecutionMode    *domain.ExecutionMode
	RecipeBinding    *domain.RecipeBinding
	Simulator        bool
	DesktopControl   bool
	SlotVerification bool
	MovedToCordoned  bool
	MovedAt          time.Time
}

type ProjectAuthoritySource func(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) (ProjectAuthority, error)

var ErrProjectSettingsRefused = errors.New("the project's settings grant its tasks no authority")

func FixedProjectAuthority(authority ProjectAuthority) ProjectAuthoritySource {
	authority = authority.clone()
	return func(context.Context, *store.ReadTx, domain.ProjectID) (ProjectAuthority, error) {
		return authority.clone(), nil
	}
}

func (a ProjectAuthority) clone() ProjectAuthority {
	a.AllowedPaths = slices.Clone(a.AllowedPaths)
	if a.ExecutionMode != nil {
		mode := *a.ExecutionMode
		a.ExecutionMode = &mode
	}
	if a.RecipeBinding != nil {
		binding := *a.RecipeBinding
		a.RecipeBinding = &binding
	}
	return a
}

func (e *Engine) projectAuthority(ctx context.Context, project domain.ProjectID) (ProjectAuthority, error) {
	if e.projectAuthoritySource == nil {
		return ProjectAuthority{}, nil
	}
	var authority ProjectAuthority
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		authority, err = e.projectAuthoritySource(ctx, tx, project)
		return err
	}); err != nil {
		return ProjectAuthority{}, fmt.Errorf("project %q authority: %w", project, err)
	}
	return authority, nil
}

func (a ProjectAuthority) sameRepository(base domain.BaseRevision) bool {
	return base.Repo == a.Repo && base.RepositoryID == a.RepositoryID && base.BaseRef == a.BaseRef
}

func WithProjectAuthority(source ProjectAuthoritySource) Option {
	return func(e *Engine) error {
		if source == nil {
			return errors.New("engine project authority: nil source")
		}
		e.projectAuthoritySource = source
		return nil
	}
}
