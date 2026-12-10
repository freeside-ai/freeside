package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type cacheChoiceFixture struct {
	repo                             upkeepRepo
	first, second, base, later, side string
	caches                           *buildcache.Store
	cacheDir                         string
	image                            domain.ProjectImage
	lane                             *productionPublicationWorkflow
	log                              *bytes.Buffer
}

func newCacheChoiceFixture(t *testing.T) *cacheChoiceFixture {
	t.Helper()
	f := &cacheChoiceFixture{repo: newUpkeepRepo(t), log: &bytes.Buffer{}}
	f.first = f.repo.npmBase()
	f.repo.git("checkout", "-q", "-b", "side")
	f.side = f.repo.commit(map[string]string{"side.txt": "side\n"})
	f.repo.git("checkout", "-q", "main")
	f.second = f.repo.commit(map[string]string{"second.txt": "second\n"})
	f.base = f.repo.commit(map[string]string{"base.txt": "base\n"})
	f.later = f.repo.commit(map[string]string{"later.txt": "later\n"})
	f.image = upkeepImage(t, f.first, nil)
	f.cacheDir = filepath.Join(t.TempDir(), "build-caches")
	logger := slog.New(slog.NewTextHandler(f.log, nil))
	caches, err := buildcache.Open(f.cacheDir, logger)
	if err != nil {
		t.Fatal(err)
	}
	f.caches = caches
	f.lane = &productionPublicationWorkflow{buildCaches: caches, workDir: t.TempDir(), logger: logger}
	return f
}

func (f *cacheChoiceFixture) put(t *testing.T, commit string, edit func(*buildcache.Binding)) buildcache.Record {
	t.Helper()
	binding, err := buildcache.BindingFor(f.image, commit)
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(&binding)
	}
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, buildcache.GoBuildDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, buildcache.GoBuildDir, "entry"), []byte("built at "+commit), 0o600); err != nil {
		t.Fatal(err)
	}
	record, err := f.caches.Put(context.Background(), work, binding, time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f *cacheChoiceFixture) choose(t *testing.T) verify.BuildCacheSource {
	t.Helper()
	return f.lane.verificationBuildCache(
		context.Background(), productionBinding{image: f.image}, f.repo.dir, f.base)
}

func chosen(t *testing.T, source verify.BuildCacheSource) domain.Digest {
	t.Helper()
	if source == nil {
		return ""
	}
	digest, err := source.Unpack(context.Background(), filepath.Join(t.TempDir(), "copy"))
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func TestVerificationBuildCacheIsTheNearestAncestors(t *testing.T) {
	t.Parallel()
	f := newCacheChoiceFixture(t)
	f.put(t, f.later, nil)
	f.put(t, f.side, nil)
	if got := chosen(t, f.choose(t)); got != "" {
		t.Fatalf("chose %s, want none: no stored cache is an ancestor's", got)
	}
	for _, commit := range []string{f.first, f.second, f.base} {
		want := f.put(t, commit, nil).Digest
		if got := chosen(t, f.choose(t)); got != want {
			t.Errorf("chose %s, want %s, built at the nearest commit yet", got, want)
		}
	}
}

func TestVerificationBuildCacheRefusesWhatDoesNotBind(t *testing.T) {
	t.Parallel()
	other := domain.Digest("sha256:" + strings.Repeat("9", 64))
	for name, edit := range map[string]func(t *testing.T, f *cacheChoiceFixture){
		"a commit after the base":    func(t *testing.T, f *cacheChoiceFixture) { f.put(t, f.later, nil) },
		"a commit of another branch": func(t *testing.T, f *cacheChoiceFixture) { f.put(t, f.side, nil) },
		"a commit the checkout lacks": func(t *testing.T, f *cacheChoiceFixture) {
			f.put(t, strings.Repeat("d", 40), nil)
		},
		"another repository": func(t *testing.T, f *cacheChoiceFixture) {
			f.put(t, f.base, func(b *buildcache.Binding) { b.RepositoryID++ })
		},
		"another image": func(t *testing.T, f *cacheChoiceFixture) {
			f.put(t, f.base, func(b *buildcache.Binding) { b.ImageID = other })
		},
		"another toolchain": func(t *testing.T, f *cacheChoiceFixture) {
			f.put(t, f.base, func(b *buildcache.Binding) { b.ToolchainDigest = other })
		},
		"an edited record": func(t *testing.T, f *cacheChoiceFixture) {
			record := f.put(t, f.later, nil)
			path := filepath.Join(f.cacheDir, contentaddr.Hex(string(record.Digest)), "record.json")
			body, err := os.ReadFile(path) //nolint:gosec // G304: a path under the test's own directory
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, bytes.ReplaceAll(body, []byte(f.later), []byte(f.base)), 0o600); err != nil { //nolint:gosec // G703: as above
				t.Fatal(err)
			}
		},
		"an unreadable store": func(t *testing.T, f *cacheChoiceFixture) {
			f.put(t, f.base, nil)
			if err := os.RemoveAll(f.cacheDir); err != nil {
				t.Fatal(err)
			}
		},
		"an unreadable checkout": func(t *testing.T, f *cacheChoiceFixture) {
			f.put(t, f.base, nil)
			f.repo.dir = t.TempDir()
		},
		"an image with no environment": func(t *testing.T, f *cacheChoiceFixture) {
			f.put(t, f.base, nil)
			f.image.Environment = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCacheChoiceFixture(t)
			edit(t, f)
			if got := chosen(t, f.choose(t)); got != "" {
				t.Errorf("chose %s, want a cold verification", got)
			}
			if !strings.Contains(f.log.String(), "runs cold") {
				t.Errorf("log does not say why: %s", f.log)
			}
		})
	}
}

