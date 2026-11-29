package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func rebuildTestImage(t *testing.T, edit func(*domain.ProjectImageInput)) domain.ProjectImage {
	t.Helper()
	input := domain.ProjectImageInput{
		Repository: "owner/repo", RepositoryID: 42, CommitSHA: strings.Repeat("a", 40),
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("1", 64)),
		PreparationCommand: []string{projectimage.PreparationPath},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64)),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: strings.Repeat("2", 64), PackageLockSHA256: strings.Repeat("3", 64),
			PreparationDigest: projectimage.PreparationDigest(),
		},
	}
	if edit != nil {
		edit(&input)
	}
	image, err := domain.NewProjectImage(input)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

// The record a rebuild binds a run to is decoded state. Whatever names it, an
// image verifies a candidate only when it keeps everything the admitted image
// binds and bakes the manifests the verified commit holds, with the running
// binary's preparation. That holds at the image's own build commit too, which
// is where every rebuilt image is asked.
func TestRebuiltImageServesOnlyWhatTheAdmittedImageBinds(t *testing.T) {
	t.Parallel()
	admitted := rebuildTestImage(t, nil)
	head := domain.ProjectImageBaseInputs{
		CommitSHA:         strings.Repeat("b", 40),
		PackageJSONSHA256: strings.Repeat("4", 64), PackageLockSHA256: strings.Repeat("5", 64),
	}
	for where, builtAt := range map[string]string{
		"built at the verified commit": head.CommitSHA,
		// The environment is what an image serves, not the commit.
		"built at another commit with the same manifests": strings.Repeat("e", 40),
	} {
		rebuilt := func(edit func(*domain.ProjectImageInput)) domain.ProjectImage {
			return rebuildTestImage(t, func(input *domain.ProjectImageInput) {
				input.CommitSHA = builtAt
				input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("f", 64))
				input.Environment = &domain.ProjectImageEnvironment{
					PackageJSONSHA256: head.PackageJSONSHA256, PackageLockSHA256: head.PackageLockSHA256,
					PreparationDigest: projectimage.PreparationDigest(),
				}
				if edit != nil {
					edit(input)
				}
			})
		}
		refused := map[string]domain.ProjectImage{
			"the admitted image itself": admitted,
			"another repository": rebuilt(func(input *domain.ProjectImageInput) {
				input.Repository = "owner/other"
			}),
			"another repository id": rebuilt(func(input *domain.ProjectImageInput) { input.RepositoryID = 43 }),
			"another recipe": rebuilt(func(input *domain.ProjectImageInput) {
				input.RecipeDigest = domain.Digest("sha256:" + strings.Repeat("9", 64))
			}),
			"another base image": rebuilt(func(input *domain.ProjectImageInput) {
				input.BaseImageRef = domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("8", 64))
			}),
			// The room runs the preparation command first, as the workspace's
			// owner: only the fixed helper the builder bakes is ever run.
			"another preparation command": rebuilt(func(input *domain.ProjectImageInput) {
				input.PreparationCommand = []string{"/bin/sh", "-c", "true"}
			}),
			"other manifests": rebuilt(func(input *domain.ProjectImageInput) {
				input.Environment.PackageLockSHA256 = strings.Repeat("7", 64)
			}),
			// What a daemon upgrade leaves behind: an image an earlier binary
			// built with other toolchain and preparation sources.
			"another preparation helper": rebuilt(func(input *domain.ProjectImageInput) {
				input.Environment.PreparationDigest = domain.Digest("sha256:" + strings.Repeat("6", 64))
			}),
			"no recorded environment": rebuilt(func(input *domain.ProjectImageInput) { input.Environment = nil }),
			"a tampered record": func() domain.ProjectImage {
				image := rebuilt(nil)
				image.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("0", 64))
				return image
			}(),
		}
		t.Run(where, func(t *testing.T) {
			t.Parallel()
			if err := rebuiltImageServes(rebuilt(nil), admitted, head, projectimage.PreparationDigest()); err != nil {
				t.Fatalf("an image baking the head's manifests was refused: %v", err)
			}
			for name, image := range refused {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					if err := rebuiltImageServes(image, admitted, head, projectimage.PreparationDigest()); err == nil {
						t.Fatal("the image was accepted")
					}
				})
			}
		})
	}
	unsupported := head
	unsupported.UnsupportedInputs = []string{".npmrc"}
	elsewhere := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.CommitSHA = strings.Repeat("e", 40)
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("f", 64))
		input.Environment = &domain.ProjectImageEnvironment{
			PackageJSONSHA256: head.PackageJSONSHA256, PackageLockSHA256: head.PackageLockSHA256,
			PreparationDigest: projectimage.PreparationDigest(),
		}
	})
	if err := rebuiltImageServes(elsewhere, admitted, unsupported, projectimage.PreparationDigest()); !errors.Is(err, domain.ErrProjectImageIncompatible) {
		t.Fatalf("a head with installation configuration = %v, want incompatible", err)
	}
}

