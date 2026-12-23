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
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const leftContainerRuntime = `#!/bin/sh
case "$1 $2" in
"list --all") printf '%s' '[
{"id":"probe-left","configuration":{"id":"probe-left","labels":{"ai.freeside.reservation":"probe-kept"}},"status":{"state":"running"}},
{"id":"probe-done","configuration":{"id":"probe-done","labels":{"ai.freeside.reservation":"probe-gone"}},"status":{"state":"stopped"}},
{"id":"registry-stopped","configuration":{"id":"registry-stopped","labels":{"ai.freeside.project-image.registry-port":"5104"}},"status":{"state":"stopped"}},
{"id":"registry-running","configuration":{"id":"registry-running","labels":{"ai.freeside.project-image.registry-port":"5105"}},"status":{"state":"running"}}]' ;;
*) echo "unexpected container command: $*" >&2; exit 1 ;;
esac
`

const (
	leftRegistry    = domain.InvocationID("image-registry-5103")
	stoppedRegistry = domain.InvocationID("image-registry-5104")
	runningRegistry = domain.InvocationID("image-registry-5105")
)

func TestRecoverDaemonReservationsReleasesOnlyWhatItProves(t *testing.T) {
	t.Parallel()
	runtime := filepath.Join(t.TempDir(), "container")
	execfixture.Write(t, runtime, []byte(leftContainerRuntime), 0o755)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	bound := runnerio.LaunchBound{BudgetMiB: 16384, RuntimeVersion: runnerio.RuntimeNone}
	earlier := &engine.DaemonMemory{Store: st, Bound: bound, Now: time.Now}
	memory := &engine.DaemonMemory{Store: st, Bound: bound, Now: time.Now}
	for id, kind := range map[domain.InvocationID]domain.LaunchReservationKind{
		"image-build-left": domain.ReservationImageBuild,
		leftRegistry:       domain.ReservationImageRegistry,
		stoppedRegistry:    domain.ReservationImageRegistry,
		runningRegistry:    domain.ReservationImageRegistry,
		"probe-kept":       domain.ReservationProofPass,
		"probe-gone":       domain.ReservationProbe,
	} {
		if _, err := earlier.TryReserve(t.Context(), engine.DaemonWork{
			Kind: kind, ID: id, Size: runnerio.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := memory.Store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordDaemonLaunchWait(t.Context(), "waiter", time.Now())
	}); err != nil {
		t.Fatal(err)
	}

	if err := recoverDaemonReservations(t.Context(), memory, runtime); err != nil {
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
	if !slices.Equal(ids, []domain.InvocationID{runningRegistry, "probe-kept"}) {
		t.Fatalf("open after recovery = %q, want only the running registry and the proof pass with a running container", ids)
	}
	for _, id := range []domain.InvocationID{runningRegistry, "probe-kept"} {
		if held := heldItems(t, st, id); len(held) != 1 || held[0].Status != domain.StatusOpen {
			t.Fatalf("daemon_memory_held items for %q = %+v, want one open item", id, held)
		}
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

func TestALeftReservationIsProvedFreeOnlyWhenNothingRunsUnderIt(t *testing.T) {
	t.Parallel()
	container := func(id, state, labels string) string {
		return fmt.Sprintf(`{"id":%[1]q,"configuration":{"id":%[1]q%[3]s},"status":{"state":%[2]q}}`, id, state, labels)
	}
	const (
		unread     = ""
		unlabelled = `,"labels":{}`
		labelled   = `,"labels":{"ai.freeside.reservation":"left"}`
	)
	for name, tc := range map[string]struct {
		kind       domain.LaunchReservationKind
		containers string
		want       string
	}{
		"no container":                  {domain.ReservationImageBuild, "", ""},
		"stopped container":             {domain.ReservationProbe, container("probe", "stopped", labelled), ""},
		"another reservation's":         {domain.ReservationProbe, container("probe", "running", unlabelled), ""},
		"running container":             {domain.ReservationProbe, container("probe", "running", labelled), "containers probe still run"},
		"stopping container":            {domain.ReservationProbe, container("probe", "stopping", labelled), "containers probe still run"},
		"labels not reported":           {domain.ReservationProbe, container("probe", "running", unread), "no labels reported"},
		"build with a builder":          {domain.ReservationImageBuild, container("buildkit", "running", unlabelled), "containers buildkit still run"},
		"verification with a builder":   {domain.ReservationVerification, container("buildkit", "running", unlabelled), "containers buildkit still run"},
		"build with a stopped builder":  {domain.ReservationImageBuild, container("buildkit", "stopped", unlabelled), ""},
		"proof pass beside the builder": {domain.ReservationProofPass, container("buildkit", "running", unlabelled), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runtime := filepath.Join(t.TempDir(), "container")
			execfixture.Write(t, runtime, fmt.Appendf(nil, "#!/bin/sh\nprintf '%%s' '[%s]'\n", tc.containers), 0o755)
			err := proveHoldsNoMemory(t.Context(), runtime, tc.kind, "left")
			if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("proof = %v, want %q", err, tc.want)
			}
		})
	}
	failing := filepath.Join(t.TempDir(), "container")
	execfixture.Write(t, failing, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	if err := proveHoldsNoMemory(t.Context(), failing, domain.ReservationProbe, "left"); err == nil {
		t.Fatal("a runtime that can't list its containers proved a reservation free")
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

const labelRuntime = `#!/bin/sh
label="$(dirname "$0")/label"
if [ -f "$label" ]; then
	printf '[{"id":"left","configuration":{"id":"left","labels":{"ai.freeside.reservation":"%s"}},"status":{"state":"running"}}]' "$(cat "$label")"
else
	printf '[]'
fi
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
			Store: st, Bound: runnerio.LaunchBound{BudgetMiB: budgetMiB, RuntimeVersion: runnerio.RuntimeNone}, Now: time.Now,
		},
	}, filepath.Join(dir, "label")
}

func passWork(id domain.InvocationID) engine.DaemonWork {
	return engine.DaemonWork{Kind: domain.ReservationProofPass, ID: id, Size: proofPassSize, VMs: proofPassVMs}
}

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

func TestDaemonWorkRunnerReservedFilesAlertWhenWorkCancelsContext(t *testing.T) {
	t.Parallel()
	runtime := filepath.Join(t.TempDir(), "container")
	execfixture.Write(t, runtime, []byte(leftContainerRuntime), 0o755)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	memory := &engine.DaemonMemory{
		Store: st,
		Bound: runnerio.LaunchBound{BudgetMiB: 16384, RuntimeVersion: runnerio.RuntimeNone},
		Now:   time.Now,
	}
	runner := daemonWorkRunner{store: st, memory: memory, containerPath: runtime}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	work := engine.DaemonWork{
		Kind: domain.ReservationProbe,
		ID:   "probe-kept",
		Size: runnerio.ContainerSize{CPUs: 1, MemoryMiB: 1024},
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

func TestReleaseDaemonMemoryProvesAndReportsEachKind(t *testing.T) {
	t.Parallel()
	runtime := filepath.Join(t.TempDir(), "container")
	execfixture.Write(t, runtime, []byte(leftContainerRuntime), 0o755)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	bound := runnerio.LaunchBound{BudgetMiB: 16384, RuntimeVersion: runnerio.RuntimeNone}
	earlier := &engine.DaemonMemory{Store: st, Bound: bound, Now: time.Now}
	memory := &engine.DaemonMemory{Store: st, Bound: bound, Now: time.Now}

	for id, kind := range map[domain.InvocationID]domain.LaunchReservationKind{
		"probe-gone":    domain.ReservationProbe,
		"probe-kept":    domain.ReservationProofPass,
		stoppedRegistry: domain.ReservationImageRegistry,
		runningRegistry: domain.ReservationImageRegistry,
	} {
		if _, err := earlier.TryReserve(t.Context(), engine.DaemonWork{
			Kind: kind, ID: id, Size: runnerio.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := memory.Recovered("probe-gone").Release(t.Context(), errors.New("earlier proof failed")); err != nil {
		t.Fatal(err)
	}

	var live []engine.DaemonReservation
	for _, work := range []engine.DaemonWork{
		{Kind: domain.ReservationProbe, ID: "probe-live", Size: runnerio.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1},
		{Kind: domain.ReservationProofPass, ID: "proof-pass-live", Size: runnerio.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1},
		{Kind: domain.ReservationImageBuild, ID: "image-build-live", Size: runnerio.ContainerSize{CPUs: 1, MemoryMiB: 1024}, VMs: 1},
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

	for _, bad := range []domain.InvocationID{"probe-live", "proof-pass-live", "image-build-live", "unknown-id"} {
		if _, err := releaseDaemonMemory(t.Context(), memory, runtime, bad); err == nil {
			t.Fatalf("releaseDaemonMemory(%q) succeeded, want refusal", bad)
		}
	}

	report, err := releaseDaemonMemory(t.Context(), memory, runtime, "")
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
	if stopped := byID[stoppedRegistry]; !stopped.Released || stopped.Reason != "" ||
		stopped.Kind != domain.ReservationImageRegistry {
		t.Fatalf("stopped registry row = %+v, want released", stopped)
	}
	if reg := byID[runningRegistry]; reg.Released || !strings.Contains(reg.Reason, "registry-running") {
		t.Fatalf("running registry row = %+v, want held naming registry-running", reg)
	}
	explicit, err := releaseDaemonMemory(t.Context(), memory, runtime, runningRegistry)
	if err != nil || len(explicit.Reservations) != 1 || explicit.Reservations[0].Released {
		t.Fatalf("explicit running registry = %+v, %v; want it held", explicit.Reservations, err)
	}
	if ids := leftReservationIDs(t, memory); !slices.Equal(ids, []domain.InvocationID{runningRegistry, "probe-kept"}) {
		t.Fatalf("open after the release = %q, want the two with a running container", ids)
	}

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
		if total != 3 {
			t.Fatalf("daemon_memory_held items = %v (total %d), want 3", byStatus, total)
		}
		if openIDs := byStatus[domain.StatusOpen]; len(openIDs) != 2 {
			t.Fatalf("open daemon_memory_held items = %v, want probe-kept's and the running registry's", openIDs)
		}
		if resolvedIDs := byStatus[domain.StatusResolved]; len(resolvedIDs) != 1 || !strings.Contains(resolvedIDs[0], "probe-gone") {
			t.Fatalf("resolved daemon_memory_held items = %v, want only probe-gone", resolvedIDs)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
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
