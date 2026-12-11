package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func twoServedProjects() ClaudeDriverConfig {
	image := func(name, fill string) domain.ImageRef {
		return domain.ImageRef("ghcr.io/owner/" + name + "@sha256:" + strings.Repeat(fill, 64))
	}
	return ClaudeDriverConfig{OperatingMode: domain.ModeUnattended}.serving([]ServedProject{
		{
			ProjectID: "project-a", Repo: "owner/a", RepositoryID: 1, BaseRef: "main", AgentImage: image("a", "a"),
			SettingsRevisions: &domain.SettingsRevisions{Instance: 3, Project: 4},
		},
		{
			ProjectID: "project-b", Repo: "owner/b", RepositoryID: 2, BaseRef: "trunk", AgentImage: image("b", "b"),
			SettingsRevisions: &domain.SettingsRevisions{Instance: 3, Project: 5},
		},
	})
}

var (
	servedTipA = strings.Repeat("a", 40)
	servedTipB = strings.Repeat("b", 40)
	servedNow  = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
)

func servedStore(t *testing.T, projects ...ServedProject) *store.Store {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	t.Cleanup(func() { _ = st.Close() })
	for _, project := range projects {
		commit, manifest := strings.Repeat("c", 40), "2"
		if project.RepositoryID == 2 {
			commit, manifest = strings.Repeat("d", 40), "5"
		}
		image, err := domain.NewProjectImage(domain.ProjectImageInput{
			Repository: project.Repo, RepositoryID: project.RepositoryID, CommitSHA: commit,
			RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("1", 64)),
			PreparationCommand: []string{projectimage.PreparationPath},
			BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
			ImageRef:           project.AgentImage,
			Environment: &domain.ProjectImageEnvironment{
				PackageJSONSHA256: strings.Repeat(manifest, 64), PackageLockSHA256: strings.Repeat(manifest, 64),
				PreparationDigest: projectimage.PreparationDigest(),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			return tx.RecordProjectImage(t.Context(), image)
		}); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func servedTipReader(failing map[string]error) func(context.Context, string, string) (string, error) {
	return func(_ context.Context, repo, branch string) (string, error) {
		switch {
		case failing[repo] != nil:
			return "", failing[repo]
		case repo == "owner/a" && branch == "main":
			return servedTipA, nil
		case repo == "owner/b" && branch == "trunk":
			return servedTipB, nil
		}
		return "", errors.New("read of " + repo + "@" + branch)
	}
}

func projectIDs(projects []ServedProject) []domain.ProjectID {
	var ids []domain.ProjectID
	for _, project := range projects {
		ids = append(ids, project.ProjectID)
	}
	return ids
}

func leftOutIDs(projects []LeftOutProject) []domain.ProjectID {
	var ids []domain.ProjectID
	for _, project := range projects {
		ids = append(ids, project.ProjectID)
	}
	return ids
}

func TestStartServesEachProjectFromItsOwnValues(t *testing.T) {
	t.Parallel()
	ctx, cfg, logger := t.Context(), twoServedProjects(), slog.New(slog.DiscardHandler)
	st := servedStore(t, cfg.Served...)
	started, err := prepareServedProjects(ctx, st, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if started, err = startServedProjects(ctx, st, started, servedTipReader(nil), servedNow, logger); err != nil {
		t.Fatal(err)
	}
	if len(started.leftOut) != 0 || !slices.Equal(started.preparation, []string{projectimage.PreparationPath}) {
		t.Fatalf("started = %+v, want both projects served", started)
	}
	wantTips := map[int64]domain.BaseRevision{
		1: {Repo: "owner/a", RepositoryID: 1, BaseRef: "main", BaseSHA: servedTipA},
		2: {Repo: "owner/b", RepositoryID: 2, BaseRef: "trunk", BaseSHA: servedTipB},
	}
	if !reflect.DeepEqual(started.tips, wantTips) {
		t.Fatalf("tips = %+v, want %+v", started.tips, wantTips)
	}
	for _, project := range cfg.Served {
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			bound, err := tx.GetProject(ctx, project.ProjectID)
			if err != nil || bound.Repo != project.Repo || bound.RepositoryID != project.RepositoryID {
				t.Errorf("%s bound to %+v, %v", project.ProjectID, bound, err)
			}
			_, pointed, found, err := tx.GetAdmittedImagePointer(ctx, project.RepositoryID, domain.HarnessClientClaudeCode)
			if err != nil || !found || pointed.ImageRef != project.AgentImage {
				t.Errorf("%s pointer = %s, found %t, %v; want %s", project.Repo, pointed.ImageRef, found, err, project.AgentImage)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		base, err := conformanceBase(ctx, st, cfg, project.AgentImage)
		if err != nil || base != wantTips[project.RepositoryID] {
			t.Errorf("%s's image proves at %+v, %v; want %+v", project.ProjectID, base, err, wantTips[project.RepositoryID])
		}
	}
	if seeds := started.seeds(); seeds[1] != cfg.Served[0].AgentImage || seeds[2] != cfg.Served[1].AgentImage {
		t.Fatalf("seeds = %v", seeds)
	}
}

func TestStartLeavesOutAProjectItsOwnChecksRefuse(t *testing.T) {
	t.Parallel()
	offline := errors.New("offline")
	for name, tc := range map[string]struct {
		unrecorded []domain.ProjectID
		rebound    bool
		failing    map[string]error
		leftOut    []domain.ProjectID
		cause, fix string
	}{
		"second image record": {
			unrecorded: []domain.ProjectID{"project-b"}, leftOut: []domain.ProjectID{"project-b"},
			cause: "project image", fix: "agent_image",
		},
		"first image record": {
			unrecorded: []domain.ProjectID{"project-a"}, leftOut: []domain.ProjectID{"project-a"},
			cause: "project image", fix: "agent_image",
		},
		"second base": {
			failing: map[string]error{"owner/b": offline}, leftOut: []domain.ProjectID{"project-b"},
			cause: "owner/b@trunk", fix: "GitHub App",
		},
		"second binding": {
			rebound: true, leftOut: []domain.ProjectID{"project-b"}, cause: "another repository", fix: "-section repository",
		},
		"both bases": {
			failing: map[string]error{"owner/a": offline, "owner/b": offline},
			leftOut: []domain.ProjectID{"project-a", "project-b"},
		},
		"both image records": {
			unrecorded: []domain.ProjectID{"project-a", "project-b"},
			leftOut:    []domain.ProjectID{"project-a", "project-b"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cfg, logger := t.Context(), twoServedProjects(), slog.New(slog.DiscardHandler)
			var recorded []ServedProject
			for _, project := range cfg.Served {
				if !slices.Contains(tc.unrecorded, project.ProjectID) {
					recorded = append(recorded, project)
				}
			}
			st := servedStore(t, recorded...)
			if tc.rebound {
				if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					return tx.RegisterProject(ctx, domain.Project{ID: "project-b", Repo: "owner/other", RepositoryID: 9})
				}); err != nil {
					t.Fatal(err)
				}
			}
			started, err := prepareServedProjects(ctx, st, cfg)
			if err == nil {
				started, err = startServedProjects(ctx, st, started, servedTipReader(tc.failing), servedNow, logger)
			}
			if len(tc.leftOut) == 2 {
				if err == nil || (tc.failing != nil && !errors.Is(err, offline)) ||
					(tc.unrecorded != nil && !errors.Is(err, projectimage.ErrComposition)) {
					t.Fatalf("a start with no project left = %v, want its projects' errors", err)
				}
				return
			}
			if err != nil || !slices.Equal(leftOutIDs(started.leftOut), tc.leftOut) {
				t.Fatalf("left out %v, %v; want %v", leftOutIDs(started.leftOut), err, tc.leftOut)
			}
			if out := started.leftOut[0]; !strings.Contains(out.Cause, tc.cause) || !strings.Contains(out.Fix, tc.fix) {
				t.Fatalf("left out for %q, fix %q; want %q and %q", out.Cause, out.Fix, tc.cause, tc.fix)
			}
			served := slices.DeleteFunc(projectIDs(cfg.Served), func(id domain.ProjectID) bool { return id == tc.leftOut[0] })
			if !slices.Equal(projectIDs(started.cfg.served()), served) || started.cfg.ProjectID != served[0] {
				t.Fatalf("serving %v as %s, want %v", projectIDs(started.cfg.served()), started.cfg.ProjectID, served)
			}
			set := composeProjectReadiness(st, started.cfg, readinessReviewDigest, projectReadinessGitHub{}, time.Now)
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				return set.gate(ctx, tx, tc.leftOut[0])
			}); !errors.Is(err, domain.ErrProjectNotReady) {
				t.Fatalf("a left-out project's gate = %v, want it refused", err)
			}
		})
	}

	st := servedStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := prepareServedProjects(ctx, st, twoServedProjects()); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled start = %v, want it to fail", err)
	}
	cfg := twoServedProjects()
	if _, err := startServedProjects(ctx, st, startedProjects{cfg: cfg}, servedTipReader(nil), servedNow,
		slog.New(slog.DiscardHandler)); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled start = %v, want it to fail", err)
	}
}

