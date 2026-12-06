package domain

import (
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

var ErrRecipeBindingInvalid = errors.New("recipe binding is invalid")

type RecipeBinding struct {
	Repository   string `json:"repository"`
	RepositoryID int64  `json:"repository_id"`
	CommitSHA    string `json:"commit_sha"`
	RecipeDigest Digest `json:"recipe_digest"`
}

func (b RecipeBinding) Validate() error {
	if !projectRepositoryPattern.MatchString(b.Repository) || strings.Contains(b.Repository, "..") {
		return fmt.Errorf("recipe binding repository %q: %w", b.Repository, ErrRecipeBindingInvalid)
	}
	if b.RepositoryID <= 0 {
		return fmt.Errorf("recipe binding repository_id %d: %w", b.RepositoryID, ErrNonPositive)
	}
	if !projectCommitPattern.MatchString(b.CommitSHA) {
		return fmt.Errorf("recipe binding commit_sha %q: %w", b.CommitSHA, ErrRecipeBindingInvalid)
	}
	if !contentaddr.Valid(string(b.RecipeDigest)) {
		return fmt.Errorf("recipe binding recipe_digest %q: %w", b.RecipeDigest, ErrRecipeBindingInvalid)
	}
	return nil
}
