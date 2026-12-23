package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func noImageServed(project domain.ProjectID, repo string, repositoryID int64, branch string) ServedProject {
	return ServedProject{
		ProjectID: project, Repo: repo, RepositoryID: repositoryID, BaseRef: branch,
		RecipeBinding: &domain.RecipeBinding{
			Repository: repo, RepositoryID: repositoryID,
			CommitSHA: strings.Repeat("a", 40), RecipeDigest: domain.Digest(storedTestDigest),
		},
		SettingsRevisions: &domain.SettingsRevisions{Instance: 3, Project: 4},
	}
}

func imageServed(project domain.ProjectID, repo string, repositoryID int64) ServedProject {
	return ServedProject{
		ProjectID: project, Repo: repo, RepositoryID: repositoryID, BaseRef: "main",
		AgentImage:        "registry.local/agent@" + storedTestDigest,
		SettingsRevisions: &domain.SettingsRevisions{Instance: 3, Project: 4},
	}
}

func twoServedProjects() ClaudeDriverConfig {
	return ClaudeDriverConfig{OperatingMode: domain.ModeUnattended}.serving([]ServedProject{
		noImageServed("project-a", "owner/a", 1, "main"),
		noImageServed("project-b", "owner/b", 2, "trunk"),
	})
}

var (
	servedTipA = strings.Repeat("a", 40)
	servedTipB = strings.Repeat("b", 40)
	servedNow  = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
)

func servedStore(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	t.Cleanup(func() { _ = st.Close() })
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
	st := servedStore(t)
	started, err := startServedProjects(ctx, st, startedProjects{cfg: cfg}, servedTipReader(nil), servedNow, logger)
	if err != nil {
		t.Fatal(err)
	}
	if len(started.leftOut) != 0 {
		t.Fatalf("left out %+v, want both projects served", started.leftOut)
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
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnImageProjectIsLeftOutInEveryOperatingMode(t *testing.T) {
	t.Parallel()
	plain := noImageServed("project-plain", "owner/plain", 1, "main")
	imaged := imageServed("project-imaged", "owner/imaged", 2)
	sharing := imageServed("project-sharing", plain.Repo, plain.RepositoryID)
	for _, mode := range []domain.OperatingMode{domain.ModeUnattended, domain.ModeAttendedDev} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			cfg := ClaudeDriverConfig{
				OperatingMode: mode, AgentBaseImage: "registry.local/base@" + storedTestDigest,
			}.serving([]ServedProject{imaged, plain, sharing})
			served, leftOut, err := cfg.withoutImageProjects()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(projectIDs(served.served()), []domain.ProjectID{plain.ProjectID}) ||
				served.ProjectID != plain.ProjectID || served.AgentImage != "" {
				t.Fatalf("serving %v as %s on image %q, want only the project with no image",
					projectIDs(served.served()), served.ProjectID, served.AgentImage)
			}
			if !slices.Equal(leftOutIDs(leftOut), []domain.ProjectID{imaged.ProjectID, sharing.ProjectID}) {
				t.Fatalf("left out %v, want both image projects", leftOutIDs(leftOut))
			}
			if out := leftOut[0]; !strings.Contains(out.Cause, "project images are retired") ||
				!strings.Contains(out.Fix, "freesided onboard owner/imaged -no-image") ||
				!errors.Is(out.Err, domain.ErrWardRetired) {
				t.Fatalf("left out = %+v, want the retirement and the -no-image fix", out)
			}
			_, _, err = cfg.serving([]ServedProject{imaged}).withoutImageProjects()
			if !errors.Is(err, domain.ErrWardRetired) || !strings.Contains(err.Error(), "-no-image") {
				t.Fatalf("a start with only an image project = %v, want the retirement and its fix", err)
			}
		})
	}
}

