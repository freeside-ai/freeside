package projectimage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestAppleBuildRunsTheBuilderAtADeclaredSizeAndStopsIt(t *testing.T) {
	t.Parallel()
	runner := &recordingRunner{}
	spec := testBuildSpec()
	spec.BuildProxy = "http://192.168.64.1:53536"
	if err := (appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir(), manageBuilder: true}).Build(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	inspect := []string{"inspect", builderContainerID}
	want := [][]string{
		inspect,
		append([]string{"builder", "start"}, ward.SizeArgs(BuilderSize)...),
		inspect,
		{"builder", "stop"},
		inspect,
	}
	if !slices.EqualFunc(runner.builder.calls, want, slices.Equal) {
		t.Fatalf("builder calls = %q, want %q", runner.builder.calls, want)
	}
	if runner.builder.state != "stopped" || len(runner.specs) != 1 || runner.specs[0].Args[0] != "build" {
		t.Fatalf("builder %q after the build, commands %q", runner.builder.state, runner.specs)
	}
}

func TestAppleBuildUsesARunningBuilderAndStillStopsIt(t *testing.T) {
	t.Parallel()
	runner := &recordingRunner{builder: builderVM{state: "running"}}
	spec := testBuildSpec()
	spec.BuildProxy = "http://192.168.64.1:53536"
	if err := (appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir(), manageBuilder: true}).Build(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(runner.builder.calls, func(args []string) bool { return slices.Contains(args, "start") }) ||
		runner.builder.state != "stopped" {
		t.Fatalf("builder calls = %q, state %q", runner.builder.calls, runner.builder.state)
	}
}

func TestAnOperatorsBuildLeavesTheBuilderAlone(t *testing.T) {
	t.Parallel()
	runner := &recordingRunner{builder: builderVM{state: "running"}}
	spec := testBuildSpec()
	spec.BuildProxy = "http://192.168.64.1:53536"
	if err := (appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir()}).Build(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if len(runner.builder.calls) != 0 || runner.builder.state != "running" {
		t.Fatalf("builder calls = %q, state %q; want the builder untouched", runner.builder.calls, runner.builder.state)
	}
}

func TestAppleBuildFailsWhenTheBuilderIsNotProvedStopped(t *testing.T) {
	t.Parallel()
	runner := &recordingRunner{}
	stuck := &stuckBuilderRunner{recordingRunner: runner}
	spec := testBuildSpec()
	spec.BuildProxy = "http://192.168.64.1:53536"
	err := (appleBackend{containerPath: "container", runner: stuck, registryLockDir: t.TempDir(), manageBuilder: true}).Build(t.Context(), spec)
	if !errors.Is(err, ErrContainerAbsenceUnproven) {
		t.Fatalf("Build = %v, want %v", err, ErrContainerAbsenceUnproven)
	}
}

type stuckBuilderRunner struct{ *recordingRunner }

func (r *stuckBuilderRunner) Run(ctx context.Context, spec commandSpec) (commandOutput, error) {
	output, err := r.recordingRunner.Run(ctx, spec)
	if slices.Equal(spec.Args, []string{"builder", "stop"}) {
		r.builder.state = "running"
	}
	return output, err
}

func TestAppleBuildStopsTheBuilderWhenItsStartFails(t *testing.T) {
	t.Parallel()
	runner := &recordingRunner{}
	spec := testBuildSpec()
	spec.BuildProxy = "http://192.168.64.1:53536"
	backend := appleBackend{
		containerPath: "container", runner: builderVMHalfStartRunner{runner}, registryLockDir: t.TempDir(), manageBuilder: true,
	}
	if err := backend.Build(t.Context(), spec); err == nil {
		t.Fatal("Build succeeded past a failed builder start")
	}
	if runner.builder.state != "stopped" || !slices.ContainsFunc(runner.builder.calls, func(args []string) bool {
		return slices.Equal(args, []string{"builder", "stop"})
	}) {
		t.Fatalf("builder %q after a failed start, calls %q; want it stopped", runner.builder.state, runner.builder.calls)
	}
	if len(runner.specs) != 0 {
		t.Fatalf("a build whose builder failed to start ran %q", runner.specs)
	}
}

