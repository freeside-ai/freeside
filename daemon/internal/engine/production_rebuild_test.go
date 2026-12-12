package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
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

func TestRebuiltImageServesOnlyWhatTheAdmittedImageBinds(t *testing.T) {
	t.Parallel()
	admitted := rebuildTestImage(t, nil)
	head := domain.ProjectImageBaseInputs{
		CommitSHA:         strings.Repeat("b", 40),
		PackageJSONSHA256: strings.Repeat("4", 64), PackageLockSHA256: strings.Repeat("5", 64),
	}
	for where, builtAt := range map[string]string{
		"built at the verified commit":                    head.CommitSHA,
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
			"another preparation command": rebuilt(func(input *domain.ProjectImageInput) {
				input.PreparationCommand = []string{"/bin/sh", "-c", "true"}
			}),
			"other manifests": rebuilt(func(input *domain.ProjectImageInput) {
				input.Environment.PackageLockSHA256 = strings.Repeat("7", 64)
			}),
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

type stallingImageBuilder struct {
	fail error
}

func (b stallingImageBuilder) Build(ctx context.Context, _ projectimage.Request) (domain.ProjectImage, error) {
	if b.fail != nil {
		return domain.ProjectImage{}, b.fail
	}
	<-ctx.Done()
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

func TestRebuildWithNoRecoveryComposedKeepsEveryBuildReservation(t *testing.T) {
	t.Parallel()
	memory := newDaemonMemory(t, 16384)
	earlier := &DaemonMemory{Store: memory.Store, Bound: memory.Bound, Now: time.Now}
	left, err := earlier.TryReserve(t.Context(), DaemonWork{
		Kind: domain.ReservationImageBuild, ID: "image-build-left",
		Size: runnerio.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	rebuild := &ProjectImageRebuild{Memory: memory}
	if err := rebuild.RecoverLeftBuilds(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !openReservation(t, memory, left.ID()) {
		t.Fatal("RecoverLeftBuilds with no RecoverBuild released a left build reservation")
	}
	outcome, err := rebuild.RecoverLeftBuild(t.Context(), left.ID())
	if err != nil || outcome.ProofErr == nil || outcome.Released {
		t.Fatalf("RecoverLeftBuild with no RecoverBuild = %+v, %v; want a proof error", outcome, err)
	}
	if !openReservation(t, memory, left.ID()) {
		t.Fatal("RecoverLeftBuild with no RecoverBuild released a left build reservation")
	}
	if err := rebuild.proveLaneBuildGone(t.Context(), "inv-verification"); !errors.Is(err, projectimage.ErrContainerAbsenceUnproven) {
		t.Fatalf("proveLaneBuildGone with no RecoverBuild = %v, want ErrContainerAbsenceUnproven", err)
	}
}

func productionRebuildClaimsForeignImage(t *testing.T, f reentryImageFixture) domain.ProjectImage {
	t.Helper()
	foreign := upkeepImage(t, f.base, func(input *domain.ProjectImageInput) {
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("9", 64))
		input.RecipeDigest = domain.Digest("sha256:" + strings.Repeat("8", 64))
		input.Environment.PreparationDigest = projectimage.PreparationDigest()
	})
	if err := f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordProjectImage(t.Context(), foreign)
	}); err != nil {
		t.Fatal(err)
	}
	return foreign
}

func TestResolveVerificationImageRefusesARowTheGateCouldNeverHaveWritten(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	foreign := productionRebuildClaimsForeignImage(t, f)
	binding := f.binding()
	if err := f.lane.recordRebuildRow(t.Context(), productionRebuildImageKind, binding.run.ID, f.merge,
		productionRebuildRecord{
			Version: productionRebuildVersion, RunID: binding.run.ID, VerifiedSHA: f.merge,
			AdmittedImage: f.admitted.ID, ProjectImage: foreign.ID,
		}); err != nil {
		t.Fatal(err)
	}
	err := f.lane.resolveVerificationImage(t.Context(), &binding, f.merge)
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("a row naming another recipe's image = %v, want ErrParentKeyMismatch", err)
	}
	if errors.Is(err, domain.ErrProjectImageIncompatible) {
		t.Fatalf("a forged row reads as the incompatibility a re-entry stops on: %v", err)
	}
	if binding.rebuilt != nil {
		t.Fatalf("a forged row bound %s", binding.rebuilt.ImageRef)
	}
}

func TestRecordRebuildRowRefusesADifferingStoredRow(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	foreign := productionRebuildClaimsForeignImage(t, f)
	row := func(image domain.Digest) productionRebuildRecord {
		return productionRebuildRecord{
			Version: productionRebuildVersion, RunID: "reentry-run", VerifiedSHA: f.merge,
			AdmittedImage: f.admitted.ID, ProjectImage: image,
		}
	}
	if err := f.lane.recordRebuildRow(t.Context(), productionRebuildImageKind, "reentry-run", f.merge, row(f.served.ID)); err != nil {
		t.Fatal(err)
	}
	if err := f.lane.recordRebuildRow(t.Context(), productionRebuildImageKind, "reentry-run", f.merge, row(f.served.ID)); err != nil {
		t.Fatalf("the same row again = %v, want it accepted", err)
	}
	if err := f.lane.recordRebuildRow(t.Context(), productionRebuildImageKind, "reentry-run", f.merge, row(foreign.ID)); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("a differing row = %v, want ErrImmutableTransition", err)
	}
}

func TestLaneRebuildUnderAnExecutionPauseIsARetryableHold(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	setExecutionPause(t, f.st, domain.ExecutionPauseRequested)
	f.lane.rebuild = &ProjectImageRebuild{Builder: funcBuilder(func(context.Context, projectimage.Request) (domain.ProjectImage, error) {
		t.Error("a paused lane built")
		return domain.ProjectImage{}, errors.New("built")
	})}
	f.lane.running = NewRunningWork()
	head, err := projectimage.ObserveBaseInputs(t.Context(), "git", f.repo.dir, f.merge,
		domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM})
	if err != nil {
		t.Fatal(err)
	}
	_, refusal, err := f.lane.rebuildUnderGate(t.Context(), productionPublicationTask{}, f.binding(), f.repo.dir, f.merge, head)
	if refusal != nil || !errors.Is(err, errProductionRetryable) || !store.NewWorkClosed(err) {
		t.Fatalf("paused rebuild = %+v, %v; want a retryable new-work-closed hold", refusal, err)
	}
}