func TestStartLeavesOutAProjectItsOwnChecksRefuse(t *testing.T) {
	t.Parallel()
	offline := errors.New("offline")
	for name, tc := range map[string]struct {
		rebound    bool
		failing    map[string]error
		leftOut    []domain.ProjectID
		cause, fix string
	}{
		"first base": {
			failing: map[string]error{"owner/a": offline}, leftOut: []domain.ProjectID{"project-a"},
			cause: "owner/a@main", fix: "GitHub App",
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
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cfg, logger := t.Context(), twoServedProjects(), slog.New(slog.DiscardHandler)
			st := servedStore(t)
			if tc.rebound {
				if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					return tx.RegisterProject(ctx, domain.Project{ID: "project-b", Repo: "owner/other", RepositoryID: 9})
				}); err != nil {
					t.Fatal(err)
				}
			}
			started, err := startServedProjects(ctx, st, startedProjects{cfg: cfg}, servedTipReader(tc.failing), servedNow, logger)
			if len(tc.leftOut) == 2 {
				if !errors.Is(err, offline) {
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
	if _, err := startServedProjects(ctx, st, startedProjects{cfg: twoServedProjects()}, servedTipReader(nil), servedNow,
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
		st := servedStore(t)
		reads := 0
		started, err := startServedProjects(ctx, st, startedProjects{cfg: cfg}, func(context.Context, string, string) (string, error) {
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

func TestReadinessIsComposedPerServedProject(t *testing.T) {
	t.Parallel()
	cfg := twoServedProjects()
	st := servedStore(t)
	set := composeProjectReadiness(st, cfg, readinessReviewDigest, projectReadinessGitHub{}, time.Now)
	if !slices.Equal(set.projects(), projectIDs(cfg.Served)) {
		t.Fatalf("evaluators for %v, want %v", set.projects(), projectIDs(cfg.Served))
	}
	for at, e := range set.evaluators.list() {
		if e.composed != cfg.Served[at].SettingsRevisions {
			t.Errorf("%s evaluates at %v, want its own revisions", e.project, e.composed)
		}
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
		"two projects":           {change: func(*ClaudeDriverConfig) {}, ok: true},
		"another first":          {change: func(c *ClaudeDriverConfig) { c.ProjectID = "project-b" }},
		"a project twice":        {change: func(c *ClaudeDriverConfig) { c.Served[1].ProjectID = "project-a" }},
		"an image and a binding": {change: func(c *ClaudeDriverConfig) { c.Served[1].AgentImage = "registry.local/agent" }},
		"no repository":          {change: func(c *ClaudeDriverConfig) { c.Served[1].RepositoryID = 0 }},
		"a malformed name":       {change: func(c *ClaudeDriverConfig) { c.Served[1].Repo = "owner" }},
		"a malformed branch":     {change: func(c *ClaudeDriverConfig) { c.Served[1].BaseRef = "-x" }},
		"one ID, two branches":   {change: func(c *ClaudeDriverConfig) { c.Served[1].RepositoryID, c.Served[1].Repo = 1, "owner/a" }},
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

func TestAStoreCompositionServesEachProjectsStoredAuthority(t *testing.T) {
	t.Parallel()
	st := storedDecisionStore(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-gadgets": storedProject("acme/gadgets", 41, "main"),
		"project-tools":   storedProject("acme/tools", 43, "main"),
	})
	cfg := ClaudeDriverConfig{OperatingMode: domain.ModeUnattended}.serving([]ServedProject{
		noImageServed("project-gadgets", "acme/gadgets", 41, "main"), noImageServed("project-tools", "acme/tools", 43, "main"),
	})
	for _, project := range cfg.Served {
		var authority engine.ProjectAuthority
		err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			authority, err = projectAuthoritySource(cfg)(t.Context(), tx, project.ProjectID)
			return err
		})
		if err != nil || authority.ProjectID != project.ProjectID || authority.Repo != project.Repo || authority.RecipeBinding == nil {
			t.Errorf("%s: %+v, %v; want its stored authority", project.ProjectID, authority, err)
		}
	}
}

func movedAuthorities(moved ...domain.ProjectID) engine.ProjectAuthoritySource {
	return func(_ context.Context, _ *store.ReadTx, project domain.ProjectID) (engine.ProjectAuthority, error) {
		return engine.ProjectAuthority{
			ProjectID: project, RecipeBinding: &domain.RecipeBinding{},
			MovedToCordoned: slices.Contains(moved, project),
		}, nil
	}
}

func testWardUse(t *testing.T, st *store.Store, source engine.ProjectAuthoritySource, served ...ServedProject) *wardUse {
	t.Helper()
	return newWardUse(st, source, served, slog.New(slog.DiscardHandler))
}

func TestTheWardIsOffOnlyWhenEveryProjectsAuthorityReadsMovedWithNoImage(t *testing.T) {
	t.Parallel()
	gadgets := ServedProject{ProjectID: "project-gadgets", RecipeBinding: &domain.RecipeBinding{}}
	tools := ServedProject{ProjectID: "project-tools", RecipeBinding: &domain.RecipeBinding{}}
	bothMoved := movedAuthorities(gadgets.ProjectID, tools.ProjectID)
	refused := func(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) (engine.ProjectAuthority, error) {
		authority, _ := bothMoved(ctx, tx, project)
		if project == tools.ProjectID {
			return authority, engine.ErrProjectSettingsRefused
		}
		return authority, nil
	}
	gainedImage := func(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) (engine.ProjectAuthority, error) {
		authority, err := bothMoved(ctx, tx, project)
		authority.RecipeBinding = nil
		return authority, err
	}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	for name, tc := range map[string]struct {
		source  engine.ProjectAuthoritySource
		served  []ServedProject
		wantOff bool
	}{
		"every project moved with no image":         {source: bothMoved, served: []ServedProject{gadgets, tools}, wantOff: true},
		"one project not moved":                     {source: movedAuthorities(gadgets.ProjectID), served: []ServedProject{gadgets, tools}},
		"one authority read refused":                {source: refused, served: []ServedProject{gadgets, tools}},
		"a moved project whose settings name image": {source: gainedImage, served: []ServedProject{gadgets}},
		"no served project":                         {source: bothMoved},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ward := testWardUse(t, st, tc.source, tc.served...)
			if ward.isOff() {
				t.Fatal("the ward reads off before anything decided it")
			}
			if off := ward.decideOff(t.Context()); off != tc.wantOff || ward.isOff() != tc.wantOff {
				t.Fatalf("ward off = %t and reads %t, want %t", off, ward.isOff(), tc.wantOff)
			}
			ward.add(ServedProject{ProjectID: "project-late", RecipeBinding: &domain.RecipeBinding{}})
			if off := ward.decideOff(t.Context()); off != tc.wantOff {
				t.Fatalf("ward off after an unmoved project joined = %t, want %t: off holds until a restart", off, tc.wantOff)
			}
		})
	}
}

func TestAProjectServedLiveKeepsTheWardInUseUntilItMoves(t *testing.T) {
	t.Parallel()
	f := newLiveFixture(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-gadgets": storedProject("acme/gadgets", 41, "main"),
		"project-tools":   storedProject("acme/tools", 43, "main"),
	}, "project-gadgets")
	move := func(project domain.ProjectID) {
		if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
			return tx.RecordProjectCordonedMode(t.Context(), domain.ProjectCordonedMode{ProjectID: project, MovedAt: &servedNow})
		}); err != nil {
			t.Fatal(err)
		}
	}
	if f.ward.decideOff(t.Context()) {
		t.Fatal("ward off before the start's project moved")
	}
	f.setSection("project-tools", domain.ProjectSectionEnabled, true)
	f.pass()
	move("project-gadgets")
	if f.ward.decideOff(t.Context()) {
		t.Fatal("ward off before the project served live moved")
	}
	move("project-tools")
	if !f.ward.decideOff(t.Context()) {
		t.Fatal("ward in use after every project moved")
	}
}

