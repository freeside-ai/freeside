package store

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type ServedBranch struct {
	RepositoryID int64
	Branch       string
}

const (
	recordDefaultBranchRecipeSQL = `
INSERT INTO default_branch_recipes (repository_id, branch, recipe_digest, commit_sha, observed_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (repository_id, branch, recipe_digest) DO NOTHING`
	listDefaultBranchRecipesSQL = `
SELECT repository_id, branch, recipe_digest, commit_sha, observed_at
FROM default_branch_recipes
WHERE repository_id = ? AND branch = ?
ORDER BY observed_at, commit_sha, recipe_digest`
	allDefaultBranchRecipesSQL = `
SELECT repository_id, branch, recipe_digest, commit_sha, observed_at
FROM default_branch_recipes
ORDER BY repository_id, branch, observed_at, commit_sha, recipe_digest`
)

func (tx *InternalTx) RecordDefaultBranchRecipe(ctx context.Context, record domain.DefaultBranchRecipe) error {
	if err := record.Validate(); err != nil {
		return fmt.Errorf("record default-branch recipe: %w", err)
	}
	tx.baseRecipes = nil
	if _, err := tx.tx.ExecContext(ctx, recordDefaultBranchRecipeSQL,
		record.RepositoryID, record.Branch, record.RecipeDigest, record.CommitSHA, formatTime(record.ObservedAt.UTC()),
	); err != nil {
		return fmt.Errorf("record default-branch recipe %s for %d@%s: %w",
			record.RecipeDigest, record.RepositoryID, record.Branch, err)
	}
	return nil
}

func (tx *ReadTx) ListDefaultBranchRecipes(
	ctx context.Context, repositoryID int64, branch string,
) ([]domain.DefaultBranchRecipe, error) {
	exists, err := tx.tableExists(ctx, "default_branch_recipes")
	if err != nil || !exists {
		return nil, err
	}
	records, err := queryAll(ctx, tx.tx, scanDefaultBranchRecipe, listDefaultBranchRecipesSQL, repositoryID, branch)
	if err != nil {
		return nil, fmt.Errorf("list default-branch recipes for %d@%s: %w", repositoryID, branch, err)
	}
	return records, nil
}

func (tx *ReadTx) servedDefaultBranchRecipes(ctx context.Context) (map[domain.Digest]bool, error) {
	recipes := map[domain.Digest]bool{}
	exists, err := tx.tableExists(ctx, "default_branch_recipes")
	if err != nil || !exists {
		return recipes, err
	}
	served, err := tx.servedBranchesSet(ctx)
	if err != nil || len(served) == 0 {
		return recipes, err
	}
	records, err := queryAll(ctx, tx.tx, scanDefaultBranchRecipe, allDefaultBranchRecipesSQL)
	if err != nil {
		return nil, fmt.Errorf("read default-branch recipes: %w", err)
	}
	for _, record := range records {
		if served[ServedBranch{RepositoryID: record.RepositoryID, Branch: record.Branch}] {
			recipes[record.RecipeDigest] = true
		}
	}
	return recipes, nil
}

func (tx *ReadTx) servedBranchesSet(ctx context.Context) (map[ServedBranch]bool, error) {
	served := map[ServedBranch]bool{}
	for branch := range tx.servedBranches {
		served[branch] = true
	}
	exists, err := tx.tableExists(ctx, "project_settings_revisions")
	if err != nil || !exists {
		return served, err
	}
	projects, err := tx.SettingsProjects(ctx)
	if err != nil {
		return nil, err
	}
	for _, project := range projects {
		record, err := tx.ProjectSettingsRecord(ctx, project)
		if err != nil {
			return nil, err
		}
		if repository, ok, err := record.Repository(); err == nil && ok {
			served[ServedBranch{RepositoryID: repository.RepositoryID, Branch: repository.BaseRef}] = true
		}
	}
	return served, nil
}

func scanDefaultBranchRecipe(row scanner) (domain.DefaultBranchRecipe, error) {
	var (
		record     domain.DefaultBranchRecipe
		digest     string
		observedAt string
	)
	if err := row.Scan(&record.RepositoryID, &record.Branch, &digest, &record.CommitSHA, &observedAt); err != nil {
		return domain.DefaultBranchRecipe{}, err
	}
	parsedAt, err := parseTime(observedAt)
	if err != nil {
		return domain.DefaultBranchRecipe{}, fmt.Errorf("default-branch recipe observed_at: %w", err)
	}
	record.RecipeDigest = domain.Digest(digest)
	record.ObservedAt = parsedAt
	if err := record.Validate(); err != nil {
		return domain.DefaultBranchRecipe{}, err
	}
	return record, nil
}
