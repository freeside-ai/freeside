package store_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func readRestartReadiness(t *testing.T, s *store.Store, now time.Time) domain.RestartReadiness {
	t.Helper()
	return readRestartReport(t, s, now, nil, domain.KeepCordonedNone).Readiness
}

func readRestartReport(
	t *testing.T, s *store.Store, now time.Time, running []store.RestartBlockerDetail, keep domain.KeepCordonedLaunches,
) store.RestartReadinessReport {
	t.Helper()
	ctx := context.Background()
	var report store.RestartReadinessReport
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		report, err = tx.RestartReadinessReport(ctx, now, running, keep, false)
		return err
	}); err != nil {
		t.Fatalf("RestartReadinessReport: %v", err)
	}
	detailed := map[domain.RestartBlockerKind]int{}
	for _, detail := range report.Details {
		detailed[detail.Kind]++
	}
	counted := map[domain.RestartBlockerKind]int{}
	for _, blocker := range report.Readiness.Blockers {
		counted[blocker.Kind] = blocker.Count
	}
	if !reflect.DeepEqual(detailed, counted) {
		t.Fatalf("details %+v by kind = %v, want the counts %v", report.Details, detailed, counted)
	}
	return report
}

func drainNow(t *testing.T, s *store.Store) {
	t.Helper()
	recordDrain(t, s, domain.UpdateDrainTransition{
		State: domain.UpdateDrainDraining, Build: drainBuild, OccurredAt: admissionEpoch,
	})
}

func TestRestartReadinessNeedsADrain(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	now := admissionEpoch.Add(time.Minute)

	undrained := readRestartReadiness(t, s, now)
	if undrained.Ready || undrained.Drain != nil || len(undrained.Blockers) != 0 || !undrained.AsOf.Equal(now) {
		t.Fatalf("readiness with no drain = %+v, want not ready with no blockers", undrained)
	}
	drainNow(t, s)
	drained := readRestartReadiness(t, s, now)
	if !drained.Ready || drained.Drain == nil || len(drained.Blockers) != 0 {
		t.Fatalf("readiness under a drain = %+v, want ready", drained)
	}
	recordDrain(t, s, domain.UpdateDrainTransition{
		State: domain.UpdateDrainLifted, Build: drainBuild, OccurredAt: now,
	})
	if lifted := readRestartReadiness(t, s, now); lifted.Ready || lifted.Drain != nil {
		t.Fatalf("readiness after the lift = %+v, want not ready with no drain", lifted)
	}
}

func TestRestartReadinessCountsHeldExecutionAndLeases(t *testing.T) {
	t.Parallel()
	now := admissionEpoch.Add(time.Minute)
	expires := admissionEpoch.Add(time.Hour)

	t.Run("execution and its own lease", func(t *testing.T) {
		t.Parallel()
		f := newAdmissionFixture(t, nil)
		s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
		drainNow(t, s)
		if err := recordAdmission(t, s, f.admission); err != nil {
			t.Fatal(err)
		}
		if err := s.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
			if _, _, err := tx.EnqueueOutbox(context.Background(), string(f.admission.InvocationID),
				string(domain.AgentInvocationRequestedKind), []byte("{}")); err != nil {
				return err
			}
			return tx.MarkOutboxDispatched(context.Background(), string(f.admission.InvocationID))
		}); err != nil {
			t.Fatal(err)
		}
		if err := acquireLease(t, s, f.admission.InvocationID, admissionEpoch, expires); err != nil {
			t.Fatal(err)
		}
		got := readRestartReport(t, s, now, nil, domain.KeepCordonedNone)
		want := []store.RestartBlockerDetail{
			store.InvocationBlocker(domain.RestartBlockerExecutionLaunch, f.admission.InvocationID),
		}
		if got.Readiness.Ready || !reflect.DeepEqual(got.Details, want) {
			t.Fatalf("readiness = %+v, want not ready with blockers %+v", got, want)
		}
	})

	t.Run("lease no launch holds", func(t *testing.T) {
		t.Parallel()
		f := newAdmissionFixture(t, nil)
		s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
		drainNow(t, s)
		if err := acquireLease(t, s, "enrollment-refresh", admissionEpoch, expires); err != nil {
			t.Fatal(err)
		}
		got := readRestartReport(t, s, now, nil, domain.KeepCordonedNone)
		want := []store.RestartBlockerDetail{
			store.InvocationBlocker(domain.RestartBlockerCredentialLease, "enrollment-refresh"),
		}
		if got.Readiness.Ready || !reflect.DeepEqual(got.Details, want) {
			t.Fatalf("readiness = %+v, want not ready with blockers %+v", got, want)
		}
		if expired := readRestartReadiness(t, s, expires); !expired.Ready {
			t.Fatalf("readiness after the lease expired = %+v, want ready", expired)
		}
	})
}

func TestRestartReadinessChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	recordTransition(t, s, stoppedAt(admissionEpoch, "cmd-stop-1"))
	drainNow(t, s)

	type state struct {
		gate   domain.UnattendedOperationGate
		stop   domain.UnattendedOperationTransition
		drain  *domain.UpdateDrainTransition
		server store.ServerState
	}
	snapshot := func() state {
		t.Helper()
		var out state
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			if out.gate, err = tx.UnattendedOperationGate(ctx); err != nil {
				return err
			}
			if out.stop, _, err = tx.LatestUnattendedOperationTransition(ctx); err != nil {
				return err
			}
			if out.drain, err = tx.UpdateDrainInForce(ctx); err != nil {
				return err
			}
			out.server, err = tx.ServerState(ctx)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := snapshot()
	readRestartReadiness(t, s, admissionEpoch.Add(time.Minute))
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatalf("state after the read = %+v, want %+v", after, before)
	}
}

func TestRestartReadinessAddsRunningWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	drainNow(t, s)
	now := admissionEpoch.Add(time.Minute)

	running := []store.RestartBlockerDetail{
		{Kind: domain.RestartBlockerVerificationJob, ID: "invocation:verify-b"},
		{Kind: domain.RestartBlockerPublication, ID: "run:run-a"},
		{Kind: domain.RestartBlockerVerificationJob, ID: "invocation:verify-a"},
	}
	report := readRestartReport(t, s, now, running, domain.KeepCordonedNone)
	want := []domain.RestartBlocker{
		{Kind: domain.RestartBlockerVerificationJob, Count: 2},
		{Kind: domain.RestartBlockerPublication, Count: 1},
	}
	wantDetails := []store.RestartBlockerDetail{running[1], running[2], running[0]}
	if report.Readiness.Ready || !reflect.DeepEqual(report.Readiness.Blockers, want) ||
		!reflect.DeepEqual(report.Details, wantDetails) {
		t.Fatalf("readiness with running work = %+v, want not ready with %+v and %+v", report, want, wantDetails)
	}
	var every []store.RestartBlockerDetail
	for _, kind := range domain.AllRestartBlockerKinds {
		every = append(every, store.RestartBlockerDetail{Kind: kind, ID: "operation:1"},
			store.RestartBlockerDetail{Kind: kind, ID: "operation:2"})
	}
	if got := readRestartReport(t, s, now, every, domain.KeepCordonedNone); len(got.Readiness.Blockers) != len(domain.AllRestartBlockerKinds) {
		t.Fatalf("readiness with two of every kind = %+v, want every kind counted", got)
	}
	var readiness domain.RestartReadiness
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		readiness, err = tx.RestartReadiness(ctx, now, []store.RestartBlockerDetail{})
		return err
	}); err != nil {
		t.Fatalf("RestartReadiness: %v", err)
	}
	if !readiness.Ready {
		t.Fatalf("readiness with nothing running = %+v, want ready", readiness)
	}
}