type liveFixture struct {
	t         *testing.T
	store     *store.Store
	live      *liveServedProjects
	ward      *wardUse
	readiness *projectReadinessSet
	moves     *cordonedModeMoves
	guarded   []int64
	tips      map[string]string
	reads     int
}

func newLiveFixture(
	t *testing.T, projects map[domain.ProjectID]map[domain.ProjectSettingsSection]string,
	enabled ...domain.ProjectID,
) *liveFixture {
	t.Helper()
	st := storedDecisionStore(t, projects)
	f := &liveFixture{t: t, store: st, tips: map[string]string{
		"acme/gadgets@main": servedTipA, "acme/gadgets@trunk": servedTipB, "acme/tools@main": servedTipA,
		"acme/widgets@main": servedTipA,
	}}
	for _, project := range slices.Sorted(maps.Keys(projects)) {
		f.setSection(project, domain.ProjectSectionEnabled, slices.Contains(enabled, project))
	}
	started, _, err := loadEnabledProjects(t.Context(), st, enabled)
	if err != nil {
		t.Fatal(err)
	}
	var served []ServedProject
	for _, settings := range started {
		served = append(served, settings.servedProject())
	}
	cfg := ClaudeDriverConfig{OperatingMode: domain.ModeUnattended}.serving(served)
	repositoryIDs := map[string]int64{"acme/gadgets": 41, "acme/widgets": 42, "acme/tools": 43}
	f.readiness = composeProjectReadiness(st, cfg, readinessReviewDigest, projectReadinessGitHub{
		observeTip: f.observeTip,
		fetchTip: func(_ context.Context, repo, _, _, _ string) (int64, error) {
			return repositoryIDs[repo], nil
		},
		appBotIdentity: &fakeBotIdentity{},
	}, time.Now)
	f.moves = &cordonedModeMoves{newMove: func(project domain.ProjectID) *cordonedModeMove {
		return &cordonedModeMove{project: project}
	}}
	for _, project := range cfg.served() {
		f.moves.add(project.ProjectID)
	}
	f.ward = newWardUse(st, StoredProjectAuthority, cfg.served(), slog.New(slog.DiscardHandler))
	f.live = newLiveServedProjects(st, cfg, f.readiness, f.moves,
		newRepositorySet(cfg.noImageRepositoryIDs()), f.ward, f.observeTip, &sync.Mutex{},
		func() time.Time { return servedNow }, slog.New(slog.DiscardHandler))
	f.live.servingRepositories(func(id int64) { f.guarded = append(f.guarded, id) })
	return f
}

