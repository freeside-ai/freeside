package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// cacheRecipe has one command of each kind a build must leave out beside
// the two it runs.
const cacheRecipe = `{"commands":[
  ["go","vet","./..."],
  {"argv":["git","log"],"room":"project_image","history":true},
  {"argv":["xcodebuild","test"],"room":"macos_host"},
  ["go","test","./..."]],"capture":"none"}`

// cacheRoom is a build room. Each command writes one Go cache entry named
// for itself, unless fail answers it.
type cacheRoom struct {
	t    *testing.T
	runs []cacheRoomRun
	fail func(argv []string) (verify.StepResult, error)
	// under is the reservation each command's context carried.
	under []domain.InvocationID
	// idle leaves the cache directory empty.
	idle   bool
	stall  bool
	recipe string
}

// cacheRoomRun is one command and what it found.
type cacheRoomRun struct {
	argv              string
	workspace, cache  string
	tree, cacheBefore []string
}

func (r *cacheRoom) ReadRecipe(context.Context) ([]byte, error) {
	if r.recipe != "" {
		return []byte(r.recipe), nil
	}
	return []byte(cacheRecipe), nil
}

func (r *cacheRoom) Run(context.Context, string, []string) (verify.StepResult, error) {
	return verify.StepResult{}, errors.New("a build runs every command with a cache directory")
}

func (r *cacheRoom) RunEnv(context.Context, string, []string, []string) (verify.StepResult, error) {
	return verify.StepResult{}, errors.New("a build runs every command with a cache directory")
}

func (r *cacheRoom) RunWithBuildCache(
	ctx context.Context, workdir, cacheDir string, argv, _ []string,
) (verify.StepResult, error) {
	reservation, _ := ward.LaunchReservationFrom(ctx)
	r.under = append(r.under, reservation)
	r.runs = append(r.runs, cacheRoomRun{
		argv: strings.Join(argv, " "), workspace: workdir, cache: cacheDir,
		tree: filesUnder(r.t, workdir), cacheBefore: filesUnder(r.t, cacheDir),
	})
	if r.stall {
		<-ctx.Done()
		return verify.StepResult{}, ctx.Err()
	}
	if r.idle {
		return verify.StepResult{}, nil
	}
	if err := os.WriteFile(filepath.Join(workdir, "left-behind"), nil, 0o600); err != nil {
		return verify.StepResult{}, err
	}
	entry := filepath.Join(cacheDir, buildcache.GoBuildDir, argv[1])
	if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
		return verify.StepResult{}, err
	}
	if err := os.WriteFile(entry, []byte("compiled"), 0o600); err != nil {
		return verify.StepResult{}, err
	}
	if r.fail != nil {
		return r.fail(argv)
	}
	return verify.StepResult{}, nil
}

// filesUnder is every regular file under dir, by path, sorted.
func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		files = append(files, filepath.ToSlash(rel))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

type cacheBuildFixture struct {
	*upkeepHarness
	room   *cacheRoom
	caches *buildcache.Store
	build  *BuildCacheUpkeep
	image  domain.ProjectImage
	tip    string
}

// newCacheBuildFixture is a repository whose admitted image serves its tip
// and runs cacheRecipe, which the operator approves.
func newCacheBuildFixture(t *testing.T) *cacheBuildFixture {
	t.Helper()
	repo := newUpkeepRepo(t)
	repo.npmBase()
	built := repo.commit(map[string]string{verify.DefaultRecipePath: cacheRecipe})
	f := &cacheBuildFixture{
		upkeepHarness: newUpkeepHarness(t, openUpkeepStore(t), repo, ""), room: &cacheRoom{t: t}, tip: built,
	}
	f.image = upkeepImage(t, built, func(input *domain.ProjectImageInput) {
		input.Environment.PreparationDigest = projectimage.PreparationDigest()
		input.RecipeDigest = verify.RecipeDigest([]byte(cacheRecipe))
	})
	f.seed(f.image)
	f.upkeep.NewRoom = func(domain.ProjectImage, ward.ContainerSize) (ProductionVerificationRoom, error) {
		return f.room, nil
	}
	caches, err := buildcache.Open(filepath.Join(t.TempDir(), "build-caches"), nil)
	if err != nil {
		t.Fatal(err)
	}
	f.caches = caches
	f.build = &BuildCacheUpkeep{
		Image: f.upkeep, Caches: caches, ScratchDir: t.TempDir(),
		ApprovedRecipes: map[domain.Digest]bool{f.image.RecipeDigest: true},
	}
	// Each build is a second after the last, so caches have an order.
	now := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	f.upkeep.Now = func() time.Time { now = now.Add(time.Second); return now }
	return f
}

