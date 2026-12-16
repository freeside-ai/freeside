package daemoncompose

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	proofsHostB  domain.ExecutionHostID = "host-b"
	proofsDigest domain.Digest          = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	otherDigest  domain.Digest          = "sha256:4444444444444444444444444444444444444444444444444444444444444444"
)

type fakeHostSuite struct {
	t                     *testing.T
	recorder              StoreConformanceRecorder
	class                 domain.RunnerBackendClass
	digest                domain.Digest
	fullFails, probeFails bool
	check                 string
	silent                bool
	fulls, probes         atomic.Int32
	onFull                func()
}

func (f *fakeHostSuite) record(ctx context.Context, outcome domain.ConformanceOutcome) {
	f.t.Helper()
	in := domain.BackendConformanceInput{
		Backend: f.class, Outcome: outcome,
		ConfigurationDigest: f.digest, ProvedAt: time.Now().UTC(),
	}
	if outcome == domain.ConformancePassed {
		in.Capabilities, _ = domain.ProvableCapabilities(f.class)
	}
	record, err := domain.NewBackendConformance(in)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.recorder.RecordBackendConformance(context.WithoutCancel(ctx), record); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeHostSuite) Full(ctx context.Context) error {
	f.fulls.Add(1)
	if f.onFull != nil {
		f.onFull()
	}
	f.record(ctx, domain.ConformanceSuperseded)
	if f.silent {
		return cordonhost.ErrNoAnswer
	}
	if f.fullFails {
		f.record(ctx, domain.ConformanceFailed)
		return &cordon.ConformanceFailure{Check: cmp.Or(f.check, "read"), Reason: "the probe read it"}
	}
	f.record(ctx, domain.ConformancePassed)
	return nil
}

func (f *fakeHostSuite) ProbeBeforeJob(ctx context.Context) error {
	f.probes.Add(1)
	if f.probeFails {
		f.record(ctx, domain.ConformanceFailed)
		return &cordon.ConformanceFailure{Check: "write", Reason: "the probe wrote it"}
	}
	return nil
}

func twoHostProofs(t *testing.T) (*store.Store, *cordonProofs, map[domain.ExecutionHostID]*fakeHostSuite) {
	t.Helper()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	account := "runner"
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.AddExecutionHost(ctx, domain.ExecutionHost{
			ID: proofsHostB, Name: "studio",
			RunAccount: domain.HostRunAccount{Name: &account},
			Reach:      &domain.HostReach{Address: "studio.local", HostKey: "ssh-ed25519 AAAAstudio"},
			Conditions: []domain.HostObservedCondition{},
		})
	}); err != nil {
		t.Fatal(err)
	}
	proofs := newCordonProofs(st, nil)
	suites := map[domain.ExecutionHostID]*fakeHostSuite{}
	for _, host := range []domain.ExecutionHostID{domain.DaemonHostID, proofsHostB} {
		suite := &fakeHostSuite{
			t: t, recorder: proofs.Recorder(host), class: domain.BackendCordonedHostProcess, digest: proofsDigest,
		}
		suites[host] = suite
		if err := proofs.Add(ctx, host, suite.class, suite, func() domain.Digest { return suite.digest }); err != nil {
			t.Fatalf("add %s: %v", host, err)
		}
	}
	return st, proofs, suites
}

func latestCordoned(t *testing.T, st *store.Store, host domain.ExecutionHostID) domain.BackendConformance {
	t.Helper()
	var (
		record domain.BackendConformance
		found  bool
	)
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		record, found, err = tx.LatestBackendConformance(t.Context(), host, domain.BackendCordonedHostProcess)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("host %s has no cordoned record", host)
	}
	return record
}

func proofNotCurrent(t *testing.T, st *store.Store, host domain.ExecutionHostID) bool {
	t.Helper()
	var h domain.ExecutionHost
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		h, err = tx.ExecutionHost(t.Context(), host)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(h.Conditions, func(o domain.HostObservedCondition) bool {
		return o.Condition == domain.ExecutionHostProofNotCurrent
	})
}