func goRebuildEnvironment(moduleDir string) *domain.ProjectImageEnvironment {
	return &domain.ProjectImageEnvironment{
		Toolchain: domain.ProjectToolchainGo, GoModuleDir: moduleDir,
		GoModSHA256: strings.Repeat("4", 64), GoSumSHA256: strings.Repeat("5", 64),
		PreparationDigest: projectimage.PreparationDigest(),
	}
}

// A Go image is held to its module's manifests and module directory, the
// way an npm image is held to its root manifests.
func TestRebuiltGoImageServesOnlyItsModuleManifests(t *testing.T) {
	t.Parallel()
	admitted := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.Environment = goRebuildEnvironment("daemon")
		input.Environment.GoSumSHA256 = strings.Repeat("3", 64)
	})
	head := domain.ProjectImageBaseInputs{
		CommitSHA:   strings.Repeat("b", 40),
		GoModSHA256: strings.Repeat("4", 64), GoSumSHA256: strings.Repeat("5", 64),
	}
	rebuilt := func(edit func(*domain.ProjectImageEnvironment)) domain.ProjectImage {
		return rebuildTestImage(t, func(input *domain.ProjectImageInput) {
			input.CommitSHA = head.CommitSHA
			input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("f", 64))
			input.Environment = goRebuildEnvironment("daemon")
			if edit != nil {
				edit(input.Environment)
			}
		})
	}
	if err := rebuiltImageServes(rebuilt(nil), admitted, head, projectimage.PreparationDigest()); err != nil {
		t.Fatalf("a Go image baking the head's module manifests was refused: %v", err)
	}
	for name, edit := range map[string]func(*domain.ProjectImageEnvironment){
		"another go.sum":           func(e *domain.ProjectImageEnvironment) { e.GoSumSHA256 = strings.Repeat("7", 64) },
		"another module directory": func(e *domain.ProjectImageEnvironment) { e.GoModuleDir = "tools" },
	} {
		if err := rebuiltImageServes(rebuilt(edit), admitted, head, projectimage.PreparationDigest()); !errors.Is(
			err, domain.ErrProjectImageIncompatible) {
			t.Errorf("%s: err = %v, want ErrProjectImageIncompatible", name, err)
		}
	}
}

func swiftRebuildEnvironment(packageDir string) *domain.ProjectImageEnvironment {
	return &domain.ProjectImageEnvironment{
		Toolchain: domain.ProjectToolchainSwift, SwiftPackageDir: packageDir,
		PackageSwiftSHA256: strings.Repeat("4", 64), PackageResolvedSHA256: strings.Repeat("5", 64),
		PreparationDigest: projectimage.PreparationDigest(),
	}
}

