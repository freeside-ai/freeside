package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type scriptedCheckPort struct {
	*fakeCheckPort
	check func(ctx context.Context, check CordonedCheck) (CordonedCheckEnd, error)
}

func (p scriptedCheckPort) Check(ctx context.Context, check CordonedCheck) (CordonedCheckEnd, error) {
	p.mu.Lock()
	p.checks = append(p.checks, check)
	p.mu.Unlock()
	return p.check(ctx, check)
}

type hostCheckFixture struct {
	cordonedImplementer
	port    scriptedCheckPort
	waited  []string
	ended   []HostCheckCommand
	removed int
}

func newHostCheckFixture(t *testing.T) *hostCheckFixture {
	t.Helper()
	f := &hostCheckFixture{cordonedImplementer: newCordonedImplementer(t), port: scriptedCheckPort{
		fakeCheckPort: &fakeCheckPort{ends: map[string]CordonedCheckEnd{}},
		check: func(context.Context, CordonedCheck) (CordonedCheckEnd, error) {
			return CordonedCheckEnd{EndedBy: stage.CordonEndedByExited}, nil
		},
	}}
	f.composePort()
	return f
}

func (f *hostCheckFixture) composePort() {
	ports := CordonedCheckPorts{domain.DaemonHostID: f.port}
	f.engine.cordonedChecks = ports
	f.engine.running = NewRunningWork()
	f.engine.productionPublication = &productionPublicationWorkflow{
		store: f.store, attention: f.signet, now: func() time.Time { return *f.now },
		running: f.engine.running, cordonedChecks: ports,
	}
}

func (f *hostCheckFixture) hostCheck(commands ...verify.Command) HostCheck {
	return HostCheck{
		Host: domain.DaemonHostID, Repository: "acme/widgets", BaseRef: "main", Tip: "tip-sha",
		Commands: commands, RetryEvery: time.Second,
		Tree: func(context.Context) (string, func() error, error) {
			return "/work/tip", func() error { f.removed++; return nil }, nil
		},
		Waiting: func(reason string) { f.waited = append(f.waited, reason) },
		Ended:   func(command HostCheckCommand) { f.ended = append(f.ended, command) },
	}
}