func (f *cacheBuildFixture) stored() []buildcache.Record {
	f.t.Helper()
	records, err := f.caches.List(42)
	if err != nil {
		f.t.Fatal(err)
	}
	return records
}

func (f *cacheBuildFixture) argvs() []string {
	var argvs []string
	for _, run := range f.room.runs {
		argvs = append(argvs, run.argv)
	}
	return argvs
}

// A build runs each command a project image can prove, once, on the tip's
// exact tree and a cache directory that began empty whatever is stored,
// and stores what they cached bound to the tip and the image.
func TestBuildCacheUpkeepBuildsFromTheTipAlone(t *testing.T) {
	t.Parallel()
	f := newCacheBuildFixture(t)
	for range 2 {
		tree := strings.Split(f.repo.git("ls-tree", "-r", "--name-only", f.tip), "\n")
		slices.Sort(tree)
		f.room.runs = nil
		if err := f.build.Build(t.Context(), f.tip); err != nil {
			t.Fatal(err)
		}
		if got := f.argvs(); !slices.Equal(got, []string{"go vet ./...", "go test ./..."}) {
			t.Fatalf("a build ran %q, want the two provable project-image commands", got)
		}
		first, second := f.room.runs[0], f.room.runs[1]
		if len(first.cacheBefore) != 0 {
			t.Errorf("the first command began with %q cached, want a cold start", first.cacheBefore)
		}
		if first.cache != second.cache || !slices.Equal(second.cacheBefore, []string{"go-build/vet"}) {
			t.Errorf("the second command began with %q, want the first's cache", second.cacheBefore)
		}
		if first.workspace == second.workspace || !slices.Equal(first.tree, tree) || !slices.Equal(second.tree, tree) {
			t.Errorf("the commands saw %q and %q, want the tip's tree %q each", first.tree, second.tree, tree)
		}
		record := f.stored()[0]
		want, err := buildcache.BindingFor(f.image, f.tip)
		if err != nil {
			t.Fatal(err)
		}
		if record.Binding != want {
			t.Errorf("stored binding %+v, want %+v", record.Binding, want)
		}
		f.tip = f.repo.commit(map[string]string{"src/index.js": "export const next = true;\n"})
	}
	if left := filesUnder(t, f.build.ScratchDir); len(left) != 0 {
		t.Errorf("builds left %q in the scratch directory", left)
	}
}

func TestBuildCacheUpkeepKeepsTheNewestCaches(t *testing.T) {
	t.Parallel()
	f := newCacheBuildFixture(t)
	var tips []string
	for i := range buildcache.Retain + 1 {
		tips = append(tips, f.tip)
		if err := f.build.Build(t.Context(), f.tip); err != nil {
			t.Fatal(err)
		}
		f.tip = f.repo.commit(map[string]string{"src/index.js": fmt.Sprintf("export const n = %d;\n", i)})
	}
	var kept []string
	for _, record := range f.stored() {
		kept = append(kept, record.CommitSHA)
	}
	slices.Reverse(kept)
	if want := tips[1:]; !slices.Equal(kept, want) {
		t.Fatalf("kept caches of %q, want the newest %d, %q", kept, buildcache.Retain, want)
	}
}

