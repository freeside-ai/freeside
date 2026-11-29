package verify

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
)

// cacheRoom is an envRoom that takes a build cache. For each command it
// records the cache directory it got, "" for a cold run, and what that
// directory held; then it writes into it, as candidate code can.
type cacheRoom struct {
	envRoom
	caches   []string
	contents []string
	fail     bool
}

func (r *cacheRoom) Run(ctx context.Context, workdir string, argv []string) (StepResult, error) {
	r.caches, r.contents = append(r.caches, ""), append(r.contents, "")
	return r.envRoom.Run(ctx, workdir, argv)
}

func (r *cacheRoom) RunWithBuildCache(
	ctx context.Context, workdir, cacheDir string, argv, env []string,
) (StepResult, error) {
	body, err := os.ReadFile(filepath.Join(cacheDir, "entry")) //nolint:gosec // G304: test-owned scratch
	if err != nil {
		return StepResult{}, err
	}
	r.caches, r.contents = append(r.caches, cacheDir), append(r.contents, string(body))
	if err := os.WriteFile(filepath.Join(cacheDir, "entry"), []byte("poisoned"), 0o600); err != nil {
		return StepResult{}, err
	}
	res, err := r.RunEnv(ctx, workdir, argv, env)
	if r.fail {
		res.ExitCode = 1
	}
	return res, err
}

var _ BuildCacheRoom = (*cacheRoom)(nil)

type cacheSource func(ctx context.Context, dir string) (domain.Digest, error)

func (s cacheSource) Unpack(ctx context.Context, dir string) (domain.Digest, error) {
	return s(ctx, dir)
}

const warmDigest domain.Digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

func warmCache(t *testing.T) cacheSource {
	return func(_ context.Context, dir string) (domain.Digest, error) {
		writeCacheEntry(t, dir)
		return warmDigest, nil
	}
}

func writeCacheEntry(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "entry"), []byte("stored"), 0o600); err != nil {
		t.Error(err)
	}
}

// Each command starts from its own copy, so nothing one writes reaches the
// next, and no copy outlives its command.
func TestVerifySeedsEachCommandItsOwnCache(t *testing.T) {
	t.Parallel()
	checkout, base := historyBase(t, nil)
	head := commitChain(t, checkout, base, []candidateCommit{{"Add feature one", map[string]string{"feature.txt": "one\n"}}})[0]
	recipe := `{"commands": [["go", "vet", "./..."], ` +
		`{"argv": ["bash", "history-probe.sh"], "room": "project_image", "history": true}, ` +
		`["go", "test", "./..."]], "capture": "none"}`
	room := &cacheRoom{}
	opts := historyOptions(t, head, base, recipe, room)
	opts.BuildCache = warmCache(t)
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if len(room.caches) != 3 || len(res.Steps) != 3 {
		t.Fatalf("commands ran in %q with steps %+v, want three", room.caches, res.Steps)
	}
	seen := map[string]bool{}
	for i, dir := range room.caches {
		if dir == "" || seen[dir] || room.contents[i] != "stored" {
			t.Errorf("command %d got cache %q holding %q, want its own copy of the stored cache", i, dir, room.contents[i])
		}
		seen[dir] = true
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("command %d's cache outlived the verification (%v)", i, err)
		}
		if got := res.Steps[i].BuildCache; got == nil || *got != (StepBuildCache{Digest: warmDigest}) {
			t.Errorf("step %d names cache %+v, want %s", i, got, warmDigest)
		}
	}
	// A seeded history command keeps the environment a cold one gets.
	for i, history := range []bool{false, true, false} {
		if got := len(room.calls[i].env) > 0 && room.calls[i].hasGit; got != history {
			t.Errorf("command %d history environment = %t, want %t", i, got, history)
		}
	}
}

// Cache trouble never fails, skips, or passes a verification: every command
// runs cold, as it would with no cache at all, and leaves nothing behind.
func TestVerifyRunsColdOnCacheTrouble(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]func(*testing.T) BuildCacheSource{
		"no source": func(*testing.T) BuildCacheSource { return nil },
		"refused": func(*testing.T) BuildCacheSource {
			return cacheSource(func(context.Context, string) (domain.Digest, error) {
				return "", errors.New("content mismatch")
			})
		},
		"refused with a directory left": func(t *testing.T) BuildCacheSource {
			return cacheSource(func(_ context.Context, dir string) (domain.Digest, error) {
				writeCacheEntry(t, dir)
				return warmDigest, errors.New("content mismatch")
			})
		},
		"malformed digest": func(t *testing.T) BuildCacheSource {
			return cacheSource(func(_ context.Context, dir string) (domain.Digest, error) {
				writeCacheEntry(t, dir)
				return "sha256:short", nil
			})
		},
	} {
		for _, outcome := range AllOutcomes {
			t.Run(name+" "+string(outcome), func(t *testing.T) {
				t.Parallel()
				checkout, opts, plain := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
				room := &coldRoom{}
				if outcome == OutcomeFailed {
					plain.results = map[string]StepResult{"go vet ./...": {ExitCode: 1}}
				}
				room.recordingRoom = plain
				opts.Rooms, opts.BuildCache = imageRooms(room), source(t)
				res, err := Verify(context.Background(), checkout, opts)
				if err != nil || res.Outcome != outcome || len(plain.runs) != 2 {
					t.Fatalf("Verify = %q, %v over %q, want %q with both commands run", res.Outcome, err, plain.runs, outcome)
				}
				for i, step := range res.Steps {
					if step.BuildCache == nil || *step.BuildCache != (StepBuildCache{Cold: true}) {
						t.Errorf("step %d names cache %+v, want cold", i, step.BuildCache)
					}
				}
				if left, err := os.ReadDir(opts.ScratchParent); err != nil || len(left) != 0 {
					t.Errorf("scratch holds %v, %v", left, err)
				}
			})
		}
	}
}