func TestLaneRebuildProvesAnEarlierPassesBuildGoneUnderItsOwnSlot(t *testing.T) {
	t.Parallel()
	rf := newReleaseFixture(t, false)
	invocation := rf.task.verificationInvocationID()
	recipe := []byte(upkeepRecipe)
	image := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.RecipeDigest = verify.RecipeDigest(recipe)
	})
	rf.w.recipeReadTimeout = time.Minute
	rf.w.newRoom = func(domain.ProjectImage, runnerio.ContainerSize) (ProductionVerificationRoom, error) {
		return upkeepRoom{recipe: recipe}, nil
	}
	var recovered []domain.InvocationID
	rf.w.rebuild = &ProjectImageRebuild{
		Inputs: projectimage.BuildInputs{BaseBuildRef: "freeside-agent-claude:local"},
		Builder: funcBuilder(func(context.Context, projectimage.Request) (domain.ProjectImage, error) {
			return domain.ProjectImage{}, errors.New("registry unreachable")
		}),
		RecoverBuild: func(_ context.Context, id domain.InvocationID) error {
			recovered = append(recovered, id)
			return nil
		},
	}
	rf.w.rebuild.markLaneUnproven(invocation)
	if !rf.w.rebuild.gate.tryAcquire(rf.w.rebuild.BuildLimit) {
		t.Fatal("gate busy")
	}
	defer rf.w.rebuild.gate.release()
	_, refusal, err := rf.w.rebuildProjectImage(t.Context(), rf.task,
		productionBinding{run: rf.run, image: image}, t.TempDir(), strings.Repeat("b", 40),
		domain.ProjectImageBaseInputs{})
	if refusal != nil || !errors.Is(err, errProductionRetryable) {
		t.Fatalf("rebuild = %+v, %v; want a retryable failure", refusal, err)
	}
	if len(recovered) != 1 || recovered[0] != invocation {
		t.Fatalf("recovered %q, want the earlier pass's build proved under this pass's slot", recovered)
	}
	if rf.held(t) {
		t.Fatal("the verification reservation stayed held after the earlier build was proved gone")
	}
}

