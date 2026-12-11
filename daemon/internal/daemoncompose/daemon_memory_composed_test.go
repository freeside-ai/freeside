package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const taskLaunch domain.InvocationID = "inv-task-launch"

func fillMemory(t *testing.T, st *store.Store, project domain.Project, budgetMiB int) {
	t.Helper()
	ctx := t.Context()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RegisterProject(ctx, project); err != nil {
			return err
		}
		task, err := tx.GetOrCreateTask(ctx, project.ID, domain.SpecificationSource{
			Kind: domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{
				Repo: project.Repo, RepositoryID: project.RepositoryID, IssueNumber: 1,
			},
		})
		if err != nil {
			return err
		}
		run := domain.Run{
			ID: "run-task-launch", ProjectID: project.ID, TaskID: task.ID,
			SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{},
		}
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.RequireMachineCapacity(ctx, budgetMiB, domain.LaunchReservation{
			InvocationID: taskLaunch, RunID: run.ID, Kind: domain.ReservationVerification, MemoryMiB: budgetMiB,
		}, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
}

func freeMemory(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.ReleaseVerificationReservation(t.Context(), taskLaunch, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
}

func requireWaiting(t *testing.T, done <-chan error) {
	t.Helper()
	time.Sleep(10 * time.Minute)
	synctest.Wait()
	select {
	case err := <-done:
		t.Fatalf("returned %v while a task launch holds the whole budget, want it waiting", err)
	default:
	}
}

func requireNoDaemonReservation(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		open, err := tx.ListOpenDaemonReservations(t.Context())
		if err == nil && len(open) != 0 {
			t.Errorf("open daemon reservations = %+v, want the finished work's released", open)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestComposedScheduledProofPassWaitsForMemory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		budgetMiB := proofPassSize.MemoryMiB * proofPassVMs
		runner, _ := newWorkRunner(t, budgetMiB)
		image := domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64))
		var ran []domain.InvocationID
		prove := func(ctx context.Context, _ domain.ImageRef, wait bool) error {
			return runner.run(ctx, domain.RestartBlockerProofPass, passWork("pass"), wait,
				func(ctx context.Context) error {
					id, _ := ward.LaunchReservationFrom(ctx)
					ran = append(ran, id)
					return nil
				})
		}
		f := newConformanceFollower(followerConfig{
			Ledger: newFakeWard(image), Prove: followerProve(prove),
			Start: image, Now: time.Now, Logger: slog.New(slog.DiscardHandler),
		})
		fillMemory(t, runner.store, domain.Project{ID: "project", Repo: "owner/project", RepositoryID: 42}, budgetMiB)
		done := make(chan error, 1)
		go func() { done <- f.runScheduled(t.Context()) }()
		requireWaiting(t, done)
		if len(ran) != 0 {
			t.Fatalf("the pass ran under %q while a task launch holds the whole budget", ran)
		}
		freeMemory(t, runner.store)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ran, []domain.InvocationID{"pass"}) {
			t.Fatalf("passes ran under %q, want one under its own reservation", ran)
		}
		requireNoDaemonReservation(t, runner.store)
	})
}

const (
	composedRecipe      = `{"commands":[["npm","test"]],"capture":"none"}`
	composedPackageJSON = `{"name":"app"}`
	composedPackageLock = `{"lockfileVersion":3,"packages":{"":{"name":"app"}}}`
)

func composedGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: fixed test git arguments
	cmd.Env = append(gitenv.Scrubbed(),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.test",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func newComposedRepo(t *testing.T) (dir, tipSHA string) {
	t.Helper()
	git := func(args ...string) string {
		t.Helper()
		out, err := composedGit(dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	dir = t.TempDir()
	git("init", "-q", "-b", "main", "--object-format=sha1")
	for path, content := range map[string]string{
		"package.json": composedPackageJSON, "package-lock.json": composedPackageLock,
	} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	return dir, git("rev-parse", "HEAD")
}

func composedImage(project domain.Project, commitSHA string, preparation domain.Digest) (domain.ProjectImage, error) {
	digest := contentaddr.Sum([]byte(preparation))
	return domain.NewProjectImage(domain.ProjectImageInput{
		Repository: project.Repo, RepositoryID: project.RepositoryID, CommitSHA: commitSHA,
		RecipeDigest:       verify.RecipeDigest([]byte(composedRecipe)),
		PreparationCommand: []string{projectimage.PreparationPath},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef(project.Repo + "@" + string(digest)),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: contentaddr.Hex(contentaddr.Sum([]byte(composedPackageJSON))),
			PackageLockSHA256: contentaddr.Hex(contentaddr.Sum([]byte(composedPackageLock))),
			PreparationDigest: preparation,
		},
	})
}

type composedBuilder struct {
	store   *store.Store
	project domain.Project
	under   []domain.InvocationID
}

func (b *composedBuilder) Build(ctx context.Context, request projectimage.Request) (domain.ProjectImage, error) {
	id, _ := ward.LaunchReservationFrom(ctx)
	b.under = append(b.under, id)
	image, err := composedImage(b.project, request.CommitSHA, projectimage.PreparationDigest())
	if err != nil {
		return domain.ProjectImage{}, err
	}
	return image, b.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordProjectImage(ctx, image)
	})
}