// A Swift image is held to its package's manifests and package directory,
// the way a Go image is held to its module's.
func TestRebuiltSwiftImageServesOnlyItsPackageManifests(t *testing.T) {
	t.Parallel()
	admitted := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.Environment = swiftRebuildEnvironment("app")
		input.Environment.PackageResolvedSHA256 = strings.Repeat("3", 64)
	})
	head := domain.ProjectImageBaseInputs{
		CommitSHA:          strings.Repeat("b", 40),
		PackageSwiftSHA256: strings.Repeat("4", 64), PackageResolvedSHA256: strings.Repeat("5", 64),
	}
	rebuilt := func(edit func(*domain.ProjectImageEnvironment)) domain.ProjectImage {
		return rebuildTestImage(t, func(input *domain.ProjectImageInput) {
			input.CommitSHA = head.CommitSHA
			input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("f", 64))
			input.Environment = swiftRebuildEnvironment("app")
			if edit != nil {
				edit(input.Environment)
			}
		})
	}
	if err := rebuiltImageServes(rebuilt(nil), admitted, head, projectimage.PreparationDigest()); err != nil {
		t.Fatalf("a Swift image baking the head's package manifests was refused: %v", err)
	}
	for name, edit := range map[string]func(*domain.ProjectImageEnvironment){
		"another Package.resolved":  func(e *domain.ProjectImageEnvironment) { e.PackageResolvedSHA256 = strings.Repeat("7", 64) },
		"another package directory": func(e *domain.ProjectImageEnvironment) { e.SwiftPackageDir = "tools" },
	} {
		if err := rebuiltImageServes(rebuilt(edit), admitted, head, projectimage.PreparationDigest()); !errors.Is(
			err, domain.ErrProjectImageIncompatible) {
			t.Errorf("%s: err = %v, want ErrProjectImageIncompatible", name, err)
		}
	}
}

// Every clause a person can be shown has its own sentence; none falls through
// to the fallback an invalid clause gets.
func TestRebuildRefusalMeaningCoversEveryClause(t *testing.T) {
	t.Parallel()
	fallback := rebuildRefusalMeaning("")
	seen := map[string]projectimage.RebuildRefusal{}
	for _, clause := range projectimage.AllRebuildRefusals {
		meaning := rebuildRefusalMeaning(clause)
		if meaning == fallback {
			t.Errorf("clause %s has no meaning of its own", clause)
		}
		if other, duplicate := seen[meaning]; duplicate {
			t.Errorf("clauses %s and %s share a meaning", clause, other)
		}
		seen[meaning] = clause
		account := rebuildRefusal{clause: clause, detail: "the detail"}.account()
		if !strings.HasPrefix(account, string(clause)+". "+meaning) || !strings.Contains(account, "the detail") {
			t.Errorf("account of %s = %q", clause, account)
		}
	}
}

// stallingImageBuilder is a build that ends only when its context does, as a
// proof running a candidate's hanging test would, or that fails at once.
type stallingImageBuilder struct {
	fail error
}

func (b stallingImageBuilder) Build(ctx context.Context, _ projectimage.Request) (domain.ProjectImage, error) {
	if b.fail != nil {
		return domain.ProjectImage{}, b.fail
	}
	<-ctx.Done()
	// What the real builder reports when a proof command is killed.
	return domain.ProjectImage{}, errors.Join(projectimage.ErrProofFailed, ctx.Err())
}

func TestProjectImageRebuildBoundsOneBuild(t *testing.T) {
	t.Parallel()
	t.Run("the bound ends a build that does not finish", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rebuild := &ProjectImageRebuild{Builder: stallingImageBuilder{}}
			started := time.Now()
			_, timedOut, err := rebuild.build(t.Context(), projectimage.Request{}, nil)
			if !timedOut || err == nil || !strings.Contains(err.Error(), "1h0m0s") {
				t.Fatalf("timedOut = %t, err = %v; want the default bound's verdict", timedOut, err)
			}
			if waited := time.Since(started); waited != defaultProjectImageRebuildTimeout {
				t.Fatalf("build ended after %s, want %s", waited, defaultProjectImageRebuildTimeout)
			}
		})
	})
	t.Run("a configured bound replaces the default", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rebuild := &ProjectImageRebuild{Builder: stallingImageBuilder{}, Timeout: time.Minute}
			started := time.Now()
			if _, timedOut, _ := rebuild.build(t.Context(), projectimage.Request{}, nil); !timedOut ||
				time.Since(started) != time.Minute {
				t.Fatalf("timedOut = %t after %s, want the bound at one minute", timedOut, time.Since(started))
			}
		})
	})
	// A cancelled pass kills a running proof too. The proof failure the
	// builder then reports says nothing about the candidate.
	t.Run("a cancelled pass is not a verdict", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(time.Second, cancel)
			rebuild := &ProjectImageRebuild{Builder: stallingImageBuilder{}}
			_, timedOut, err := rebuild.build(ctx, projectimage.Request{}, nil)
			if timedOut || !errors.Is(err, context.Canceled) || errors.Is(err, projectimage.ErrProofFailed) {
				t.Fatalf("timedOut = %t, err = %v; want the pass's cancellation alone", timedOut, err)
			}
		})
	})
	t.Run("a build's own failure passes through", func(t *testing.T) {
		t.Parallel()
		for _, fault := range []error{projectimage.ErrProofFailed, errors.New("registry unreachable")} {
			rebuild := &ProjectImageRebuild{Builder: stallingImageBuilder{fail: fault}}
			if _, timedOut, err := rebuild.build(t.Context(), projectimage.Request{}, nil); timedOut || !errors.Is(err, fault) {
				t.Fatalf("timedOut = %t, err = %v; want %v", timedOut, err, fault)
			}
		}
	})
}