func TestStartReadsASharedRepositoryOnce(t *testing.T) {
	t.Parallel()
	ctx, logger := t.Context(), slog.New(slog.DiscardHandler)
	first := twoServedProjects().Served[0]
	second := first
	second.ProjectID = "project-a2"
	cfg := ClaudeDriverConfig{OperatingMode: domain.ModeUnattended}.serving([]ServedProject{first, second})
	for _, failing := range []error{nil, errors.New("offline")} {
		st := servedStore(t, first)
		prepared, err := prepareServedProjects(ctx, st, cfg)
		if err != nil {
			t.Fatal(err)
		}
		reads := 0
		started, err := startServedProjects(ctx, st, prepared, func(context.Context, string, string) (string, error) {
			reads++
			return servedTipA, failing
		}, servedNow, logger)
		if reads != 1 {
			t.Fatalf("the repository's tip was read %d times, want once", reads)
		}
		if failing != nil {
			if !errors.Is(err, failing) {
				t.Fatalf("start = %v, want the read's failure", err)
			}
			continue
		}
		if err != nil || len(started.cfg.served()) != 2 || len(started.cfg.servedRepositories()) != 1 {
			t.Fatalf("started = %+v, %v; want both projects on one repository", started, err)
		}
	}
}

func TestStartClaudeConformanceServesEveryRepository(t *testing.T) {
	t.Parallel()
	failure := errors.New("fetch failed")
	for name, tc := range map[string]struct {
		failing   []int64
		renamed   []int64
		wantStart int
		leftOut   []domain.ProjectID
		wantErr   []error
	}{
		"both readable":     {},
		"first unreadable":  {failing: []int64{1}, wantStart: 1, leftOut: []domain.ProjectID{"project-a"}},
		"second unreadable": {failing: []int64{2}},
		"none readable":     {failing: []int64{1, 2}, wantErr: []error{failure, exec.ErrInputUnavailable}},
		"first renamed":     {renamed: []int64{1}, wantStart: 1, leftOut: []domain.ProjectID{"project-a"}},
		"second renamed":    {renamed: []int64{2}, leftOut: []domain.ProjectID{"project-b"}},
		"both renamed":      {renamed: []int64{1, 2}, wantErr: []error{domain.ErrRepositoryIdentityMismatch}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cfg, logger := t.Context(), twoServedProjects(), slog.New(slog.DiscardHandler)
			st := servedStore(t, cfg.Served...)
			prepared, err := prepareServedProjects(ctx, st, cfg)
			if err != nil {
				t.Fatal(err)
			}
			started, err := startServedProjects(ctx, st, prepared, servedTipReader(nil), servedNow, logger)
			if err != nil {
				t.Fatal(err)
			}
			started.cfg.Served = slices.Clone(started.cfg.Served)
			for i := range started.cfg.Served {
				if slices.Contains(tc.renamed, started.cfg.Served[i].RepositoryID) {
					started.cfg.Served[i].Repo += "-renamed"
				}
			}
			ward := newFakeWard()
			for _, project := range cfg.Served {
				recordConformance(t, st, ward, project.AgentImage, domain.ConformancePassed)
			}
			tips := map[int64]string{1: servedTipA, 2: servedTipB}
			memo := newBaseInputsMemo(func(
				_ context.Context, repositoryID int64, baseSHA string, _ domain.ProjectImageInputLayout,
			) (domain.ProjectImageBaseInputs, error) {
				if slices.Contains(tc.failing, repositoryID) {
					return domain.ProjectImageBaseInputs{}, failure
				}
				if baseSHA != tips[repositoryID] {
					t.Errorf("repository %d read at %s", repositoryID, baseSHA)
				}
				manifest := map[int64]string{1: "2", 2: "5"}[repositoryID]
				return domain.ProjectImageBaseInputs{
					CommitSHA:         baseSHA,
					PackageJSONSHA256: strings.Repeat(manifest, 64), PackageLockSHA256: strings.Repeat(manifest, 64),
				}, nil
			}, logger)
			start, _, leftOut, err := startClaudeConformance(ctx, st, ward, started.cfg, started.tips, memo, started.seeds(),
				refuseProof(t), logger)
			for _, want := range tc.wantErr {
				if !errors.Is(err, want) {
					t.Fatalf("start = %v, want %v", err, want)
				}
			}
			if tc.wantErr != nil {
				return
			}
			if err != nil || start != cfg.Served[tc.wantStart].AgentImage || !slices.Equal(leftOutIDs(leftOut), tc.leftOut) {
				t.Fatalf("start = %s, left out %v, %v; want %s and %v",
					start, leftOutIDs(leftOut), err, cfg.Served[tc.wantStart].AgentImage, tc.leftOut)
			}
			want := []string{string(cfg.Served[0].AgentImage), string(cfg.Served[1].AgentImage)}
			if got := ward.ProvenImages(); !slices.Equal(got, want) {
				t.Fatalf("restored %v, want both repositories' proofs %v", got, want)
			}
		})
	}
}