type builderVMHalfStartRunner struct{ *recordingRunner }

func (r builderVMHalfStartRunner) Run(ctx context.Context, spec commandSpec) (commandOutput, error) {
	output, err := r.recordingRunner.Run(ctx, spec)
	if len(spec.Args) >= 2 && spec.Args[0] == "builder" && spec.Args[1] == "start" {
		return commandOutput{bytes: []byte("start timed out")}, errors.New("exit status 1")
	}
	return output, err
}

func TestAppleRegistryStartsUnderItsOwnReservation(t *testing.T) {
	t.Parallel()
	const port = 5104
	var started []string
	runner := &managedRunner{next: func(ctx context.Context, spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return commandOutput{bytes: []byte("[]")}, nil
		case slices.Equal(spec.Args, []string{"image", "inspect", registryImage}):
			return inspectOutputFor(registryImage, registryImageDigest), nil
		case len(spec.Args) >= 2 && spec.Args[0] == "image" && spec.Args[1] == "push":
			return commandOutput{bytes: []byte("push failed")}, errors.New("exit status 1")
		case spec.Args[0] == "run" && slices.Contains(spec.Args, "--detach"):
			id, _ := ward.LaunchReservationFrom(ctx)
			started = append(started, string(id))
		}
		return commandOutput{}, nil
	}}
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(), registryMemory: &fakeRegistryMemory{},
		probeRegistry: func(context.Context, string) error { return errors.New("registry is not running") },
		waitRegistry:  func(context.Context, string) error { return nil },
	}
	ctx := ward.WithLaunchReservation(t.Context(), "build-under-way")
	if _, err := backend.Publish(ctx, publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
	}); err == nil {
		t.Fatal("Publish succeeded past a failed push")
	}
	if want := []string{string(RegistryReservationID(port))}; !slices.Equal(started, want) {
		t.Fatalf("registry started under %q, want %q", started, want)
	}
}

func TestAppleProbesCarryTheirReservation(t *testing.T) {
	t.Parallel()
	label := ward.ReservationLabel + "=image-build-1"
	for name, ctx := range map[string]context.Context{
		"reserved":   ward.WithLaunchReservation(t.Context(), "image-build-1"),
		"unreserved": t.Context(),
	} {
		runner := &managedRunner{next: func(context.Context, commandSpec) (commandOutput, error) {
			return commandOutput{exited: true}, nil
		}}
		backend := appleBackend{containerPath: "container", runner: runner}
		if _, err := backend.Run(ctx, runSpec{ImageRef: "image", Argv: []string{"true"}}); err != nil {
			t.Fatalf("%s: Run = %v", name, err)
		}
		labeled := slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
			return spec.Args[0] == "run" && slices.Contains(spec.Args, label)
		})
		if labeled != (name == "reserved") {
			t.Fatalf("%s: run labeled %t: %q", name, labeled, runner.specs)
		}
	}
}

func TestAppleProbeCleanupFailureIsUnprovenAbsence(t *testing.T) {
	t.Parallel()
	failing := &failingDeleteRunner{managedRunner: &managedRunner{}}
	_, err := appleBackend{containerPath: "container", runner: failing}.Run(t.Context(),
		runSpec{ImageRef: "image", Argv: []string{"true"}})
	if !errors.Is(err, ErrContainerAbsenceUnproven) {
		t.Fatalf("Run = %v, want %v", err, ErrContainerAbsenceUnproven)
	}
}

type failingDeleteRunner struct{ *managedRunner }