func TestCordonProofsProveEachHost(t *testing.T) {
	t.Parallel()
	st, proofs, suites := twoHostProofs(t)
	for host, suite := range suites {
		if suite.fulls.Load() != 1 {
			t.Fatalf("host %s ran %d full passes when added, want 1", host, suite.fulls.Load())
		}
		if got := latestCordoned(t, st, host); got.Outcome != domain.ConformancePassed || got.Host != host {
			t.Fatalf("host %s's newest record = %+v, want its own pass", host, got)
		}
		if proofNotCurrent(t, st, host) {
			t.Fatalf("host %s carries %s after a pass", host, domain.ExecutionHostProofNotCurrent)
		}
	}

	changed := st.RevisionChanged()
	if err := proofs.RunScheduled(t.Context()); err != nil {
		t.Fatal(err)
	}
	for host, suite := range suites {
		if suite.fulls.Load() != 2 {
			t.Fatalf("host %s ran %d full passes after the schedule, want 2", host, suite.fulls.Load())
		}
	}
	select {
	case <-changed:
		t.Fatal("a scheduled pass that changed no condition moved the server revision")
	default:
	}
}

func TestCordonProofsFailedPassClosesItsHostAlone(t *testing.T) {
	t.Parallel()
	st, proofs, suites := twoHostProofs(t)

	suites[proofsHostB].fullFails = true
	if err := proofs.RunScheduled(t.Context()); err != nil {
		t.Fatalf("a failed pass = %v, want nil", err)
	}
	if !proofNotCurrent(t, st, proofsHostB) {
		t.Fatalf("host B's failed pass didn't set %s", domain.ExecutionHostProofNotCurrent)
	}
	if proofNotCurrent(t, st, domain.DaemonHostID) {
		t.Fatalf("host B's failed pass set %s on the daemon's host", domain.ExecutionHostProofNotCurrent)
	}

	suites[proofsHostB].fullFails = false
	if err := proofs.RunScheduled(t.Context()); err != nil {
		t.Fatal(err)
	}
	if proofNotCurrent(t, st, proofsHostB) {
		t.Fatalf("host B's next pass didn't clear %s", domain.ExecutionHostProofNotCurrent)
	}
}

func TestCordonProofsPreJobRerunsOnADigestChange(t *testing.T) {
	t.Parallel()
	st, proofs, suites := twoHostProofs(t)

	if err := proofs.PreJob(t.Context(), domain.DaemonHostID, domain.BackendCordonedHostProcess); err != nil {
		t.Fatal(err)
	}
	if suites[domain.DaemonHostID].fulls.Load() != 1 || suites[domain.DaemonHostID].probes.Load() != 1 {
		t.Fatalf("an unchanged host ran %d full passes and %d probes before a job, want 1 and 1",
			suites[domain.DaemonHostID].fulls.Load(), suites[domain.DaemonHostID].probes.Load())
	}

	suites[domain.DaemonHostID].digest = otherDigest
	if err := proofs.PreJob(t.Context(), domain.DaemonHostID, domain.BackendCordonedHostProcess); err != nil {
		t.Fatal(err)
	}
	if suites[domain.DaemonHostID].fulls.Load() != 2 {
		t.Fatalf("the daemon's host ran %d full passes after its digest changed, want 2", suites[domain.DaemonHostID].fulls.Load())
	}
	if got := latestCordoned(t, st, domain.DaemonHostID); got.ConfigurationDigest != otherDigest {
		t.Fatalf("the daemon's host's newest record is for %s, want the new digest", got.ConfigurationDigest)
	}
	if suites[proofsHostB].fulls.Load() != 1 {
		t.Fatalf("the daemon's host's digest change reran host B: %d full passes", suites[proofsHostB].fulls.Load())
	}

	suites[proofsHostB].digest = otherDigest
	if err := proofs.PreJob(t.Context(), proofsHostB, domain.BackendCordonedHostProcess); err == nil {
		t.Fatal("a job on host B ran under a configuration it hasn't proved")
	}
	if suites[proofsHostB].fulls.Load() != 1 || suites[proofsHostB].probes.Load() != 0 {
		t.Fatalf("host B ran %d full passes and %d probes before a job, want its first pass alone",
			suites[proofsHostB].fulls.Load(), suites[proofsHostB].probes.Load())
	}
}

