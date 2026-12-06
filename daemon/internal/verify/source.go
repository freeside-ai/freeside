package verify

import (
	"bytes"
	"context"
	"fmt"
	"strings"
)

func verifyBase(ctx context.Context, g *gitRunner, baseSHA string) error {
	out, err := g.run(ctx, nil, "rev-parse", "--verify", baseSHA+"^{commit}")
	if err != nil {
		return fmt.Errorf("base %s is not a commit in the checkout: %w: %w", baseSHA, ErrBaseMismatch, err)
	}
	if got := strings.TrimSpace(string(out)); got != baseSHA {
		return fmt.Errorf("base %s resolved to %s: %w", baseSHA, got, ErrBaseMismatch)
	}
	return nil
}

func verifyEvaluated(ctx context.Context, g *gitRunner, evaluatedSHA, baseSHA, headSHA string) error {
	out, err := g.run(ctx, nil, "rev-parse", "--verify", evaluatedSHA+"^{commit}")
	if err != nil {
		return fmt.Errorf("evaluated %s is not a commit in the checkout: %w: %w", evaluatedSHA, ErrEvaluatedMismatch, err)
	}
	if got := strings.TrimSpace(string(out)); got != evaluatedSHA {
		return fmt.Errorf("evaluated %s resolved to %s: %w", evaluatedSHA, got, ErrEvaluatedMismatch)
	}
	out, err = g.run(ctx, nil, "rev-parse", evaluatedSHA+"^@")
	if err != nil {
		return fmt.Errorf("read parents of evaluated %s: %w: %w", evaluatedSHA, ErrEvaluatedMismatch, err)
	}
	parents := strings.Fields(string(out))
	if len(parents) != 2 || parents[0] != baseSHA || parents[1] != headSHA {
		return fmt.Errorf("evaluated %s has parents %v, want base %s then head %s: %w",
			evaluatedSHA, parents, baseSHA, headSHA, ErrEvaluatedMismatch)
	}
	return nil
}

func loadTrustedRecipeBytes(ctx context.Context, g *gitRunner, src RecipeSource, baseSHA, recipePath string, maxBytes int64) ([]byte, error) {
	if !src.valid() {
		return nil, fmt.Errorf("recipe source is unset: %w", ErrInvalidOptions)
	}
	if !src.fromBase {
		return src.raw, nil
	}
	content, state, err := g.blobAt(ctx, baseSHA, recipePath, maxBytes)
	if err != nil {
		return nil, err
	}
	switch state {
	case blobPresent:
		return content, nil
	case blobAbsent:
		return nil, fmt.Errorf("recipe %s absent at trusted base %s: %w", recipePath, baseSHA, ErrRecipeUnreadable)
	case blobNotRegular:
		return nil, fmt.Errorf("recipe %s at trusted base %s is not a regular blob: %w", recipePath, baseSHA, ErrRecipeUnreadable)
	case blobTooLarge:
		return nil, fmt.Errorf("recipe %s at trusted base %s exceeds the %d-byte cap: %w", recipePath, baseSHA, maxBytes, ErrRecipeUnreadable)
	}
	return nil, fmt.Errorf("recipe %s at trusted base %s: unknown blob state: %w", recipePath, baseSHA, ErrRecipeUnreadable)
}

func recipeDivergence(ctx context.Context, g *gitRunner, src RecipeSource, headSHA, recipePath string, trusted []byte, maxBytes int64) ([]Finding, error) {
	content, state, err := g.blobAt(ctx, headSHA, recipePath, maxBytes)
	if err != nil {
		return nil, err
	}
	detail := ""
	switch state {
	case blobPresent:
		if bytes.Equal(content, trusted) {
			return nil, nil
		}
		detail = "candidate copy differs from the trusted recipe; the trusted source was executed"
	case blobAbsent:
		if !src.fromBase {
			return nil, nil
		}
		detail = "candidate deleted the trusted base recipe; the trusted source was executed"
	case blobNotRegular:
		detail = "candidate replaced the recipe path with a non-blob; the trusted source was executed"
	case blobTooLarge:
		detail = "candidate copy exceeds the recipe read cap so cannot equal the trusted recipe; the trusted source was executed"
	}
	return []Finding{{Path: recipePath, Kind: FindingRecipeDivergence, Detail: detail}}, nil
}
