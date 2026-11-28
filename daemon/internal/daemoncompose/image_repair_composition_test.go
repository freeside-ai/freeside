package daemoncompose

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestImageRepairProjectIsTheFirstConfiguredProject(t *testing.T) {
	t.Parallel()
	if _, ok := ImageRepairProject(nil); ok {
		t.Fatal("no configured project chose one")
	}
	got, ok := ImageRepairProject(map[domain.ProjectID]engine.ManualInitiator{"project-b": {}, "project-a": {}})
	if !ok || got != "project-a" {
		t.Fatalf("project = %q %v, want project-a", got, ok)
	}
}

// Only a composition that selects each attempt's image submits maintenance
// tasks: without selection a task could not run at its refusal's tip.
func TestImageUpkeepSubmitsMaintenanceOnlyWithImageSelection(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
	t.Cleanup(func() { _ = st.Close() })
	cfg := ClaudeStartupConfig{Claude: &ClaudeDriverConfig{SeedRoot: t.TempDir(), Repo: "owner/repo", RepositoryID: 7}}
	for name, selection := range map[string]engine.ImageSelection{
		"attended": nil,
		"unattended": func(context.Context, domain.InvocationID, domain.BaseRevision, *domain.ImageUpkeepRefusal) (domain.ImageRef, error) {
			return "", nil
		},
	} {
		loops, err := servedLoops(t.Context(), st, cfg, &ClaudeComposition{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		upkeeps, err := composeImageUpkeeps(st, signet.NewService(st), nil, cfg,
			&ClaudeComposition{selectImage: selection}, nil, loops, nil)
		if err != nil {
			t.Fatal(err)
		}
		upkeep := upkeeps[0].upkeep
		submits := upkeep.SubmitMaintenance != nil && upkeep.MaintenancePending != nil
		if submits != (selection != nil) {
			t.Fatalf("%s composition submits maintenance = %t", name, submits)
		}
	}
}

// A project with no project image composes no upkeep, so nothing keeps,
// repairs, or bumps an image, and its scheduled pass does nothing. Its tip
// watch stays: a moved tip is recorded as handled with no failure, though no
// upkeep serves the repository.
func TestNoProjectImageComposesNoUpkeepAndKeepsTheTipWatch(t *testing.T) {
	t.Parallel()
	const project = domain.ProjectID("project-no-image")
	st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
	t.Cleanup(func() { _ = st.Close() })
	bound, err := domain.NewProject(project, testTipWatch.Repo, tipWatchRepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RegisterProject(t.Context(), bound)
	}); err != nil {
		t.Fatal(err)
	}
	withImage := ClaudeDriverConfig{
		SeedRoot: t.TempDir(), Repo: testTipWatch.Repo, RepositoryID: tipWatchRepositoryID, BaseRef: testTipWatch.Branch,
		OperatingMode: domain.ModeUnattended,
	}
	noImage := noImageClaudeConfig(withImage)
	compose := func(cfg ClaudeDriverConfig) (ClaudeStartupConfig, []repositoryLoop, imageUpkeeps) {
		t.Helper()
		startup := ClaudeStartupConfig{Claude: &cfg}
		loops, err := servedLoops(t.Context(), st, startup, &ClaudeComposition{}, map[domain.ProjectID]engine.ManualInitiator{project: {}})
		if err != nil {
			t.Fatal(err)
		}
		upkeeps, err := composeImageUpkeeps(st, signet.NewService(st), nil, startup, &ClaudeComposition{}, nil, loops, nil)
		if err != nil {
			t.Fatal(err)
		}
		return startup, loops, upkeeps
	}
	// The same project with an image gets an upkeep and a bump, so their
	// absence below is the missing image's doing.
	startup, _, upkeeps := compose(withImage)
	if len(upkeeps) != 1 || len(composeAgentBaseBumps(st, nil, startup, &ClaudeComposition{}, upkeeps)) == 0 {
		t.Fatalf("a project with an image composed %d upkeeps, want one and a bump", len(upkeeps))
	}
	startup, loops, upkeeps := compose(noImage)
	if len(upkeeps) != 0 || len(composeAgentBaseBumps(st, nil, startup, &ClaudeComposition{}, upkeeps)) != 0 {
		t.Fatalf("a project with no image composed %d upkeeps or a bump, want neither", len(upkeeps))
	}
	if err := upkeeps.runScheduled(t.Context(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("scheduled pass = %v, want nothing to run", err)
	}
	watches := tipWatches(loops)
	if len(watches) != 1 || watches[0] != testTipWatch {
		t.Fatalf("tip watches = %+v, want the served repository's", watches)
	}
	trigger := newImageUpkeepTrigger(upkeeps.all()...)
	trigger.Run(t.Context(), slog.New(slog.DiscardHandler))
	h := &tipWatchHarness{tip: tipA, now: activeResourceTestTime}
	r := h.reconciler(st)
	r.tipWatches, r.upkeepTipAdvance = watches, upkeepTipAdvance(noImage, trigger)
	if failures := reconcileTipWatch(t, r); len(failures) != 0 {
		t.Fatalf("a moved tip failed the pass: %v", failures)
	}
	if got, found := readTipObservation(t, st); !found || got.TipSHA != tipA || got.UpkeepTipSHA != tipA {
		t.Fatalf("tip observation = %+v (found %t), want the moved tip recorded as handled", got, found)
	}
}

// TestNoProjectImageResolvesNoRecord: the composition of a project with no
// image reads no project-image record, so it runs no preparation, and its
// gates read the configured binding by value.
func TestNoProjectImageResolvesNoRecord(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
	_ = st.Close() // any read fails
	cfg := noImageClaudeConfig(ClaudeDriverConfig{Repo: "owner/repo", RepositoryID: 7, OperatingMode: domain.ModeUnattended})
	prepared, err := prepareServedProjects(t.Context(), st, cfg)
	if err != nil || len(prepared.images) != 0 || prepared.preparation != nil || len(prepared.leftOut) != 0 {
		t.Fatalf("prepareServedProjects = %+v, %v; want nothing read", prepared, err)
	}
	authority := fixedProjectAuthority(cfg)
	if authority.RecipeBinding == nil || *authority.RecipeBinding != *cfg.RecipeBinding {
		t.Fatalf("authority binding = %+v, want %+v", authority.RecipeBinding, cfg.RecipeBinding)
	}
	cfg.RecipeBinding.CommitSHA = "changed"
	if authority.RecipeBinding.CommitSHA == "changed" {
		t.Fatal("the authority shares the configuration's binding")
	}
}

// baseCapableBuilder builds project images and agent bases, as the daemon's
// builder does. Composition only checks its shape; nothing calls it.
type baseCapableBuilder struct{}

func (baseCapableBuilder) Build(context.Context, projectimage.Request) (domain.ProjectImage, error) {
	return domain.ProjectImage{}, nil
}

func (baseCapableBuilder) BuildAgentBase(context.Context, projectimage.AgentBaseRequest) (projectimage.AgentBase, error) {
	return projectimage.AgentBase{}, nil
}

// Each served repository gets its own upkeep, reading its own repository and
// branch, with its own cards and repair project, and a project the start left
// out takes no other repository's.
func TestImageUpkeepsServeEachRepository(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
	t.Cleanup(func() { _ = st.Close() })
	for _, project := range []domain.Project{
		{ID: "project-a", Repo: "owner/a", RepositoryID: 1},
		{ID: "project-b", Repo: "owner/b", RepositoryID: 2},
	} {
		if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			return tx.RegisterProject(t.Context(), project)
		}); err != nil {
			t.Fatal(err)
		}
	}
	claude := twoServedProjects()
	claude.SeedRoot = t.TempDir()
	var reads, fetches []string
	wiring := &ClaudeComposition{
		observeRepositoryTip: func(_ context.Context, repo, branch string) (string, error) {
			reads = append(reads, repo+"@"+branch)
			return "", nil
		},
		fetchTip: func(_ context.Context, repo, branch, _, _ string) (int64, error) {
			fetches = append(fetches, repo+"@"+branch)
			return 0, nil
		},
		leftOut: []LeftOutProject{{ProjectID: "a-left-out"}},
	}
	var doctorLock sync.Mutex
	compose := func(startup ClaudeStartupConfig, manual map[domain.ProjectID]engine.ManualInitiator) (imageUpkeeps, error) {
		loops, err := servedLoops(t.Context(), st, startup, wiring, manual)
		if err != nil {
			return nil, err
		}
		return composeImageUpkeeps(st, signet.NewService(st), nil, startup, wiring, nil, loops, &doctorLock)
	}
	upkeeps, err := compose(ClaudeStartupConfig{Claude: &claude},
		map[domain.ProjectID]engine.ManualInitiator{"project-a": {}, "project-b": {}, "a-left-out": {}})
	if err != nil || len(upkeeps) != 2 {
		t.Fatalf("upkeeps = %+v, %v; want one per repository", upkeeps, err)
	}
	for at, want := range []struct {
		project domain.ProjectID
		id      int64
	}{{"project-a", 1}, {"project-b", 2}} {
		served := upkeeps[at]
		repair, ok := ImageRepairProject(served.loop.Manual)
		if served.upkeep.RepositoryID != want.id || served.loop.cardProject() != want.project || !ok || repair != want.project ||
			!slices.Equal(served.upkeep.Projects, []domain.ProjectID{want.project}) {
			t.Fatalf("upkeep %d = %+v, repair project %s; want %s's", at, served.loop, repair, want.project)
		}
		if _, err := served.upkeep.ReadTip(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := served.upkeep.Checkout(t.Context(), "", ""); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"owner/a@main", "owner/b@trunk"}
	if !slices.Equal(reads, want) || !slices.Equal(fetches, want) {
		t.Fatalf("read %v and fetched %v, want %v", reads, fetches, want)
	}
	watches := tipWatches([]repositoryLoop{upkeeps[0].loop, upkeeps[1].loop})
	if watches[1] != (repositoryTipWatch{Repo: "owner/b", RepositoryID: 2, Branch: "trunk"}) {
		t.Fatalf("tip watches = %+v", watches)
	}

	// With one repository served, an unbound project joins it only when the
	// start did not leave that project out, whichever half of it did.
	one := claude.serving(claude.Served[:1])
	wiring.leftOut = []LeftOutProject{{ProjectID: "b-left-out"}}
	startup := StartOptions{}.claudeStartup([]LeftOutProject{{ProjectID: "a-left-out"}})
	startup.Claude = &one
	upkeeps, err = compose(startup,
		map[domain.ProjectID]engine.ManualInitiator{"project-a": {}, "a-left-out": {}, "b-left-out": {}})
	if err != nil || len(upkeeps) != 1 || !slices.Equal(upkeeps[0].upkeep.Projects, []domain.ProjectID{"project-a"}) {
		t.Fatalf("upkeeps = %+v, %v; want project-a alone on its repository", upkeeps, err)
	}
}

// The agent base is one daemon-wide pointer built from the repository the
// agent_base setting names, so the keeper of that repository's upkeep reads
// the setting and another served repository's keeper reads none. A setting
// that names no served repository reaches every keeper, which reports it.
func TestTheAgentBaseSettingPicksTheUpkeepThatKeepsIt(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
	t.Cleanup(func() { _ = st.Close() })
	served := twoServedProjects()
	cfg := ClaudeStartupConfig{Claude: &served}
	rebuild := &engine.ProjectImageRebuild{Builder: baseCapableBuilder{}}
	var doctorLock sync.Mutex
	for _, repository := range served.servedRepositories() {
		loop := repositoryLoop{Repo: repository.Repo, RepositoryID: repository.RepositoryID, Project: repository.ProjectID}
		upkeep := composeImageUpkeep(st, signet.NewService(st), nil, cfg, &ClaudeComposition{}, rebuild, loop,
			t.TempDir(), &doctorLock, &orphanUpkeepCards{store: st, cfg: cfg})
		if upkeep.AgentBase == nil || upkeep.AgentBase.Repository != repository.Repo {
			t.Fatalf("%s's upkeep has keeper %+v, want its own", repository.Repo, upkeep.AgentBase)
		}
		for _, setting := range []int64{1, 2, 9} {
			source := agentBaseSourceFor(served, repository.RepositoryID, func(context.Context) (*domain.AgentBaseSettings, error) {
				return &domain.AgentBaseSettings{RepositoryID: setting}, nil
			})
			read, err := source(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if keeps := read != nil; keeps != (setting == repository.RepositoryID || setting == 9) {
				t.Fatalf("with the setting at repository %d, %s's keeper reads it = %t", setting, repository.Repo, keeps)
			}
		}
	}
}