func TestCordonProofsRedProbeRefusesOnItsHost(t *testing.T) {
	t.Parallel()
	for host, other := range map[domain.ExecutionHostID]domain.ExecutionHostID{
		proofsHostB: domain.DaemonHostID, domain.DaemonHostID: proofsHostB,
	} {
		t.Run(string(host), func(t *testing.T) {
			t.Parallel()
			testRedProbeRefuses(t, host, other)
		})
	}
}

func testRedProbeRefuses(t *testing.T, host, other domain.ExecutionHostID) {
	t.Helper()
	st, proofs, suites := twoHostProofs(t)
	before := latestCordoned(t, st, other)

	suites[host].probeFails = true
	var failure *cordon.ConformanceFailure
	if err := proofs.PreJob(t.Context(), host, domain.BackendCordonedHostProcess); !errors.As(err, &failure) {
		t.Fatalf("a red probe = %v, want its conformance failure", err)
	}
	if got := latestCordoned(t, st, host); got.Outcome != domain.ConformanceFailed {
		t.Fatalf("its host's newest record after a red probe = %s, want failed", got.Outcome)
	}
	if !proofNotCurrent(t, st, host) {
		t.Fatalf("its host's red probe didn't set %s", domain.ExecutionHostProofNotCurrent)
	}
	if after := latestCordoned(t, st, other); after.Generation != before.Generation {
		t.Fatalf("its host's red probe moved the other host's record from %d to %d", before.Generation, after.Generation)
	}
	if proofNotCurrent(t, st, other) {
		t.Fatalf("its host's red probe set %s on the other host", domain.ExecutionHostProofNotCurrent)
	}
	if err := proofs.PreJob(t.Context(), "host-c", domain.BackendCordonedHostProcess); err == nil {
		t.Fatal("a job on a host the runner holds no suite for was proved")
	}
}