func (r *failingDeleteRunner) Run(ctx context.Context, spec commandSpec) (commandOutput, error) {
	if len(spec.Args) > 0 && spec.Args[0] == "delete" {
		return commandOutput{bytes: []byte("runtime busy")}, errors.New("exit status 1")
	}
	return r.managedRunner.Run(ctx, spec)
}

func TestAppleRecoverBuildDeletesOnlyItsReservationsContainers(t *testing.T) {
	t.Parallel()
	labels := map[string]string{"probe-a": "image-build-1", "probe-b": "image-build-2", "probe-c": "image-build-1"}
	runner := &recordingRunner{builder: builderVM{state: "running"}}
	runner.run = func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			var listed []containerInspect
			for _, id := range slices.Sorted(maps.Keys(labels)) {
				listed = append(listed, tidyContainer(id, ""))
			}
			body, err := json.Marshal(listed)
			return commandOutput{bytes: body}, err
		case len(spec.Args) == 2 && spec.Args[0] == "inspect":
			report := tidyContainer(spec.Args[1], "")
			report.Configuration.Labels[ward.ReservationLabel] = labels[spec.Args[1]]
			return containerInspectOutput(report), nil
		case len(spec.Args) == 3 && spec.Args[0] == "delete":
			delete(labels, spec.Args[2])
			return commandOutput{}, nil
		}
		return commandOutput{}, nil
	}
	if err := (appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir()}).recoverBuild(t.Context(), "image-build-1"); err != nil {
		t.Fatal(err)
	}
	if runner.builder.state != "stopped" {
		t.Fatalf("builder %q after recovery", runner.builder.state)
	}
	if _, kept := labels["probe-b"]; !kept || len(labels) != 1 {
		t.Fatalf("containers after recovery = %v, want only another build's", labels)
	}
}

type stallingRunner struct {
	*recordingRunner
	stalled []string
	output  string
	stall   bool
}

func (r *stallingRunner) Run(ctx context.Context, spec commandSpec) (commandOutput, error) {
	if r.stall && slices.Equal(spec.Args, r.stalled) {
		r.specs = append(r.specs, spec)
		<-ctx.Done()
		return commandOutput{bytes: []byte(r.output)}, ctx.Err()
	}
	return r.recordingRunner.Run(ctx, spec)
}

func TestAppleRecoverBuildBoundsAStalledCommand(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stalled []string
		output  string
		names   string
	}{
		"delete": {
			stalled: []string{"delete", "--force", "probe-a"},
			output:  "Error: notFound: \"container with id probe-a not found\"",
			names:   "delete container probe-a",
		},
		"inspection": {
			stalled: []string{"inspect", "probe-a"},
			output:  "Error: container not found: probe-a",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				labels := map[string]string{"probe-a": "image-build-1", "probe-b": "image-build-2", "probe-c": "image-build-1"}
				recording := &recordingRunner{builder: builderVM{state: "running"}}
				recording.run = func(spec commandSpec) (commandOutput, error) {
					switch {
					case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
						var listed []containerInspect
						for _, id := range slices.Sorted(maps.Keys(labels)) {
							listed = append(listed, tidyContainer(id, ""))
						}
						body, err := json.Marshal(listed)
						return commandOutput{bytes: body}, err
					case len(spec.Args) == 2 && spec.Args[0] == "inspect":
						report := tidyContainer(spec.Args[1], "")
						report.Configuration.Labels[ward.ReservationLabel] = labels[spec.Args[1]]
						return containerInspectOutput(report), nil
					case len(spec.Args) == 3 && spec.Args[0] == "delete":
						delete(labels, spec.Args[2])
						return commandOutput{}, nil
					}
					return commandOutput{}, nil
				}
				runner := &stallingRunner{recordingRunner: recording, stalled: tc.stalled, output: tc.output, stall: true}
				backend := appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir()}

				start := time.Now()
				err := backend.recoverBuild(t.Context(), "image-build-1")
				if elapsed := time.Since(start); elapsed != recoverBuildTimeout {
					t.Fatalf("stalled recovery returned after %s, want %s", elapsed, recoverBuildTimeout)
				}
				if !errors.Is(err, ErrContainerAbsenceUnproven) {
					t.Fatalf("stalled recovery = %v, want %v", err, ErrContainerAbsenceUnproven)
				}
				for _, want := range []string{"image-build-1", recoverBuildTimeout.String(), tc.names} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("stalled recovery error %q does not name %q", err, want)
					}
				}
				if recording.builder.state != "stopped" {
					t.Fatalf("builder %q after the stalled recovery", recording.builder.state)
				}
				stalledAt := slices.IndexFunc(recording.specs, func(spec commandSpec) bool {
					return slices.Equal(spec.Args, tc.stalled)
				})
				if stalledAt < 0 || stalledAt != len(recording.specs)-1 {
					t.Fatalf("commands after the stalled one: %q", recording.specs)
				}
				for _, spec := range recording.specs {
					if spec.Args[0] == "delete" && spec.Args[len(spec.Args)-1] != "probe-a" {
						t.Fatalf("stalled recovery deleted %q", spec.Args)
					}
				}

				runner.stall = false
				if err := backend.recoverBuild(t.Context(), "image-build-1"); err != nil {
					t.Fatalf("recovery once the runtime answers = %v", err)
				}
				if _, kept := labels["probe-b"]; !kept || len(labels) != 1 {
					t.Fatalf("containers after recovery = %v, want only another build's", labels)
				}
			})
		})
	}
}