func TestBaseInputsAreReadPerServedRepository(t *testing.T) {
	t.Parallel()
	cfg := twoServedProjects()
	var fetched []string
	fetch := func(_ context.Context, repo, branch, _, _ string) (int64, error) {
		fetched = append(fetched, repo+"@"+branch)
		return 0, errors.New("stop at the fetch")
	}
	observe := servedBaseInputs(cfg, fetch)
	for _, repositoryID := range []int64{1, 2} {
		if _, err := observe(t.Context(), repositoryID, servedTipA, domain.ProjectImageInputLayout{}); err == nil {
			t.Fatal("a failed fetch read base inputs")
		}
	}
	if !slices.Equal(fetched, []string{"owner/a@main", "owner/b@trunk"}) {
		t.Fatalf("fetched %v, want each repository's own base", fetched)
	}
	if _, err := observe(t.Context(), 9, servedTipA, domain.ProjectImageInputLayout{}); !errors.Is(err, exec.ErrInputUnavailable) {
		t.Fatalf("an unserved repository's base = %v, want input_unavailable", err)
	}

	memo := newBaseInputsMemo(func(
		_ context.Context, repositoryID int64, baseSHA string, _ domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error) {
		return domain.ProjectImageBaseInputs{
			CommitSHA: baseSHA, PackageJSONSHA256: strings.Repeat(map[int64]string{1: "1", 2: "2"}[repositoryID], 64),
		}, nil
	}, slog.New(slog.DiscardHandler))
	for repositoryID, want := range map[int64]string{1: "1", 2: "2"} {
		for range 2 {
			inputs, err := memo.read(t.Context(), repositoryID, servedTipA, domain.ProjectImageInputLayout{})
			if err != nil || inputs.PackageJSONSHA256 != strings.Repeat(want, 64) {
				t.Fatalf("repository %d at a shared commit = %+v, %v", repositoryID, inputs, err)
			}
		}
	}
}