func TestCordonProofsDigestChangeRerunsOnce(t *testing.T) {
	t.Parallel()
	_, proofs, suites := twoHostProofs(t)
	suites[domain.DaemonHostID].digest = otherDigest
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() { errs[i] = proofs.PreJob(t.Context(), domain.DaemonHostID, domain.BackendCordonedHostProcess) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if got := suites[domain.DaemonHostID].fulls.Load(); got != 2 {
		t.Fatalf("the daemon's host ran %d full passes, want 2: one when added and one for the change", got)
	}
}

func TestCordonProofsRecheckUnderWayLeavesTheCondition(t *testing.T) {
	t.Parallel()
	st, proofs, suites := twoHostProofs(t)
	suites[proofsHostB].record(t.Context(), domain.ConformanceSuperseded)
	if err := proofs.Settle(t.Context(), proofsHostB, domain.BackendCordonedHostProcess, errors.New("probe")); err != nil {
		t.Fatal(err)
	}
	if proofNotCurrent(t, st, proofsHostB) {
		t.Fatalf("a recheck under way set %s", domain.ExecutionHostProofNotCurrent)
	}
}

func TestCordonProofsCanceledJobSettlesItsRedProbe(t *testing.T) {
	t.Parallel()
	st, proofs, suites := twoHostProofs(t)
	suites[proofsHostB].probeFails = true
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := proofs.PreJob(ctx, proofsHostB, domain.BackendCordonedHostProcess); err == nil {
		t.Fatal("a red probe under a canceled job was proved")
	}
	if !proofNotCurrent(t, st, proofsHostB) {
		t.Fatalf("a red probe under a canceled job didn't set %s", domain.ExecutionHostProofNotCurrent)
	}
}

func TestCordonProofsReplacedBinaryLeavesTheHostsProof(t *testing.T) {
	t.Parallel()
	st, proofs, _ := twoHostProofs(t)
	var logged bytes.Buffer
	proofs.logger = slog.New(slog.NewTextHandler(&logged, nil))
	replaced := fmt.Errorf("%w: /x is gone", cordon.ErrBinaryReplaced)
	suite := &scriptedSuite{full: replaced, probes: []error{replaced, replaced}}
	digest := func() domain.Digest { return proofsDigest }
	before := latestCordoned(t, st, proofsHostB)
	proofs.proofs[hostClass{proofsHostB, domain.BackendCordonedHostProcess}].suite = suite
	for range 2 {
		if err := proofs.Join(t.Context(), proofsHostB, domain.BackendCordonedHostProcess, suite, digest, "launcher"); err != nil {
			t.Fatal(err)
		}
		if err := proofs.PreJob(t.Context(), proofsHostB, domain.BackendCordonedHostProcess); !errors.Is(err, cordon.ErrBinaryReplaced) {
			t.Fatalf("PreJob = %v, want ErrBinaryReplaced", err)
		}
	}
	if suite.fulls != 1 {
		t.Fatalf("%d full passes on one launcher process, want 1", suite.fulls)
	}
	if proofNotCurrent(t, st, proofsHostB) {
		t.Fatalf("a pass that didn't run set %s", domain.ExecutionHostProofNotCurrent)
	}
	if got := latestCordoned(t, st, proofsHostB); !reflect.DeepEqual(got, before) {
		t.Fatalf("the newest record is %+v, want the one before the refused pass", got)
	}
	if log := logged.String(); !strings.Contains(log, "pass didn't run") || strings.Contains(log, "declares nothing") {
		t.Fatalf("logged %q, want a pass that didn't run", log)
	}
}

func TestCordonProofsCanceledPassDoesNotBegin(t *testing.T) {
	t.Parallel()
	_, proofs, _ := twoHostProofs(t)
	suite := &scriptedSuite{}
	h := proofs.proofs[hostClass{domain.DaemonHostID, domain.BackendCordonedHostProcess}]
	h.suite, h.provedUnder = suite, ""
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := proofs.PreJob(ctx, domain.DaemonHostID, domain.BackendCordonedHostProcess); !errors.Is(err, context.Canceled) {
		t.Fatalf("PreJob = %v, want the cancellation", err)
	}
	if suite.fulls != 0 {
		t.Fatalf("%d full passes began under a canceled context, want none", suite.fulls)
	}
}

func TestCordonProofsKeepsClassesApart(t *testing.T) {
	t.Parallel()
	st, proofs, suites := twoHostProofs(t)
	cordoned := suites[proofsHostB]
	simulator := &fakeHostSuite{
		t: t, recorder: proofs.Recorder(proofsHostB), class: domain.BackendUncordonedSimulatorHostProcess,
		digest: otherDigest, fullFails: true, probeFails: true,
	}
	digest := func() domain.Digest { return simulator.digest }
	if err := proofs.Add(t.Context(), proofsHostB, simulator.class, simulator, digest); err != nil {
		t.Fatal(err)
	}
	if err := proofs.Add(t.Context(), proofsHostB, simulator.class, simulator, digest); err == nil {
		t.Fatal("a second suite for one class on one host was taken")
	}
	for name, check := range map[string]func() error{
		"pre-job": func() error { return proofs.PreJob(t.Context(), proofsHostB, simulator.class) },
		"settle": func() error {
			probe := errors.New("probe")
			return errors.Join(probe, proofs.Settle(t.Context(), proofsHostB, simulator.class, probe))
		},
	} {
		if err := check(); err == nil {
			t.Fatalf("%s: a red Simulator probe was proved", name)
		}
		if proofNotCurrent(t, st, proofsHostB) {
			t.Fatalf("%s: a red Simulator proof set %s", name, domain.ExecutionHostProofNotCurrent)
		}
	}
	if cordoned.fulls.Load() != 1 || cordoned.probes.Load() != 0 {
		t.Fatalf("a Simulator job ran the cordoned suite: %d full passes, %d probes", cordoned.fulls.Load(), cordoned.probes.Load())
	}
	if err := proofs.PreJob(t.Context(), proofsHostB, cordoned.class); err != nil {
		t.Fatalf("a red Simulator proof refused a cordoned job: %v", err)
	}

	cordoned.fullFails = true
	simulator.fullFails, simulator.probeFails = false, false
	simulatorFirst := false
	simulator.onFull = func() { simulatorFirst = cordoned.fulls.Load() == 1 }
	if err := proofs.RunScheduled(t.Context()); err != nil {
		t.Fatal(err)
	}
	if simulatorFirst || simulator.fulls.Load() != 2 || cordoned.fulls.Load() != 2 {
		t.Fatalf("a scheduled run proved the Simulator class first (%t), %d and %d full passes, want 2 each",
			simulatorFirst, simulator.fulls.Load(), cordoned.fulls.Load())
	}
	if !proofNotCurrent(t, st, proofsHostB) {
		t.Fatalf("a Simulator pass cleared %s set by a red cordoned one", domain.ExecutionHostProofNotCurrent)
	}

	simulator.digest = proofsDigest
	probes := simulator.probes.Load()
	if err := proofs.PreJob(t.Context(), proofsHostB, simulator.class); err == nil || simulator.probes.Load() != probes {
		t.Fatalf("a job under an unproved Simulator digest: %v, %d probes", err, simulator.probes.Load()-probes)
	}
	for range 2 {
		if err := proofs.Join(t.Context(), proofsHostB, simulator.class, simulator, digest, "launcher"); err != nil {
			t.Fatal(err)
		}
	}
	if simulator.fulls.Load() != 3 {
		t.Fatalf("%d Simulator passes after a digest change, want 3", simulator.fulls.Load())
	}
	for _, step := range []struct {
		silent bool
		want   int32
	}{{true, 4}, {false, 5}, {false, 5}} {
		simulator.silent = step.silent
		err := proofs.Join(t.Context(), proofsHostB, simulator.class, simulator, digest, "restarted")
		if errors.Is(err, cordonhost.ErrNoAnswer) != step.silent || simulator.fulls.Load() != step.want {
			t.Fatalf("a restarted launcher's join (silent %t) = %v with %d passes, want %d",
				step.silent, err, simulator.fulls.Load(), step.want)
		}
	}
	simulator.silent = true
	if err := proofs.RunScheduled(t.Context()); err != nil {
		t.Fatal(err)
	}
	simulator.silent = false
	if err := proofs.PreJob(t.Context(), proofsHostB, simulator.class); err == nil {
		t.Fatal("a job ran after a pass that was cut short")
	}
	if err := proofs.Join(t.Context(), proofsHostB, simulator.class, simulator, digest, "restarted"); err != nil {
		t.Fatal(err)
	}
	if err := proofs.PreJob(t.Context(), proofsHostB, simulator.class); err != nil {
		t.Fatal(err)
	}
	if simulator.fulls.Load() != 7 || cordoned.fulls.Load() != 3 {
		t.Fatalf("the Simulator joins ran %d Simulator and %d cordoned full passes, want 7 and 3",
			simulator.fulls.Load(), cordoned.fulls.Load())
	}
}

func TestNamedHostPreJobWaitsOnNoHost(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			st, proofs, _ := twoHostProofs(t)
			testPreJobWaitsOnNoHost(t, proofs, hostClass{proofsHostB, class})
			if proofNotCurrent(t, st, proofsHostB) {
				t.Fatalf("an unanswered probe set %s", domain.ExecutionHostProofNotCurrent)
			}
		})
	}
}

