package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	compositionPackageJSON = `{"scripts":{}}`
	compositionPackageLock = `{"lockfileVersion":3}`
	compositionRecipe      = `{"commands":[["npm","test"]]}`
)

func compositionManifestSHA256(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func compositionCommit(t *testing.T, root string, changes map[string]string) string {
	t.Helper()
	for path, content := range changes {
		full := filepath.Join(root, filepath.FromSlash(path))
		if content == "" {
			if err := os.RemoveAll(full); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	authorPreflightGit(t, root, "add", "-A")
	authorPreflightGit(t, root, "commit", "-q", "--allow-empty", "-m", "change")
	return authorPreflightGit(t, root, "rev-parse", "HEAD")
}

type compositionImageFixture struct {
	root        string
	buildCommit string
	image       domain.ProjectImage
	legacy      domain.ProjectImage
}

func newCompositionImageFixture(t *testing.T) compositionImageFixture {
	t.Helper()
	root, buildCommit := authorPreflightRepository(t, map[string]string{
		"package.json": compositionPackageJSON, "package-lock.json": compositionPackageLock,
		verify.DefaultRecipePath: compositionRecipe, "src/index.js": "export {};\n",
	})
	record := func(environment *domain.ProjectImageEnvironment) domain.ProjectImage {
		image, err := domain.NewProjectImage(domain.ProjectImageInput{
			Repository: "freeside-ai/candidate", RepositoryID: 42, CommitSHA: buildCommit,
			RecipeDigest:       verify.RecipeDigest([]byte(compositionRecipe)),
			PreparationCommand: []string{projectimage.PreparationPath},
			BaseImageRef:       domain.ImageRef("example.test/base@sha256:" + strings.Repeat("b", 64)),
			ImageRef:           domain.ImageRef("ghcr.io/x/agent@sha256:" + strings.Repeat("a", 64)),
			Environment:        environment,
		})
		if err != nil {
			t.Fatal(err)
		}
		return image
	}
	return compositionImageFixture{
		root: root, buildCommit: buildCommit,
		image: record(&domain.ProjectImageEnvironment{
			PackageJSONSHA256: compositionManifestSHA256(compositionPackageJSON),
			PackageLockSHA256: compositionManifestSHA256(compositionPackageLock),
			PreparationDigest: projectimage.PreparationDigest(),
		}),
		legacy: record(nil),
	}
}

func (f compositionImageFixture) rebuild(t *testing.T, commit, lock string, digit string) domain.ProjectImage {
	t.Helper()
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: f.image.Repository, RepositoryID: f.image.RepositoryID, CommitSHA: commit,
		RecipeDigest: f.image.RecipeDigest, PreparationCommand: f.image.PreparationCommand,
		BaseImageRef: f.image.BaseImageRef,
		ImageRef:     domain.ImageRef("ghcr.io/x/agent@sha256:" + strings.Repeat(digit, 64)),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: compositionManifestSHA256(compositionPackageJSON),
			PackageLockSHA256: compositionManifestSHA256(lock),
			PreparationDigest: projectimage.PreparationDigest(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func (f compositionImageFixture) config(seed domain.ProjectImage, base string) preflightConfig {
	return preflightConfig{
		AgentImage: string(seed.ImageRef), Repo: f.image.Repository,
		RepositoryID: f.image.RepositoryID, RepositoryCheckout: f.root,
		BaseSHA: base, ApprovedRecipe: f.image.RecipeDigest,
	}
}

func recorded(seed domain.ProjectImage, pointer *domain.ProjectImage, images ...domain.ProjectImage) databaseInspection {
	database := databaseInspection{ProjectImage: seed, ProjectImageFound: true, ProjectImages: images}
	if pointer != nil {
		database.AdmittedImage, database.AdmittedImageFound = *pointer, true
	}
	return database
}

func TestSelectPreflightWriterImage(t *testing.T) {
	t.Parallel()
	fixture := newCompositionImageFixture(t)
	selectAt := func(t *testing.T, database databaseInspection, cfg preflightConfig) (domain.ProjectImage, bool) {
		t.Helper()
		image, serves, err := selectPreflightWriterImage(t.Context(), database, cfg)
		if err != nil {
			t.Fatalf("select at %s: %v", cfg.BaseSHA, err)
		}
		return image, serves
	}
	serves := func(t *testing.T, database databaseInspection, cfg preflightConfig, want domain.ProjectImage) {
		t.Helper()
		if image, ok := selectAt(t, database, cfg); !ok || image.ID != want.ID {
			t.Fatalf("selected %s (serves %t), want %s serving", image.ImageRef, ok, want.ImageRef)
		}
	}
	holds := func(t *testing.T, database databaseInspection, cfg preflightConfig, pointed domain.ProjectImage) {
		t.Helper()
		if image, ok := selectAt(t, database, cfg); ok || image.ID != pointed.ID {
			t.Fatalf("selected %s (serves %t), want a hold on %s", image.ImageRef, ok, pointed.ImageRef)
		}
	}
	seedOnly := recorded(fixture.image, nil, fixture.image)

	t.Run("build commit", func(t *testing.T) {
		t.Parallel()
		cfg := fixture.config(fixture.image, fixture.buildCommit)
		cfg.RepositoryCheckout = filepath.Join(t.TempDir(), "absent")
		serves(t, seedOnly, cfg, fixture.image)
		legacy := fixture.config(fixture.legacy, fixture.buildCommit)
		legacy.RepositoryCheckout = cfg.RepositoryCheckout
		holds(t, recorded(fixture.legacy, nil, fixture.legacy), legacy, fixture.legacy)
	})

	sourceOnly := compositionCommit(t, fixture.root, map[string]string{
		"src/index.js": "export const changed = true;\n", "README.md": "docs\n",
	})
	serves(t, seedOnly, fixture.config(fixture.image, sourceOnly), fixture.image)
	undeclared := compositionCommit(t, fixture.root, map[string]string{verify.DefaultRecipePath: ""})
	serves(t, seedOnly, fixture.config(fixture.image, undeclared), fixture.image)
	compositionCommit(t, fixture.root, map[string]string{verify.DefaultRecipePath: compositionRecipe})

	holds(t, recorded(fixture.legacy, nil, fixture.legacy), fixture.config(fixture.legacy, sourceOnly), fixture.legacy)
	foreign := *fixture.image.Environment
	foreign.PreparationDigest = domain.Digest("sha256:" + strings.Repeat("9", 64))
	anotherBuilder, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: fixture.image.Repository, RepositoryID: fixture.image.RepositoryID,
		CommitSHA: fixture.image.CommitSHA, RecipeDigest: fixture.image.RecipeDigest,
		PreparationCommand: fixture.image.PreparationCommand,
		BaseImageRef:       fixture.image.BaseImageRef, ImageRef: fixture.image.ImageRef,
		Environment: &foreign,
	})
	if err != nil {
		t.Fatal(err)
	}
	holds(t, recorded(anotherBuilder, nil, anotherBuilder), fixture.config(anotherBuilder, sourceOnly), anotherBuilder)

	for _, drift := range []struct {
		name    string
		changes map[string]string
		revert  map[string]string
	}{
		{
			"package.json",
			map[string]string{"package.json": `{"scripts":{"build":"tsc"}}`},
			map[string]string{"package.json": compositionPackageJSON},
		},
		{
			"package-lock.json",
			map[string]string{"package-lock.json": `{"lockfileVersion":2}`},
			map[string]string{"package-lock.json": compositionPackageLock},
		},
		{
			".npmrc",
			map[string]string{".npmrc": "ignore-scripts=false\n"},
			map[string]string{".npmrc": ""},
		},
		{
			"npm-shrinkwrap.json",
			map[string]string{"npm-shrinkwrap.json": compositionPackageLock},
			map[string]string{"npm-shrinkwrap.json": ""},
		},
		{
			"recipe",
			map[string]string{verify.DefaultRecipePath: `{"commands":[["npm","run","lint"]]}`},
			map[string]string{verify.DefaultRecipePath: compositionRecipe},
		},
	} {
		drifted := compositionCommit(t, fixture.root, drift.changes)
		holds(t, seedOnly, fixture.config(fixture.image, drifted), fixture.image)
		restored := compositionCommit(t, fixture.root, drift.revert)
		serves(t, seedOnly, fixture.config(fixture.image, restored), fixture.image)
	}

	const driftedLock = `{"lockfileVersion":2}`
	drifted := compositionCommit(t, fixture.root, map[string]string{"package-lock.json": driftedLock})
	rebuilt := fixture.rebuild(t, drifted, driftedLock, "e")
	serves(t, recorded(fixture.image, &fixture.image, fixture.image, rebuilt),
		fixture.config(fixture.image, drifted), rebuilt)
	serves(t, recorded(fixture.image, &rebuilt, fixture.image, rebuilt),
		fixture.config(fixture.image, drifted), rebuilt)
	serves(t, recorded(fixture.image, &rebuilt, fixture.image, rebuilt),
		fixture.config(fixture.image, sourceOnly), fixture.image)
	serves(t, recorded(fixture.image, nil, fixture.image, rebuilt),
		fixture.config(fixture.image, drifted), rebuilt)
	holds(t, recorded(fixture.image, &rebuilt, fixture.image, rebuilt),
		fixture.config(fixture.image, compositionCommit(t, fixture.root, map[string]string{
			"package.json": `{"scripts":{"build":"tsc"}}`,
		})), rebuilt)

	_, _, err = selectPreflightWriterImage(t.Context(), seedOnly, fixture.config(fixture.image, strings.Repeat("f", 40)))
	if !errors.Is(err, exec.ErrInputUnavailable) || errors.Is(err, projectimage.ErrComposition) {
		t.Fatalf("unknown base = %v, want exec.ErrInputUnavailable and no composition refusal", err)
	}

	otherRepository, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeside-ai/other", RepositoryID: rebuilt.RepositoryID, CommitSHA: rebuilt.CommitSHA,
		RecipeDigest: rebuilt.RecipeDigest, PreparationCommand: rebuilt.PreparationCommand,
		BaseImageRef: rebuilt.BaseImageRef, ImageRef: rebuilt.ImageRef, Environment: rebuilt.Environment,
	})
	if err != nil {
		t.Fatal(err)
	}
	unapprovedPreparation := fixture.image
	unapprovedPreparation.PreparationCommand = []string{"/bin/sh", "-c", "true"}
	unapprovedRecipe := fixture.config(fixture.image, sourceOnly)
	unapprovedRecipe.ApprovedRecipe = domain.Digest("sha256:" + strings.Repeat("d", 64))
	unreadable := seedOnly
	unreadable.ProjectImageError = errors.New("database is locked")
	for name, tc := range map[string]struct {
		database databaseInspection
		cfg      preflightConfig
		want     error
	}{
		"pointer repository mismatch": {
			recorded(fixture.image, &otherRepository, fixture.image), fixture.config(fixture.image, drifted),
			domain.ErrRepositoryIdentityMismatch,
		},
		"unrecorded seed": {
			databaseInspection{}, fixture.config(fixture.image, sourceOnly), projectimage.ErrComposition,
		},
		"unapproved preparation command": {
			recorded(unapprovedPreparation, nil, unapprovedPreparation),
			fixture.config(fixture.image, sourceOnly), projectimage.ErrComposition,
		},
		"unapproved recipe":        {seedOnly, unapprovedRecipe, projectimage.ErrComposition},
		"unreadable image records": {unreadable, fixture.config(fixture.image, sourceOnly), projectimage.ErrComposition},
	} {
		if _, _, err := selectPreflightWriterImage(t.Context(), tc.database, tc.cfg); !errors.Is(err, tc.want) {
			t.Fatalf("%s = %v, want %v", name, err, tc.want)
		}
	}
	anotherRecipe, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: rebuilt.Repository, RepositoryID: rebuilt.RepositoryID, CommitSHA: rebuilt.CommitSHA,
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("d", 64)),
		PreparationCommand: rebuilt.PreparationCommand,
		BaseImageRef:       rebuilt.BaseImageRef, ImageRef: rebuilt.ImageRef, Environment: rebuilt.Environment,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := selectPreflightWriterImage(t.Context(),
		recorded(fixture.image, &anotherRecipe, fixture.image, anotherRecipe), fixture.config(fixture.image, drifted),
	); !errors.Is(err, projectimage.ErrComposition) {
		t.Fatalf("pointer under an unapproved recipe = %v, want projectimage.ErrComposition", err)
	}
}