func TestSelectionReadsTheRunsOwnRepository(t *testing.T) {
	t.Parallel()
	ctx, cfg, logger := t.Context(), twoServedProjects(), slog.New(slog.DiscardHandler)
	st := servedStore(t, cfg.Served...)
	started, err := prepareServedProjects(ctx, st, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if started, err = startServedProjects(ctx, st, started, servedTipReader(nil), servedNow, logger); err != nil {
		t.Fatal(err)
	}
	var proved []domain.ImageRef
	memo := newBaseInputsMemo(func(
		_ context.Context, repositoryID int64, baseSHA string, _ domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error) {
		fill := map[int64]string{1: "2", 2: "5"}[repositoryID]
		return domain.ProjectImageBaseInputs{
			CommitSHA: baseSHA, PackageJSONSHA256: strings.Repeat(fill, 64), PackageLockSHA256: strings.Repeat(fill, 64),
		}, nil
	}, logger)
	for _, project := range cfg.Served {
		proved = append(proved, project.AgentImage)
	}
	for _, project := range cfg.Served {
		selected := func() (domain.ProjectImage, bool, error) {
			return selectRecordedImage(
				ctx, st, project.Repo, project.RepositoryID, started.tips[project.RepositoryID], proved, memo)
		}
		image, found, err := selected()
		if errors.Is(err, engine.ErrBaseInputsPending) {
			memo.fetches.Wait()
			image, found, err = selected()
		}
		if err != nil || !found || image.ImageRef != project.AgentImage {
			t.Errorf("%s selects %s, found %t, %v; want %s", project.Repo, image.ImageRef, found, err, project.AgentImage)
		}
	}
}

func TestReadinessIsComposedPerServedProject(t *testing.T) {
	t.Parallel()
	cfg := twoServedProjects()
	st := servedStore(t)
	set := composeProjectReadiness(st, cfg, readinessReviewDigest, projectReadinessGitHub{}, time.Now)
	if !slices.Equal(set.projects(), projectIDs(cfg.Served)) {
		t.Fatalf("evaluators for %v, want %v", set.projects(), projectIDs(cfg.Served))
	}
	for at, e := range set.evaluators.list() {
		if e.agentImage != cfg.Served[at].AgentImage || e.composed != cfg.Served[at].SettingsRevisions {
			t.Errorf("%s evaluates %s at %v, want its own image and revisions", e.project, e.agentImage, e.composed)
		}
	}
	var memoRead []int64
	memo := newBaseInputsMemo(func(
		_ context.Context, repositoryID int64, baseSHA string, _ domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error) {
		memoRead = append(memoRead, repositoryID)
		return domain.ProjectImageBaseInputs{CommitSHA: baseSHA}, nil
	}, slog.New(slog.DiscardHandler))
	var fetched []string
	read := readinessBaseInputs(cfg, memo, func(_ context.Context, repo, branch, _, _ string) (int64, error) {
		fetched = append(fetched, repo+"@"+branch)
		return 0, errors.New("stop at the fetch")
	})
	for _, repository := range []readinessRepository{
		{repo: "owner/a", repositoryID: 1, baseRef: "main"},
		{repo: "owner/b", repositoryID: 2, baseRef: "trunk"},
		{repo: "owner/b", repositoryID: 2, baseRef: "dev"},
		{repo: "owner/c", repositoryID: 3, baseRef: "main"},
	} {
		_, _ = read(t.Context(), repository, servedTipA, domain.ProjectImageInputLayout{})
	}
	if !slices.Equal(memoRead, []int64{1, 2}) || !slices.Equal(fetched, []string{"owner/b@dev", "owner/c@main"}) {
		t.Fatalf("memo read %v and fetched %v", memoRead, fetched)
	}
}

func TestStartNeedsATrustProfileForOneServedRepository(t *testing.T) {
	t.Parallel()
	cfg := twoServedProjects()
	profile := func(repo string, id int64) store.CurrentTrustProfileInspection {
		return store.CurrentTrustProfileInspection{Repo: repo, Profile: domain.AutomationTrustProfile{RepositoryID: id}}
	}
	for name, tc := range map[string]struct {
		profiles []store.CurrentTrustProfileInspection
		want     error
	}{
		"both":          {profiles: []store.CurrentTrustProfileInspection{profile("owner/a", 1), profile("owner/b", 2)}},
		"first":         {profiles: []store.CurrentTrustProfileInspection{profile("owner/a", 1)}},
		"second":        {profiles: []store.CurrentTrustProfileInspection{profile("owner/b", 2)}},
		"unserved only": {profiles: []store.CurrentTrustProfileInspection{profile("owner/c", 3)}, want: domain.ErrReviewConfigurationUnapproved},
		"another ID":    {profiles: []store.CurrentTrustProfileInspection{profile("owner/a", 1), profile("owner/b", 3)}},
		"first's other": {profiles: []store.CurrentTrustProfileInspection{profile("owner/a", 3), profile("owner/b", 2)}},
		"none":          {want: domain.ErrReviewConfigurationUnapproved},
		"undecodable": {
			profiles: []store.CurrentTrustProfileInspection{
				profile("owner/a", 1), {Repo: "owner/b", ReconstructionError: errors.New("bad row")},
			},
			want: domain.ErrRepositoryIdentityMismatch,
		},
		"the other's ID": {profiles: []store.CurrentTrustProfileInspection{profile("owner/a", 2)}, want: domain.ErrRepositoryIdentityMismatch},
	} {
		if err := requireServedTrustProfile(cfg, tc.profiles, domain.ErrReviewConfigurationUnapproved); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

func TestServedProjectsAreValidated(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*ClaudeDriverConfig)
		ok     bool
	}{
		"two projects":    {change: func(*ClaudeDriverConfig) {}, ok: true},
		"another first":   {change: func(c *ClaudeDriverConfig) { c.ProjectID = "project-b" }},
		"a project twice": {change: func(c *ClaudeDriverConfig) { c.Served[1].ProjectID = "project-a" }},
		"one without image": {
			change: func(c *ClaudeDriverConfig) {
				c.Served[1].AgentImage, c.Served[1].RecipeBinding = "", &domain.RecipeBinding{}
			},
			ok: true,
		},
		"first without image, second with image": {
			change: func(c *ClaudeDriverConfig) {
				c.Served[0].AgentImage, c.AgentImage = "", ""
				c.Served[0].RecipeBinding, c.RecipeBinding = &domain.RecipeBinding{}, &domain.RecipeBinding{}
			},
			ok: true,
		},
		"two without image": {
			change: func(c *ClaudeDriverConfig) {
				c.Served[0].AgentImage, c.AgentImage = "", ""
				c.Served[0].RecipeBinding, c.RecipeBinding = &domain.RecipeBinding{}, &domain.RecipeBinding{}
				c.Served[1].AgentImage, c.Served[1].RecipeBinding = "", &domain.RecipeBinding{}
			},
			ok: true,
		},
		"one repository both with and without image": {
			change: func(c *ClaudeDriverConfig) {
				c.Served[1].RepositoryID, c.Served[1].Repo, c.Served[1].BaseRef = 1, "owner/a", "main"
				c.Served[1].AgentImage, c.Served[1].RecipeBinding = "", &domain.RecipeBinding{}
			},
		},
		"no image, bound, alone": {change: func(c *ClaudeDriverConfig) {
			*c = c.serving(c.Served[:1])
			c.Served[0].AgentImage, c.AgentImage = "", ""
			c.Served[0].RecipeBinding, c.RecipeBinding = &domain.RecipeBinding{}, &domain.RecipeBinding{}
		}, ok: true},
		"no repository":        {change: func(c *ClaudeDriverConfig) { c.Served[1].RepositoryID = 0 }},
		"a malformed name":     {change: func(c *ClaudeDriverConfig) { c.Served[1].Repo = "owner" }},
		"a malformed branch":   {change: func(c *ClaudeDriverConfig) { c.Served[1].BaseRef = "-x" }},
		"one ID, two branches": {change: func(c *ClaudeDriverConfig) { c.Served[1].RepositoryID, c.Served[1].Repo = 1, "owner/a" }},
	} {
		cfg := twoServedProjects()
		tc.change(&cfg)
		if err := cfg.validateServed(); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want valid = %t", name, err, tc.ok)
		}
	}
}

