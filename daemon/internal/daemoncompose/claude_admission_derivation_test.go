package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func recordTipObservation(t *testing.T, st *store.Store, observation domain.RepositoryTipObservation) {
	t.Helper()
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordRepositoryTipObservation(t.Context(), observation)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeAdmissionDerivationReadsTheStoredTip(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
	t.Cleanup(func() { _ = st.Close() })
	project := engine.ProjectAuthority{Repo: "owner/repo", RepositoryID: 7, BaseRef: "main"}
	derive := func(ctx context.Context, id domain.InvocationID) (string, domain.BaseRevision, error) {
		return claudeAdmissionDerivation(st)(ctx, id, project)
	}

	if _, _, err := derive(t.Context(), "inv-1"); !errors.Is(err, exec.ErrInputUnavailable) {
		t.Fatalf("no stored tip: err = %v, want ErrInputUnavailable", err)
	}

	observed := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	recordTipObservation(t, st, domain.RepositoryTipObservation{
		RepositoryID: 7, Repository: "owner/repo", Branch: "release",
		TipSHA: "1111111111111111111111111111111111111111", ObservedAt: observed,
	})
	if _, _, err := derive(t.Context(), "inv-1"); !errors.Is(err, domain.ErrRepositoryIdentityMismatch) {
		t.Fatalf("tip of another branch: err = %v, want ErrRepositoryIdentityMismatch", err)
	}

	for _, sha := range []string{"2222222222222222222222222222222222222222", "3333333333333333333333333333333333333333"} {
		recordTipObservation(t, st, domain.RepositoryTipObservation{
			RepositoryID: 7, Repository: "owner/repo", Branch: "main", TipSHA: sha, ObservedAt: observed,
		})
		workspace, base, err := derive(t.Context(), "inv-1")
		if err != nil {
			t.Fatal(err)
		}
		want := domain.BaseRevision{Repo: "owner/repo", RepositoryID: 7, BaseRef: "main", BaseSHA: sha}
		if base != want || workspace != claude.WorkspaceFor("inv-1") {
			t.Fatalf("derived %q at %+v, want %q at %+v", workspace, base, claude.WorkspaceFor("inv-1"), want)
		}
	}
}

func TestClaudeAdmissionDerivationReadsTheTasksProject(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
	t.Cleanup(func() { _ = st.Close() })
	observed := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	projects := map[string]engine.ProjectAuthority{
		"1111111111111111111111111111111111111111": {ProjectID: "project-a", Repo: "owner/a", RepositoryID: 7, BaseRef: "main"},
		"2222222222222222222222222222222222222222": {ProjectID: "project-b", Repo: "owner/b", RepositoryID: 8, BaseRef: "trunk"},
	}
	for sha, project := range projects {
		recordTipObservation(t, st, domain.RepositoryTipObservation{
			RepositoryID: project.RepositoryID, Repository: project.Repo, Branch: project.BaseRef,
			TipSHA: sha, ObservedAt: observed,
		})
	}
	derive := claudeAdmissionDerivation(st)
	for sha, project := range projects {
		_, base, err := derive(t.Context(), "inv-1", project)
		want := domain.BaseRevision{Repo: project.Repo, RepositoryID: project.RepositoryID, BaseRef: project.BaseRef, BaseSHA: sha}
		if err != nil || base != want {
			t.Fatalf("%s derives (%+v, %v), want %+v", project.ProjectID, base, err, want)
		}
	}
}

func TestStartupRepositoryTip(t *testing.T) {
	t.Parallel()
	cfg := ServedProject{Repo: "owner/repo", RepositoryID: 7, BaseRef: "main"}
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	stale, remote := "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	logger := slog.New(slog.DiscardHandler)
	newStore := func(t *testing.T) *store.Store {
		st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
		t.Cleanup(func() { _ = st.Close() })
		return st
	}
	type read struct{ repo, branch string }
	observer := func(sha string, err error) (func(context.Context, string, string) (string, error), *[]read) {
		var reads []read
		return func(_ context.Context, repo, branch string) (string, error) {
			reads = append(reads, read{repo, branch})
			return sha, err
		}, &reads
	}
	stored := func(t *testing.T, st *store.Store) domain.RepositoryTipObservation {
		var observation domain.RepositoryTipObservation
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			observation, _, err = tx.GetRepositoryTipObservation(t.Context(), 7)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return observation
	}
	want := domain.BaseRevision{Repo: "owner/repo", RepositoryID: 7, BaseRef: "main", BaseSHA: remote}

	for name, branch := range map[string]string{
		"a stale stored tip is replaced": "main",
		"a missing tip is stored":        "release",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := newStore(t)
			recordTipObservation(t, st, domain.RepositoryTipObservation{
				RepositoryID: 7, Repository: "owner/repo", Branch: branch, TipSHA: stale, ObservedAt: now,
				UpkeepTipSHA: stale,
			})
			observe, reads := observer(remote, nil)
			tip, err := startupRepositoryTip(t.Context(), st, cfg, observe, now, logger)
			if err != nil || tip != want || len(*reads) != 1 || (*reads)[0] != (read{"owner/repo", "main"}) {
				t.Fatalf("start = (%+v, %v) after reads %v, want %+v after one read of owner/repo@main", tip, err, *reads, want)
			}
			if got := stored(t, st); got.Branch != "main" || got.TipSHA != remote || got.UpkeepTipSHA != stale {
				t.Fatalf("stored %+v, want main at %s with upkeep still at %s", got, remote, stale)
			}
			if derived, err := storedRepositoryTip(t.Context(), st, cfg.Repo, cfg.RepositoryID, cfg.BaseRef); err != nil || derived != want {
				t.Fatalf("admission derives %+v, %v, want the tip start stored", derived, err)
			}
		})
	}

	t.Run("a failed read starts at the stored tip", func(t *testing.T) {
		t.Parallel()
		st := newStore(t)
		recordTipObservation(t, st, domain.RepositoryTipObservation{
			RepositoryID: 7, Repository: "owner/repo", Branch: "main", TipSHA: stale, ObservedAt: now,
		})
		observe, _ := observer("", errors.New("ref read failed"))
		tip, err := startupRepositoryTip(t.Context(), st, cfg, observe, now, logger)
		if err != nil || tip.BaseSHA != stale {
			t.Fatalf("start = (%+v, %v), want the stored tip %s", tip, err, stale)
		}
	})

	t.Run("a failed read with no stored tip fails the start", func(t *testing.T) {
		t.Parallel()
		st := newStore(t)
		failure := errors.New("ref read failed")
		observe, _ := observer("", failure)
		if _, err := startupRepositoryTip(t.Context(), st, cfg, observe, now, logger); !errors.Is(err, failure) {
			t.Fatalf("start = %v, want the read failure", err)
		}
		if _, err := storedRepositoryTip(t.Context(), st, cfg.Repo, cfg.RepositoryID, cfg.BaseRef); !errors.Is(err, exec.ErrInputUnavailable) {
			t.Fatalf("after a failed start the stored tip = %v, want none", err)
		}
	})
}

