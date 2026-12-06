package verify

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type BuildCacheRoom interface {
	EnvRoom
	RunWithBuildCache(ctx context.Context, workdir, cacheDir string, argv, env []string) (StepResult, error)
}

type BuildCacheSource interface {
	Unpack(ctx context.Context, dir string) (domain.Digest, error)
}

const seedTimeout = 5 * time.Minute

type StepBuildCache struct {
	Digest domain.Digest `json:"digest,omitempty"`
	Cold   bool          `json:"cold,omitempty"`
}

func (c StepBuildCache) valid() bool {
	if c.Cold {
		return c.Digest == ""
	}
	return contentaddr.Valid(string(c.Digest))
}

func seedBuildCache(ctx context.Context, opts Options, dir string) (StepBuildCache, error) {
	if opts.BuildCache == nil {
		return StepBuildCache{Cold: true}, nil
	}
	unpackCtx, cancel := context.WithTimeout(ctx, seedTimeout)
	defer cancel()
	digest, err := opts.BuildCache.Unpack(unpackCtx, dir)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return StepBuildCache{}, errors.Join(fmt.Errorf("seed build cache: %w", ctxErr), RemoveScratch(dir))
	}
	seeded := StepBuildCache{Digest: digest}
	if err != nil || !seeded.valid() {
		_ = RemoveScratch(dir)
		return StepBuildCache{Cold: true}, nil
	}
	return seeded, nil
}

func buildCacheDir(scratch string, i int) string {
	return filepath.Join(scratch, fmt.Sprintf("build-cache-%d", i))
}