func (f *hostCheckFixture) openChecks(t *testing.T) []domain.CordonedCheckAdmission {
	t.Helper()
	var open []domain.CordonedCheckAdmission
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		open, err = tx.ListOpenCordonedChecks(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return open
}

func argv(arguments ...string) verify.Command { return verify.Command{Argv: arguments} }

func TestHostCheckRunsEveryCommandInOrderPastAFailure(t *testing.T) {
	t.Parallel()
	f := newHostCheckFixture(t)
	f.port.check = func(_ context.Context, check CordonedCheck) (CordonedCheckEnd, error) {
		open := f.openChecks(t)
		if len(open) != 1 || open[0].RunID != "" || open[0].Places != 1 || open[0].Commands != 4 ||
			open[0].OperatingMode != domain.ModeUnattended ||
			open[0].BackendConfigurationDigest != f.cordon.ConfigurationDigest() {
			t.Errorf("open checks while %v runs = %+v, want the host check's one place", check.Argv, open)
		}
		switch check.Argv[0] {
		case "fails":
			return CordonedCheckEnd{EndedBy: stage.CordonEndedByExited, ExitCode: 3, Output: []byte("no\n")}, nil
		case "stalls":
			return CordonedCheckEnd{EndedBy: stage.CordonEndedByStalled, Reason: "silent"}, nil
		}
		return CordonedCheckEnd{EndedBy: stage.CordonEndedByExited}, nil
	}
	f.composePort()
	history := argv("log")
	history.History = true
	failed, err := f.engine.RunHostCheck(t.Context(), f.hostCheck(argv("fails"), history, argv("stalls"), argv("passes")))
	if err != nil || failed != 3 {
		t.Fatalf("RunHostCheck = %d failed, %v; want 3", failed, err)
	}
	for i := range f.ended {
		f.ended[i].Elapsed = 0
	}
	want := []HostCheckCommand{
		{Position: 1, Argv: []string{"fails"}, Outcome: HostCheckExited, ExitCode: 3, Output: []byte("no\n")},
		{
			Position: 2, Argv: []string{"log"}, Outcome: HostCheckHistoryRefused,
			Reason: "it asks for git history, which a check launch can't give",
		},
		{Position: 3, Argv: []string{"stalls"}, Outcome: HostCheckStalled, Reason: "silent"},
		{Position: 4, Argv: []string{"passes"}, Outcome: HostCheckExited},
	}
	if !reflect.DeepEqual(f.ended, want) {
		t.Fatalf("ended = %+v, want %+v", f.ended, want)
	}
	checks, _, released := f.port.snapshot()
	if len(checks) != 3 || f.removed != 3 {
		t.Fatalf("%d checks ran and %d trees were removed, want a removed tree for each of 3", len(checks), f.removed)
	}
	for _, check := range checks {
		if check.Class != domain.BackendCordonedHostProcess || check.Workspace != "/work/tip" ||
			check.Repository != "acme/widgets" || check.BaseRef != "main" || check.BaseSHA != "tip-sha" ||
			check.OperatingMode != domain.ModeUnattended || !slices.Contains(released, check.RunID) {
			t.Fatalf("check = %+v (released %v), want the tip's tree on the cordon", check, released)
		}
	}
	if open := f.openChecks(t); len(open) != 0 {
		t.Fatalf("open checks after the last command = %+v, want none", open)
	}
}

func TestHostCheckWaitsForItsHostWithNoPlaceAndNoRecordedWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newHostCheckFixture(t)
		setDaemonHostCondition(t, f.store, domain.ExecutionHostMemoryPressure, *f.now)
		check := f.hostCheck(argv("passes"))
		check.Waiting = func(reason string) {
			f.waited = append(f.waited, reason)
			if open := f.openChecks(t); len(open) != 0 {
				t.Errorf("a waiting host check holds %+v", open)
			}
			go func() {
				time.Sleep(3 * check.RetryEvery)
				if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
					_, err := tx.ClearExecutionHostCondition(t.Context(), domain.DaemonHostID, domain.ExecutionHostMemoryPressure)
					return err
				}); err != nil {
					t.Error(err)
				}
			}()
		}
		if failed, err := f.engine.RunHostCheck(t.Context(), check); err != nil || failed != 0 {
			t.Fatalf("RunHostCheck = %d failed, %v; want it to run once the host clears", failed, err)
		}
		if want := []string{"host daemon to clear memory_pressure"}; !slices.Equal(f.waited, want) {
			t.Fatalf("waited = %q, want %q said once", f.waited, want)
		}
	})
}

func TestAnInterruptedHostCheckStopsAndGivesItsPlaceBack(t *testing.T) {
	t.Parallel()
	f := newHostCheckFixture(t)
	ctx, interrupt := context.WithCancel(t.Context())
	f.port.check = func(_ context.Context, check CordonedCheck) (CordonedCheckEnd, error) {
		f.port.ends[check.RunID] = CordonedCheckEnd{EndedBy: stage.CordonEndedByCanceled}
		interrupt()
		return CordonedCheckEnd{}, ctx.Err()
	}
	f.composePort()
	_, err := f.engine.RunHostCheck(ctx, f.hostCheck(argv("first"), argv("second")))
	if !errors.Is(err, ErrHostCheckInterrupted) || errors.Is(err, ErrHostCheckUnproven) {
		t.Fatalf("RunHostCheck = %v, want only an interrupt", err)
	}
	if checks, _, _ := f.port.snapshot(); len(checks) != 1 || f.removed != 1 || len(f.ended) != 0 {
		t.Fatalf("%d checks ran, %d trees removed, ended %+v; want one of each and no result", len(checks), f.removed, f.ended)
	}
	if open := f.openChecks(t); len(open) != 0 {
		t.Fatalf("open checks after the interrupt = %+v, want none", open)
	}
}

func TestAHostCheckWithAnUnprovenEndStopsAndKeepsItsPlace(t *testing.T) {
	t.Parallel()
	f := newHostCheckFixture(t)
	f.port.unproven = map[string]bool{}
	f.port.check = func(_ context.Context, check CordonedCheck) (CordonedCheckEnd, error) {
		f.port.unproven[check.RunID] = true
		return CordonedCheckEnd{}, errors.New("host connection lost")
	}
	f.composePort()
	if _, err := f.engine.RunHostCheck(t.Context(), f.hostCheck(argv("first"), argv("second"))); !errors.Is(err, ErrHostCheckUnproven) {
		t.Fatalf("RunHostCheck = %v, want ErrHostCheckUnproven", err)
	}
	if checks, _, _ := f.port.snapshot(); len(checks) != 1 {
		t.Fatalf("%d checks ran, want none started beside one that may still run", len(checks))
	}
	if open := f.openChecks(t); len(open) != 1 {
		t.Fatalf("open checks = %+v, want the place kept", open)
	}
}