func testPreJobWaitsOnNoHost(t *testing.T, proofs *cordonProofs, at hostClass) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h := &hostProof{suite: silentSuite{}, digest: func() domain.Digest { return proofsDigest }, provedUnder: proofsDigest}
		proofs.proofs[at] = h
		h.pass.Lock()
		if err := proofs.PreJob(t.Context(), at.host, at.class); err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a job during a pass = %v, want it refused unprobed", err)
		}
		h.pass.Unlock()
		began := time.Now()
		if err := proofs.PreJob(t.Context(), at.host, at.class); !errors.Is(err, context.DeadlineExceeded) ||
			time.Since(began) != namedHostProbeTimeout {
			t.Fatalf("an unanswered probe = %v after %s, want the bound", err, time.Since(began))
		}
		if err := proofs.PreJob(t.Context(), at.host, at.class); err == nil || time.Since(began) != namedHostProbeTimeout {
			t.Fatalf("the job after it = %v after %s, want it refused unasked", err, time.Since(began))
		}
	})
}

func TestAJobCanceledDuringItsProbeLeavesTheHostsProof(t *testing.T) {
	t.Parallel()
	_, proofs, _ := twoHostProofs(t)
	synctest.Test(t, func(t *testing.T) {
		at := hostClass{proofsHostB, domain.BackendCordonedHostProcess}
		h := &hostProof{suite: silentSuite{}, digest: func() domain.Digest { return proofsDigest }, provedUnder: proofsDigest}
		proofs.proofs[at] = h
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := proofs.PreJob(ctx, at.host, at.class); !errors.Is(err, cordonhost.ErrNoAnswer) {
			t.Fatalf("a job canceled during its probe = %v, want no answer", err)
		}
		if h.provedUnder != proofsDigest {
			t.Fatal("one job's cancellation took the host's proof from every other")
		}
	})
}