// TestBuildBoundLeavesOutATurnWait: a wait for the builder VM's turn pauses
// the bound, so a build that waited behind another's longer than the bound
// still gets its whole bound for its own work, and a pause after the bound
// fired leaves it fired.
func TestBuildBoundLeavesOutATurnWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		bound := startBuildBound(time.Minute, cancel)
		defer bound.stop()
		time.Sleep(30 * time.Second)
		resume, err := bound.pause()
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Hour)
		resume()
		time.Sleep(29 * time.Second)
		if ctx.Err() != nil {
			t.Fatalf("the bound fired after 59s of work: %v", context.Cause(ctx))
		}
		time.Sleep(2 * time.Second)
		if !errors.Is(context.Cause(ctx), errBuildBoundExceeded) {
			t.Fatalf("cause after 61s of work = %v, want the bound", context.Cause(ctx))
		}
		resume, _ = bound.pause()
		resume()
		if !errors.Is(context.Cause(ctx), errBuildBoundExceeded) {
			t.Fatalf("cause after a late pause = %v, want the bound", context.Cause(ctx))
		}
	})
}

func TestRebuiltImageKeepsAdmittedNeedsNoHead(t *testing.T) {
	t.Parallel()
	admitted := rebuildTestImage(t, nil)
	rebuilt := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("e", 64))
	})
	if err := rebuiltImageKeepsAdmitted(rebuilt, admitted); err != nil {
		t.Fatalf("an image that keeps what the admitted one binds: %v", err)
	}
	other := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("e", 64))
		input.RecipeDigest = domain.Digest("sha256:" + strings.Repeat("9", 64))
	})
	// An image that installs another toolchain's inputs prepares another
	// workspace, whatever else it keeps.
	goImage := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("e", 64))
		input.Environment = goRebuildEnvironment("daemon")
	})
	for name, image := range map[string]domain.ProjectImage{
		"the admitted image": admitted, "another recipe": other, "another input layout": goImage,
	} {
		if err := rebuiltImageKeepsAdmitted(image, admitted); !errors.Is(err, domain.ErrProjectImageIncompatible) {
			t.Fatalf("%s: err = %v, want ErrProjectImageIncompatible", name, err)
		}
	}
}

