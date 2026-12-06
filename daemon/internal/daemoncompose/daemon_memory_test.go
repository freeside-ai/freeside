package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// leftContainerRuntime is a container runtime holding no builder and four
// containers: probe-left runs under reservation probe-kept; probe-done,
// stopped, carries probe-gone's label; and the registries for ports 5104 and
// 5105 are stopped and running.
const leftContainerRuntime = `#!/bin/sh
case "$1 $2" in
"list --all") printf '%s' '[{"id":"probe-left","configuration":{"id":"probe-left"}},{"id":"probe-done","configuration":{"id":"probe-done"}},{"id":"registry-stopped","configuration":{"id":"registry-stopped"}},{"id":"registry-running","configuration":{"id":"registry-running"}}]' ;;
"inspect probe-left") printf '%s' '[{"id":"probe-left","configuration":{"id":"probe-left","labels":{"ai.freeside.reservation":"probe-kept"}},"status":{"state":"running"}}]' ;;
"inspect probe-done") printf '%s' '[{"id":"probe-done","configuration":{"id":"probe-done","labels":{"ai.freeside.reservation":"probe-gone"}},"status":{"state":"stopped"}}]' ;;
"inspect registry-stopped") printf '%s' '[{"id":"registry-stopped","configuration":{"id":"registry-stopped","labels":{"ai.freeside.project-image.registry-port":"5104"}},"status":{"state":"stopped"}}]' ;;
"inspect registry-running") printf '%s' '[{"id":"registry-running","configuration":{"id":"registry-running","labels":{"ai.freeside.project-image.registry-port":"5105"}},"status":{"state":"running"}}]' ;;
"inspect "*) echo "Error: container not found: $2"; exit 1 ;;
*) exit 0 ;;
esac
`