func TestTwoJobsOnANamedHostNeverRefuseEachOther(t *testing.T) {
	t.Parallel()
	_, proofs, _ := twoHostProofs(t)
	synctest.Test(t, func(t *testing.T) {
		at := hostClass{proofsHostB, domain.BackendCordonedHostProcess}
		slowDigest := func() domain.Digest {
			time.Sleep(time.Second)
			return proofsDigest
		}
		proofs.proofs[at] = &hostProof{suite: answeringSuite{}, digest: slowDigest, provedUnder: proofsDigest}
		errs := make(chan error, 2)
		for range 2 {
			go func() { errs <- proofs.PreJob(t.Context(), at.host, at.class) }()
		}
		if err := errors.Join(<-errs, <-errs); err != nil {
			t.Fatalf("two jobs starting together = %v, want both proved", err)
		}
	})
}

type answeringSuite struct{}

func (answeringSuite) Full(context.Context) error { return nil }

func (answeringSuite) ProbeBeforeJob(context.Context) error { return nil }

type silentSuite struct{}

func (silentSuite) Full(ctx context.Context) error { return silentSuite{}.ProbeBeforeJob(ctx) }

func (silentSuite) ProbeBeforeJob(ctx context.Context) error {
	<-ctx.Done()
	return fmt.Errorf("%w: %w", cordonhost.ErrNoAnswer, ctx.Err())
}

func TestAnUncordonedProofItsLauncherLostIsProvedAgain(t *testing.T) {
	t.Parallel()
	undeclared := &cordon.ConformanceFailure{Check: cordon.CheckDeclaration, Reason: "no recorded pass"}
	broken := &cordon.ConformanceFailure{Check: "read", Reason: "the probe read it"}
	for name, c := range map[string]struct {
		full   error
		probes []error
		want   int
	}{
		"unanswered":                     {nil, []error{cordonhost.ErrNoAnswer}, 2},
		"undeclared after a pass":        {nil, []error{undeclared}, 2},
		"undeclared after a red pass":    {broken, []error{undeclared}, 1},
		"undeclared after a red probe":   {nil, []error{broken, undeclared}, 1},
		"a red probe":                    {nil, []error{broken}, 1},
		"a job canceled before it asked": {nil, []error{context.Canceled}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			suite := &scriptedSuite{full: c.full, probes: c.probes}
			proofs := newCordonProofs(nil, nil)
			class := domain.BackendUncordonedSimulatorHostProcess
			join := func() {
				t.Helper()
				if err := proofs.Join(t.Context(), proofsHostB, class, suite,
					func() domain.Digest { return proofsDigest }, "launcher"); err != nil {
					t.Fatal(err)
				}
			}
			join()
			for range c.probes {
				if err := proofs.PreJob(t.Context(), proofsHostB, class); err == nil {
					t.Fatal("a failed probe let its job run")
				}
			}
			join()
			if suite.fulls != c.want {
				t.Fatalf("%d full passes, want %d", suite.fulls, c.want)
			}
		})
	}
}