func TestVerificationBuildCacheNeedsAWardRoom(t *testing.T) {
	t.Parallel()
	f := newCacheChoiceFixture(t)
	f.put(t, f.base, nil)
	binding := productionBinding{image: f.image, recipeBinding: &domain.RecipeBinding{}}
	if source := f.lane.verificationBuildCache(t.Context(), binding, f.repo.dir, f.base); source != nil {
		t.Error("chose a cache for a project with no image")
	}
	binding = productionBinding{image: f.image, movedMode: domain.ExecutionModeCordoned}
	if source := f.lane.verificationBuildCache(t.Context(), binding, f.repo.dir, f.base); source != nil {
		t.Error("chose a cache for a cordoned-mode candidate in a moved project")
	}
	f.lane.buildCaches = nil
	if source := f.choose(t); source != nil {
		t.Error("chose a cache with no store")
	}
}

type scribblingRoom struct {
	upkeepRoom
	seeded, cold int
}

func (r *scribblingRoom) Run(context.Context, string, []string) (verify.StepResult, error) {
	r.cold++
	return verify.StepResult{}, nil
}

func (r *scribblingRoom) RunEnv(ctx context.Context, workdir string, argv, _ []string) (verify.StepResult, error) {
	return r.Run(ctx, workdir, argv)
}

func (r *scribblingRoom) RunWithBuildCache(
	_ context.Context, _, cacheDir string, _, _ []string,
) (verify.StepResult, error) {
	r.seeded++
	entry := filepath.Join(cacheDir, buildcache.GoBuildDir, "entry")
	body, err := os.ReadFile(entry) //nolint:gosec // G304: a path under the test's own directory
	if err != nil || !strings.HasPrefix(string(body), "built at ") {
		return verify.StepResult{}, errors.Join(err, errors.New("the copy is not the stored cache: "+string(body)))
	}
	return verify.StepResult{}, errors.Join(
		os.WriteFile(entry, []byte("poisoned"), 0o600),
		os.Remove(filepath.Join(cacheDir, buildcache.GoBuildDir, "testexpire.txt")),
	)
}

var _ verify.BuildCacheRoom = (*scribblingRoom)(nil)

