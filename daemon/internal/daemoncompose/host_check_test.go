package daemoncompose

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestHostCheckRunsTheTipsRecipeOnCleanTreesOfTheTip(t *testing.T) {
	t.Parallel()
	dir, _ := newComposedRepo(t)
	recipePath := filepath.Join(dir, filepath.FromSlash(verify.DefaultRecipePath))
	if err := os.MkdirAll(filepath.Dir(recipePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recipePath, []byte(composedRecipe), 0o600); err != nil {
		t.Fatal(err)
	}
	runSweepGit(t, dir, "add", "-A")
	runSweepGit(t, dir, "commit", "-q", "-m", "recipe")
	tip := runSweepGit(t, dir, "rev-parse", "HEAD")
	authority := engine.ProjectAuthority{Repo: "acme/widgets", RepositoryID: 42, BaseRef: "main", MovedToCordoned: true}
	var roots []string
	checks := hostChecksServing(t, authority, func(ctx context.Context, check engine.HostCheck) (int, error) {
		want := engine.HostCheck{
			Host: "mini", Repository: "acme/widgets", BaseRef: "main", Tip: tip,
			Commands: check.Commands, RetryEvery: hostCheckRetryInterval,
		}
		got := check
		got.Tree, got.Waiting, got.Ended = nil, nil, nil
		if !reflect.DeepEqual(got, want) || len(check.Commands) != 1 {
			t.Errorf("host check = %+v, want the recipe's one command at the tip", got)
		}
		for range 2 {
			tree, remove, err := check.Tree(ctx)
			if err != nil {
				return 0, err
			}
			roots = append(roots, filepath.Dir(tree))
			if body, err := fs.ReadFile(os.DirFS(tree), "package.json"); err != nil || string(body) != composedPackageJSON {
				t.Errorf("package.json in the tip's tree = %q, %v", body, err)
			}
			if err := os.WriteFile(filepath.Join(tree, "package.json"), []byte("changed"), 0o600); err != nil {
				return 0, err
			}
			if err := remove(); err != nil {
				return 0, err
			}
		}
		return 1, nil
	})
	checks.tips.observeTip = func(_ context.Context, repo, branch string) (string, error) {
		if repo != "acme/widgets" || branch != "main" {
			t.Errorf("observed %s %s, want acme/widgets main", repo, branch)
		}
		return tip, nil
	}
	checks.tips.fetchTip = func(_ context.Context, _, _, _, into string) (int64, error) {
		roots = append(roots, filepath.Dir(into))
		_, err := composedGit(filepath.Dir(into), "clone", "--quiet", "--no-checkout", dir, into)
		return 42, err
	}
	var told HostCheckTip
	tally, err := checks.Run(t.Context(), HostCheckRequest{Host: "mini"}, HostCheckReport{
		Tip: func(tip HostCheckTip) { told = tip },
	})
	if err != nil || tally != (HostCheckTally{Commands: 1, Failed: 1}) {
		t.Fatalf("Run = %+v, %v; want 1 of 1 failed", tally, err)
	}
	if want := (HostCheckTip{
		Project: "widgets", Repository: "acme/widgets", BaseRef: "main", SHA: tip,
		Recipe: verify.RecipeDigest([]byte(composedRecipe)), Commands: 1,
	}); told != want {
		t.Fatalf("tip = %+v, want %+v", told, want)
	}
	for _, root := range roots {
		if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("scratch %s after the host check: %v, want it gone", root, err)
		}
	}
}

func hostChecksServing(
	t *testing.T, authority engine.ProjectAuthority, run func(context.Context, engine.HostCheck) (int, error),
) *HostChecks {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	checks := newHostChecks(t.Context(), st,
		func(_ context.Context, _ *store.ReadTx, project domain.ProjectID) (engine.ProjectAuthority, error) {
			authority.ProjectID = project
			return authority, nil
		}, tipRecipeReader{
			observeTip: func(context.Context, string, string) (string, error) { return "", errors.New("no tip") },
		}, run)
	checks.serving(func() []domain.ProjectID { return []domain.ProjectID{"widgets"} })
	return checks
}

func TestHostCheckRefusesAProjectItCannotCheck(t *testing.T) {
	t.Parallel()
	moved := engine.ProjectAuthority{Repo: "acme/widgets", RepositoryID: 42, BaseRef: "main", MovedToCordoned: true}
	for _, tc := range []struct {
		name      string
		authority engine.ProjectAuthority
		served    []domain.ProjectID
		project   domain.ProjectID
		fetched   int64
		want      string
	}{
		{name: "none served", authority: moved, want: "serves no project"},
		{
			name: "several served and none named", authority: moved,
			served: []domain.ProjectID{"gadgets", "widgets"}, want: "-project is required: gadgets, widgets",
		},
		{
			name: "unknown project", authority: moved, served: []domain.ProjectID{"widgets"}, project: "gizmos",
			want: `project "gizmos" isn't one this daemon serves: widgets`,
		},
		{
			name: "verifies in the ward", authority: engine.ProjectAuthority{Repo: "acme/widgets"},
			served: []domain.ProjectID{"widgets"}, want: "doesn't verify its candidates as cordoned checks",
		},
		{
			name: "another repository answers", authority: moved, served: []domain.ProjectID{"widgets"}, fetched: 7,
			want: "carries repository id 7",
		},
		{
			name: "unreadable tip", authority: moved, served: []domain.ProjectID{"widgets"}, want: "no tip",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checks := hostChecksServing(t, tc.authority, func(context.Context, engine.HostCheck) (int, error) {
				t.Error("a refused host check ran")
				return 0, nil
			})
			checks.serving(func() []domain.ProjectID { return tc.served })
			if tc.fetched != 0 {
				checks.tips.observeTip = func(context.Context, string, string) (string, error) { return strings.Repeat("1", 40), nil }
				checks.tips.fetchTip = func(context.Context, string, string, string, string) (int64, error) { return tc.fetched, nil }
			}
			_, err := checks.Run(t.Context(), HostCheckRequest{Host: "mini", Project: tc.project}, HostCheckReport{
				Tip: func(HostCheckTip) { t.Error("a refused host check named a tip") },
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Run = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

func TestClosingHostChecksCancelsAndWaitsForARunningOne(t *testing.T) {
	t.Parallel()
	checks := hostChecksServing(t, engine.ProjectAuthority{}, nil)
	ctx, done, err := checks.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	released := false
	go func() {
		<-ctx.Done()
		released = true
		done()
	}()
	if err := checks.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !released {
		t.Fatal("Close returned before the running host check gave its place back")
	}
	if _, _, err := checks.Begin(t.Context()); err == nil {
		t.Fatal("a closed daemon began a host check")
	}
}