func TestLaneRebuildLeavesItsTaskQueuedWhileTheBuilderTurnIsHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		turnHeld  bool
		wantRooms int
	}{
		{name: "held turn skips the recipe read", turnHeld: true, wantRooms: 0},
		{name: "turn lost to a racing build gives up in build", turnHeld: false, wantRooms: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rf := newReleaseFixture(t, false)
			recipe := []byte(upkeepRecipe)
			image := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
				input.RecipeDigest = verify.RecipeDigest(recipe)
			})
			rf.w.recipeReadTimeout = time.Minute
			rooms := 0
			rf.w.newRoom = func(domain.ProjectImage, runnerio.ContainerSize) (ProductionVerificationRoom, error) {
				rooms++
				return upkeepRoom{recipe: recipe}, nil
			}
			builds := 0
			rf.w.rebuild = &ProjectImageRebuild{
				Inputs: projectimage.BuildInputs{BaseBuildRef: "freeside-agent-claude:local"}, BuildLimit: 2,
				Builder: funcBuilder(func(context.Context, projectimage.Request) (domain.ProjectImage, error) {
					builds++
					return domain.ProjectImage{}, ErrProjectImageBuilderBusy
				}),
				TurnHeld: func() (bool, error) { return tc.turnHeld, nil },
			}
			if !rf.w.rebuild.gate.tryAcquire(rf.w.rebuild.BuildLimit) {
				t.Fatal("gate busy")
			}
			defer rf.w.rebuild.gate.release()
			_, refusal, err := rf.w.rebuildProjectImage(t.Context(), rf.task,
				productionBinding{run: rf.run, image: image}, t.TempDir(), strings.Repeat("b", 40),
				domain.ProjectImageBaseInputs{})
			if refusal != nil || !errors.Is(err, errProductionRetryable) || !errors.Is(err, ErrProjectImageBuilderBusy) {
				t.Fatalf("rebuild = %+v, %v; want a retryable busy builder", refusal, err)
			}
			if rooms != tc.wantRooms || builds != tc.wantRooms {
				t.Fatalf("rebuild built %d rooms and called the builder %d times, want %d each", rooms, builds, tc.wantRooms)
			}
			if held := rf.held(t); held != tc.turnHeld {
				t.Fatalf("verification reservation held = %t, want %t: a skipped pass leaves it untouched, a pass that reserved releases it", held, tc.turnHeld)
			}
		})
	}
}

