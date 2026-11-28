package daemoncompose

import (
	"context"
	"log/slog"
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
		loops, err := servedLoops(t.Context(), st, cfg, nil)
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
		loops, err := servedLoops(t.Context(), st, startup, map[domain.ProjectID]engine.ManualInitiator{project: {}})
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
	if len(upkeeps) != 1 || composeAgentBaseBump(st, nil, startup, &ClaudeComposition{}, upkeeps) == nil {
		t.Fatalf("a project with an image composed %d upkeeps, want one and a bump", len(upkeeps))
	}
	startup, loops, upkeeps := compose(noImage)
	if len(upkeeps) != 0 || composeAgentBaseBump(st, nil, startup, &ClaudeComposition{}, upkeeps) != nil {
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
	image, preparation, err := resolveProjectImage(t.Context(), st, cfg)
	if err != nil || image.ID != "" || preparation != nil {
		t.Fatalf("resolveProjectImage = %+v, %v, %v; want nothing read", image, preparation, err)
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

// Only the configured repository's upkeep keeps the agent base: the base is
// one daemon-wide pointer the agent_base setting may build from that
// repository alone, so another repository's upkeep gets no keeper.
func TestOnlyTheConfiguredRepositorysUpkeepKeepsTheAgentBase(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, t.TempDir()+"/freesided.db", store.Options{})
	t.Cleanup(func() { _ = st.Close() })
	cfg := ClaudeStartupConfig{Claude: &ClaudeDriverConfig{Repo: "owner/a", RepositoryID: 1}}
	rebuild := &engine.ProjectImageRebuild{Builder: baseCapableBuilder{}}
	var doctorLock sync.Mutex
	for _, loop := range []repositoryLoop{
		{Repo: "owner/a", RepositoryID: 1, Project: "project-a"},
		{Repo: "owner/b", RepositoryID: 2, Projects: []domain.ProjectID{"project-b"}},
	} {
		upkeep := composeImageUpkeep(st, signet.NewService(st), nil, cfg, &ClaudeComposition{}, rebuild, loop,
			t.TempDir(), &doctorLock, &orphanUpkeepCards{store: st, cfg: cfg})
		keeps := upkeep.AgentBase != nil
		if keeps != (loop.RepositoryID == cfg.Claude.RepositoryID) {
			t.Fatalf("%s keeps the agent base = %t", loop.Repo, keeps)
		}
		if keeps && upkeep.AgentBase.Repository != loop.Repo {
			t.Fatalf("keeper repository = %q, want %q", upkeep.AgentBase.Repository, loop.Repo)
		}
	}
}