func (f *liveFixture) observeTip(_ context.Context, repo, branch string) (string, error) {
	if tip, ok := f.tips[repo+"@"+branch]; ok {
		return tip, nil
	}
	f.reads++
	return "", fmt.Errorf("read %d of %s@%s", f.reads, repo, branch)
}

func (f *liveFixture) setSection(project domain.ProjectID, section domain.ProjectSettingsSection, value any) {
	f.t.Helper()
	body, err := json.Marshal(value)
	if section == domain.ProjectSectionEnabled {
		body, err = json.Marshal(map[string]any{"enabled": value})
	}
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.Write(f.t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AppendProjectSettingsRevision(f.t.Context(), domain.ProjectSettingsInput{
			ProjectID: project, Section: section, Value: body, SetBy: "cli:operator",
		}, servedNow)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *liveFixture) pass() {
	f.t.Helper()
	if err := f.live.pass(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *liveFixture) serves(project domain.ProjectID, repositoryID int64) bool {
	return slices.Contains(f.readiness.projects(), project) && slices.Contains(f.moves.moves.projects(), project) &&
		slices.ContainsFunc(f.live.watches(), func(w repositoryTipWatch) bool { return w.RepositoryID == repositoryID })
}

func (f *liveFixture) leftOutCards() map[domain.ProjectID]string {
	f.t.Helper()
	cards := map[domain.ProjectID]string{}
	if err := f.store.Read(f.t.Context(), func(tx *store.ReadTx) error {
		items, err := tx.ListOpenAttentionItems(f.t.Context(), domain.AttentionSystemHealth)
		for _, item := range items {
			if strings.HasPrefix(string(item.ID), leftOutProjectItemPrefix) {
				cards[item.ProjectID] = item.Reason
			}
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return cards
}

func (f *liveFixture) tip(repositoryID int64) domain.RepositoryTipObservation {
	f.t.Helper()
	var observation domain.RepositoryTipObservation
	if err := f.store.Read(f.t.Context(), func(tx *store.ReadTx) error {
		var err error
		observation, _, err = tx.GetRepositoryTipObservation(f.t.Context(), repositoryID)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return observation
}

func TestLivePassServesAndStopsANoImageProjectWithoutARestart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newLiveFixture(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
			"project-gadgets": storedProject("acme/gadgets", 41, "main"),
			"project-tools":   storedProject("acme/tools", 43, "main"),
		}, "project-gadgets")
		ctx, cancel := context.WithCancel(t.Context())
		var loops sync.WaitGroup
		loops.Go(func() {
			f.readiness.run(ctx, 24*time.Hour, &sync.Mutex{}, operations.Doctor{
				Store: f.store, Attention: signet.NewService(f.store), ProjectID: "project-system", Now: time.Now,
			}, slog.New(slog.DiscardHandler))
		})
		loops.Go(func() { f.live.run(ctx) })
		synctest.Wait()
		if !f.serves("project-gadgets", 41) || f.serves("project-tools", 43) {
			t.Fatalf("at start: readiness for %v, watches %v; want only project-gadgets", f.readiness.projects(), f.live.watches())
		}
		for range 3 {
			f.setSection("project-tools", domain.ProjectSectionEnabled, true)
			time.Sleep(liveServedProjectsInterval)
			synctest.Wait()
			if !f.serves("project-tools", 43) {
				t.Fatalf("after enabling: readiness for %v, watches %v; want project-tools served",
					f.readiness.projects(), f.live.watches())
			}
			if tip := f.tip(43); tip.TipSHA != servedTipA || tip.Branch != "main" {
				t.Fatalf("tip of the enabled project's repository = %+v, want %s on main", tip, servedTipA)
			}
			f.setSection("project-tools", domain.ProjectSectionEnabled, false)
			time.Sleep(liveServedProjectsInterval)
			synctest.Wait()
			if f.serves("project-tools", 43) || !f.serves("project-gadgets", 41) {
				t.Fatalf("after disabling: readiness for %v, watches %v; want only project-gadgets",
					f.readiness.projects(), f.live.watches())
			}
			var notReady *domain.ProjectNotReadyError
			if err := gateErrOf(t, f.store, f.readiness, "project-tools"); !errors.As(err, &notReady) {
				t.Fatalf("gate of the disabled project = %v, want it held", err)
			}
		}
		if !slices.Contains(f.guarded, 43) {
			t.Fatalf("onboarding guard got %v, want repository 43", f.guarded)
		}
		cancel()
		loops.Wait()
	})
}

func TestLivePassFollowsARepositoryEdit(t *testing.T) {
	t.Parallel()
	f := newLiveFixture(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-gadgets": storedProject("acme/gadgets", 41, "main"),
	}, "project-gadgets")
	f.setSection("project-gadgets", domain.ProjectSectionRepository,
		map[string]any{"repo": "acme/gadgets", "repository_id": 41, "base_ref": "trunk"})
	f.pass()
	want := []repositoryTipWatch{{Repo: "acme/gadgets", RepositoryID: 41, Branch: "trunk"}}
	if got := f.live.watches(); !slices.Equal(got, want) {
		t.Fatalf("watches after the edit = %+v, want %+v", got, want)
	}
	if tip := f.tip(41); tip.TipSHA != servedTipB || tip.Branch != "trunk" {
		t.Fatalf("tip after the edit = %+v, want %s on trunk", tip, servedTipB)
	}
	f.setSection("project-gadgets", domain.ProjectSectionRecipeBinding, nil)
	f.setSection("project-gadgets", domain.ProjectSectionAgentImage, "registry.local/agent-41@"+storedTestDigest)
	f.pass()
	if card := f.leftOutCards()["project-gadgets"]; f.serves("project-gadgets", 41) ||
		!strings.Contains(card, "project images are retired") {
		t.Fatalf("after gaining a project image: readiness for %v, card %q; want it left out for the retirement",
			f.readiness.projects(), card)
	}
	f.setSection("project-gadgets", domain.ProjectSectionAgentImage, nil)
	f.setSection("project-gadgets", domain.ProjectSectionRecipeBinding, json.RawMessage(
		storedProject("acme/gadgets", 41, "main")[domain.ProjectSectionRecipeBinding]))
	f.pass()
	if !f.serves("project-gadgets", 41) || len(f.leftOutCards()) != 0 {
		t.Fatalf("after moving to no image: readiness for %v, cards %v; want it served without a restart",
			f.readiness.projects(), f.leftOutCards())
	}
}

func TestLivePassLeavesOutWhatTheStartWould(t *testing.T) {
	t.Parallel()
	f := newLiveFixture(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-gadgets": storedProject("acme/gadgets", 41, "main"),
		"project-widgets": storedImageProject("acme/widgets", 42),
		"project-spares":  storedProject("acme/widgets", 42, "main"),
		"project-tools":   storedProject("acme/tools", 43, "main"),
	}, "project-gadgets", "project-widgets")
	f.setSection("project-spares", domain.ProjectSectionEnabled, true)
	f.pass()
	cards := f.leftOutCards()
	if !f.serves("project-spares", 42) || len(cards) != 1 ||
		!strings.Contains(cards["project-widgets"], "freesided onboard acme/widgets -no-image") {
		t.Fatalf("cards %v, readiness for %v; want only the image project left out of the repository they share",
			cards, f.readiness.projects())
	}

	delete(f.tips, "acme/tools@main")
	f.setSection("project-tools", domain.ProjectSectionEnabled, true)
	f.pass()
	unread := f.leftOutCards()["project-tools"]
	f.pass()
	if again := f.leftOutCards()["project-tools"]; unread == "" || again != unread {
		t.Fatalf("card for an unreadable base = %q, then %q; want one card that stays as written", unread, again)
	}
}