// A tip is built once: not again while its cache is stored, and not again
// by this process after a try that stored none.
func TestBuildCacheUpkeepTriesATipOnce(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		room    cacheRoom
		wantErr bool
		stored  int
		runs    int
	}{
		"stored":        {stored: 1, runs: 2},
		"nothing to do": {room: cacheRoom{idle: true}, runs: 2},
		"a failed command": {wantErr: true, runs: 1, room: cacheRoom{fail: func([]string) (verify.StepResult, error) {
			return verify.StepResult{ExitCode: 1}, nil
		}}},
		"a failed last command": {wantErr: true, runs: 2, room: cacheRoom{fail: func(argv []string) (verify.StepResult, error) {
			if argv[1] == "test" {
				return verify.StepResult{ExitCode: 1}, nil
			}
			return verify.StepResult{}, nil
		}}},
		"a failed room": {wantErr: true, runs: 1, room: cacheRoom{fail: func([]string) (verify.StepResult, error) {
			return verify.StepResult{}, errors.New("the container could not start")
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCacheBuildFixture(t)
			*f.room = test.room
			f.room.t = t
			if err := f.build.Build(t.Context(), f.tip); (err != nil) != test.wantErr {
				t.Fatalf("first build = %v, want an error: %t", err, test.wantErr)
			}
			if err := f.build.Build(t.Context(), f.tip); err != nil {
				t.Fatalf("second build = %v, want nothing to do", err)
			}
			if got := len(f.stored()); got != test.stored || len(f.room.runs) != test.runs {
				t.Fatalf("%d caches after %d commands, want %d after %d", got, len(f.room.runs), test.stored, test.runs)
			}
		})
	}
}