func TestProjectImageRebuildRunBuild(t *testing.T) {
	t.Parallel()
	t.Run("recovers left builds, gates concurrent builds, reserves memory, and counts image_build", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const budget = 16384
			memory := newDaemonMemory(t, budget)
			st := memory.Store
			// Seed a left build reservation from a prior process so RunBuild must
			// recover it under the build gate before reserving its own.
			leftID := domain.InvocationID("image-build-left")
			leftRes, ok, err := memory.Bound.DaemonReservation(leftID, domain.ReservationImageBuild, projectimage.BuilderSize, 1)
			if err != nil || !ok {
				t.Fatalf("DaemonReservation = %+v, %t, %v", leftRes, ok, err)
			}
			if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
				return tx.RequireMachineCapacity(t.Context(), budget, leftRes,
					time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC))
			}); err != nil {
				t.Fatal(err)
			}
			var recovered []domain.InvocationID
			rebuild := &ProjectImageRebuild{
				BuildLimit: 1,
				Memory:     memory,
				RecoverBuild: func(_ context.Context, id domain.InvocationID) error {
					recovered = append(recovered, id)
					return nil
				},
			}
			running := NewRunningWork()
			wantImage := rebuildTestImage(t, nil)

			inBuild := make(chan struct{})
			releaseFirst := make(chan struct{})
			firstDone := make(chan error, 1)
			go func() {
				got, err := rebuild.RunBuild(t.Context(), st, running, func(buildCtx context.Context) (domain.ProjectImage, error) {
					resID, ok := ward.LaunchReservationFrom(buildCtx)
					if !ok {
						t.Error("build context carries no launch reservation")
					}
					if got := running.Counts()[domain.RestartBlockerImageBuild]; got != 1 {
						t.Errorf("image_build running count = %d, want 1", got)
					}
					open := storedOpen(t, memory)
					if len(open) != 1 || open[0].InvocationID != resID || open[0].Kind != domain.ReservationImageBuild {
						t.Errorf("open daemon reservations during build = %+v, want [%s image_build]", open, resID)
					}
					close(inBuild)
					<-releaseFirst
					return wantImage, nil
				})
				if err == nil && got.ID != wantImage.ID {
					t.Errorf("RunBuild image ID = %s, want %s", got.ID, wantImage.ID)
				}
				firstDone <- err
			}()
			<-inBuild
			if len(recovered) != 1 || recovered[0] != leftID {
				t.Fatalf("recovered left builds = %v, want [%s]", recovered, leftID)
			}

			// A second build waits for the single build slot while the first runs.
			secondStarted := make(chan struct{})
			secondDone := make(chan error, 1)
			go func() {
				_, err := rebuild.RunBuild(t.Context(), st, running, func(context.Context) (domain.ProjectImage, error) {
					close(secondStarted)
					return wantImage, nil
				})
				secondDone <- err
			}()
			synctest.Wait()
			select {
			case <-secondStarted:
				t.Fatal("second build entered build function while the first held the single build slot")
			default:
			}
			if rebuild.gate.tryAcquire(1) {
				rebuild.gate.release()
				t.Fatal("build gate was free while first build ran")
			}

			close(releaseFirst)
			if err := <-firstDone; err != nil {
				t.Fatalf("first RunBuild: %v", err)
			}
			if err := <-secondDone; err != nil {
				t.Fatalf("second RunBuild: %v", err)
			}
			select {
			case <-secondStarted:
			default:
				t.Fatal("second build did not run after first released the slot")
			}
			if counts := running.Counts(); len(counts) != 0 {
				t.Fatalf("running counts after builds = %v, want empty", counts)
			}
			if open := storedOpen(t, memory); len(open) != 0 {
				t.Fatalf("open reservations after builds = %+v, want none", open)
			}
		})
	})

	t.Run("waits for memory without holding a gate slot", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			buildSize, err := BuildReservationSize(nil)
			if err != nil {
				t.Fatal(err)
			}
			budget := buildSize.MemoryMiB * 2
			memory := newDaemonMemory(t, budget)
			holder, err := memory.TryReserve(t.Context(), daemonWork("holder", buildSize.MemoryMiB+1024))
			if err != nil {
				t.Fatal(err)
			}
			rebuild := &ProjectImageRebuild{BuildLimit: 1, Memory: memory}
			running := NewRunningWork()
			wantImage := rebuildTestImage(t, nil)

			started := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				_, err := rebuild.RunBuild(t.Context(), memory.Store, running, func(context.Context) (domain.ProjectImage, error) {
					close(started)
					return wantImage, nil
				})
				done <- err
			}()
			synctest.Wait()

			select {
			case <-started:
				t.Fatal("RunBuild entered build function while memory budget was held")
			default:
			}
			if !rebuild.gate.tryAcquire(1) {
				t.Fatal("build gate is held while RunBuild waits for memory")
			}
			rebuild.gate.release()

			if err := holder.Release(t.Context(), nil); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("RunBuild after memory released: %v", err)
			}
			select {
			case <-started:
			default:
				t.Fatal("RunBuild did not run after memory was released")
			}
		})
	})

	t.Run("keeps memory reservation on unproven container absence", func(t *testing.T) {
		t.Parallel()
		memory := newDaemonMemory(t, 16384)
		rebuild := &ProjectImageRebuild{BuildLimit: 1, Memory: memory}
		running := NewRunningWork()
		var heldID domain.InvocationID
		_, err := rebuild.RunBuild(t.Context(), memory.Store, running, func(buildCtx context.Context) (domain.ProjectImage, error) {
			heldID, _ = ward.LaunchReservationFrom(buildCtx)
			return domain.ProjectImage{}, errors.Join(errors.New("build failed"), projectimage.ErrContainerAbsenceUnproven)
		})
		if !errors.Is(err, projectimage.ErrContainerAbsenceUnproven) {
			t.Fatalf("RunBuild err = %v, want ErrContainerAbsenceUnproven", err)
		}
		open := storedOpen(t, memory)
		if len(open) != 1 || open[0].InvocationID != heldID {
			t.Fatalf("open reservations after unproven failure = %+v, want [%s]", open, heldID)
		}
		if counts := running.Counts(); len(counts) != 0 {
			t.Fatalf("running counts after failed build = %v, want empty", counts)
		}
	})

	t.Run("refuses while paused without running build or keeping reservation", func(t *testing.T) {
		t.Parallel()
		memory := newDaemonMemory(t, 16384)
		rebuild := &ProjectImageRebuild{BuildLimit: 1, Memory: memory}
		running := NewRunningWork()
		setExecutionPause(t, memory.Store, domain.ExecutionPauseRequested)
		called := false
		_, err := rebuild.RunBuild(t.Context(), memory.Store, running, func(context.Context) (domain.ProjectImage, error) {
			called = true
			return domain.ProjectImage{}, nil
		})
		if !store.NewWorkClosed(err) {
			t.Fatalf("RunBuild while paused = %v, want new-work-closed refusal", err)
		}
		if called {
			t.Fatal("build function ran while execution pause was in force")
		}
		if counts := running.Counts(); len(counts) != 0 {
			t.Fatalf("running counts after refused build = %v, want empty", counts)
		}
		if open := storedOpen(t, memory); len(open) != 0 {
			t.Fatalf("open reservations after refused build = %+v, want none", open)
		}
	})

	t.Run("nil receiver fails closed", func(t *testing.T) {
		t.Parallel()
		st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
		var rebuild *ProjectImageRebuild
		called := false
		_, err := rebuild.RunBuild(t.Context(), st, NewRunningWork(), func(context.Context) (domain.ProjectImage, error) {
			called = true
			return domain.ProjectImage{}, nil
		})
		if err == nil || called {
			t.Fatalf("nil RunBuild = %v (called=%t), want error without calling build", err, called)
		}
	})

	t.Run("bounds build duration, excludes slot wait and turn pause, and releases resources", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			memory := newDaemonMemory(t, 16384)
			running := NewRunningWork()
			var turnBusy projectimage.TurnBusy
			rebuild := &ProjectImageRebuild{
				BuildLimit: 1,
				Memory:     memory,
				Timeout:    time.Minute,
				wrapTurnBusy: func(ctx context.Context, busy projectimage.TurnBusy) context.Context {
					turnBusy = busy
					return projectimage.WithTurnBusy(ctx, busy)
				},
			}
			// Hold the single build slot longer than Timeout before releasing so
			// we prove the build bound starts only once the slot and reservation
			// are held.
			if !rebuild.gate.tryAcquire(1) {
				t.Fatal("failed to acquire initial build gate")
			}
			var activeElapsed time.Duration
			done := make(chan error, 1)
			go func() {
				_, err := rebuild.RunBuild(t.Context(), memory.Store, running, func(buildCtx context.Context) (domain.ProjectImage, error) {
					if turnBusy == nil {
						t.Error("RunBuild did not attach TurnBusy pause callback")
						return domain.ProjectImage{}, errors.New("missing TurnBusy")
					}
					started := time.Now()
					time.Sleep(30 * time.Second)
					resume, pauseErr := turnBusy()
					if pauseErr != nil {
						return domain.ProjectImage{}, pauseErr
					}
					time.Sleep(2 * time.Hour)
					resume()
					time.Sleep(29 * time.Second)
					if buildCtx.Err() != nil {
						t.Errorf("build bound fired early after 59s of active work: %v", context.Cause(buildCtx))
					}
					<-buildCtx.Done()
					activeElapsed = time.Since(started) - 2*time.Hour
					return domain.ProjectImage{}, errors.Join(projectimage.ErrProofFailed, buildCtx.Err())
				})
				done <- err
			}()
			synctest.Wait()
			time.Sleep(2 * time.Minute)
			rebuild.gate.release()

			err := <-done
			if err == nil || !strings.Contains(err.Error(), "did not finish within 1m0s") {
				t.Fatalf("RunBuild timeout err = %v, want message naming 1m0s limit", err)
			}
			if errors.Is(err, projectimage.ErrProofFailed) {
				t.Fatalf("RunBuild timeout err = %v, should not keep ErrProofFailed", err)
			}
			if activeElapsed != time.Minute {
				t.Fatalf("active work before bound fired = %s, want 1m0s", activeElapsed)
			}
			if !rebuild.gate.tryAcquire(1) {
				t.Fatal("build gate remained held after timed-out RunBuild")
			}
			rebuild.gate.release()
			if counts := running.Counts(); len(counts) != 0 {
				t.Fatalf("running counts after timed-out RunBuild = %v, want empty", counts)
			}
			if open := storedOpen(t, memory); len(open) != 0 {
				t.Fatalf("open reservations after timed-out RunBuild = %+v, want none", open)
			}
		})
	})

	t.Run("default timeout keeps reservation on unproven container absence", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			memory := newDaemonMemory(t, 16384)
			running := NewRunningWork()
			rebuild := &ProjectImageRebuild{BuildLimit: 1, Memory: memory}
			var heldID domain.InvocationID
			started := time.Now()
			_, err := rebuild.RunBuild(t.Context(), memory.Store, running, func(buildCtx context.Context) (domain.ProjectImage, error) {
				heldID, _ = ward.LaunchReservationFrom(buildCtx)
				<-buildCtx.Done()
				return domain.ProjectImage{}, errors.Join(projectimage.ErrContainerAbsenceUnproven, buildCtx.Err())
			})
			if waited := time.Since(started); waited != defaultProjectImageRebuildTimeout {
				t.Fatalf("default bound fired after %s, want %s", waited, defaultProjectImageRebuildTimeout)
			}
			if err == nil || !strings.Contains(err.Error(), "did not finish within 1h0m0s") ||
				!errors.Is(err, projectimage.ErrContainerAbsenceUnproven) {
				t.Fatalf("RunBuild default timeout err = %v, want 1h0m0s timeout with ErrContainerAbsenceUnproven", err)
			}
			open := storedOpen(t, memory)
			if len(open) != 1 || open[0].InvocationID != heldID {
				t.Fatalf("open reservations after unproven timeout = %+v, want [%s]", open, heldID)
			}
			if !rebuild.gate.tryAcquire(1) {
				t.Fatal("build gate remained held after unproven timeout")
			}
			rebuild.gate.release()
			if counts := running.Counts(); len(counts) != 0 {
				t.Fatalf("running counts after unproven timeout = %v, want empty", counts)
			}
		})
	})

	t.Run("caller cancellation returns caller context error", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			memory := newDaemonMemory(t, 16384)
			running := NewRunningWork()
			rebuild := &ProjectImageRebuild{BuildLimit: 1, Memory: memory, Timeout: time.Minute}
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(time.Second, cancel)
			_, err := rebuild.RunBuild(ctx, memory.Store, running, func(buildCtx context.Context) (domain.ProjectImage, error) {
				<-buildCtx.Done()
				return domain.ProjectImage{}, errors.Join(projectimage.ErrProofFailed, buildCtx.Err())
			})
			if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "did not finish within") ||
				errors.Is(err, projectimage.ErrProofFailed) {
				t.Fatalf("RunBuild canceled err = %v, want caller context.Canceled alone", err)
			}
			if open := storedOpen(t, memory); len(open) != 0 {
				t.Fatalf("open reservations after canceled RunBuild = %+v, want none", open)
			}
		})
	})
}