type sharedBuilderRunner struct {
	mu      sync.Mutex
	builder builderVM
	log     []string
}

type builderActor struct {
	shared *sharedBuilderRunner
	name   string
}

func (r builderActor) Run(_ context.Context, spec commandSpec) (commandOutput, error) {
	r.shared.mu.Lock()
	defer r.shared.mu.Unlock()
	if output, err, ok := r.shared.builder.answer(spec.Args); ok {
		r.shared.log = append(r.shared.log, r.name)
		return output, err
	}
	switch {
	case len(spec.Args) > 0 && spec.Args[0] == "build":
		r.shared.log = append(r.shared.log, r.name)
		r.shared.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		r.shared.mu.Lock()
		r.shared.log = append(r.shared.log, r.name)
	case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
		return commandOutput{bytes: []byte("[]")}, nil
	}
	return commandOutput{}, nil
}

func TestBuildsAndRecoveryTakeTurnsOnTheBuilder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		shared := &sharedBuilderRunner{}
		lockDir := t.TempDir()
		backend := func(name string, manage bool) appleBackend {
			return appleBackend{
				containerPath: "container", runner: builderActor{shared: shared, name: name},
				registryLockDir: lockDir, manageBuilder: manage,
			}
		}
		spec := testBuildSpec()
		spec.BuildProxy = "http://192.168.64.1:53536"
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for round := range 2 {
			for _, name := range []string{"build-a", "build-b"} {
				wg.Go(func() { errs <- backend(fmt.Sprint(name, round), true).Build(t.Context(), spec) })
			}
			wg.Go(func() { errs <- backend(fmt.Sprint("operator", round), false).Build(t.Context(), spec) })
			wg.Go(func() {
				errs <- backend(fmt.Sprint("recovery", round), true).recoverBuild(t.Context(), "image-build-1")
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		seen := map[string]bool{}
		for i, name := range shared.log {
			if i > 0 && shared.log[i-1] == name {
				continue
			}
			if seen[name] {
				t.Fatalf("%s's builder commands are split by another's: %q", name, shared.log)
			}
			seen[name] = true
		}
		if len(seen) != 8 {
			t.Fatalf("actors in the log = %v, want all eight", seen)
		}
	})
}