type composedRoom struct{}

func (composedRoom) Run(context.Context, string, []string) (verify.StepResult, error) {
	return verify.StepResult{}, errors.New("the recipe-read room runs nothing")
}

func (composedRoom) ReadRecipe(context.Context) ([]byte, error) { return []byte(composedRecipe), nil }

func TestComposedImageUpkeepWaitsForMemory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	project := domain.Project{ID: "project", Repo: "owner/project", RepositoryID: 42}
	repo, tipSHA := newComposedRepo(t)
	containerBin := filepath.Join(root, "container")
	execfixture.Write(t, containerBin, []byte("#!/bin/sh\nexit 1\n"), 0o700)
	synctest.Test(t, func(t *testing.T) {
		claude := ClaudeDriverConfig{
			OperatingMode: domain.ModeUnattended, SeedRoot: filepath.Join(root, "seed"), ContainerBin: containerBin,
			Rebuild: projectimage.BuildInputs{BaseBuildRef: "freeside-agent-claude:local"},
		}.serving([]ServedProject{{
			ProjectID: project.ID, Repo: project.Repo, RepositoryID: project.RepositoryID, BaseRef: "main",
		}})
		memory := &engine.DaemonMemory{
			Store: st, Bound: runnerio.LaunchBound{RuntimeVersion: runnerio.RuntimeNone}, Now: time.Now,
		}
		rebuild, err := newProjectImageRebuild(claude, dbPath, st, memory)
		if err != nil {
			t.Fatal(err)
		}
		builder := &composedBuilder{store: st, project: project}
		rebuild.Builder = builder
		wiring := &ClaudeComposition{
			observeRepositoryTip: func(_ context.Context, _, branch string) (string, error) {
				return composedGit(repo, "rev-parse", branch)
			},
			fetchTip: func(_ context.Context, _, _, tipSHA, dir string) (int64, error) {
				if _, err := composedGit(root, "clone", "-q", "--no-hardlinks", repo, dir); err != nil {
					return 0, err
				}
				_, err := composedGit(dir, "checkout", "-q", "--detach", tipSHA)
				return project.RepositoryID, err
			},
		}
		startup := ClaudeStartupConfig{Claude: &claude, Now: time.Now}
		loops, err := servedLoops(t.Context(), st, startup, wiring, nil)
		if err != nil {
			t.Fatal(err)
		}
		var doctorLock sync.Mutex
		upkeeps, err := composeImageUpkeeps(st, signet.NewService(st), nil, startup, wiring, rebuild, loops, &doctorLock)
		if err != nil || len(upkeeps) != 1 {
			t.Fatalf("upkeeps = %+v, %v; want the served repository's", upkeeps, err)
		}
		upkeep := upkeeps[0].upkeep
		upkeep.Running = engine.NewRunningWork()
		upkeep.NewRoom = func(domain.ProjectImage, runnerio.ContainerSize) (engine.ProductionVerificationRoom, error) {
			return composedRoom{}, nil
		}

		size, err := engine.BuildReservationSize(upkeep.Policy.Keys)
		if err != nil {
			t.Fatal(err)
		}
		memory.Bound.BudgetMiB = size.MemoryMiB
		fillMemory(t, st, project, memory.Bound.BudgetMiB)
		stale, err := composedImage(project, tipSHA, domain.Digest("sha256:"+strings.Repeat("6", 64)))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			if err := tx.RecordProjectImage(t.Context(), stale); err != nil {
				return err
			}
			return tx.AdvanceAdmittedImagePointer(t.Context(), domain.AdmittedImagePointer{
				RepositoryID: project.RepositoryID, Repository: project.Repo, Harness: domain.HarnessClientClaudeCode,
				ImageID: stale.ID, ImageRef: stale.ImageRef, AdvancedAt: time.Now().UTC(),
			})
		}); err != nil {
			t.Fatal(err)
		}

		done := make(chan error, 1)
		go func() { done <- upkeep.RunAll(t.Context()) }()
		requireWaiting(t, done)
		if len(builder.under) != 0 {
			t.Fatalf("a build ran under %q while a task launch holds the whole budget", builder.under)
		}
		freeMemory(t, st)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if len(builder.under) != 1 || !strings.HasPrefix(string(builder.under[0]), "image-build-") {
			t.Fatalf("builds ran under %q, want one under an image-build reservation", builder.under)
		}
		requireNoDaemonReservation(t, st)
	})
}
