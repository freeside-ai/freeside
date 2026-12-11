package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

var ErrDefaultBranchRecipeInvalid = errors.New("default-branch recipe record is invalid")

type DefaultBranchRecipe struct {
	RepositoryID int64
	Branch       string
	RecipeDigest Digest
	CommitSHA    string
	ObservedAt   time.Time
}

func (r DefaultBranchRecipe) Validate() error {
	if r.RepositoryID <= 0 {
		return fmt.Errorf("default-branch recipe repository_id %d: %w", r.RepositoryID, ErrNonPositive)
	}
	if strings.TrimSpace(r.Branch) == "" || strings.HasPrefix(r.Branch, "refs/") {
		return fmt.Errorf("default-branch recipe branch %q: %w", r.Branch, ErrDefaultBranchRecipeInvalid)
	}
	if !contentaddr.Valid(string(r.RecipeDigest)) {
		return fmt.Errorf("default-branch recipe digest %q: %w", r.RecipeDigest, ErrDefaultBranchRecipeInvalid)
	}
	if !projectCommitPattern.MatchString(r.CommitSHA) {
		return fmt.Errorf("default-branch recipe commit_sha %q: %w", r.CommitSHA, ErrDefaultBranchRecipeInvalid)
	}
	if r.ObservedAt.IsZero() {
		return fmt.Errorf("default-branch recipe observed_at: %w", ErrDefaultBranchRecipeInvalid)
	}
	return nil
}