// coldRoom takes a build cache but must never be given one.
type coldRoom struct{ *recordingRoom }

func (coldRoom) RunEnv(context.Context, string, []string, []string) (StepResult, error) {
	return StepResult{}, errors.New("no command asks for an environment")
}

func (coldRoom) RunWithBuildCache(context.Context, string, string, []string, []string) (StepResult, error) {
	return StepResult{}, errors.New("a cold command got a cache")
}

// A room that takes no cache is given none, and its report keeps its bytes.
func TestVerifySeedsOnlyARoomThatTakesACache(t *testing.T) {
	t.Parallel()
	checkout, opts, _ := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	plain, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.BuildCache = cacheSource(func(context.Context, string) (domain.Digest, error) {
		t.Error("unpacked a cache for a room that takes none")
		return "", errors.New("unreachable")
	})
	seeded, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatal(err)
	}
	if string(seeded.Evidence[0].Content) != string(plain.Evidence[0].Content) {
		t.Error("a cache source changed the report of a room that takes none")
	}
}

// An ended verification starts nothing after the unpacking that outlived it.
func TestVerifyStopsWhenCanceledWhileSeeding(t *testing.T) {
	t.Parallel()
	checkout, opts, _ := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	room := &cacheRoom{}
	opts.Rooms = imageRooms(room)
	opts.BuildCache = cacheSource(func(_ context.Context, dir string) (domain.Digest, error) {
		writeCacheEntry(t, dir)
		cancel()
		return warmDigest, nil
	})
	if _, err := Verify(ctx, checkout, opts); !errors.Is(err, context.Canceled) {
		t.Errorf("Verify = %v, want canceled", err)
	}
	if len(room.caches) != 0 {
		t.Errorf("commands ran after the cancel: %q", room.caches)
	}
}

// TestVerifyStampsBuildCacheGolden pins a report with a seeded step, and
// what ParseReport refuses of one.
// An unpacking that never ends costs its bound, and then the command runs
// cold.
func TestSeedingIsBounded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		source := cacheSource(func(ctx context.Context, _ string) (domain.Digest, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		got, err := seedBuildCache(t.Context(), Options{BuildCache: source}, filepath.Join(t.TempDir(), "cache"))
		if err != nil || got != (StepBuildCache{Cold: true}) {
			t.Errorf("seedBuildCache = %+v, %v, want a cold run", got, err)
		}
	})
}

func TestVerifyStampsBuildCacheGolden(t *testing.T) {
	t.Parallel()
	checkout, opts, _ := verifyFixture(
		t,
		map[string]string{"main.go": "package main\n"},
		[]importer.Change{{Path: "main.go", Kind: importer.ChangeAdded, Mode: "100644", Digest: "sha256:bb"}},
	)
	opts.Rooms = imageRooms(&cacheRoom{})
	unpacked := 0
	opts.BuildCache = cacheSource(func(ctx context.Context, dir string) (domain.Digest, error) {
		// The second command's copy is refused, so the report shows both.
		if unpacked++; unpacked == 2 {
			return "", errors.New("content mismatch")
		}
		return warmCache(t)(ctx, dir)
	})
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	raw := res.Evidence[0].Content
	golden.Assert(t, "verify_report_build_cache", raw)
	if _, err := ParseReport(raw); err != nil {
		t.Fatalf("rejected the verifier's own report: %v", err)
	}
	for name, mutate := range map[string]func(*Step){
		"neither":          func(s *Step) { s.BuildCache = &StepBuildCache{} },
		"both":             func(s *Step) { s.BuildCache.Cold = true },
		"malformed digest": func(s *Step) { s.BuildCache.Digest = "sha256:short" },
		"not applicable": func(s *Step) {
			s.NotApplicable = &NotApplicableProof{RuleDigest: zeroDigest, ChangesDigest: zeroDigest}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rep, err := ParseReport(raw)
			if err != nil {
				t.Fatal(err)
			}
			mutate(&rep.Steps[0])
			encoded, err := json.MarshalIndent(rep, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseReport(append(encoded, '\n')); err == nil || !strings.Contains(err.Error(), "build cache") {
				t.Fatalf("ParseReport = %v, want the build cache refused", err)
			}
		})
	}
}

// A failed command still names its cache and still loses its copy.
func TestVerifyRecordsTheCacheOfAFailedCommand(t *testing.T) {
	t.Parallel()
	checkout, opts, _ := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	room := &cacheRoom{fail: true}
	opts.Rooms, opts.BuildCache = imageRooms(room), warmCache(t)
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil || res.Outcome != OutcomeFailed || len(res.Steps) != 1 {
		t.Fatalf("Verify = %+v, %v, want one failed step", res.Steps, err)
	}
	if got := res.Steps[0].BuildCache; got == nil || got.Digest != warmDigest {
		t.Errorf("failed step names cache %+v", got)
	}
	if left, err := os.ReadDir(opts.ScratchParent); err != nil || len(left) != 0 {
		t.Errorf("scratch holds %v, %v", left, err)
	}
}