func TestAStoreCompositionServesNoFixedAuthority(t *testing.T) {
	t.Parallel()
	st := servedStore(t)
	err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := projectAuthoritySource(twoServedProjects())(t.Context(), tx, "project-b")
		return err
	})
	if !errors.Is(err, engine.ErrProjectSettingsRefused) {
		t.Fatalf("a project with no settings = %v, want the stored authority to refuse it", err)
	}
}

func TestAStoreCompositionServesNoImageProjectsAlongsideImageProjects(t *testing.T) {
	t.Parallel()
	const noImageA, noImageB, imaged = domain.ProjectID("project-gadgets"), domain.ProjectID("project-tools"), domain.ProjectID("project-widgets")
	st := storedDecisionStore(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		noImageA: storedNoImageProject("acme/gadgets", 41),
		noImageB: storedNoImageProject("acme/tools", 43),
		imaged:   storedProject("acme/widgets", 42, "main"),
	})
	revisions := &domain.SettingsRevisions{Instance: 1, Project: 1}
	mixed := ClaudeDriverConfig{OperatingMode: domain.ModeUnattended}.serving([]ServedProject{
		{
			ProjectID: noImageA, Repo: "acme/gadgets", RepositoryID: 41, BaseRef: "main",
			RecipeBinding:     &domain.RecipeBinding{Repository: "acme/gadgets", RepositoryID: 41, CommitSHA: strings.Repeat("a", 40), RecipeDigest: domain.Digest(storedTestDigest)},
			SettingsRevisions: revisions,
		},
		{
			ProjectID: noImageB, Repo: "acme/tools", RepositoryID: 43, BaseRef: "main",
			RecipeBinding:     &domain.RecipeBinding{Repository: "acme/tools", RepositoryID: 43, CommitSHA: strings.Repeat("a", 40), RecipeDigest: domain.Digest(storedTestDigest)},
			SettingsRevisions: revisions,
		},
		{
			ProjectID: imaged, Repo: "acme/widgets", RepositoryID: 42, BaseRef: "main",
			AgentImage: "registry.local/agent-42@" + storedTestDigest, SettingsRevisions: revisions,
		},
	})
	for _, project := range []domain.ProjectID{noImageA, noImageB, imaged} {
		var authority engine.ProjectAuthority
		err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			authority, err = projectAuthoritySource(mixed)(t.Context(), tx, project)
			return err
		})
		if err != nil || authority.ProjectID != project {
			t.Errorf("%s: %+v, %v; want its stored authority", project, authority, err)
		}
		if wantNoImage := project != imaged; (authority.RecipeBinding != nil) != wantNoImage {
			t.Errorf("%s: recipe binding present = %t, want %t", project, authority.RecipeBinding != nil, wantNoImage)
		}
	}
}