func TestUpdateRestartReadinessKeepsRunningCordonedLaunches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := admissionEpoch.Add(time.Minute)
	onHost := func(class domain.RunnerBackendClass, host domain.ExecutionHostID) func(*domain.ExecutionAdmissionInput) {
		return func(in *domain.ExecutionAdmissionInput) {
			in.Backend = string(class)
			in.Capabilities = domain.CordonedCapabilities()
			if class.Uncordoned() {
				in.Capabilities, _ = domain.ProvableCapabilities(class)
			}
			in.EgressProfile = domain.EgressHostOpen
			in.ExecutionHostID = host
		}
	}
	for name, tc := range map[string]struct {
		mutate         func(*domain.ExecutionAdmissionInput)
		handedOff      bool
		wantKeptAll    bool
		wantKeptDaemon bool
	}{
		"cordoned on the daemon's host":  {mutate: onHost(domain.BackendCordonedHostProcess, ""), wantKeptAll: true, wantKeptDaemon: true},
		"cordoned on an execution host":  {mutate: onHost(domain.BackendCordonedHostProcess, "a-studio"), wantKeptAll: true, wantKeptDaemon: false},
		"ward":                           {},
		"uncordoned":                     {mutate: onHost(domain.BackendUncordonedSimulatorHostProcess, "a-studio")},
		"cordoned with its handoff open": {mutate: onHost(domain.BackendCordonedHostProcess, ""), handedOff: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAdmissionFixture(t, tc.mutate)
			held := []store.RestartBlockerDetail{
				store.InvocationBlocker(domain.RestartBlockerExecutionLaunch, f.admission.InvocationID),
			}
			s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
			if err := s.Write(ctx, func(tx *store.WriteTx) error {
				return tx.AddExecutionHost(ctx, extraExecutionHost("a-studio", "studio"))
			}); err != nil {
				t.Fatal(err)
			}
			drainNow(t, s)
			if err := recordAdmission(t, s, f.admission); err != nil {
				t.Fatal(err)
			}
			if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				if _, _, err := tx.EnqueueOutbox(ctx, string(f.admission.InvocationID),
					string(domain.AgentInvocationRequestedKind), []byte("{}")); err != nil {
					return err
				}
				if err := tx.MarkOutboxDispatched(ctx, string(f.admission.InvocationID)); err != nil {
					return err
				}
				if tc.handedOff {
					_, err := tx.BeginLeasedHandoffJournal(ctx, journalRecord("handoff-run"), "auth-1",
						f.admission.InvocationID, admissionEpoch, admissionEpoch.Add(time.Hour))
					return err
				}
				_, err := tx.AcquireAuthStoreMutationLease(ctx, "auth-1", f.admission.InvocationID,
					admissionEpoch, admissionEpoch.Add(time.Hour))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if tc.handedOff {
				recordAdmissionExport(t, s, f.admission)
			}

			if plain := readRestartReport(t, s, now, nil, domain.KeepCordonedNone); plain.Readiness.Ready || !reflect.DeepEqual(plain.Details, held) {
				t.Fatalf("plain readiness = %+v, want not ready with blockers %+v", plain, held)
			}
			for _, check := range []struct {
				keep domain.KeepCordonedLaunches
				want bool
			}{
				{domain.KeepCordonedDaemonHost, tc.wantKeptDaemon},
				{domain.KeepCordonedAllHosts, tc.wantKeptAll},
			} {
				got := readRestartReport(t, s, now, nil, check.keep)
				if check.want {
					if !got.Readiness.Ready || len(got.Details) != 0 || got.CordonedLaunchesKept != 1 {
						t.Fatalf("readiness(%q) = %+v; want ready with the launch kept", check.keep, got)
					}
					continue
				}
				if got.Readiness.Ready || !reflect.DeepEqual(got.Details, held) || got.CordonedLaunchesKept != 0 {
					t.Fatalf("readiness(%q) = %+v; want not ready with blockers %+v", check.keep, got, held)
				}
			}
		})
	}
}