// Nothing runs and nothing is stored unless the commit, the image, and the
// recipe all hold.
func TestBuildCacheUpkeepRefusesToBuild(t *testing.T) {
	t.Parallel()
	refused := func(context.Context, *store.ReadTx, domain.ProjectID) (ProjectAuthority, error) {
		return ProjectAuthority{}, ErrProjectSettingsRefused
	}
	for name, test := range map[string]struct {
		edit    func(f *cacheBuildFixture)
		wantErr bool
	}{
		"a commit the default branch lacks": {wantErr: true, edit: func(f *cacheBuildFixture) {
			f.upkeep.Checkout = func(context.Context, string, string) (int64, error) {
				return 0, errors.New("base is not on remote branch")
			}
		}},
		"another repository's checkout": {wantErr: true, edit: func(f *cacheBuildFixture) {
			checkout := f.upkeep.Checkout
			f.upkeep.Checkout = func(ctx context.Context, tip, dir string) (int64, error) {
				_, err := checkout(ctx, tip, dir)
				return 43, err
			}
		}},
		"an image that does not serve the tip": {edit: func(f *cacheBuildFixture) {
			f.tip = f.repo.commit(map[string]string{"package.json": upkeepHeadJSON, "package-lock.json": upkeepAddedLock})
		}},
		"an image of other preparation sources": {edit: func(f *cacheBuildFixture) {
			f.upkeep.PreparationDigest = upkeepStaleDigest
		}},
		"a recipe nothing approves": {wantErr: true, edit: func(f *cacheBuildFixture) { f.build.ApprovedRecipes = nil }},
		"a recipe only a refused project approves": {wantErr: true, edit: func(f *cacheBuildFixture) {
			f.build.ApprovedRecipes = nil
			f.build.Projects, f.build.ProjectAuthority = []domain.ProjectID{"project"}, refused
		}},
		"a recipe only another repository's project approves": {wantErr: true, edit: func(f *cacheBuildFixture) {
			f.build.ApprovedRecipes = nil
			f.build.Projects = []domain.ProjectID{"project"}
			f.build.ProjectAuthority = FixedProjectAuthority(ProjectAuthority{
				RepositoryID: 43, ApprovedRecipe: f.image.RecipeDigest,
			})
		}},
		"a drain": {edit: func(f *cacheBuildFixture) {
			drain := UpdateDrain{Store: f.st, Build: drainOldBuild, Now: f.upkeep.Now}
			if _, err := drain.Request(f.t.Context()); err != nil {
				f.t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCacheBuildFixture(t)
			test.edit(f)
			if err := f.build.Build(t.Context(), f.tip); (err != nil) != test.wantErr {
				t.Fatalf("build = %v, want an error: %t", err, test.wantErr)
			}
			if len(f.room.runs) != 0 || len(f.stored()) != 0 {
				t.Fatalf("a refused build ran %q and stored %v", f.argvs(), f.stored())
			}
		})
	}
}

// A project on the repository approves the recipe in the operator's place.
func TestBuildCacheUpkeepBuildsUnderAProjectsRecipe(t *testing.T) {
	t.Parallel()
	f := newCacheBuildFixture(t)
	f.build.ApprovedRecipes = nil
	f.build.Projects = []domain.ProjectID{"project"}
	f.build.ProjectAuthority = FixedProjectAuthority(ProjectAuthority{
		RepositoryID: 42, ApprovedRecipe: f.image.RecipeDigest,
	})
	if err := f.build.Build(t.Context(), f.tip); err != nil {
		t.Fatal(err)
	}
	if len(f.stored()) != 1 {
		t.Fatal("a project's approved recipe built no cache")
	}
}

// A build's rooms run under one reservation, released once they are proved
// gone and kept otherwise.
func TestBuildCacheUpkeepHoldsItsMemory(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		err  error
		open int
	}{
		"proved gone":   {err: nil, open: 0},
		"a failed room": {err: errors.New("the container could not start"), open: 0},
		"unproven":      {err: ward.ErrVerificationAbsenceUnproven, open: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCacheBuildFixture(t)
			f.build.Memory = &DaemonMemory{
				Store: f.st, Bound: ward.LaunchBound{BudgetMiB: daemonMemoryBudgetMiB, RuntimeVersion: ward.RuntimeNone},
			}
			f.room.fail = func([]string) (verify.StepResult, error) { return verify.StepResult{}, test.err }
			if err := f.build.Build(t.Context(), f.tip); !errors.Is(err, test.err) {
				t.Fatalf("build = %v, want %v", err, test.err)
			}
			for _, under := range f.room.under {
				if !strings.HasPrefix(string(under), "build-cache-") || under != f.room.under[0] {
					t.Errorf("a command ran under %q, want the build's one reservation", under)
				}
			}
			if open := openBuilds(t, f.build.Memory); len(open) != test.open {
				t.Errorf("open reservations = %+v, want %d", open, test.open)
			}
		})
	}
}