// TestRecoverDaemonReservationsReleasesOnlyWhatItProves: a start clears the
// waits an earlier process left and releases each reservation whose
// containers it proves gone: a build whose builder is stopped and whose label
// marks no container, a registry the listing does not find or finds stopped,
// and a probe whose only container is stopped, which holds no memory. A proof
// pass whose container still runs, and a running registry, keep theirs.
func TestRecoverDaemonReservationsReleasesOnlyWhatItProves(t *testing.T) {
	t.Parallel()
	runtime := filepath.Join(t.TempDir(), "container")
	execfixture.Write(t, runtime, []byte(leftContainerRuntime), 0o755)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	bound := ward.LaunchBound{BudgetMiB: 16384, RuntimeVersion: ward.RuntimeNone}
	// The earlier process reserved; this start holds none of its work.
	earlier := &engine.DaemonMemory{Store: st, Bound: bound, Now: time.Now}
	memory := &engine.DaemonMemory{Store: st, Bound: bound, Now: time.Now}
	for id, kind := range map[domain.InvocationID]domain.LaunchReservationKind{
		"image-build-left":                       domain.ReservationImageBuild,
		projectimage.RegistryReservationID(5103): domain.ReservationImageRegistry,
		projectimage.RegistryReservationID(5104): domain.ReservationImageRegistry,
		projectimage.RegistryReservationID(5105): domain.ReservationImageRegistry,
		"probe-kept":                             domain.ReservationProofPass,
		"probe-gone":                             domain.ReservationProbe,
	} {
		if _, err := earlier.TryReserve(t.Context(), engine.DaemonWork{
			Kind: kind, ID: id, Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := memory.Store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordDaemonLaunchWait(t.Context(), "waiter", time.Now())
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := recoverDaemonReservations(t.Context(), memory, nil, runtime); err != nil {
		t.Fatal(err)
	}
	open, err := memory.ListLeft(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var ids []domain.InvocationID
	for _, r := range open {
		ids = append(ids, r.InvocationID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []domain.InvocationID{projectimage.RegistryReservationID(5105), "probe-kept"}) {
		t.Fatalf("open after recovery = %q, want only the running registry and the proof pass with a running container", ids)
	}
	var waiting bool
	if err := memory.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, waiting, err = tx.LaunchWaitRefusedAt(t.Context(), "waiter")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if waiting {
		t.Fatal("a start kept an earlier process's wait")
	}
}

// TestRecoverDaemonReservationsKeepsABuildItCannotProve: a start whose left
// build's recovery fails, as one projectimage's bound ends does, still
// starts. It keeps the build's reservation with one open daemon_memory_held
// item carrying the proof, and still releases another kind's proved
// reservation. A later recovery that proves the build gone releases it and
// concludes the item.
func TestRecoverDaemonReservationsKeepsABuildItCannotProve(t *testing.T) {
	t.Parallel()
	runtime := filepath.Join(t.TempDir(), "container")
	execfixture.Write(t, runtime, []byte(leftContainerRuntime), 0o755)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	bound := ward.LaunchBound{BudgetMiB: 16384, RuntimeVersion: ward.RuntimeNone}
	earlier := &engine.DaemonMemory{Store: st, Bound: bound, Now: time.Now}
	memory := &engine.DaemonMemory{Store: st, Bound: bound, Now: time.Now}
	for id, kind := range map[domain.InvocationID]domain.LaunchReservationKind{
		"image-build-left": domain.ReservationImageBuild,
		"probe-gone":       domain.ReservationProbe,
	} {
		if _, err := earlier.TryReserve(t.Context(), engine.DaemonWork{
			Kind: kind, ID: id, Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	const proofText = "recovery of build image-build-left ran past its 2m0s bound"
	proof := fmt.Errorf("%w: %s", projectimage.ErrContainerAbsenceUnproven, proofText)
	rebuild := &engine.ProjectImageRebuild{Memory: memory, RecoverBuild: func(context.Context, domain.InvocationID) error {
		return proof
	}}

	if _, err := recoverDaemonReservations(t.Context(), memory, rebuild, runtime); err != nil {
		t.Fatalf("a start whose left build is unproven = %v, want it to start", err)
	}
	if ids := leftReservationIDs(t, memory); !slices.Equal(ids, []domain.InvocationID{"image-build-left"}) {
		t.Fatalf("open after recovery = %q, want only the unproven build", ids)
	}
	held := heldItems(t, st, "image-build-left")
	if len(held) != 1 || held[0].Status != domain.StatusOpen || !strings.Contains(held[0].Reason, proofText) {
		t.Fatalf("daemon_memory_held items for the build = %+v, want one open item carrying the proof", held)
	}

	proof = nil
	if err := rebuild.RecoverLeftBuilds(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ids := leftReservationIDs(t, memory); len(ids) != 0 {
		t.Fatalf("open after a passing proof = %q, want none", ids)
	}
	held = heldItems(t, st, "image-build-left")
	if len(held) != 1 || held[0].Status == domain.StatusOpen {
		t.Fatalf("daemon_memory_held items after a passing proof = %+v, want the one item concluded", held)
	}
}

func leftReservationIDs(t *testing.T, memory *engine.DaemonMemory) []domain.InvocationID {
	t.Helper()
	open, err := memory.ListLeft(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var ids []domain.InvocationID
	for _, r := range open {
		ids = append(ids, r.InvocationID)
	}
	slices.Sort(ids)
	return ids
}

// heldItems lists the daemon_memory_held items filed for reservation id.
func heldItems(t *testing.T, st *store.Store, id domain.InvocationID) []domain.AttentionItem {
	t.Helper()
	var held []domain.AttentionItem
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(t.Context())
		for _, item := range items {
			if strings.HasPrefix(string(item.Value.ID), "daemon-memory-held-"+string(id)+"-") {
				held = append(held, item.Value)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

// labelRuntime is a container runtime holding one running container whose
// reservation label is the contents of the file label beside it, or no
// container while that file is absent.
const labelRuntime = `#!/bin/sh
label="$(dirname "$0")/label"
case "$1 $2" in
"list --all") if [ -f "$label" ]; then printf '%s' '[{"id":"left","configuration":{"id":"left"}}]'; else printf '[]'; fi ;;
"inspect left") printf '[{"id":"left","configuration":{"id":"left","labels":{"ai.freeside.reservation":"%s"}},"status":{"state":"running"}}]' "$(cat "$label")" ;;
*) exit 0 ;;
esac
`

func newWorkRunner(t *testing.T, budgetMiB int) (daemonWorkRunner, string) {
	t.Helper()
	dir := t.TempDir()
	runtime := filepath.Join(dir, "container")
	execfixture.Write(t, runtime, []byte(labelRuntime), 0o755)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	return daemonWorkRunner{
		store: st, running: engine.NewRunningWork(), containerPath: runtime,
		memory: &engine.DaemonMemory{
			Store: st, Bound: ward.LaunchBound{BudgetMiB: budgetMiB, RuntimeVersion: ward.RuntimeNone}, Now: time.Now,
		},
	}, filepath.Join(dir, "label")
}

func passWork(id domain.InvocationID) engine.DaemonWork {
	return engine.DaemonWork{Kind: domain.ReservationProofPass, ID: id, Size: proofPassSize, VMs: proofPassVMs}
}

// TestDaemonWorkRunnerWaitsBeforeThePassRuns: a waiting proof pass runs
// nothing until its memory is granted, so the proof it would replace stands
// while it waits; once granted it runs under its reservation, counted as a
// running proof pass, and releases once no container with its label runs.
func TestDaemonWorkRunnerWaitsBeforeThePassRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runner, _ := newWorkRunner(t, proofPassSize.MemoryMiB*proofPassVMs)
		holder, err := runner.memory.TryReserve(t.Context(), passWork("holder"))
		if err != nil || !holder.Held() {
			t.Fatalf("holder = %+v, %v", holder, err)
		}
		var (
			under   domain.InvocationID
			counted int
		)
		done := make(chan error, 1)
		go func() {
			done <- runner.run(t.Context(), domain.RestartBlockerProofPass, passWork("pass"), true,
				func(ctx context.Context) error {
					under, _ = ward.LaunchReservationFrom(ctx)
					counted = runner.running.Counts()[domain.RestartBlockerProofPass]
					return nil
				})
		}()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if under != "" {
			t.Fatal("the pass ran while its memory was held by another")
		}
		if err := holder.Release(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if under != "pass" || counted != 1 {
			t.Fatalf("pass ran under %q counted %d, want its reservation and one running pass", under, counted)
		}
		if left, err := runner.memory.ListLeft(t.Context()); err != nil || len(left) != 0 {
			t.Fatalf("left = %+v, %v; want the proved pass released", left, err)
		}
	})
}

// TestDaemonWorkRunnerRefusedAtOnceRunsNothing: a start-time pass refused
// for memory returns the refusal and runs nothing.
func TestDaemonWorkRunnerRefusedAtOnceRunsNothing(t *testing.T) {
	t.Parallel()
	runner, _ := newWorkRunner(t, proofPassSize.MemoryMiB*proofPassVMs)
	if _, err := runner.memory.TryReserve(t.Context(), passWork("holder")); err != nil {
		t.Fatal(err)
	}
	ran := false
	err := runner.run(t.Context(), domain.RestartBlockerProofPass, passWork("pass"), false,
		func(context.Context) error { ran = true; return nil })
	if !errors.Is(err, domain.ErrMachineCapacity) || ran {
		t.Fatalf("refused pass = %v, ran %t; want a capacity refusal and nothing run", err, ran)
	}
}

// TestDaemonWorkRunnerKeepsAReservationWhoseContainerRuns: a pass that left
// a container running under its label keeps its reservation, and a later
// sweep releases it once that container is gone.
func TestDaemonWorkRunnerKeepsAReservationWhoseContainerRuns(t *testing.T) {
	t.Parallel()
	runner, label := newWorkRunner(t, 16384)
	err := runner.run(t.Context(), domain.RestartBlockerProofPass, passWork("pass"), true,
		func(ctx context.Context) error {
			id, _ := ward.LaunchReservationFrom(ctx)
			return os.WriteFile(label, []byte(id), 0o600)
		})
	if err != nil {
		t.Fatal(err)
	}
	left, err := runner.memory.ListLeft(t.Context())
	if err != nil || len(left) != 1 || left[0].InvocationID != "pass" {
		t.Fatalf("left = %+v, %v; want the pass's reservation kept", left, err)
	}
	if err := os.Remove(label); err != nil {
		t.Fatal(err)
	}
	if err := sweepLeftReservations(t.Context(), runner.memory, runner.containerPath,
		domain.ReservationProofPass); err != nil {
		t.Fatal(err)
	}
	if left, err := runner.memory.ListLeft(t.Context()); err != nil || len(left) != 0 {
		t.Fatalf("left after the container went = %+v, %v", left, err)
	}
}

// TestDaemonWorkRunnerReservedFilesAlertWhenWorkCancelsContext: work whose
// caller context is canceled before it returns still runs its absence proof
// uncanceled to completion, so a container left running keeps the reservation
// and files one open daemon_memory_held item rather than treating the
// conclusive proof failure as cut short.
func TestDaemonWorkRunnerReservedFilesAlertWhenWorkCancelsContext(t *testing.T) {
	t.Parallel()
	runtime := filepath.Join(t.TempDir(), "container")
	execfixture.Write(t, runtime, []byte(leftContainerRuntime), 0o755)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	memory := &engine.DaemonMemory{
		Store: st,
		Bound: ward.LaunchBound{BudgetMiB: 16384, RuntimeVersion: ward.RuntimeNone},
		Now:   time.Now,
	}
	runner := daemonWorkRunner{store: st, memory: memory, containerPath: runtime}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	work := engine.DaemonWork{
		Kind: domain.ReservationProbe,
		ID:   "probe-kept",
		Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024},
		VMs:  1,
	}
	if err := runner.reserved(ctx, work, false, func(context.Context) error {
		cancel()
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	left, err := memory.ListLeft(t.Context())
	if err != nil || len(left) != 1 || left[0].InvocationID != "probe-kept" {
		t.Fatalf("left = %+v, %v; want probe-kept reservation kept", left, err)
	}

	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(t.Context())
		if err != nil {
			return err
		}
		var openIDs []string
		for _, item := range items {
			if !strings.HasPrefix(string(item.Value.ID), "daemon-memory-held-") {
				continue
			}
			if item.Value.Status != domain.StatusOpen {
				t.Fatalf("daemon_memory_held item %q status = %q, want open", item.Value.ID, item.Value.Status)
			}
			openIDs = append(openIDs, string(item.Value.ID))
		}
		if len(openIDs) != 1 || !strings.HasPrefix(openIDs[0], "daemon-memory-held-probe-kept-") {
			t.Fatalf("open daemon_memory_held items = %v, want one item for probe-kept", openIDs)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestScheduledConformanceSkipsAPassTheBudgetRefusesForGood: a scheduled
// proof pass whose memory the budget can never grant, after a lowered budget
// or on a runtime with no recorded overhead, runs nothing and fails no
// doctor pass, which would stop the daemon; any other failure that leaves
// no proof standing still fails it.
func TestScheduledConformanceSkipsAPassTheBudgetRefusesForGood(t *testing.T) {
	t.Parallel()
	suiteFailed := errors.New("suite failed")
	for name, tc := range map[string]struct {
		cause error
		want  error
	}{
		"never fits":       {cause: &domain.LaunchNeverFitsError{SizeMiB: 4096, OverheadMiB: 256, BudgetMiB: 2048}},
		"unknown overhead": {cause: &domain.RuntimeOverheadUnknownError{RuntimeVersion: "9.9.9"}},
		"suite failure":    {cause: suiteFailed, want: suiteFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			image := domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64))
			ledger := newFakeWard(image)
			f := newConformanceFollower(followerConfig{
				Ledger: ledger,
				Prove: func(context.Context, domain.ImageRef) error {
					if tc.want != nil {
						// A pass that ran withdrew the image's proof first.
						ledger.publish(image, false)
					}
					return fmt.Errorf("reserve memory for the proof pass: %w", tc.cause)
				},
				Start: image, Now: time.Now, Logger: slog.New(slog.DiscardHandler),
			})
			if err := f.runScheduled(t.Context()); !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("scheduled pass = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestReleaseDaemonMemoryProvesAndReportsEachKind: the operator release frees
// a left probe with no running container (concluding its alert), holds a probe
// with a running container naming it, reaches registries this process reserved
// through registryMemory.Reserve (holding a running one without raising an
// alert, releasing a stopped one, and reporting busy while a build holds the
// gate without releasing it), and refuses live probe, proof pass, and build
// reservations of this process plus unknown ids before any proof runs.
func TestReleaseDaemonMemoryProvesAndReportsEachKind(t *testing.T) {
	t.Parallel()
	runtime := filepath.Join(t.TempDir(), "container")
	execfixture.Write(t, runtime, []byte(leftContainerRuntime), 0o755)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	bound := ward.LaunchBound{BudgetMiB: 16384, RuntimeVersion: ward.RuntimeNone}
	earlier := &engine.DaemonMemory{Store: st, Bound: bound, Now: time.Now}
	memory := &engine.DaemonMemory{Store: st, Bound: bound, Now: time.Now}

	for id, kind := range map[domain.InvocationID]domain.LaunchReservationKind{
		"probe-gone": domain.ReservationProbe,
		"probe-kept": domain.ReservationProofPass,
	} {
		if _, err := earlier.TryReserve(t.Context(), engine.DaemonWork{
			Kind: kind, ID: id, Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Seed an open daemon_memory_held item for probe-gone to verify release concludes it.
	if err := memory.Recovered("probe-gone").Release(t.Context(), errors.New("earlier proof failed")); err != nil {
		t.Fatal(err)
	}
	// Reserve both a running and a stopped registry on this process's own
	// DaemonMemory as builds do, leaving both ids in memory's held set.
	regMem := registryMemory{memory: memory}
	runningRegID := projectimage.RegistryReservationID(5105)
	stoppedRegID := projectimage.RegistryReservationID(5104)
	if err := regMem.Reserve(t.Context(), 5105); err != nil {
		t.Fatal(err)
	}
	if err := regMem.Reserve(t.Context(), 5104); err != nil {
		t.Fatal(err)
	}
	// ListLeft itself must still exclude held registries, since sweeps and
	// RecoverLeftBuild rely on it.
	leftBefore, err := memory.ListLeft(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range leftBefore {
		if r.InvocationID == runningRegID || r.InvocationID == stoppedRegID {
			t.Fatalf("ListLeft included held registry %q", r.InvocationID)
		}
	}

	var live []engine.DaemonReservation
	for _, work := range []engine.DaemonWork{
		{Kind: domain.ReservationProbe, ID: "probe-live", Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1},
		{Kind: domain.ReservationProofPass, ID: "proof-pass-live", Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1},
		{Kind: domain.ReservationImageBuild, ID: "image-build-live", Size: ward.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1},
	} {
		r, err := memory.TryReserve(t.Context(), work)
		if err != nil {
			t.Fatal(err)
		}
		live = append(live, r)
	}
	defer func() {
		for _, r := range live {
			_ = r.Release(t.Context(), nil)
		}
	}()

	rebuild := &engine.ProjectImageRebuild{
		Memory: memory,
		RecoverBuild: func(_ context.Context, id domain.InvocationID) error {
			t.Fatalf("RecoverBuild called unexpectedly for %q", id)
			return nil
		},
	}

	// Refuses live probe, proof pass, and build reservations of this process,
	// plus an unknown id, before any proof runs.
	for _, bad := range []domain.InvocationID{"probe-live", "proof-pass-live", "image-build-live", "unknown-id"} {
		if _, err := releaseDaemonMemory(t.Context(), memory, rebuild, runtime, bad); err == nil {
			t.Fatalf("releaseDaemonMemory(%q) succeeded, want refusal", bad)
		}
	}

	// While a build holds the gate, a registry row reports the builder busy
	// and stays open (even for a stopped registry whose proof would pass).
	var busyReport DaemonMemoryRelease
	if err := rebuild.WithExclusiveBuildGate(func() error {
		var err error
		busyReport, err = releaseDaemonMemory(t.Context(), memory, rebuild, runtime, stoppedRegID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(busyReport.Reservations) != 1 || busyReport.Reservations[0].Released ||
		busyReport.Reservations[0].Reason != engine.ErrProjectImageBuilderBusy.Error() {
		t.Fatalf("stopped registry while gate held = %+v, want busy row", busyReport.Reservations)
	}
	releasableAfterBusy, err := memory.ListReleasable(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(releasableAfterBusy, func(r domain.LaunchReservation) bool {
		return r.InvocationID == stoppedRegID
	}) {
		t.Fatalf("stopped registry %q was released while build gate was held", stoppedRegID)
	}

	report, err := releaseDaemonMemory(t.Context(), memory, rebuild, runtime, "")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[domain.InvocationID]DaemonMemoryReservation{}
	for _, row := range report.Reservations {
		byID[row.ReservationID] = row
	}
	if len(byID) != 4 {
		t.Fatalf("rows = %+v, want 4 (probe-gone, probe-kept, stopped and running registries)", report.Reservations)
	}
	if gone := byID["probe-gone"]; !gone.Released || gone.Reason != "" || gone.Kind != domain.ReservationProbe || gone.MemoryMiB != 1024 {
		t.Fatalf("probe-gone row = %+v, want released", gone)
	}
	if kept := byID["probe-kept"]; kept.Released || !strings.Contains(kept.Reason, "probe-left") {
		t.Fatalf("probe-kept row = %+v, want held naming probe-left", kept)
	}
	if stopped := byID[stoppedRegID]; !stopped.Released || stopped.Reason != "" ||
		stopped.Kind != domain.ReservationImageRegistry || stopped.MemoryMiB != projectimage.RegistrySize.MemoryMiB {
		t.Fatalf("stopped registry row = %+v, want released", stopped)
	}
	if reg := byID[runningRegID]; reg.Released || !strings.Contains(reg.Reason, "running") {
		t.Fatalf("running registry row = %+v, want held because running", reg)
	}

	// Explicit -reservation on the running registry reserved by this process
	// also reports it held because running, rather than refusing it.
	explicitRunning, err := releaseDaemonMemory(t.Context(), memory, rebuild, runtime, runningRegID)
	if err != nil {
		t.Fatal(err)
	}
	if len(explicitRunning.Reservations) != 1 || explicitRunning.Reservations[0].Released ||
		!strings.Contains(explicitRunning.Reservations[0].Reason, "running") {
		t.Fatalf("explicit running registry = %+v, want held because running", explicitRunning.Reservations)
	}

	// Stopped registry is no longer open; running registry remains open.
	releasableAfter, err := memory.ListReleasable(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(releasableAfter, func(r domain.LaunchReservation) bool {
		return r.InvocationID == stoppedRegID
	}) {
		t.Fatalf("stopped registry %q stayed open after passing proof", stoppedRegID)
	}
	if !slices.ContainsFunc(releasableAfter, func(r domain.LaunchReservation) bool {
		return r.InvocationID == runningRegID
	}) {
		t.Fatalf("running registry %q was released while running", runningRegID)
	}

	// Verify alerts: probe-gone's alert is resolved, probe-kept has an open
	// alert, and neither registry raised an alert.
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(t.Context())
		if err != nil {
			return err
		}
		byStatus := map[domain.ItemStatus][]string{}
		total := 0
		for _, item := range items {
			if !strings.HasPrefix(string(item.Value.ID), "daemon-memory-held-") {
				continue
			}
			total++
			byStatus[item.Value.Status] = append(byStatus[item.Value.Status], string(item.Value.ID))
		}
		if total != 2 {
			t.Fatalf("daemon_memory_held items = %v (total %d), want 2", byStatus, total)
		}
		if openIDs := byStatus[domain.StatusOpen]; len(openIDs) != 1 || !strings.Contains(openIDs[0], "probe-kept") {
			t.Fatalf("open daemon_memory_held items = %v, want only probe-kept", openIDs)
		}
		if resolvedIDs := byStatus[domain.StatusResolved]; len(resolvedIDs) != 1 || !strings.Contains(resolvedIDs[0], "probe-gone") {
			t.Fatalf("resolved daemon_memory_held items = %v, want only probe-gone", resolvedIDs)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverDaemonReservationsReturnsTheComposedRebuildOrARecoveryOne(t *testing.T) {
	t.Parallel()
	runtime := filepath.Join(t.TempDir(), "container")
	execfixture.Write(t, runtime, []byte(leftContainerRuntime), 0o755)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	memory := &engine.DaemonMemory{
		Store: st, Bound: ward.LaunchBound{BudgetMiB: 16384, RuntimeVersion: ward.RuntimeNone}, Now: time.Now,
	}

	recovery, err := recoverDaemonReservations(t.Context(), memory, nil, runtime)
	if err != nil {
		t.Fatal(err)
	}
	if recovery == nil || recovery.Memory != memory || recovery.RecoverBuild == nil {
		t.Fatalf("with no rebuild composed got %+v, want a recovery rebuild on the daemon's memory", recovery)
	}

	composed := &engine.ProjectImageRebuild{Memory: memory}
	got, err := recoverDaemonReservations(t.Context(), memory, composed, runtime)
	if err != nil {
		t.Fatal(err)
	}
	if got != composed {
		t.Fatal("a composed rebuild was replaced by another")
	}
}

func TestDaemonWorkRunnerSweepsWhatEarlierWorkOfItsKindLeft(t *testing.T) {
	t.Parallel()
	runner, _ := newWorkRunner(t, proofPassSize.MemoryMiB*proofPassVMs)
	earlier := &engine.DaemonMemory{Store: runner.store, Bound: runner.memory.Bound, Now: time.Now}
	if _, err := earlier.TryReserve(t.Context(), passWork("earlier")); err != nil {
		t.Fatal(err)
	}
	ran := false
	err := runner.run(t.Context(), domain.RestartBlockerProofPass, passWork("pass"), false,
		func(context.Context) error { ran = true; return nil })
	if err != nil || !ran {
		t.Fatalf("a pass beside a left reservation with no container = %v, ran %t; want it swept and the pass run", err, ran)
	}
}

func TestDaemonWorkRunnerWithNoMemoryRunsTheWorkUnreserved(t *testing.T) {
	t.Parallel()
	runner, _ := newWorkRunner(t, 16384)
	runner.memory = nil
	var (
		ran   bool
		under domain.InvocationID
	)
	err := runner.run(t.Context(), domain.RestartBlockerProofPass, passWork("pass"), true,
		func(ctx context.Context) error {
			ran = true
			under, _ = ward.LaunchReservationFrom(ctx)
			return nil
		})
	if err != nil || !ran || under != "" {
		t.Fatalf("a runner with no memory = %v, ran %t under %q; want the work run with no reservation", err, ran, under)
	}
}

func TestRegistryMemoryRefusesAtOnceRatherThanWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
		memory := &engine.DaemonMemory{
			Store: st, Bound: ward.LaunchBound{BudgetMiB: projectimage.RegistrySize.MemoryMiB, RuntimeVersion: ward.RuntimeNone},
			Now: time.Now,
		}
		registries := registryMemory{memory: memory}
		if err := registries.Reserve(t.Context(), 5104); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		if err := registries.Reserve(ctx, 5105); !errors.Is(err, domain.ErrMachineCapacity) {
			t.Fatalf("a registry beyond the budget = %v, want a capacity refusal at once", err)
		}
	})
}