func TestAnOperatorsBuildHoldsTheTurnForItsBuild(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lockDir := t.TempDir()
		spec := testBuildSpec()
		spec.BuildProxy = "http://192.168.64.1:53536"
		building, finish := make(chan struct{}), make(chan struct{})
		operator := appleBackend{containerPath: "container", registryLockDir: lockDir, runner: &recordingRunner{
			run: func(commandSpec) (commandOutput, error) {
				close(building)
				<-finish
				return commandOutput{}, nil
			},
		}}
		operatorDone := make(chan error, 1)
		go func() { operatorDone <- operator.Build(t.Context(), spec) }()
		<-building

		giveUp := errors.New("the lane never waits")
		daemonRunner := &recordingRunner{builder: builderVM{state: "running"}}
		daemon := appleBackend{containerPath: "container", runner: daemonRunner, registryLockDir: lockDir, manageBuilder: true}
		ctx := WithTurnBusy(t.Context(), func() (func(), error) { return nil, giveUp })
		if err := daemon.Build(ctx, spec); !errors.Is(err, giveUp) {
			t.Fatalf("Build beside an operator's build = %v, want %v", err, giveUp)
		}
		if len(daemonRunner.builder.calls) != 0 || len(daemonRunner.specs) != 0 {
			t.Fatalf("a build that gave up ran builder calls %q and commands %q", daemonRunner.builder.calls, daemonRunner.specs)
		}

		close(finish)
		if err := <-operatorDone; err != nil {
			t.Fatal(err)
		}
		if err := daemon.Build(ctx, spec); err != nil {
			t.Fatalf("Build after the operator's build = %v", err)
		}
		if daemonRunner.builder.state != "stopped" || len(daemonRunner.specs) != 1 {
			t.Fatalf("builder %q, commands %q; want one build and a proved stop", daemonRunner.builder.state, daemonRunner.specs)
		}
	})
}

func TestAWaitingOperatorsBuildSaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lockDir := t.TempDir()
		holder := appleBackend{containerPath: "container", runner: &recordingRunner{}, registryLockDir: lockDir}
		release, err := holder.acquireBuilderTurn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		shared := &sharedBuilderRunner{}
		backend := appleBackend{
			containerPath: "container", runner: builderActor{shared: shared, name: "operator"}, registryLockDir: lockDir,
		}
		spec := testBuildSpec()
		spec.BuildProxy = "http://192.168.64.1:53536"

		gaveUp := make(lineWriter, 4)
		spec.Output = gaveUp
		giveUp := errors.New("give up")
		ctx := WithTurnBusy(t.Context(), func() (func(), error) { return nil, giveUp })
		if err := backend.Build(ctx, spec); !errors.Is(err, giveUp) {
			t.Fatalf("Build beside a held turn = %v, want %v", err, giveUp)
		}
		if len(gaveUp) != 0 {
			t.Fatalf("a build that gave up wrote %d lines", len(gaveUp))
		}

		waited := make(lineWriter, 4)
		spec.Output = waited
		done := make(chan error, 1)
		go func() { done <- backend.Build(t.Context(), spec) }()
		time.Sleep(60 * time.Millisecond)
		synctest.Wait()
		shared.mu.Lock()
		early := len(shared.log)
		shared.mu.Unlock()
		if len(waited) != 1 || early != 0 {
			t.Fatalf("a waiting build wrote %d lines and ran %d builder commands; want one line and none", len(waited), early)
		}
		if line := <-waited; !strings.Contains(line, "waiting for another build") {
			t.Fatalf("waiting line = %q", line)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if len(waited) != 0 || len(shared.log) != 2 {
			t.Fatalf("after the wait: %d more lines, builder log %q; want none and one build", len(waited), shared.log)
		}
	})
}

type lineWriter chan string

func (w lineWriter) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

