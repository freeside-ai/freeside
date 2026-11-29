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

// BuildCacheRoom is a Room that can start a command with a warm build cache
// in place of an empty one. The cache directory is the command's own: the
// room may write anything there, and the verifier removes it afterwards. A
// report names, for each command such a room ran, the cache it started with
// or that it started cold.
type BuildCacheRoom interface {
	EnvRoom
	// RunWithBuildCache is RunEnv with cacheDir as the command's build
	// cache. env may not name a variable the room points at the cache.
	RunWithBuildCache(ctx context.Context, workdir, cacheDir string, argv, env []string) (StepResult, error)
}

// BuildCacheSource unpacks the build cache a verification chose. The source
// owns that choice and the checks on it; the verifier gives each command a
// copy of its own and records which cache it was.
type BuildCacheSource interface {
	// Unpack creates dir, fills it with a private copy of the cache, and
	// returns the cache's digest. On an error it leaves no dir, and the
	// command runs cold.
	Unpack(ctx context.Context, dir string) (domain.Digest, error)
}

// seedTimeout bounds one unpacking, so a cache slow to unpack costs a
// command this much and then nothing. A measured cache takes seconds.
const seedTimeout = 5 * time.Minute

// StepBuildCache is what build cache one command started with: exactly one
// of its two fields is set.
type StepBuildCache struct {
	// Digest is the cache the room was seeded from.
	Digest domain.Digest `json:"digest,omitempty"`
	// Cold records that the room was seeded from none.
	Cold bool `json:"cold,omitempty"`
}

func (c StepBuildCache) valid() bool {
	if c.Cold {
		return c.Digest == ""
	}
	return contentaddr.Valid(string(c.Digest))
}

// seedBuildCache unpacks opts.BuildCache for one command into dir and
// returns the step's account of it. Every failure leaves the command cold:
// a cache only saves time, so trouble with one never fails, skips, or
// passes a verification. Only an ended ctx is an error, because then the
// command must not start.
//
// The source reports its own failures; the verifier records only that the
// command ran cold.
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

// buildCacheDir is command i's own cache directory under a verification's
// scratch.
func buildCacheDir(scratch string, i int) string {
	return filepath.Join(scratch, fmt.Sprintf("build-cache-%d", i))
}