func TestLaneRebuildGatesTheRecordedImageNotTheBuildersReturn(t *testing.T) {
	t.Parallel()
	rf := newReleaseFixture(t, false)
	recipe := []byte(upkeepRecipe)
	verifiedSHA := strings.Repeat("b", 40)
	admitted := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.RecipeDigest = verify.RecipeDigest(recipe)
	})
	head := domain.ProjectImageBaseInputs{
		CommitSHA:         verifiedSHA,
		PackageJSONSHA256: strings.Repeat("4", 64), PackageLockSHA256: strings.Repeat("5", 64),
	}
	unrecorded := rebuildTestImage(t, func(input *domain.ProjectImageInput) {
		input.RecipeDigest = admitted.RecipeDigest
		input.CommitSHA = verifiedSHA
		input.ImageRef = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("f", 64))
		input.Environment = &domain.ProjectImageEnvironment{
			PackageJSONSHA256: head.PackageJSONSHA256, PackageLockSHA256: head.PackageLockSHA256,
			PreparationDigest: projectimage.PreparationDigest(),
		}
	})
	if err := rebuiltImageServes(unrecorded, admitted, head, projectimage.PreparationDigest()); err != nil {
		t.Fatalf("the builder's return would pass the gate on its own fields: %v", err)
	}
	rf.w.preparationDigest = projectimage.PreparationDigest()
	rf.w.recipeReadTimeout = time.Minute
	rf.w.newRoom = func(domain.ProjectImage, runnerio.ContainerSize) (ProductionVerificationRoom, error) {
		return upkeepRoom{recipe: recipe}, nil
	}
	rf.w.rebuild = &ProjectImageRebuild{
		Inputs: projectimage.BuildInputs{BaseBuildRef: "freeside-agent-claude:local"},
		Builder: funcBuilder(func(context.Context, projectimage.Request) (domain.ProjectImage, error) {
			return unrecorded, nil
		}),
	}
	image, refusal, err := rf.w.rebuildProjectImage(t.Context(), rf.task,
		productionBinding{run: rf.run, image: admitted}, t.TempDir(), verifiedSHA, head)
	if refusal != nil || !errors.Is(err, store.ErrNotFound) || image.ID != "" {
		t.Fatalf("rebuild = %s, %+v, %v; want the unrecorded return refused as a fault", image.ImageRef, refusal, err)
	}
}

func TestBoundRebuiltImageIsRegatedAgainstTheRunningPreparationSources(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	head, err := projectimage.ObserveBaseInputs(t.Context(), "git", f.repo.dir, f.merge, f.admitted.InputLayout())
	if err != nil {
		t.Fatal(err)
	}
	decision := projectimage.RebuildDecision{Needed: true, Head: head}
	binding := f.binding()
	binding.rebuilt = &f.served
	if _, refusal, err := f.lane.bindRebuiltImage(
		t.Context(), productionPublicationTask{}, binding, f.repo.dir, f.merge, decision,
	); err != nil || refusal != nil {
		t.Fatalf("bound image under its own preparation sources = %v, %v; want it kept", refusal, err)
	}
	f.lane.preparationDigest = domain.Digest("sha256:" + strings.Repeat("6", 64))
	if _, _, err := f.lane.bindRebuiltImage(
		t.Context(), productionPublicationTask{}, binding, f.repo.dir, f.merge, decision,
	); !errors.Is(err, domain.ErrProjectImageIncompatible) {
		t.Fatalf("bound image after the preparation sources moved = %v, want it refused", err)
	}
}

func TestBoundedRebuildTextCutsCandidateOutputAtItsLimit(t *testing.T) {
	t.Parallel()
	if got, want := boundedRebuildText(strings.Repeat("x", 5000)), strconv.Quote(strings.Repeat("x", 1000)+"..."); got != want {
		t.Fatalf("bounded text has %d bytes, want %d", len(got), len(want))
	}
	if got := boundedRebuildText("npm \"error\"\n"); got != `"npm \"error\"\n"` {
		t.Fatalf("short text = %s, want it quoted whole", got)
	}
}

func TestContainersUnprovenKeepsOnlyAnAbsenceError(t *testing.T) {
	t.Parallel()
	for _, unproven := range []error{
		fmt.Errorf("stop builder: %w", projectimage.ErrContainerAbsenceUnproven),
		fmt.Errorf("prove room: %w", ward.ErrVerificationAbsenceUnproven),
	} {
		if got := containersUnproven(unproven); !errors.Is(got, unproven) {
			t.Errorf("containersUnproven(%v) = %v, want the error kept", unproven, got)
		}
	}
	if got := containersUnproven(errors.New("registry unreachable")); got != nil {
		t.Errorf("containersUnproven(registry fault) = %v, want nil", got)
	}
}