func TestBuilderTurnProbeAnswersWithoutHoldingTheTurn(t *testing.T) {
	t.Parallel()
	lockDir := t.TempDir()
	holder := appleBackend{registryLockDir: lockDir}
	prober := appleBackend{registryLockDir: lockDir}
	release, err := holder.acquireBuilderTurn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if held, err := prober.builderTurnHeld(); err != nil || !held {
		t.Fatalf("probe beside a held turn = %t, %v; want held", held, err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if held, err := prober.builderTurnHeld(); err != nil || held {
		t.Fatalf("probe of a free turn = %t, %v; want free", held, err)
	}
	ctx := WithTurnBusy(t.Context(), func() (func(), error) {
		return nil, errors.New("the probe left the turn held")
	})
	release, err = holder.acquireBuilderTurn(ctx)
	if err != nil {
		t.Fatalf("take the turn after a probe = %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestABusyBuilderTurnIsAnsweredByTheCaller(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lockDir := t.TempDir()
		holder := appleBackend{containerPath: "container", runner: &recordingRunner{}, registryLockDir: lockDir}
		release, err := holder.acquireBuilderTurn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		spec := testBuildSpec()
		spec.BuildProxy = "http://192.168.64.1:53536"

		giveUp := errors.New("the lane never waits")
		runner := &recordingRunner{}
		backend := appleBackend{containerPath: "container", runner: runner, registryLockDir: lockDir, manageBuilder: true}
		ctx := WithTurnBusy(t.Context(), func() (func(), error) { return nil, giveUp })
		if err := backend.Build(ctx, spec); !errors.Is(err, giveUp) {
			t.Fatalf("Build beside a held turn = %v, want %v", err, giveUp)
		}
		if len(runner.builder.calls) != 0 || len(runner.specs) != 0 {
			t.Fatalf("a build that gave up ran builder calls %q and commands %q", runner.builder.calls, runner.specs)
		}

		var told, resumed int
		ctx = WithTurnBusy(t.Context(), func() (func(), error) {
			told++
			return func() { resumed++ }, nil
		})
		shared := &sharedBuilderRunner{}
		backend.runner = builderActor{shared: shared, name: "waiter"}
		done := make(chan error, 1)
		go func() { done <- backend.Build(ctx, spec) }()
		time.Sleep(60 * time.Millisecond)
		synctest.Wait()
		shared.mu.Lock()
		early := slices.Clone(shared.log)
		shared.mu.Unlock()
		if len(early) != 0 {
			t.Fatalf("a waiting build ran %d builder commands before the turn was free", len(early))
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if told != 1 || resumed != 1 || len(shared.log) == 0 {
			t.Fatalf("told %d, resumed %d, builder commands %d; want one wait, then the build", told, resumed, len(shared.log))
		}
	})
}

func TestApplePublishReservesTheRegistryItStarts(t *testing.T) {
	t.Parallel()
	const port = 5103
	newRunner := func() *managedRunner {
		return &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
			switch {
			case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
				return commandOutput{bytes: []byte("[]")}, nil
			case slices.Equal(spec.Args, []string{"image", "inspect", registryImage}):
				return inspectOutputFor(registryImage, registryImageDigest), nil
			case len(spec.Args) >= 2 && spec.Args[0] == "image" && spec.Args[1] == "push":
				return commandOutput{bytes: []byte("push failed")}, errors.New("exit status 1")
			}
			return commandOutput{}, nil
		}}
	}
	publish := func(runner *managedRunner, memory *fakeRegistryMemory) error {
		backend := appleBackend{
			containerPath: "container", runner: runner, registryLockDir: t.TempDir(), registryMemory: memory,
			probeRegistry: func(context.Context, string) error { return errors.New("registry is not running") },
			waitRegistry:  func(context.Context, string) error { return nil },
		}
		_, err := backend.Publish(t.Context(), publishSpec{
			LocalRef: "project:local", Digest: testImageDigest,
			ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
		})
		return err
	}

	runner, memory := newRunner(), &fakeRegistryMemory{}
	if err := publish(runner, memory); err == nil {
		t.Fatal("Publish succeeded past a failed push")
	}
	if want := []string{"release 5103", "reserve 5103", "release 5103"}; !slices.Equal(memory.calls, want) {
		t.Fatalf("registry memory calls = %q, want %q", memory.calls, want)
	}
	if !slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
		return spec.Args[0] == "run" && slices.Contains(spec.Args, "--detach") &&
			containsRun(spec.Args, ward.SizeArgs(RegistrySize))
	}) {
		t.Fatalf("no registry started at its declared size: %q", runner.specs)
	}

	runner, memory = newRunner(), &fakeRegistryMemory{refuse: errors.New("no memory")}
	if err := publish(runner, memory); err == nil || !errors.Is(err, memory.refuse) {
		t.Fatalf("Publish under a refused reservation = %v", err)
	}
	if slices.ContainsFunc(runner.specs, func(spec commandSpec) bool { return spec.Args[0] == "run" }) {
		t.Fatalf("a refused reservation started the registry: %q", runner.specs)
	}
}