func TestSeededVerificationLeavesTheStoredCacheAlone(t *testing.T) {
	t.Parallel()
	f := newCacheChoiceFixture(t)
	record := f.put(t, f.base, nil)
	recipe := `{"commands":[["npm","test"],["npm","run","lint"]],"capture":"none"}`
	run := func(source verify.BuildCacheSource) (verify.Result, *scribblingRoom) {
		t.Helper()
		room := &scribblingRoom{}
		scratch := t.TempDir()
		result, err := verify.Verify(t.Context(), f.repo.dir, verify.Options{
			HeadSHA: f.later, BaseSHA: f.base, InvocationID: "verify-1",
			RecipeSource: verify.ConfigRecipe([]byte(recipe)),
			Rooms: map[verify.ExecutionClass]verify.Room{
				verify.ClassProjectImage: placeRoom(room, wardPlacement),
			},
			ScratchParent: scratch, BuildCache: source,
		})
		if err != nil || result.Outcome != verify.OutcomePassed {
			t.Fatalf("Verify = %q, %v", result.Outcome, err)
		}
		return result, room
	}
	before := readCacheFiles(t, f.cacheDir)
	source := f.choose(t)
	result, room := run(source)
	if room.seeded != 2 || room.cold != 0 {
		t.Errorf("%d seeded and %d cold commands, want both seeded", room.seeded, room.cold)
	}
	for _, step := range result.Steps {
		if step.BuildCache == nil || step.BuildCache.Digest != record.Digest {
			t.Errorf("step names cache %+v, want %s", step.BuildCache, record.Digest)
		}
	}
	if after := readCacheFiles(t, f.cacheDir); !maps.Equal(before, after) {
		t.Error("a seeded verification changed the stored cache")
	}

	archive := filepath.Join(f.cacheDir, contentaddr.Hex(string(record.Digest)), "cache.tar")
	if err := os.WriteFile(archive, bytes.ReplaceAll(
		[]byte(before[archive]), []byte("built at"), []byte("forged a")), 0o600); err != nil {
		t.Fatal(err)
	}
	result, room = run(source)
	if room.seeded != 0 || room.cold != 2 {
		t.Errorf("%d seeded and %d cold commands after the archive changed, want both cold", room.seeded, room.cold)
	}
	for _, step := range result.Steps {
		if step.BuildCache == nil || !step.BuildCache.Cold {
			t.Errorf("step names cache %+v, want cold", step.BuildCache)
		}
	}
	if !strings.Contains(f.log.String(), "build cache refused") {
		t.Errorf("log does not name the refusal: %s", f.log)
	}
}

func readCacheFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := os.ReadFile(path) //nolint:gosec // G304: a path under the test's own directory
		files[path] = string(body)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func TestVerificationBuildCacheTakesTheNewestOfEquallyNearCaches(t *testing.T) {
	t.Parallel()
	f := newCacheChoiceFixture(t)
	binding, err := buildcache.BindingFor(f.image, f.base)
	if err != nil {
		t.Fatal(err)
	}
	var newest domain.Digest
	for i, builtAt := range []time.Time{
		time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 28, 6, 0, 0, 0, time.UTC),
	} {
		work := t.TempDir()
		if err := os.Mkdir(filepath.Join(work, buildcache.GoBuildDir), 0o700); err != nil {
			t.Fatal(err)
		}
		body := []byte("built at " + f.base + " " + strings.Repeat("x", i))
		if err := os.WriteFile(filepath.Join(work, buildcache.GoBuildDir, "entry"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		record, err := f.caches.Put(context.Background(), work, binding, builtAt)
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			newest = record.Digest
		}
	}
	if got := chosen(t, f.choose(t)); got != newest {
		t.Fatalf("chose %s, want the newest of the caches at the base, %s", got, newest)
	}
}

func TestCommitsSinceReportsTheEndedPassRatherThanANo(t *testing.T) {
	t.Parallel()
	f := newCacheChoiceFixture(t)
	runner, err := gitrun.New(gitrun.Options{Scratch: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.PinCheckout(t.Context(), f.repo.dir); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := commitsSince(t.Context(), runner, strings.Repeat("d", 40), f.base); ok || err != nil {
		t.Fatalf("a commit the checkout lacks = ok %v, err %v; want a plain no", ok, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok, err := commitsSince(ctx, runner, f.first, f.base); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("an ended pass = ok %v, err %v; want the cancellation", ok, err)
	}
}

func TestWriterBuildCacheSelectsByRecordedImageAndRepository(t *testing.T) {
	t.Parallel()
	f := newCacheChoiceFixture(t)
	record := f.put(t, f.base, nil)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freesided.db"), store.Options{})
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordProjectImage(t.Context(), f.image)
	}); err != nil {
		t.Fatal(err)
	}
	choose := WriterBuildCache(st, f.caches, t.TempDir(), slog.New(slog.NewTextHandler(f.log, nil)))
	base := domain.BaseRevision{
		Repo: f.image.Repository, RepositoryID: f.image.RepositoryID,
		BaseRef: "refs/heads/main", BaseSHA: f.base,
	}
	if got := chosen(t, choose(t.Context(), base, f.image.ImageRef, f.repo.dir)); got != record.Digest {
		t.Fatalf("writer build cache = %s, want %s", got, record.Digest)
	}

	otherRepo := base
	otherRepo.RepositoryID++
	if got := choose(t.Context(), otherRepo, f.image.ImageRef, f.repo.dir); got != nil {
		t.Errorf("mismatched repository chose a build cache: %v", got)
	}
	unknownImage := domain.ImageRef("127.0.0.1:5000/unknown@sha256:" + strings.Repeat("e", 64))
	if got := choose(t.Context(), base, unknownImage, f.repo.dir); got != nil {
		t.Errorf("unknown image chose a build cache: %v", got)
	}
}