// A build never waits in the memory order, where it would hold back every
// launch: with no room it is skipped and a later call tries again.
func TestBuildCacheUpkeepSkipsAFullBudget(t *testing.T) {
	t.Parallel()
	f := newCacheBuildFixture(t)
	f.build.Memory = &DaemonMemory{
		Store: f.st, Bound: ward.LaunchBound{BudgetMiB: daemonMemoryBudgetMiB, RuntimeVersion: ward.RuntimeNone},
	}
	holder, err := f.build.Memory.TryReserve(t.Context(), daemonWork("holder", daemonMemoryBudgetMiB))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.build.Build(t.Context(), f.tip); err != nil || len(f.room.runs) != 0 {
		t.Fatalf("build = %v after %d runs, want it skipped", err, len(f.room.runs))
	}
	if err := holder.Release(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := f.build.Build(t.Context(), f.tip); err != nil || len(f.stored()) != 1 {
		t.Errorf("build = %v with %d caches stored, want the retry to store one", err, len(f.stored()))
	}
}

// A build whose containers were not proved gone keeps its reservation, and
// the next build recovers it instead of finding no room for good.
func TestBuildCacheUpkeepRecoversWhatABuildLeft(t *testing.T) {
	t.Parallel()
	f := newCacheBuildFixture(t)
	memory := &DaemonMemory{
		Store: f.st, Bound: ward.LaunchBound{BudgetMiB: daemonMemoryBudgetMiB, RuntimeVersion: ward.RuntimeNone},
	}
	f.build.Memory, f.upkeep.Rebuild.Memory = memory, memory
	var recovered []domain.InvocationID
	f.upkeep.Rebuild.RecoverBuild = func(_ context.Context, id domain.InvocationID) error {
		recovered = append(recovered, id)
		return nil
	}
	f.room.fail = func([]string) (verify.StepResult, error) {
		return verify.StepResult{}, ward.ErrVerificationAbsenceUnproven
	}
	if err := f.build.Build(t.Context(), f.tip); !errors.Is(err, ward.ErrVerificationAbsenceUnproven) {
		t.Fatalf("build = %v, want the unproven absence", err)
	}
	left := openBuilds(t, memory)
	if len(left) != 1 {
		t.Fatalf("open reservations = %+v, want the one left", left)
	}
	// As after a new tip or image, which the build would try.
	f.room.fail, f.build.tried = nil, buildcache.Binding{}
	if err := f.build.Build(t.Context(), f.tip); err != nil || len(f.stored()) != 1 {
		t.Errorf("build = %v with %d caches stored, want one", err, len(f.stored()))
	}
	if len(recovered) != 1 || recovered[0] != left[0].InvocationID {
		t.Errorf("recovered %v, want %s", recovered, left[0].InvocationID)
	}
	if open := openBuilds(t, memory); len(open) != 0 {
		t.Errorf("open reservations = %+v, want none", open)
	}
}

// Image upkeep tells the cache build only the tips its image serves.
func TestImageUpkeepTellsTheTipsItServes(t *testing.T) {
	t.Parallel()
	f := newCacheBuildFixture(t)
	var served []string
	f.upkeep.TipServed = func(tip string) { served = append(served, tip) }
	if err := f.upkeep.TipAdvanced(t.Context(), 42, f.tip); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(served, []string{f.tip}) {
		t.Fatalf("told %q, want the current tip", served)
	}
	// Rebuilding for the change fails: no tip is served.
	f.builder.fail = errors.New("the builder could not start")
	refused := f.repo.commit(map[string]string{"package.json": upkeepHeadJSON, "package-lock.json": upkeepAddedLock})
	if err := f.upkeep.TipAdvanced(t.Context(), 42, refused); err != nil {
		t.Fatal(err)
	}
	if len(served) != 1 {
		t.Fatalf("told %q, want nothing of a refused tip", served)
	}
}

func TestBuildCacheUpkeepStagesUnderTheSweptScratchPrefix(t *testing.T) {
	t.Parallel()
	f := newCacheBuildFixture(t)
	if err := f.build.Build(t.Context(), f.tip); err != nil {
		t.Fatal(err)
	}
	if staged := filepath.Base(filepath.Dir(f.room.runs[0].workspace)); !strings.HasPrefix(staged, verify.ScratchPrefix) {
		t.Fatalf("a build staged in %q, want a name the start sweep matches (%q)", staged, verify.ScratchPrefix)
	}
}

func TestBuildCacheUpkeepBoundsEachCommand(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		timeout, want time.Duration
	}{
		"its own bound":        {timeout: time.Minute, want: time.Minute},
		"the verifier default": {want: verify.DefaultCommandTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newCacheBuildFixture(t)
				f.build.CommandTimeout = test.timeout
				f.room.stall = true
				start := time.Now()
				if err := f.build.Build(t.Context(), f.tip); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("build = %v, want the command's deadline", err)
				}
				if elapsed := time.Since(start); elapsed != test.want {
					t.Fatalf("the command ran %s, want %s", elapsed, test.want)
				}
			})
		})
	}
}