func TestBindStartupProject(t *testing.T) {
	t.Parallel()
	for name, project := range map[string]domain.ProjectID{"named project": "project-1", "no project": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
			t.Cleanup(func() { _ = st.Close() })
			cfg := ServedProject{Repo: "owner/repo", RepositoryID: 7, BaseRef: "main", ProjectID: project}
			if err := bindStartupProject(t.Context(), st, cfg); err != nil {
				t.Fatal(err)
			}
			var got domain.Project
			err := st.Read(t.Context(), func(tx *store.ReadTx) error {
				var err error
				got, err = tx.GetProject(t.Context(), "project-1")
				return err
			})
			if project == "" {
				if !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("no configured project: read = (%+v, %v), want no row", got, err)
				}
				return
			}
			if want := (domain.Project{ID: "project-1", Repo: "owner/repo", RepositoryID: 7}); err != nil || got != want {
				t.Fatalf("bound project = (%+v, %v), want %+v", got, err, want)
			}
		})
	}
}

func TestConformanceBaseIsTheImagesRepositoryTip(t *testing.T) {
	t.Parallel()
	recorded := func(repo string, repositoryID int64, name string) domain.ProjectImage {
		image, err := domain.NewProjectImage(domain.ProjectImageInput{
			Repository: repo, RepositoryID: repositoryID, CommitSHA: strings.Repeat("a", 40),
			RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("1", 64)),
			PreparationCommand: []string{"/usr/local/bin/freeside-project-prepare"},
			BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
			ImageRef:           domain.ImageRef("ghcr.io/owner/" + name + "@sha256:" + strings.Repeat("d", 64)),
		})
		if err != nil {
			t.Fatal(err)
		}
		return image
	}
	served, other := recorded(selectorRepo, selectorRepositoryID, "project"), recorded("owner/other", 43, "other")
	selectorRevision := domain.BaseRevision{
		Repo: selectorRepo, RepositoryID: selectorRepositoryID, BaseRef: "main", BaseSHA: selectorBase,
	}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return errors.Join(tx.RecordProjectImage(t.Context(), served), tx.RecordProjectImage(t.Context(), other))
	}); err != nil {
		t.Fatal(err)
	}
	cfg := ClaudeDriverConfig{Repo: selectorRepo, RepositoryID: selectorRepositoryID, BaseRef: "main"}
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	recordTipObservation(t, st, domain.RepositoryTipObservation{
		RepositoryID: selectorRepositoryID, Repository: selectorRepo, Branch: "main", TipSHA: selectorBase, ObservedAt: now,
	})
	if _, err := conformanceBase(t.Context(), st, cfg, other.ImageRef); !errors.Is(err, exec.ErrInputUnavailable) {
		t.Fatalf("another repository with no stored tip = %v, want input_unavailable", err)
	}
	otherTip := strings.Repeat("9", 40)
	recordTipObservation(t, st, domain.RepositoryTipObservation{
		RepositoryID: 43, Repository: "owner/renamed", Branch: "trunk", TipSHA: otherTip, ObservedAt: now,
	})
	if _, err := conformanceBase(t.Context(), st, cfg, other.ImageRef); !errors.Is(err, domain.ErrRepositoryIdentityMismatch) {
		t.Fatalf("another repository's tip stored under another name = %v, want ErrRepositoryIdentityMismatch", err)
	}
	recordTipObservation(t, st, domain.RepositoryTipObservation{
		RepositoryID: 43, Repository: "owner/other", Branch: "trunk", TipSHA: otherTip, ObservedAt: now.Add(time.Minute),
	})
	for name, test := range map[string]struct {
		image domain.ImageRef
		want  domain.BaseRevision
	}{
		"the configured repository's image": {image: served.ImageRef, want: selectorRevision},
		"an image with no record":           {image: "ghcr.io/owner/agent:latest", want: selectorRevision},
		"another repository's image": {image: other.ImageRef, want: domain.BaseRevision{
			Repo: "owner/other", RepositoryID: 43, BaseRef: "trunk", BaseSHA: otherTip,
		}},
	} {
		if base, err := conformanceBase(t.Context(), st, cfg, test.image); err != nil || base != test.want {
			t.Fatalf("%s seeds at %+v, %v; want %+v", name, base, err, test.want)
		}
	}
}

func TestAFixedAuthorityCopiesItsRecipeBinding(t *testing.T) {
	t.Parallel()
	cfg := noImageClaudeConfig(ClaudeDriverConfig{Repo: "owner/repo", RepositoryID: 7, OperatingMode: domain.ModeUnattended})
	authority := fixedProjectAuthority(cfg)
	if authority.RecipeBinding == nil || *authority.RecipeBinding != *cfg.RecipeBinding {
		t.Fatalf("authority binding = %+v, want %+v", authority.RecipeBinding, cfg.RecipeBinding)
	}
	cfg.RecipeBinding.CommitSHA = "changed"
	if authority.RecipeBinding.CommitSHA == "changed" {
		t.Fatal("the authority shares the configuration's binding")
	}
}