type scriptedSuite struct {
	full   error
	probes []error
	fulls  int
}

func (s *scriptedSuite) Full(context.Context) error { s.fulls++; return s.full }

func (s *scriptedSuite) ProbeBeforeJob(context.Context) error {
	err := s.probes[0]
	s.probes = s.probes[1:]
	return err
}

func TestCordonProofsRetryAMissingCodexPinUntilItReturns(t *testing.T) {
	t.Parallel()
	st, proofs, suites := twoHostProofs(t)
	local, remote := suites[domain.DaemonHostID], suites[proofsHostB]
	synctest.Test(t, func(t *testing.T) {
		var recovered atomic.Int32
		passes := func() int32 { synctest.Wait(); return local.fulls.Load() }
		await := func(wait time.Duration, want int32) {
			t.Helper()
			before := passes()
			time.Sleep(wait - time.Second)
			if got := passes(); got != before {
				t.Fatalf("a retry ran %s early", time.Second)
			}
			time.Sleep(time.Second)
			if got := passes(); got != before+want {
				t.Fatalf("passes after %s = %d, want %d", wait, got-before, want)
			}
		}
		h := proofs.proofs[daemonCordon]
		local.fullFails, local.check = true, cordon.CheckCodexCLIPin
		if err := proofs.full(t.Context(), daemonCordon, h); err != nil {
			t.Fatal(err)
		}
		time.Sleep(24 * time.Hour)
		if passes() != 2 {
			t.Fatal("a retry ran before the driver started them")
		}
		proofs.startPinRetries(t.Context(), func() { recovered.Add(1) })
		for _, wait := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour} {
			await(wait, 1)
		}
		if err := proofs.full(t.Context(), daemonCordon, h); err != nil {
			t.Fatal(err)
		}
		await(time.Hour, 1)
		if !proofNotCurrent(t, st, domain.DaemonHostID) || proofNotCurrent(t, st, proofsHostB) || remote.fulls.Load() != 1 {
			t.Fatal("the retries closed or reran the other host, or opened this one")
		}

		desktop := proofs.Desktop(domain.DaemonHostID)
		desktop.launching.Add(1)
		await(time.Hour, 0)
		desktop.launching.Add(-1)
		await(time.Hour, 1)

		local.fullFails = false
		await(time.Hour, 1)
		if proofNotCurrent(t, st, domain.DaemonHostID) || recovered.Load() != 1 {
			t.Fatalf("after the pin returned, proof not current = %t, recoveries = %d",
				proofNotCurrent(t, st, domain.DaemonHostID), recovered.Load())
		}
		time.Sleep(24 * time.Hour)
		if passes() != 11 {
			t.Fatal("a retry ran after the pin returned")
		}

		local.fullFails, local.check = true, "read"
		if err := proofs.full(t.Context(), daemonCordon, h); err != nil {
			t.Fatal(err)
		}
		time.Sleep(24 * time.Hour)
		if passes() != 12 || recovered.Load() != 1 {
			t.Fatal("a failure of another check started pin retries or a recovery")
		}

		local.check = cordon.CheckCodexCLIPin
		if err := proofs.full(t.Context(), daemonCordon, h); err != nil {
			t.Fatal(err)
		}
		if err := proofs.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(24 * time.Hour)
		if passes() != 13 {
			t.Fatal("a retry ran after the driver closed")
		}
	})
}