type fakeRegistryMemory struct {
	calls  []string
	refuse error
}

func (m *fakeRegistryMemory) Reserve(_ context.Context, port int) error {
	m.calls = append(m.calls, fmt.Sprintf("reserve %d", port))
	return m.refuse
}

func (m *fakeRegistryMemory) Release(_ context.Context, port int) error {
	m.calls = append(m.calls, fmt.Sprintf("release %d", port))
	return nil
}

func containsRun(args, want []string) bool {
	for i := range args {
		if i+len(want) <= len(args) && slices.Equal(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

func TestRegistryHoldsNoMemoryOnlyWhenNoRegistryRuns(t *testing.T) {
	t.Parallel()
	const port = 5106
	registry := func(id, state string) containerInspect {
		report := registryContainer(id, "owner", port)
		report.Status.State = state
		return report
	}
	for name, tc := range map[string]struct {
		reports []containerInspect
		want    bool
	}{
		"none":                        {nil, true},
		"stopped":                     {[]containerInspect{registry("registry-a", "stopped")}, true},
		"running":                     {[]containerInspect{registry("registry-a", "running")}, false},
		"another port's running only": {[]containerInspect{registryContainer("registry-b", "owner", port+1)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := RegistryHoldsNoMemory(t.Context(), builderVMFakeContainer(t, tc.reports), port)
			if err != nil || got != tc.want {
				t.Fatalf("RegistryHoldsNoMemory = %t, %v; want %t", got, err, tc.want)
			}
		})
	}
}

func TestContainersHoldingMemoryListsOnlyUnstoppedContainers(t *testing.T) {
	t.Parallel()
	labeled := func(id, reservation, state string) containerInspect {
		report := tidyContainer(id, "")
		report.Configuration.Labels[ward.ReservationLabel] = reservation
		report.Status.State = state
		return report
	}
	container := builderVMFakeContainer(t, []containerInspect{
		labeled("probe-running", "image-build-9", "running"),
		labeled("probe-stopped", "image-build-9", "stopped"),
		labeled("probe-other", "image-build-8", "running"),
	})
	got, err := ContainersHoldingMemory(t.Context(), container, "image-build-9")
	if err != nil || !slices.Equal(got, []string{"probe-running"}) {
		t.Fatalf("ContainersHoldingMemory = %q, %v; want only the running container of the reservation", got, err)
	}
}

func builderVMFakeContainer(t *testing.T, reports []containerInspect) string {
	t.Helper()
	dir := t.TempDir()
	listed := make([]containerInspect, 0, len(reports))
	for _, report := range reports {
		listed = append(listed, tidyContainer(report.ID, ""))
		if err := os.WriteFile(filepath.Join(dir, "inspect-"+report.ID+".json"), containerInspectOutput(report).bytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "list.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "container")
	execfixture.Write(t, script, []byte("#!/bin/sh\ncd '"+dir+"' || exit 2\ncase \"$1\" in\nlist) cat list.json ;;\ninspect) cat \"inspect-$2.json\" ;;\n*) exit 2 ;;\nesac\n"), 0o700)
	return script
}
