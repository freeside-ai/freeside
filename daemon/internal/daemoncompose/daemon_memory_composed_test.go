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
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// taskLaunch is the invocation of the task launch that fills the memory
// budget (fillMemory).
const taskLaunch domain.InvocationID = "inv-task-launch"

// fillMemory gives a task launch of project the whole budget, so the daemon's
// own work finds no memory free until freeMemory.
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

// freeMemory ends the task launch's reservation.
func freeMemory(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.ReleaseVerificationReservation(t.Context(), taskLaunch, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
}

// requireWaiting lets the fake clock run long past the memory wait's poll and
// fails if the work that reports on done returned meanwhile.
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

// requireNoDaemonReservation fails if the daemon's own finished work kept its
// reservation.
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

// TestComposedScheduledProofPassWaitsForMemory: the Prove the daemon composes
// for its follower asks the work runner to wait, so a scheduled proof pass
// that finds the budget full runs nothing and is not refused, then runs under
// its own reservation once the task launch's memory frees. The prove stand-in
// hands its wait to the work runner as runClaudeConformance does.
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

// The composed upkeep's repository, and the manifests and recipe its image
// was built with.
const (
	composedRecipe      = `{"commands":[["npm","test"]],"capture":"none"}`
	composedPackageJSON = `{"name":"app"}`
	composedPackageLock = `{"lockfileVersion":3,"packages":{"":{"name":"app"}}}`
)

// composedGit runs git in dir and returns its trimmed output. It returns its
// failure, because the upkeep calls it off the test's goroutine.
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

// newComposedRepo makes the repository the composed upkeep keeps an image of
// and returns it and the tip of its main branch.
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

// composedImage is the project image of commitSHA prepared by preparation.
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

// composedBuilder stands for the builder newProjectImageRebuild composes,
// which needs the container runtime. It records the image it is asked for,
// and the reservation each build runs under.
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

// composedRoom stands for the container room an upkeep reads its image's
// recipe through.
type composedRoom struct{}

func (composedRoom) Run(context.Context, string, []string) (verify.StepResult, error) {
	return verify.StepResult{}, errors.New("the recipe-read room runs nothing")
}

func (composedRoom) ReadRecipe(context.Context) ([]byte, error) { return []byte(composedRecipe), nil }

// TestComposedImageUpkeepWaitsForMemory: an image upkeep composed as the
// daemon composes it takes its build's memory from the daemon's budget, so
// with the budget full its build doesn't start, and it builds under its own
// reservation once the task launch's memory frees. The rebuild's memory is the
// one newProjectImageRebuild passes on. The tip read, the fetch, the builder,
// and the recipe room are stand-ins, and the builder's builds no agent base.
func TestComposedImageUpkeepWaitsForMemory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	project := domain.Project{ID: "project", Repo: "owner/project", RepositoryID: 42}
	repo, tipSHA := newComposedRepo(t)
	// projectimage.New only resolves the runtime's path; nothing runs it.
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
			Store: st, Bound: ward.LaunchBound{RuntimeVersion: ward.RuntimeNone}, Now: time.Now,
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
		upkeep.NewRoom = func(domain.ProjectImage, ward.ContainerSize) (engine.ProductionVerificationRoom, error) {
			return composedRoom{}, nil
		}

		// The budget fits one build and nothing beside it.
		size, err := engine.BuildReservationSize(upkeep.Policy.Keys)
		if err != nil {
			t.Fatal(err)
		}
		memory.Bound.BudgetMiB = size.MemoryMiB
		fillMemory(t, st, project, memory.Bound.BudgetMiB)
		// An earlier daemon build prepared the admitted image, so upkeep
		// rebuilds it at the tip it already stands at.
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