func TestPrepareChecksNoImageRecordForAnAttendedOrNoImageStart(t *testing.T) {
	t.Parallel()
	attended := twoServedProjects()
	attended.OperatingMode = domain.ModeAttendedDev
	noImage := noImageClaudeConfig(ClaudeDriverConfig{
		OperatingMode: domain.ModeUnattended, ProjectID: "project-a", Repo: "owner/a", RepositoryID: 1, BaseRef: "main",
	})
	for name, cfg := range map[string]ClaudeDriverConfig{"attended": attended, "no project image": noImage} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			started, err := prepareServedProjects(t.Context(), st, cfg)
			if err != nil || len(started.images) != 0 || started.preparation != nil {
				t.Fatalf("start with no recorded image: %+v, %v; want nothing checked or prepared", started, err)
			}
		})
	}
}

func TestMixedCompositionPreparesSelectsAndUpkeepsPerProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	imageRef := domain.ImageRef("registry.local/agent-b@sha256:" + strings.Repeat("b", 64))
	baseImage := domain.ImageRef("registry.local/agent-base@sha256:" + strings.Repeat("f", 64))
	revisions := &domain.SettingsRevisions{Instance: 1, Project: 1}
	cfg := ClaudeDriverConfig{
		OperatingMode: domain.ModeUnattended, SeedRoot: t.TempDir(),
		AgentBaseImage: baseImage,
		ApprovedRecipe: domain.Digest(storedTestDigest),
	}.serving([]ServedProject{
		{
			ProjectID: "project-no-a", Repo: "owner/no-a", RepositoryID: 11, BaseRef: "main",
			RecipeBinding: &domain.RecipeBinding{
				Repository: "owner/no-a", RepositoryID: 11,
				CommitSHA: strings.Repeat("a", 40), RecipeDigest: domain.Digest(storedTestDigest),
			},
			SettingsRevisions: revisions,
		},
		{
			ProjectID: "project-no-b", Repo: "owner/no-b", RepositoryID: 13, BaseRef: "main",
			RecipeBinding: &domain.RecipeBinding{
				Repository: "owner/no-b", RepositoryID: 13,
				CommitSHA: strings.Repeat("a", 40), RecipeDigest: domain.Digest(storedTestDigest),
			},
			SettingsRevisions: revisions,
		},
		{ProjectID: "project-img", Repo: "owner/img", RepositoryID: 12, BaseRef: "main", AgentImage: imageRef, SettingsRevisions: revisions},
	})
	if err := cfg.validateWriterImage(); err != nil {
		t.Fatalf("validateWriterImage: %v", err)
	}
	if err := cfg.validateServed(); err != nil {
		t.Fatalf("validateServed: %v", err)
	}
	imagedProject := ServedProject{
		ProjectID: "project-img", Repo: "owner/img", RepositoryID: 12, BaseRef: "main", AgentImage: imageRef,
	}
	st := servedStore(t, imagedProject)
	started, err := prepareServedProjects(ctx, st, cfg)
	if err != nil {
		t.Fatalf("prepareServedProjects: %v", err)
	}
	if len(started.leftOut) != 0 || len(started.images) != 1 || started.images["project-img"].ImageRef != imageRef {
		t.Fatalf("prepared = %+v, want only project-img resolved and none left out", started)
	}
	seeds := started.seeds()
	if len(seeds) != 1 || seeds[12] != imageRef {
		t.Fatalf("seeds = %+v, want only repository 12", seeds)
	}
	startup := ClaudeStartupConfig{Claude: &cfg}
	loops, err := servedLoops(ctx, st, startup, &ClaudeComposition{}, nil)
	if err != nil {
		t.Fatalf("servedLoops: %v", err)
	}
	upkeeps, err := composeImageUpkeeps(st, signet.NewService(st), nil, startup, &ClaudeComposition{}, nil, loops, nil)
	if err != nil {
		t.Fatalf("composeImageUpkeeps: %v", err)
	}
	if len(upkeeps) != 1 || upkeeps[0].upkeep.RepositoryID != 12 {
		t.Fatalf("upkeeps = %+v, want one upkeep for repository 12 only", upkeeps)
	}
	trigger := newImageUpkeepTrigger(upkeeps.all()...)
	advance := upkeepTipAdvance(newRepositorySet(cfg.noImageRepositoryIDs()), trigger)
	for _, repoID := range []int64{11, 13, 12} {
		if err := advance(ctx, domain.RepositoryTipObservation{
			RepositoryID: repoID, TipSHA: strings.Repeat("1", 40),
		}); err != nil {
			t.Fatalf("upkeepTipAdvance(%d): %v", repoID, err)
		}
	}
	if err := seedAdmittedImagePointer(ctx, st, started.images["project-img"], servedNow, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	ward := fakeProvenImages{proven: []string{string(baseImage), string(imageRef)}}
	follower := newConformanceFollower(followerConfig{Start: imageRef})
	t.Cleanup(func() { _ = follower.Close(ctx) })
	selector := &claudeImageSelector{
		store: st, backend: ward, follower: follower,
		base: newBaseInputsMemo(func(context.Context, int64, string, domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error) {
			return domain.ProjectImageBaseInputs{}, nil
		}, nil),
		agentBase:    baseImage,
		noImageRepos: newRepositorySet(cfg.noImageRepositoryIDs()),
	}
	for _, tc := range []struct {
		repo   string
		repoID int64
		want   domain.ImageRef
	}{
		{"owner/no-a", 11, baseImage},
		{"owner/no-b", 13, baseImage},
		{"owner/img", 12, imageRef},
	} {
		got, err := selector.selectImage(ctx, "inv-1", domain.BaseRevision{
			Repo: tc.repo, RepositoryID: tc.repoID, BaseRef: "main", BaseSHA: started.images["project-img"].CommitSHA,
		}, nil)
		if err != nil || got != tc.want {
			t.Errorf("selectImage(%s) = %s, %v; want %s", tc.repo, got, err, tc.want)
		}
	}
}

type fakeProvenImages struct {
	proven []string
}

func (f fakeProvenImages) ProvenImages() []string { return f.proven }