func TestHostCheckRefusesAHostItCannotRunOn(t *testing.T) {
	t.Parallel()
	f := newHostCheckFixture(t)
	addRunnerHost(t, f.store, "studio")
	for _, host := range []domain.ExecutionHostID{"attic", "studio"} {
		check := f.hostCheck(argv("passes"))
		check.Host = host
		if _, err := f.engine.RunHostCheck(t.Context(), check); !errors.Is(err, ErrHostCheckRefused) {
			t.Fatalf("a host check on %q = %v, want a refusal", host, err)
		}
	}
	unproven := f.engine.admission.cordons[domain.DaemonHostID]
	unproven.configurationDigest = shadowTestDigest("e")
	f.engine.admission.cordons[domain.DaemonHostID] = unproven
	if _, err := f.engine.RunHostCheck(t.Context(), f.hostCheck(argv("passes"))); !errors.Is(err, ErrHostCheckRefused) {
		t.Fatalf("an unattended host check under a configuration with no proof = %v, want a refusal", err)
	}
	if checks, _, _ := f.port.snapshot(); len(checks) != 0 || len(f.waited) != 0 {
		t.Fatalf("refused host checks ran %+v and waited for %q", checks, f.waited)
	}
}

func TestSweepKeepsARunningHostCheck(t *testing.T) {
	t.Parallel()
	f := newHostCheckFixture(t)
	f.port.check = func(_ context.Context, check CordonedCheck) (CordonedCheckEnd, error) {
		f.port.ends[check.RunID] = CordonedCheckEnd{EndedBy: stage.CordonEndedByExited}
		for _, pendingKnown := range []bool{true, false} {
			started, err := f.engine.productionPublication.releaseEndedCordonedChecks(
				t.Context(), map[domain.RunID]bool{}, pendingKnown)
			if err != nil || len(started) != 0 {
				t.Errorf("sweep beside a running host check started %d, %v; want none", len(started), err)
			}
		}
		return CordonedCheckEnd{EndedBy: stage.CordonEndedByExited}, nil
	}
	f.composePort()
	if _, err := f.engine.RunHostCheck(t.Context(), f.hostCheck(argv("passes"))); err != nil {
		t.Fatal(err)
	}
}

func TestSweepReleasesAHostCheckARestartLeft(t *testing.T) {
	t.Parallel()
	f := newCordonedCheckRoomReleaseFixture(t)
	class := domain.BackendCordonedHostProcess
	left := f.admission
	left.InvocationID, left.RunID, left.IsolationClass = "host-check-left", "", class
	addRunnerHost(t, f.store, "attic")
	left.ExecutionHostID = "attic"
	f.workflow.cordonedChecks["attic"] = f.port
	runID := cordonedCheckRunID(left.InvocationID, 0)
	f.port.unproven = map[string]bool{runID: true}
	provable := left
	provable.InvocationID = "host-check-left-provable"
	f.port.ends = map[string]CordonedCheckEnd{
		cordonedCheckRunID(provable.InvocationID, 0): {EndedBy: stage.CordonEndedByExited},
	}
	for _, admission := range []domain.CordonedCheckAdmission{left, provable} {
		if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
			_, err := tx.AdmitCordonedCheck(t.Context(), admission, domain.CordonedCapabilities())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	sweep := func(left int) {
		t.Helper()
		started, err := f.workflow.releaseEndedCordonedChecks(t.Context(), nil, false)
		if err != nil || len(started) != left {
			t.Fatalf("sweep started %d, %v; want the %d left host checks alone", len(started), err, left)
		}
		for _, done := range started {
			<-done
		}
	}
	sweep(2)
	f.admission = provable
	if !f.ended(t) {
		t.Fatal("one host check with an unproven end kept the sweep from releasing another")
	}
	f.admission = left
	if f.ended(t) {
		t.Fatal("the sweep gave back a place whose check's end isn't proven")
	}
	f.port.unproven = nil
	f.port.ends = map[string]CordonedCheckEnd{runID: {EndedBy: stage.CordonEndedByLost}}
	sweep(1)
	if !f.ended(t) {
		t.Fatal("the sweep kept the place of a host check a restart left")
	}
}
