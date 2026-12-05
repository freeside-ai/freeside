package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// cacheTriggerUpkeep is repository 42's upkeep with an admitted image, whose
// build cache build fetches through checkout. Nothing is ever built: the
// fetch is the first thing a build does, and checkout always fails it.
func cacheTriggerUpkeep(
	t *testing.T, st *store.Store, checkout func(ctx context.Context, tip string) error,
) imageUpkeeps {
	t.Helper()
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "owner/repo", RepositoryID: 42, CommitSHA: strings.Repeat("a", 40),
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("1", 64)),
		PreparationCommand: []string{projectimage.PreparationPath},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64)),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: strings.Repeat("2", 64), PackageLockSHA256: strings.Repeat("3", 64),
			PreparationDigest: projectimage.PreparationDigest(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		if err := tx.RecordProjectImage(t.Context(), image); err != nil {
			return err
		}
		return tx.AdvanceAdmittedImagePointer(t.Context(), domain.AdmittedImagePointer{
			RepositoryID: 42, Repository: image.Repository, Harness: domain.HarnessClientClaudeCode,
			ImageID: image.ID, ImageRef: image.ImageRef, AdvancedAt: time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC),
		})
	}); err != nil {
		t.Fatal(err)
	}
	upkeep := &engine.ImageUpkeep{
		Store: st, RepositoryID: 42, Logger: slog.New(slog.DiscardHandler), Now: time.Now,
		Checkout: func(ctx context.Context, tip, _ string) (int64, error) { return 0, checkout(ctx, tip) },
	}
	caches := openBuildCaches(t.TempDir(), nil)
	if caches == nil {
		t.Fatal("no build cache store")
	}
	return imageUpkeeps{
		{upkeep: upkeep, caches: &engine.BuildCacheUpkeep{Image: upkeep, Caches: caches, ScratchDir: t.TempDir()}},
		// A repository with no build cache builds gets no worker.
		{upkeep: &engine.ImageUpkeep{RepositoryID: 43}},
	}
}

// A served tip never blocks the pass that serves it: a tip served while a
// build runs waits, and a newer one replaces it. A failed build is logged
// and doesn't end the worker.
func TestBuildCacheTriggerBuildsTheNewestServedTip(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freesided.db"), store.Options{})
	first, second, third := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	synctest.Test(t, func(t *testing.T) {
		var built []string
		release := make(chan struct{})
		upkeeps := cacheTriggerUpkeep(t, st, func(ctx context.Context, tip string) error {
			built = append(built, tip)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return errors.New("the fetch failed")
		})
		trigger := newBuildCacheTrigger(upkeeps)
		if upkeeps[1].upkeep.TipServed != nil {
			t.Error("a repository with no build cache builds is told of tips")
		}
		var logs lockedBuffer
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			trigger.Run(ctx, slog.New(slog.NewTextHandler(&logs, nil)))
		}()
		served := upkeeps[0].upkeep.TipServed
		served(first)
		synctest.Wait()
		served(second)
		served(third)
		close(release)
		synctest.Wait()
		cancel()
		<-done
		if want := []string{first, third}; !slices.Equal(built, want) {
			t.Errorf("built %q, want the running tip and then the newest, %q", built, want)
		}
		if got := strings.Count(logs.String(), "build cache build failed"); got != 2 {
			t.Errorf("logged %d failed builds, want 2:\n%s", got, logs.String())
		}
	})
}

// Only a daemon that verifies candidates builds caches, and each build may
// be approved by every project on its repository.
func TestComposeBuildCaches(t *testing.T) {
	t.Parallel()
	caches := openBuildCaches(t.TempDir(), nil)
	for name, test := range map[string]struct {
		mode  domain.OperatingMode
		loop  repositoryLoop
		built bool
	}{
		"attended": {mode: domain.ModeAttendedDev, loop: repositoryLoop{Project: "served"}},
		"unattended": {
			mode: domain.ModeUnattended, built: true,
			loop: repositoryLoop{Project: "served", Projects: []domain.ProjectID{"intake"}},
		},
	} {
		upkeeps := imageUpkeeps{{loop: test.loop, upkeep: &engine.ImageUpkeep{RepositoryID: 42}}}
		composeBuildCaches(upkeeps, caches, ClaudeStartupConfig{Claude: &ClaudeDriverConfig{OperatingMode: test.mode}},
			&ClaudeComposition{}, nil, t.TempDir())
		got := upkeeps[0].caches
		if (got != nil) != test.built {
			t.Errorf("%s: composed %v, want builds: %t", name, got, test.built)
			continue
		}
		if got != nil && !slices.Equal(got.Projects, []domain.ProjectID{"intake", "served"}) {
			t.Errorf("%s: approving projects %q, want both on the repository", name, got.Projects)
		}
	}
}

// A store that can't open leaves verifications cold instead of stopping the
// daemon's start.
func TestOpenBuildCachesDegrades(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "build-caches"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if caches := openBuildCaches(dir, nil); caches != nil {
		t.Fatal("opened a store over a file")
	}
}

func TestScheduledUpkeepPassOfOneRepositoryDoesNotWaitOnAnothers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		reached := make(chan struct{})
		upkeeps := imageUpkeeps{
			{loop: repositoryLoop{Repo: "owner/stuck"}, upkeep: &engine.ImageUpkeep{
				ReadTip: func(context.Context) (string, error) {
					<-release
					return "", errors.New("tip unreadable")
				},
			}},
			{loop: repositoryLoop{Repo: "owner/quick"}, upkeep: &engine.ImageUpkeep{
				ReadTip: func(context.Context) (string, error) {
					close(reached)
					return "", errors.New("tip unreadable")
				},
			}},
		}
		done := make(chan error, 1)
		go func() { done <- upkeeps.runScheduled(t.Context(), slog.New(slog.DiscardHandler)) }()
		synctest.Wait()
		select {
		case <-reached:
		default:
			t.Error("owner/quick's pass waited on owner/stuck's")
		}
		close(release)
		err := <-done
		if err == nil || !strings.Contains(err.Error(), "owner/stuck") || !strings.Contains(err.Error(), "owner/quick") {
			t.Fatalf("runScheduled = %v, want both repositories' failures", err)
		}
	})
}
