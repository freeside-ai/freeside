package engine

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func (w *productionPublicationWorkflow) verificationBuildCache(
	ctx context.Context, binding productionBinding, checkoutDir, baseSHA string,
) verify.BuildCacheSource {
	if w.buildCaches == nil || binding.recipeBinding != nil {
		return nil
	}
	logger := w.logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	logger = logger.With("run", string(binding.run.ID), "base", baseSHA)
	record, err := chooseBuildCache(ctx, w.buildCaches, binding.verificationImage(), w.workDir, checkoutDir, baseSHA)
	if err != nil {
		logger.Warn("no build cache chosen; verification runs cold", "error", err)
		return nil
	}
	if record == nil {
		logger.Info("no stored build cache fits; verification runs cold")
		return nil
	}
	logger.Info("verification seeds its rooms from a build cache",
		"build_cache", string(record.Digest), "build_cache_commit", record.CommitSHA)
	return chosenBuildCache{caches: w.buildCaches, record: *record, logger: logger}
}

func chooseBuildCache(
	ctx context.Context, caches *buildcache.Store, image domain.ProjectImage, workDir, checkoutDir, baseSHA string,
) (*buildcache.Record, error) {
	want, err := buildcache.BindingFor(image, baseSHA)
	if err != nil {
		return nil, err
	}
	records, err := caches.List(image.RepositoryID)
	if err != nil {
		return nil, err
	}
	var fitting []buildcache.Record
	for _, record := range records {
		bound := record.Binding
		bound.CommitSHA = baseSHA
		if bound == want {
			fitting = append(fitting, record)
		}
	}
	if len(fitting) == 0 {
		return nil, nil
	}
	scratch, err := os.MkdirTemp(workDir, ".build-cache-choice-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // daemon-owned scratch
	runner, err := gitrun.New(gitrun.Options{Scratch: scratch})
	if err != nil {
		return nil, err
	}
	if _, err := runner.PinCheckout(ctx, checkoutDir); err != nil {
		return nil, fmt.Errorf("bind build cache checkout: %w", err)
	}
	var nearest *buildcache.Record
	var nearestDistance int
	for _, record := range fitting {
		distance, ok, err := commitsSince(ctx, runner, record.CommitSHA, baseSHA)
		if err != nil {
			return nil, err
		}
		if ok && (nearest == nil || distance < nearestDistance) {
			nearest, nearestDistance = &record, distance
		}
	}
	return nearest, nil
}

func commitsSince(ctx context.Context, runner *gitrun.Runner, commit, base string) (int, bool, error) {
	if _, err := runner.Run(ctx, nil, "merge-base", "--is-ancestor", commit, base); err != nil {
		return 0, false, ctx.Err()
	}
	out, err := runner.Run(ctx, nil, "rev-list", "--count", commit+".."+base)
	if err != nil {
		return 0, false, fmt.Errorf("count commits since build cache: %w", err)
	}
	distance, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, false, fmt.Errorf("count commits since build cache: %w", err)
	}
	return distance, true, nil
}

type chosenBuildCache struct {
	caches *buildcache.Store
	record buildcache.Record
	logger *slog.Logger
}

func (c chosenBuildCache) Unpack(ctx context.Context, dir string) (domain.Digest, error) {
	if err := c.caches.Unpack(ctx, c.record, dir); err != nil {
		c.logger.Warn("build cache refused; the command runs cold",
			"build_cache", string(c.record.Digest), "error", err)
		return "", err
	}
	return c.record.Digest, nil
}