func TestObserveCompositionBaseInputs(t *testing.T) {
	t.Parallel()
	fixture := newCompositionImageFixture(t)
	base := compositionCommit(t, fixture.root, map[string]string{"README.md": "docs\n"})
	var fetched string
	fetch := func(repositoryID int64) daemoncompose.ExactBaseFetcher {
		return func(_ context.Context, dir string) (int64, error) {
			fetched = dir
			authorPreflightGit(t, fixture.root, "clone", "-q", "--bare", fixture.root, dir)
			return repositoryID, nil
		}
	}

	inputs, err := daemoncompose.ObserveCompositionBaseInputs(t.Context(), fetch(42), 42, base, domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.image.AdmissibleAt(inputs, projectimage.PreparationDigest()); err != nil {
		t.Fatalf("inputs fetched at a source-only base refuse the image: %v", err)
	}
	if _, statErr := os.Stat(fetched); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("fetched checkout %s survived the observation: %v", fetched, statErr)
	}

	if _, err := daemoncompose.ObserveCompositionBaseInputs(t.Context(), fetch(7), 42, base, domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM}); !errors.Is(
		err, domain.ErrRepositoryIdentityMismatch) {
		t.Fatalf("foreign repository = %v, want ErrRepositoryIdentityMismatch", err)
	}
	missing := errors.New("base absent from branch")
	if _, err := daemoncompose.ObserveCompositionBaseInputs(t.Context(),
		func(context.Context, string) (int64, error) { return 0, missing }, 42, base, domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM},
	); !errors.Is(err, missing) {
		t.Fatalf("failed fetch = %v, want the fetch error", err)
	}
}