func TestBuildCacheUpkeepNeverCachesAnImageWithNoEnvironment(t *testing.T) {
	t.Parallel()
	f := newCacheBuildFixture(t)
	f.tip = f.repo.commit(map[string]string{"src/index.js": "export const bare = true;\n"})
	f.seed(upkeepImage(t, f.tip, func(input *domain.ProjectImageInput) {
		input.Environment = nil
		input.RecipeDigest = f.image.RecipeDigest
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("f", 64))
	}))
	if err := f.build.Build(t.Context(), f.tip); err != nil || len(f.room.runs) != 0 {
		t.Fatalf("build = %v after %d runs, want nothing to do", err, len(f.room.runs))
	}
}

func TestBuildCacheUpkeepSkipsARefusedProjectForOneThatApproves(t *testing.T) {
	t.Parallel()
	f := newCacheBuildFixture(t)
	f.build.ApprovedRecipes = nil
	f.build.Projects = []domain.ProjectID{"refused", "approving"}
	f.build.ProjectAuthority = func(_ context.Context, _ *store.ReadTx, id domain.ProjectID) (ProjectAuthority, error) {
		if id == "refused" {
			return ProjectAuthority{}, ErrProjectSettingsRefused
		}
		return ProjectAuthority{RepositoryID: 42, ApprovedRecipe: f.image.RecipeDigest}, nil
	}
	if err := f.build.Build(t.Context(), f.tip); err != nil || len(f.stored()) != 1 {
		t.Fatalf("build = %v with %d caches, want the approving project's recipe to build one", err, len(f.stored()))
	}
}

func TestBuildCacheUpkeepReservesTheVerificationSize(t *testing.T) {
	t.Parallel()
	f := newCacheBuildFixture(t)
	f.upkeep.Policy.Keys = []domain.PolicyKey{{Key: ward.PolicyVerificationMemoryMiB, Value: "3072"}}
	f.build.Memory = &DaemonMemory{
		Store: f.st, Bound: ward.LaunchBound{BudgetMiB: daemonMemoryBudgetMiB, RuntimeVersion: ward.RuntimeNone},
	}
	f.room.fail = func([]string) (verify.StepResult, error) {
		return verify.StepResult{}, ward.ErrVerificationAbsenceUnproven
	}
	if err := f.build.Build(t.Context(), f.tip); !errors.Is(err, ward.ErrVerificationAbsenceUnproven) {
		t.Fatalf("build = %v, want the unproven absence", err)
	}
	sizes, err := ward.ResolveLaunchSizes(f.upkeep.Policy.Keys, ward.LaunchBound{})
	if err != nil {
		t.Fatal(err)
	}
	if open := openBuilds(t, f.build.Memory); len(open) != 1 || open[0].MemoryMiB != sizes.Verification.MemoryMiB {
		t.Fatalf("open reservations = %+v, want one of the verification size %d MiB", open, sizes.Verification.MemoryMiB)
	}
}

func TestBuildCacheUpkeepBuildsUnderAnAdoptedRecipe(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	tip := h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
	card, _ := h.onlyCard()
	h.decide(card, domain.ActionApprove)
	if err := h.upkeep.RunAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	room := &cacheRoom{t: t, recipe: adoptionOtherRecipe}
	h.upkeep.NewRoom = func(domain.ProjectImage, ward.ContainerSize) (ProductionVerificationRoom, error) {
		return room, nil
	}
	caches, err := buildcache.Open(filepath.Join(t.TempDir(), "build-caches"), nil)
	if err != nil {
		t.Fatal(err)
	}
	build := &BuildCacheUpkeep{Image: h.upkeep, Caches: caches, ScratchDir: t.TempDir()}
	if err := build.Build(t.Context(), tip); err != nil {
		t.Fatal(err)
	}
	if stored, err := caches.List(42); err != nil || len(stored) != 1 {
		t.Fatalf("stored = %d, %v; want one cache under the adopted recipe", len(stored), err)
	}
}
