package stage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// stallingStartAuthority holds the first AuthenticateStart of its invocation,
// as a commit-author check that reaches a stalled GitHub would, until release
// closes, and closes reached when it starts holding.
type stallingStartAuthority struct {
	stubAuthority
	id               domain.InvocationID
	reached, release chan struct{}
	once             sync.Once
}

func (a *stallingStartAuthority) AuthenticateStart(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) error {
	if id == a.id {
		held := false
		a.once.Do(func() { held = true })
		if held {
			close(a.reached)
			<-a.release
		}
	}
	return a.stubAuthority.AuthenticateStart(ctx, id, spec)
}

// stallingImportAuthority is stallingStartAuthority for AuthenticateImport,
// the check a restarted exported intent with a current import start runs.
type stallingImportAuthority struct {
	stubAuthority
	id               domain.InvocationID
	reached, release chan struct{}
	once             sync.Once
}

func (a *stallingImportAuthority) AuthenticateImport(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) error {
	if id == a.id {
		held := false
		a.once.Do(func() { held = true })
		if held {
			close(a.reached)
			<-a.release
		}
	}
	return a.stubAuthority.AuthenticateImport(ctx, id, spec)
}

// returnsWithin fails t when call does not return within ten seconds.
func returnsWithin(t *testing.T, what string, call func()) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		call()
	}()
	select {
	case <-returned:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s waited on the stalled call", what)
	}
}

// TestStartAuthenticationHoldsNoDriverLock: while one start's first
// current-authority check hangs, another invocation's Inspect, which takes
// the driver's lock as every session commit does, still answers (#3215).
func TestStartAuthenticationHoldsNoDriverLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	authority := &stallingStartAuthority{id: testInvoke, reached: make(chan struct{}), release: make(chan struct{})}
	d.authority = authority
	spec := testStartSpec()
	inputs := stageInputs(t, &spec)
	started := make(chan error, 1)
	go func() {
		started <- d.StartWithInputs(ctx, testInvoke, spec,
			func(context.Context) (exec.StageInputs, error) { return inputs, nil })
	}()
	<-authority.reached
	returnsWithin(t, "another invocation's Inspect", func() {
		if _, err := d.Inspect(ctx, "inv-implement-run-2"); !errors.Is(err, exec.ErrUnknownInvocation) {
			t.Errorf("Inspect of an unstarted invocation = %v, want ErrUnknownInvocation", err)
		}
	})
	close(authority.release)
	if err := <-started; err != nil {
		t.Fatalf("StartWithInputs: %v", err)
	}
	waitSessionDone(t, d, testInvoke)
}

// TestInspectRecoversOutsideTheCaller: while the recovery of an orphaned
// handoff hangs on ward, Inspect reports the invocation running rather than
// waiting, and a later Inspect reads the phase the recovery left (#3215).
func TestInspectRecoversOutsideTheCaller(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	gate := &stubGate{
		handoffFn: func(ward.HandoffSpec) (*ward.HandoffResult, error) {
			return nil, errors.New("handoff returned before teardown was proven")
		},
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			once.Do(func() { close(reached) })
			<-release
			return &ward.RecoveryResult{Outcome: ward.RecoveryLoss}, nil
		},
	}
	d := newTestDriver(t, gate, newStubExports())
	spec := testStartSpec()
	inputs := stageInputs(t, &spec)
	if err := d.StartWithInputs(ctx, testInvoke, spec,
		func(context.Context) (exec.StageInputs, error) { return inputs, nil },
	); err != nil {
		t.Fatalf("StartWithInputs: %v", err)
	}
	waitSessionDone(t, d, testInvoke)
	// With its session gone, the first Inspect runs the current-policy check
	// off the lock (#3268); the one after it starts recovery.
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting the check = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()
	returnsWithin(t, "Inspect", func() {
		if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
			t.Errorf("Inspect while recovery runs = %+v, %v; want running", status, err)
		}
	})
	<-reached
	close(release)
	if status, err := inspectRecovered(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusGone {
		t.Fatalf("Inspect after recovery = %+v, %v; want gone", status, err)
	}
}

// TestAuthenticateStartRunsTheStartCheckAlone: the driver's exported start
// check returns the authority's refusal wrapped as Start reports it, and a
// check that hangs takes no driver lock, so another invocation's Inspect
// still answers while it runs (#3224).
func TestAuthenticateStartRunsTheStartCheckAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refusal := errors.New("commit author is not the App bot")
	refused := newTestDriver(t, &stubGate{}, newStubExports())
	refused.authority = stubAuthority{startErr: refusal}
	if err := refused.AuthenticateStart(ctx, testInvoke, testStartSpec()); !errors.Is(err, refusal) {
		t.Fatalf("AuthenticateStart = %v, want the authority's refusal", err)
	}

	d := newTestDriver(t, &stubGate{}, newStubExports())
	authority := &stallingStartAuthority{id: testInvoke, reached: make(chan struct{}), release: make(chan struct{})}
	d.authority = authority
	checked := make(chan error, 1)
	go func() { checked <- d.AuthenticateStart(ctx, testInvoke, testStartSpec()) }()
	<-authority.reached
	returnsWithin(t, "another invocation's Inspect", func() {
		if _, err := d.Inspect(ctx, "inv-implement-run-2"); !errors.Is(err, exec.ErrUnknownInvocation) {
			t.Errorf("Inspect of an unstarted invocation = %v, want ErrUnknownInvocation", err)
		}
	})
	close(authority.release)
	if err := <-checked; err != nil {
		t.Fatalf("AuthenticateStart: %v", err)
	}
	if _, err := d.Inspect(ctx, testInvoke); !errors.Is(err, exec.ErrUnknownInvocation) {
		t.Fatalf("Inspect after the check = %v, want ErrUnknownInvocation: the check commits nothing", err)
	}
}

// countRecoveryLaunches makes d's recovery launcher count each recovery it is
// asked to run and suppress it as workflow closure would, so the durable
// intent stays as it is and the count shows whether recovery started.
func countRecoveryLaunches(d *Driver) *atomic.Int32 {
	var launched atomic.Int32
	d.SetRecoveryLauncher(func(context.Context, domain.RunID, func(context.Context) error) error {
		launched.Add(1)
		return ErrWorkflowClosed
	})
	return &launched
}

// TestRestartCurrentCheckHoldsNoDriverLock: after a restart, while one
// preterminal invocation's current-policy re-check hangs, its own Inspect
// reports running, another invocation's Inspect still answers, and recovery
// waits for the check; once released, a later Inspect recovers (#3268).
func TestRestartCurrentCheckHoldsNoDriverLock(t *testing.T) {
	t.Parallel()
	for _, ph := range []phase{phaseSeeding, phaseRunning} {
		t.Run(string(ph), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d := newTestDriver(t, &stubGate{}, newStubExports())
			launched := countRecoveryLaunches(d)
			orphan(t, d, ph, nil)
			orphanInvocation(t, d, quarantineSecond, phaseRunning, nil, specFor(quarantineSecond))
			authority := &stallingStartAuthority{id: testInvoke, reached: make(chan struct{}), release: make(chan struct{})}
			d.authority = authority

			returnsWithin(t, "the restarted invocation's Inspect", func() {
				if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
					t.Errorf("Inspect while its check starts = %+v, %v; want running", status, err)
				}
			})
			<-authority.reached
			returnsWithin(t, "another invocation's Inspect", func() {
				if _, err := d.Inspect(ctx, quarantineSecond); err != nil {
					t.Errorf("Inspect of another invocation = %v", err)
				}
			})
			returnsWithin(t, "the stalled invocation's Inspect", func() {
				if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
					t.Errorf("Inspect while its check hangs = %+v, %v; want running", status, err)
				}
			})
			if got := launched.Load(); got != 0 {
				t.Fatalf("recoveries launched while the check hangs = %d, want none", got)
			}

			close(authority.release)
			if status, err := inspectRecovered(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
				t.Fatalf("Inspect after the check = %+v, %v; want running", status, err)
			}
			if got := launched.Load(); got != 1 {
				t.Fatalf("recoveries launched after the check = %d, want 1", got)
			}
		})
	}
}

// TestRestartCurrentCheckRefusalBlocksRecovery is a Tier A gate test: the
// background re-check of a restarted invocation still refuses one whose
// current authority the authority refuses. A later Inspect returns that
// refusal as the locked re-check did, and recovery never starts (#3268).
func TestRestartCurrentCheckRefusalBlocksRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refusal := errors.New("commit author is not the App bot")
	d := newTestDriver(t, &stubGate{}, newStubExports())
	launched := countRecoveryLaunches(d)
	orphan(t, d, phaseRunning, nil)
	d.authority = stubAuthority{startErr: refusal}

	for range 2 {
		_, err := inspectChecked(t, ctx, d, testInvoke)
		if !errors.Is(err, refusal) || !strings.Contains(err.Error(), "authenticate current intent "+string(testInvoke)+": ") {
			t.Fatalf("Inspect after the refused check = %v, want the authority's refusal as the current intent check", err)
		}
	}
	if got := launched.Load(); got != 0 {
		t.Fatalf("recoveries launched for a refused invocation = %d, want none", got)
	}
}

// TestRestartImportCheckHoldsNoDriverLock: a restarted exported intent with
// a current import start re-checks its import authority, and while that
// check hangs another invocation's Inspect still answers (#3268).
func TestRestartImportCheckHoldsNoDriverLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	launched := countRecoveryLaunches(d)
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-restart-import-check"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	exports.importStarts[testInvoke] = domain.CurrentImportStart{
		InvocationID: testInvoke, AdmissionID: in.Spec.AdmissionID,
	}
	orphanInvocation(t, d, quarantineSecond, phaseRunning, nil, specFor(quarantineSecond))
	authority := &stallingImportAuthority{id: testInvoke, reached: make(chan struct{}), release: make(chan struct{})}
	d.authority = authority

	returnsWithin(t, "the restarted invocation's Inspect", func() {
		if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
			t.Errorf("Inspect while its import check starts = %+v, %v; want running", status, err)
		}
	})
	<-authority.reached
	returnsWithin(t, "another invocation's Inspect", func() {
		if _, err := d.Inspect(ctx, quarantineSecond); err != nil {
			t.Errorf("Inspect of another invocation = %v", err)
		}
	})
	if got := launched.Load(); got != 0 {
		t.Fatalf("recoveries launched while the import check hangs = %d, want none", got)
	}
	close(authority.release)
	d.recoveries.Wait()
	d.mu.Lock()
	check := d.currentChecks[testInvoke]
	d.mu.Unlock()
	if check.state != currentCheckPassed || check.phase != phaseExported {
		t.Fatalf("import check after release = %+v, want passed for the exported phase", check)
	}
}

// TestCloseWaitsForRestartCurrentCheck: Close returns only after a held
// current-policy check returns.
func TestCloseWaitsForRestartCurrentCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newTestDriver(t, &stubGate{}, newStubExports())
		orphan(t, d, phaseRunning, nil)
		authority := &stallingStartAuthority{id: testInvoke, reached: make(chan struct{}), release: make(chan struct{})}
		d.authority = authority
		if status, err := d.Inspect(t.Context(), testInvoke); err != nil || status.Status != exec.StatusRunning {
			t.Fatalf("Inspect = %+v, %v; want running", status, err)
		}
		<-authority.reached
		closed := make(chan error, 1)
		go func() { closed <- d.Close(context.Background()) }()
		synctest.Wait()
		select {
		case err := <-closed:
			t.Fatalf("Close returned while a check is held: %v", err)
		default:
		}
		close(authority.release)
		if err := <-closed; err != nil {
			t.Fatalf("Close: %v", err)
		}
	})
}

// TestRestartCurrentCheckWithEndedContextRecordsNothing: a refusal from a
// check whose context ended is not kept for the next Inspect, which starts a
// new check instead of reporting it (#3268).
func TestRestartCurrentCheckWithEndedContextRecordsNothing(t *testing.T) {
	t.Parallel()
	refusal := errors.New("commit author is not the App bot")
	d := newTestDriver(t, &stubGate{}, newStubExports())
	orphan(t, d, phaseRunning, nil)
	authority := &stallingStartAuthority{
		stubAuthority: stubAuthority{startErr: refusal},
		id:            testInvoke, reached: make(chan struct{}), release: make(chan struct{}),
	}
	d.authority = authority
	ctx, cancel := context.WithCancel(context.Background())
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect = %+v, %v; want running", status, err)
	}
	<-authority.reached
	cancel()
	close(authority.release)
	d.recoveries.Wait()
	if status, err := d.Inspect(context.Background(), testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect after the ended check = %+v, %v; want running from a new check", status, err)
	}
	d.recoveries.Wait()
	if _, err := d.Inspect(context.Background(), testInvoke); !errors.Is(err, refusal) {
		t.Fatalf("Inspect after the new check = %v, want its refusal", err)
	}
}

// TestRecoveryAttemptRechecksOffTheLock: launching recovery consumes the
// passed check, because recovery can drop the authority's cached answer
// (import forgets it). The next Inspect re-checks off the lock, so a
// re-check that then hangs holds neither that Inspect nor another
// invocation's (#3268).
func TestRecoveryAttemptRechecksOffTheLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	launched := countRecoveryLaunches(d)
	orphan(t, d, phaseRunning, nil)
	orphanInvocation(t, d, quarantineSecond, phaseRunning, nil, specFor(quarantineSecond))
	for _, step := range []string{"the restart check", "the first recovery"} {
		if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
			t.Fatalf("Inspect starting %s = %+v, %v; want running", step, status, err)
		}
		d.recoveries.Wait()
	}
	if got := launched.Load(); got != 1 {
		t.Fatalf("recoveries launched = %d, want 1", got)
	}
	authority := &stallingStartAuthority{id: testInvoke, reached: make(chan struct{}), release: make(chan struct{})}
	d.authority = authority
	returnsWithin(t, "Inspect after a recovery attempt", func() {
		if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
			t.Errorf("Inspect after a recovery attempt = %+v, %v; want running", status, err)
		}
	})
	<-authority.reached
	returnsWithin(t, "another invocation's Inspect", func() {
		if _, err := d.Inspect(ctx, quarantineSecond); err != nil {
			t.Errorf("Inspect of another invocation = %v", err)
		}
	})
	close(authority.release)
	d.recoveries.Wait()
}

// TestRestartCurrentCheckRefusalIsBoundToItsPhase: a refusal is reported
// only while the intent stays in the phase its check examined. Once the
// phase moves to one whose gate the refusal does not apply to, here a
// released export with no current import start, the next Inspect checks
// the intent as it is instead of reporting the stale refusal (#3268).
func TestRestartCurrentCheckRefusalIsBoundToItsPhase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refusal := errors.New("commit author is not the App bot")
	d := newTestDriver(t, &stubGate{}, newStubExports())
	orphan(t, d, phaseRunning, nil)
	d.authority = stubAuthority{startErr: refusal}
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()
	orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-phase-moved"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect after the phase moved = %+v, %v; want running from a new check", status, err)
	}
	d.recoveries.Wait()
	d.mu.Lock()
	check := d.currentChecks[testInvoke]
	d.mu.Unlock()
	if check.state != currentCheckPassed || check.phase != phaseExported {
		t.Fatalf("check after the phase moved = %+v, want passed for the exported phase", check)
	}
}

// TestRestartCurrentCheckRetriesAnUnreachableAuthority: while the authority
// can't be reached, Inspect keeps a held restarted intent running and
// launches no recovery; once the authority answers, a later Inspect
// recovers it (#3381).
func TestRestartCurrentCheckRetriesAnUnreachableAuthority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	launched := countRecoveryLaunches(d)
	orphan(t, d, phaseRunning, nil)
	d.authority = stubAuthority{startErr: fmt.Errorf("resolve App bot identity: %w", ErrAuthorityUnavailable)}

	if err := reconcileHeld(t, ctx, d); !errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("held error = %v, want retryable", err)
	}
	for range 3 {
		if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
			t.Fatalf("Inspect while the authority is unreachable = %+v, %v; want running", status, err)
		}
	}
	if got := launched.Load(); got != 0 {
		t.Fatalf("recoveries launched while the authority is unreachable = %d, want none", got)
	}

	// inspectChecked waited for the last check, so no check reads the
	// authority while it is replaced.
	d.authority = stubAuthority{}
	if status, err := inspectRecovered(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect once the authority answers = %+v, %v; want running", status, err)
	}
	if got := launched.Load(); got != 1 {
		t.Fatalf("recoveries launched once the authority answers = %d, want 1", got)
	}
}

// countingSeeder counts FetchBase calls from export recovery and returns err,
// letting a test prove whether recovery started for a phaseExported intent.
type countingSeeder struct {
	calls *atomic.Int32
	err   error
}

func (s countingSeeder) FetchBase(_ context.Context, _, _, _, _ string) error {
	s.calls.Add(1)
	return s.err
}

func (s countingSeeder) FetchBaseWorktree(_ context.Context, _, _, _, _ string) error {
	return s.err
}

// TestRestartCurrentCheckHoldRaisesNoticeAndNeverAbandons covers the held
// current-policy re-check lifecycle across both re-gate branches (running via
// AuthenticateStart, exported via AuthenticateImport): warns on hold start and
// error change, raises exactly one CurrentCheck notice after
// RecoveryNoticeAfter, never abandons even past RecoveryGrace, and resolves
// the notice and starts recovery once the authority answers (#3654).
func TestRestartCurrentCheckHoldRaisesNoticeAndNeverAbandons(t *testing.T) {
	t.Parallel()
	for _, ph := range []phase{phaseRunning, phaseExported} {
		t.Run(string(ph), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			exports := newStubExports()
			d := newTestDriver(t, &stubGate{}, exports)
			var recoveryStarts *atomic.Int32
			handler := &captureHandler{}
			d.logger = slog.New(handler)
			now := fixedNow
			d.now = func() time.Time { return now }
			notices := &recoveryStallRecorder{}
			d.recoveryStall = notices.hook

			var in intent
			if ph == phaseExported {
				recoveryStarts = &atomic.Int32{}
				d.seeder = countingSeeder{calls: recoveryStarts, err: errors.New("fetch import base: network down")}
				in = orphan(t, d, phaseExported, &releasedExport{
					Dir:             survivingExportDir(t),
					Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
					ObservedBaseSHA: testBase.BaseSHA,
				})
				exports.importStarts[testInvoke] = domain.CurrentImportStart{
					InvocationID: testInvoke, AdmissionID: in.Spec.AdmissionID,
				}
			} else {
				recoveryStarts = countRecoveryLaunches(d)
				in = orphan(t, d, phaseRunning, nil)
			}

			setAuthorityErr := func(err error) {
				if ph == phaseExported {
					d.authority = stubAuthority{importErr: err}
				} else {
					d.authority = stubAuthority{startErr: err}
				}
			}
			warnCount := func() int {
				n := 0
				for _, rec := range handler.snapshot() {
					if rec.level == slog.LevelWarn && rec.msg == "stage current-policy check held" {
						n++
					}
				}
				return n
			}

			firstErr := fmt.Errorf("resolve App bot identity: %s: dial tcp: %w",
				strings.Repeat("x", maxSummaryBytes), ErrAuthorityUnavailable)
			secondErr := fmt.Errorf("resolve App bot identity: x509 bad cert: %w", ErrAuthorityUnavailable)

			passes := []struct {
				at        time.Duration
				err       error
				wantWarns int
			}{
				{0, firstErr, 1},
				{time.Minute, firstErr, 1},
				{defaultRecoveryNoticeAfter - time.Second, firstErr, 1},
				{defaultRecoveryNoticeAfter, firstErr, 1},
				{defaultRecoveryNoticeAfter + time.Minute, secondErr, 2},
				{defaultRecoveryGrace * 3, secondErr, 2},
			}
			for i, pass := range passes {
				now = fixedNow.Add(pass.at)
				setAuthorityErr(pass.err)
				if status, err := inspectChecked(t, ctx, d, in.InvocationID); err != nil || status.Status != exec.StatusRunning {
					t.Fatalf("pass %d Inspect while held = %+v, %v; want running", i, status, err)
				}
				calls := notices.snapshot()
				if pass.at < defaultRecoveryNoticeAfter && len(calls) != 0 {
					t.Fatalf("pass %d at %s raised %+v before notice bound", i, pass.at, calls)
				}
				if pass.at >= defaultRecoveryNoticeAfter && len(calls) != 1 {
					t.Fatalf("pass %d at %s notices = %+v, want exactly one raise", i, pass.at, calls)
				}
				if got := warnCount(); got != pass.wantWarns {
					t.Fatalf("pass %d warn count = %d, want %d", i, got, pass.wantWarns)
				}
			}

			wantCause := currentAuthorityFailure(
				fmt.Errorf("authenticate current intent %s: %w", in.InvocationID, firstErr),
			).Error()
			if ph == phaseExported {
				wantCause = currentAuthorityFailure(
					fmt.Errorf("authenticate current import %s: %w", in.InvocationID, firstErr),
				).Error()
			}
			wantErr := truncateFailureSummary(wantCause)
			if len(wantCause) <= maxSummaryBytes || wantErr == wantCause {
				t.Fatalf("test error must exceed maxSummaryBytes (%d): len=%d", maxSummaryBytes, len(wantCause))
			}

			calls := notices.snapshot()
			want := RecoveryStall{
				InvocationID: in.InvocationID, RunID: in.RunID, Phase: string(ph),
				Elapsed: defaultRecoveryNoticeAfter, Grace: 0,
				Error: wantErr, Stalled: true, CurrentCheck: true,
			}
			if calls[0] != want {
				t.Fatalf("raised notice = %+v, want %+v", calls[0], want)
			}
			if got := recoveryStarts.Load(); got != 0 {
				t.Fatalf("recoveries started while held = %d, want none", got)
			}
			if len(exports.outcomes) != 0 {
				t.Fatalf("held intent committed %d outcomes past grace, want none", len(exports.outcomes))
			}
			d.mu.Lock()
			stored, err := d.loadIntentAdmission(ctx, in.InvocationID)
			d.mu.Unlock()
			if err != nil || stored.Phase != ph || stored.Result != nil {
				t.Fatalf("intent after hold past grace = %+v, %v; want phase %s with no result", stored, err, ph)
			}

			// Authority answers: the hold ends, the notice resolves, and
			// recovery starts.
			d.authority = stubAuthority{}
			if status, err := inspectRecovered(t, ctx, d, in.InvocationID); err != nil || status.Status != exec.StatusRunning {
				t.Fatalf("Inspect once authority answers = %+v, %v; want running", status, err)
			}
			if got := recoveryStarts.Load(); got != 1 {
				t.Fatalf("recoveries started once authority answers = %d, want 1", got)
			}
			calls = notices.snapshot()
			if len(calls) != 2 || calls[1] != (RecoveryStall{InvocationID: in.InvocationID}) {
				t.Fatalf("notices after hold ended = %+v, want one raise then one resolve", calls)
			}
		})
	}
}

// TestRestartCurrentCheckHoldResolvesOnRefusalAndTerminal proves a held
// re-check's notice also resolves when the re-check ends in a refusal or when
// the invocation turns terminal (#3654).
func TestRestartCurrentCheckHoldResolvesOnRefusalAndTerminal(t *testing.T) {
	t.Parallel()
	t.Run("refusal", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		d := newTestDriver(t, &stubGate{}, newStubExports())
		launched := countRecoveryLaunches(d)
		now := fixedNow
		d.now = func() time.Time { return now }
		notices := &recoveryStallRecorder{}
		d.recoveryStall = notices.hook
		orphan(t, d, phaseRunning, nil)
		d.authority = stubAuthority{startErr: fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)}

		if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
			t.Fatalf("first Inspect: %v", err)
		}
		now = fixedNow.Add(defaultRecoveryNoticeAfter)
		if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
			t.Fatalf("Inspect at notice bound: %v", err)
		}
		if calls := notices.snapshot(); len(calls) != 1 || !calls[0].Stalled || !calls[0].CurrentCheck {
			t.Fatalf("notices before refusal = %+v, want one CurrentCheck raise", calls)
		}

		refusal := errors.New("commit author is not the App bot")
		d.authority = stubAuthority{startErr: refusal}
		if _, err := inspectChecked(t, ctx, d, testInvoke); !errors.Is(err, refusal) {
			t.Fatalf("Inspect after refusal = %v, want %v", err, refusal)
		}
		if got := launched.Load(); got != 0 {
			t.Fatalf("recoveries launched after refusal = %d, want none", got)
		}
		calls := notices.snapshot()
		if len(calls) != 2 || calls[1] != (RecoveryStall{InvocationID: testInvoke}) {
			t.Fatalf("notices after refusal = %+v, want raise then resolve", calls)
		}
	})

	t.Run("terminal", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		gate := &stubGate{
			cancelFn:       func(string) error { return ward.ErrJournalRecordNotFound },
			handoffStarted: func(string) (bool, error) { return false, nil },
		}
		d := newTestDriver(t, gate, newStubExports())
		now := fixedNow
		d.now = func() time.Time { return now }
		notices := &recoveryStallRecorder{}
		d.recoveryStall = notices.hook
		orphan(t, d, phaseRunning, nil)
		d.authority = stubAuthority{startErr: fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)}

		if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
			t.Fatalf("first Inspect: %v", err)
		}
		now = fixedNow.Add(defaultRecoveryNoticeAfter)
		if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
			t.Fatalf("Inspect at notice bound: %v", err)
		}
		if calls := notices.snapshot(); len(calls) != 1 || !calls[0].Stalled || !calls[0].CurrentCheck {
			t.Fatalf("notices before terminal = %+v, want one CurrentCheck raise", calls)
		}

		if err := d.Cancel(ctx, testInvoke); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusCanceled {
			t.Fatalf("Inspect after Cancel = %+v, %v; want canceled", status, err)
		}
		calls := notices.snapshot()
		if len(calls) != 2 || calls[1] != (RecoveryStall{InvocationID: testInvoke}) {
			t.Fatalf("notices after terminal = %+v, want raise then resolve", calls)
		}
		d.mu.Lock()
		_, leaked := d.currentCheckHolds[testInvoke]
		d.mu.Unlock()
		if leaked {
			t.Fatal("terminal Inspect left a current-check hold in memory")
		}
	})
}

// TestRestartCurrentCheckHoldRetriesFailedNoticeRaise proves a failed raise
// hook is retried on the next failed check, and that the hold's end still
// resolves even if the raise failed (#3654).
func TestRestartCurrentCheckHoldRetriesFailedNoticeRaise(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	countRecoveryLaunches(d)
	now := fixedNow
	d.now = func() time.Time { return now }
	notices := &recoveryStallRecorder{}
	d.recoveryStall = notices.hook
	orphan(t, d, phaseRunning, nil)
	d.authority = stubAuthority{startErr: fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)}

	if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
		t.Fatalf("first Inspect: %v", err)
	}
	now = fixedNow.Add(defaultRecoveryNoticeAfter)
	notices.setFail(errors.New("store busy"))
	if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
		t.Fatalf("Inspect with failing hook: %v", err)
	}
	notices.setFail(nil)
	now = fixedNow.Add(defaultRecoveryNoticeAfter + time.Minute)
	if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
		t.Fatalf("Inspect retrying raise: %v", err)
	}
	calls := notices.snapshot()
	if len(calls) != 2 || !calls[0].Stalled || !calls[0].CurrentCheck ||
		!calls[1].Stalled || !calls[1].CurrentCheck {
		t.Fatalf("notices after failed raise and retry = %+v, want two CurrentCheck raises", calls)
	}

	// Ending the hold resolves it.
	d.authority = stubAuthority{}
	if _, err := inspectRecovered(t, ctx, d, testInvoke); err != nil {
		t.Fatalf("Inspect after hold ended: %v", err)
	}
	calls = notices.snapshot()
	if len(calls) != 3 || calls[2] != (RecoveryStall{InvocationID: testInvoke}) {
		t.Fatalf("notices after hold ended = %+v, want two raises then one resolve", calls)
	}

	// Even when no retry succeeds before the hold ends, the hold's end still
	// resolves whatever the failed raise may have filed.
	d2 := newTestDriver(t, &stubGate{}, newStubExports())
	countRecoveryLaunches(d2)
	now2 := fixedNow
	d2.now = func() time.Time { return now2 }
	notices2 := &recoveryStallRecorder{}
	d2.recoveryStall = notices2.hook
	orphan(t, d2, phaseRunning, nil)
	d2.authority = stubAuthority{startErr: fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)}
	if _, err := inspectChecked(t, ctx, d2, testInvoke); err != nil {
		t.Fatalf("d2 first Inspect: %v", err)
	}
	now2 = fixedNow.Add(defaultRecoveryNoticeAfter)
	notices2.setFail(errors.New("store busy"))
	if _, err := inspectChecked(t, ctx, d2, testInvoke); err != nil {
		t.Fatalf("d2 Inspect with failing hook: %v", err)
	}
	notices2.setFail(nil)
	d2.authority = stubAuthority{}
	if _, err := inspectRecovered(t, ctx, d2, testInvoke); err != nil {
		t.Fatalf("d2 Inspect after hold ended: %v", err)
	}
	calls2 := notices2.snapshot()
	if len(calls2) != 2 || !calls2[0].Stalled || calls2[1] != (RecoveryStall{InvocationID: testInvoke}) {
		t.Fatalf("d2 notices = %+v, want failed raise then resolve", calls2)
	}
}

// TestRestartCurrentCheckHoldClockIsSeparateFromRecoveryGrace proves a hold
// longer than RecoveryGrace never eats into export recovery's own grace clock:
// once the authority answers, the first retryable recovery failure defers
// rather than abandoning at once (#3654).
func TestRestartCurrentCheckHoldClockIsSeparateFromRecoveryGrace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	d.seeder = stubSeeder{err: errors.New("fetch import base: network down")}
	now := fixedNow
	d.now = func() time.Time { return now }
	notices := &recoveryStallRecorder{}
	d.recoveryStall = notices.hook
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir:             survivingExportDir(t),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	exports.importStarts[testInvoke] = domain.CurrentImportStart{
		InvocationID: testInvoke, AdmissionID: in.Spec.AdmissionID,
	}
	d.authority = stubAuthority{importErr: fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)}

	// Hold longer than RecoveryGrace.
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("first Inspect while held = %+v, %v; want running", status, err)
	}
	now = fixedNow.Add(defaultRecoveryGrace * 2)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect after long hold = %+v, %v; want running", status, err)
	}
	if calls := notices.snapshot(); len(calls) != 1 || !calls[0].CurrentCheck {
		t.Fatalf("notices during long hold = %+v, want one CurrentCheck raise", calls)
	}

	// Authority answers; recovery fails retryably and must defer, not abandon.
	d.authority = stubAuthority{}
	recoveryStart := now
	if status, err := inspectRecovered(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("first recovery failure after long hold = %+v, %v; want running (deferred)", status, err)
	}
	if len(exports.outcomes) != 0 {
		t.Fatalf("first recovery failure abandoned immediately: %d outcomes", len(exports.outcomes))
	}
	if calls := notices.snapshot(); len(calls) != 2 || calls[1] != (RecoveryStall{InvocationID: testInvoke}) {
		t.Fatalf("notices after hold ended = %+v, want hold raise then resolve", calls)
	}

	// Still under recovery's own grace: defers and raises the export-recovery
	// notice (CurrentCheck clear).
	now = recoveryStart.Add(defaultRecoveryGrace - time.Minute)
	if status, err := inspectRecovered(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("recovery failure before its own grace = %+v, %v; want running", status, err)
	}
	if len(exports.outcomes) != 0 {
		t.Fatalf("recovery abandoned before its own grace: %d outcomes", len(exports.outcomes))
	}
	calls := notices.snapshot()
	if len(calls) != 3 || !calls[2].Stalled || calls[2].CurrentCheck || calls[2].Grace != defaultRecoveryGrace {
		t.Fatalf("notices during export deferral = %+v, want export-recovery raise third", calls)
	}

	// Past recovery's own grace: abandons and resolves.
	now = recoveryStart.Add(defaultRecoveryGrace + time.Minute)
	if status, err := inspectRecovered(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusFailed {
		t.Fatalf("recovery past its own grace = %+v, %v; want failed", status, err)
	}
	if len(exports.outcomes) != 1 {
		t.Fatalf("outcomes after recovery grace = %d, want 1", len(exports.outcomes))
	}
}

// TestRestartCurrentCheckHoldResolvesDespiteUnnoticedDeferral covers the
// reachable sequence that requires per-source notice flags: an exported intent
// fails recovery retryably once (creating an unnoticed deferral and consuming
// the passed check), then its re-checks are held past RecoveryNoticeAfter.
// When the authority answers while the clock is still inside RecoveryGrace
// from the deferral's first failure, the hold's notice must resolve even
// though the earlier deferral entry still exists (#3654).
func TestRestartCurrentCheckHoldResolvesDespiteUnnoticedDeferral(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	d.seeder = stubSeeder{err: errors.New("fetch import base: network down")}
	now := fixedNow
	d.now = func() time.Time { return now }
	notices := &recoveryStallRecorder{}
	d.recoveryStall = notices.hook
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir:             survivingExportDir(t),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	exports.importStarts[testInvoke] = domain.CurrentImportStart{
		InvocationID: testInvoke, AdmissionID: in.Spec.AdmissionID,
	}

	// First recovery fails retryably once: leaves an unnoticed deferral in
	// deferred and consumes the passed current-policy check.
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting first recovery = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()
	d.mu.Lock()
	deferral, deferred := d.deferred[testInvoke]
	_, hasCheck := d.currentChecks[testInvoke]
	d.mu.Unlock()
	if !deferred || deferral.noticed || hasCheck {
		t.Fatalf("after first retryable recovery: deferred=%v noticed=%v hasCheck=%v, want unnoticed deferral and consumed check",
			deferred, deferral.noticed, hasCheck)
	}
	if calls := notices.snapshot(); len(calls) != 0 {
		t.Fatalf("notices after unnoticed deferral = %+v, want none", calls)
	}

	// Re-checks are held past RecoveryNoticeAfter while staying well inside
	// RecoveryGrace measured from the deferral's first failure.
	d.authority = stubAuthority{importErr: fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)}
	now = fixedNow.Add(time.Minute)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting hold = %+v, %v; want running", status, err)
	}
	now = fixedNow.Add(time.Minute + defaultRecoveryNoticeAfter)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect raising hold notice = %+v, %v; want running", status, err)
	}
	if calls := notices.snapshot(); len(calls) != 1 || !calls[0].Stalled || !calls[0].CurrentCheck {
		t.Fatalf("notices after hold bound = %+v, want one CurrentCheck raise", calls)
	}

	// Authority answers while the deferral is still within RecoveryGrace: the
	// hold's notice must resolve before recovery resumes, even though the
	// earlier deferral entry remains in deferred.
	d.authority = stubAuthority{}
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect after authority answers = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()

	if len(exports.outcomes) != 0 {
		t.Fatalf("outcomes inside RecoveryGrace = %d, want none (deferral must not abandon)", len(exports.outcomes))
	}
	d.mu.Lock()
	_, deferred = d.deferred[testInvoke]
	_, held := d.currentCheckHolds[testInvoke]
	d.mu.Unlock()
	if !deferred || held {
		t.Fatalf("post-answer state: deferred=%v held=%v, want active deferral and cleared hold", deferred, held)
	}
	calls := notices.snapshot()
	if len(calls) != 3 ||
		!calls[0].Stalled || !calls[0].CurrentCheck ||
		calls[1] != (RecoveryStall{InvocationID: testInvoke}) ||
		!calls[2].Stalled || calls[2].CurrentCheck || calls[2].Grace != defaultRecoveryGrace {
		t.Fatalf("notices after authority answers = %+v, want CurrentCheck raise, resolve, then export-recovery raise", calls)
	}
}

// gatingSeeder fails FetchBase with err, pausing one armed call until release
// closes so a test can order work while export recovery is in flight.
type gatingSeeder struct {
	mu      sync.Mutex
	err     error
	entered chan struct{}
	release chan struct{}
}

func (s *gatingSeeder) arm(entered, release chan struct{}) {
	s.mu.Lock()
	s.entered = entered
	s.release = release
	s.mu.Unlock()
}

func (s *gatingSeeder) FetchBase(_ context.Context, _, _, _, _ string) error {
	s.mu.Lock()
	entered, release := s.entered, s.release
	s.entered, s.release = nil, nil
	err := s.err
	s.mu.Unlock()
	if entered != nil {
		close(entered)
		<-release
	}
	return err
}

func (s *gatingSeeder) FetchBaseWorktree(_ context.Context, _, _, _, _ string) error {
	return s.err
}

// switchableAuthority lets a test change AuthenticateImport's error while
// another goroutine is running recovery, without racing on Driver.authority.
type switchableAuthority struct {
	stubAuthority
	mu        sync.Mutex
	importErr error
}

func (a *switchableAuthority) setImportErr(err error) {
	a.mu.Lock()
	a.importErr = err
	a.mu.Unlock()
}

func (a *switchableAuthority) AuthenticateImport(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) error {
	a.mu.Lock()
	err := a.importErr
	a.mu.Unlock()
	if err != nil {
		return err
	}
	return a.stubAuthority.AuthenticateImport(ctx, id, spec)
}

// notifyOnMsgHandler invokes onMatch whenever a log record carries msg, so a
// test can synchronize on a background check's post-unlock log without polling.
type notifyOnMsgHandler struct {
	msg     string
	onMatch func()
}

func (h *notifyOnMsgHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *notifyOnMsgHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message == h.msg {
		h.onMatch()
	}
	return nil
}

func (h *notifyOnMsgHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *notifyOnMsgHandler) WithGroup(string) slog.Handler      { return h }

// pauseStaleResolve starts a concurrent resolveRecoveryNotices call that pauses
// in d.recoveryStall after snapshotting ended notices, while other calls pass
// straight through to notices. It returns once the resolver is paused; calling
// the returned function lets the stale resolve land and waits for it to return.
func pauseStaleResolve(
	t *testing.T, ctx context.Context, d *Driver, notices *recoveryStallRecorder,
) func() {
	t.Helper()
	type staleKey struct{}
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	var enterOnce sync.Once
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		releaseOnce()
		<-done
	})
	d.recoveryStall = func(hookCtx context.Context, report RecoveryStall) error {
		if hookCtx.Value(staleKey{}) != nil {
			enterOnce.Do(func() { close(entered) })
			<-release
		}
		return notices.hook(hookCtx, report)
	}
	go func() {
		defer close(done)
		d.resolveRecoveryNotices(context.WithValue(ctx, staleKey{}, true))
	}()
	<-entered
	return func() {
		releaseOnce()
		<-done
	}
}

// TestRestartCurrentCheckStaleResolveReopensNewExportNotice covers the window
// where a concurrent resolveRecoveryNotices snapshots an ended hold under mu,
// waits outside mu while recovery files a new export-recovery notice for the
// same invocation, and then lands its stale resolve: the invocation keeps its
// recoveryNotices entry and clears the deferral's noticed mark so the next
// failing recovery pass inside the grace raises the export notice again (#3654).
func TestRestartCurrentCheckStaleResolveReopensNewExportNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	d.seeder = stubSeeder{err: errors.New("fetch import base: network down")}
	now := fixedNow
	d.now = func() time.Time { return now }
	notices := &recoveryStallRecorder{}
	d.recoveryStall = notices.hook
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir:             survivingExportDir(t),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	exports.importStarts[testInvoke] = domain.CurrentImportStart{
		InvocationID: testInvoke, AdmissionID: in.Spec.AdmissionID,
	}

	// First recovery fails retryably once: leaves an unnoticed deferral at t=0.
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting first recovery = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()

	// Hold the re-check past RecoveryNoticeAfter so the hold raises a notice.
	d.authority = stubAuthority{importErr: fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)}
	now = fixedNow.Add(time.Minute)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting hold = %+v, %v; want running", status, err)
	}
	now = fixedNow.Add(time.Minute + defaultRecoveryNoticeAfter)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect raising hold notice = %+v, %v; want running", status, err)
	}

	// Let the re-check pass after its starting Inspect has returned, so the
	// hold ends while its notice is still unresolved in recoveryNotices.
	passing := &stallingImportAuthority{
		id: testInvoke, reached: make(chan struct{}), release: make(chan struct{}),
	}
	d.authority = passing
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting passing check = %+v, %v; want running", status, err)
	}
	<-passing.reached
	close(passing.release)
	d.recoveries.Wait()

	// A concurrent resolver snapshots testInvoke as ended and pauses before its
	// store write lands.
	finishStale := pauseStaleResolve(t, ctx, d, notices)

	// While the stale resolver waits, Inspect resolves the hold and starts
	// recovery; the deferral is already past RecoveryNoticeAfter, so this pass
	// files the export-recovery notice.
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting recovery during stale resolve = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()

	// The stale resolve lands and closes the newly filed export notice.
	finishStale()

	d.mu.Lock()
	notice, tracked := d.recoveryNotices[testInvoke]
	d.mu.Unlock()
	if !tracked || !notice.deferral {
		t.Fatalf("recoveryNotices after stale resolve = (%+v, %v), want active deferral entry kept", notice, tracked)
	}

	// The next failing recovery pass inside the grace must raise the export
	// notice again rather than staying silent until abandonment.
	now = fixedNow.Add(time.Minute + defaultRecoveryNoticeAfter + time.Minute)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect on next failing recovery pass = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()

	calls := notices.snapshot()
	if len(calls) != 5 ||
		!calls[0].Stalled || !calls[0].CurrentCheck ||
		calls[1] != (RecoveryStall{InvocationID: testInvoke}) ||
		!calls[2].Stalled || calls[2].CurrentCheck || calls[2].Grace != defaultRecoveryGrace ||
		calls[3] != (RecoveryStall{InvocationID: testInvoke}) ||
		!calls[4].Stalled || calls[4].CurrentCheck || calls[4].Grace != defaultRecoveryGrace {
		t.Fatalf("notices across stale resolve = %+v, want hold raise, resolve, export raise, stale resolve, then export re-raise", calls)
	}
}

// TestRestartCurrentCheckStaleResolveReopensNewHoldNotice covers the hold half
// of the stale-resolve window: a concurrent resolveRecoveryNotices snapshots
// ended hold A and pauses in the hook while a later Inspect resolves A and a
// new hold B raises its notice; when the stale resolve lands, hold B keeps its
// recoveryNotices entry and clears its noticed mark so the next failing check
// raises again and hold B's end still resolves (#3654).
func TestRestartCurrentCheckStaleResolveReopensNewHoldNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	countRecoveryLaunches(d)
	now := fixedNow
	d.now = func() time.Time { return now }
	notices := &recoveryStallRecorder{}
	d.recoveryStall = notices.hook
	orphan(t, d, phaseRunning, nil)
	unavailable := fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)

	// Hold A is noticed past RecoveryNoticeAfter.
	d.authority = stubAuthority{startErr: unavailable}
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting hold A = %+v, %v; want running", status, err)
	}
	now = fixedNow.Add(defaultRecoveryNoticeAfter)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect raising hold A notice = %+v, %v; want running", status, err)
	}

	// Pass the check after its starting Inspect returns so hold A ends while
	// its notice is still unresolved in recoveryNotices.
	passing := &stallingStartAuthority{
		id: testInvoke, reached: make(chan struct{}), release: make(chan struct{}),
	}
	d.authority = passing
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting passing check = %+v, %v; want running", status, err)
	}
	<-passing.reached
	close(passing.release)
	d.recoveries.Wait()

	// A concurrent resolver snapshots ended hold A and pauses in the hook.
	finishStale := pauseStaleResolve(t, ctx, d, notices)

	// Inspect resolves hold A and launches inert recovery, consuming the passed check.
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect resolving hold A during stale resolve = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()

	// A new hold B starts and raises its notice once past RecoveryNoticeAfter.
	d.authority = stubAuthority{startErr: unavailable}
	now = fixedNow.Add(defaultRecoveryNoticeAfter + time.Minute)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting hold B = %+v, %v; want running", status, err)
	}
	now = fixedNow.Add(2*defaultRecoveryNoticeAfter + time.Minute)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect raising hold B notice = %+v, %v; want running", status, err)
	}

	// The stale resolve lands and closes hold B's notice.
	finishStale()

	d.mu.Lock()
	notice, tracked := d.recoveryNotices[testInvoke]
	d.mu.Unlock()
	if !tracked || !notice.currentCheck {
		t.Fatalf("recoveryNotices after stale resolve = (%+v, %v), want active current-check entry kept", notice, tracked)
	}

	// The next failing check must raise again.
	now = fixedNow.Add(2*defaultRecoveryNoticeAfter + 2*time.Minute)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect on next failing check = %+v, %v; want running", status, err)
	}

	// Ending hold B must still resolve its notice.
	d.authority = stubAuthority{}
	if status, err := inspectRecovered(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect after hold B ended = %+v, %v; want running", status, err)
	}

	d.mu.Lock()
	_, stillTracked := d.recoveryNotices[testInvoke]
	d.mu.Unlock()
	if stillTracked {
		t.Fatal("recoveryNotices still tracks invocation after hold B resolved")
	}

	calls := notices.snapshot()
	if len(calls) != 6 ||
		!calls[0].Stalled || !calls[0].CurrentCheck ||
		calls[1] != (RecoveryStall{InvocationID: testInvoke}) ||
		!calls[2].Stalled || !calls[2].CurrentCheck ||
		calls[3] != (RecoveryStall{InvocationID: testInvoke}) ||
		!calls[4].Stalled || !calls[4].CurrentCheck ||
		calls[5] != (RecoveryStall{InvocationID: testInvoke}) {
		t.Fatalf("notices across stale resolve = %+v, want hold A raise, resolve, hold B raise, stale resolve, hold B re-raise, then resolve", calls)
	}
}

// TestRestartCurrentCheckDeferredNoticeResolvesDespiteUnnoticedHold is the
// mirror of TestRestartCurrentCheckHoldResolvesDespiteUnnoticedDeferral: a
// noticed export deferral that ends while an unnoticed current-policy hold
// exists must still resolve its notice (#3654).
func TestRestartCurrentCheckDeferredNoticeResolvesDespiteUnnoticedHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	seeder := &gatingSeeder{err: errors.New("fetch import base: network down")}
	d.seeder = seeder
	auth := &switchableAuthority{}
	d.authority = auth
	now := fixedNow
	d.now = func() time.Time { return now }
	notices := &recoveryStallRecorder{}
	d.recoveryStall = notices.hook
	holdRecorded := make(chan struct{})
	var holdOnce sync.Once
	d.logger = slog.New(&notifyOnMsgHandler{
		msg:     "stage current-policy check held",
		onMatch: func() { holdOnce.Do(func() { close(holdRecorded) }) },
	})
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir:             survivingExportDir(t),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	exports.importStarts[testInvoke] = domain.CurrentImportStart{
		InvocationID: testInvoke, AdmissionID: in.Spec.AdmissionID,
	}

	// Deferral starts at t=0 and raises its notice at RecoveryNoticeAfter.
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting deferral = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()
	now = fixedNow.Add(defaultRecoveryNoticeAfter)
	if status, err := inspectChecked(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect raising deferral notice = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()
	if calls := notices.snapshot(); len(calls) != 1 || !calls[0].Stalled || calls[0].CurrentCheck {
		t.Fatalf("notices after deferral bound = %+v, want one export-recovery raise", calls)
	}

	// Past RecoveryGrace, pass the current-policy check and launch recovery,
	// pausing it in FetchBase so a concurrent Inspect can record an unnoticed
	// hold while recovery is still in flight.
	now = fixedNow.Add(defaultRecoveryGrace + time.Minute)
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect running check past grace = %+v, %v; want running", status, err)
	}
	d.recoveries.Wait()

	entered, release := make(chan struct{}), make(chan struct{})
	seeder.arm(entered, release)
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting final recovery = %+v, %v; want running", status, err)
	}
	<-entered

	// Authority becomes unreachable while recovery is in flight: Inspect starts
	// a fresh current-policy check that records an unnoticed hold.
	auth.setImportErr(fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable))
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting unnoticed hold = %+v, %v; want running", status, err)
	}
	<-holdRecorded

	d.mu.Lock()
	hold, held := d.currentCheckHolds[testInvoke]
	deferral, deferred := d.deferred[testInvoke]
	notice := d.recoveryNotices[testInvoke]
	d.mu.Unlock()
	if !held || hold.noticed || !deferred || !deferral.noticed || notice != (recoveryNotice{deferral: true}) {
		t.Fatalf("state before abandonment: held=%v holdNoticed=%v deferred=%v deferralNoticed=%v notice=%+v",
			held, hold.noticed, deferred, deferral.noticed, notice)
	}

	// Releasing recovery abandons the export and clears deferred while the
	// unnoticed hold still exists; the deferral's notice must still resolve.
	close(release)
	d.recoveries.Wait()

	calls := notices.snapshot()
	if len(calls) != 2 || !calls[0].Stalled || calls[0].CurrentCheck ||
		calls[1] != (RecoveryStall{InvocationID: testInvoke}) {
		t.Fatalf("notices after abandonment with unnoticed hold = %+v, want export raise then resolve", calls)
	}
	d.mu.Lock()
	_, stillHeld := d.currentCheckHolds[testInvoke]
	_, stillDeferred := d.deferred[testInvoke]
	_, stillNoticed := d.recoveryNotices[testInvoke]
	d.mu.Unlock()
	if !stillHeld || stillDeferred || stillNoticed {
		t.Fatalf("post-abandonment state: held=%v deferred=%v noticed=%v, want unnoticed hold left and notice cleared",
			stillHeld, stillDeferred, stillNoticed)
	}
}

// TestRestartCurrentCheckHoldResolvesBeforeRecoveryLaunches proves Inspect
// resolves an ended hold's notice before startRecovery launches recovery, so
// recovery cannot open a new deferral notice while the hold's resolve is still
// waiting to run (#3654).
func TestRestartCurrentCheckHoldResolvesBeforeRecoveryLaunches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		gate := &stubGate{
			handoffStarted: func(string) (bool, error) { return true, nil },
		}
		d := newTestDriver(t, gate, newStubExports())
		launched := countRecoveryLaunches(d)
		now := fixedNow
		d.now = func() time.Time { return now }
		orphan(t, d, phaseRunning, nil)
		d.authority = stubAuthority{startErr: fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)}

		var (
			mu               sync.Mutex
			calls            []RecoveryStall
			resolveEntered   = make(chan struct{})
			allowResolve     = make(chan struct{})
			blockResolveOnce sync.Once
		)
		releaseResolve := sync.OnceFunc(func() { close(allowResolve) })
		defer releaseResolve()

		d.recoveryStall = func(_ context.Context, report RecoveryStall) error {
			if !report.Stalled {
				blockResolveOnce.Do(func() { close(resolveEntered) })
				<-allowResolve
			}
			mu.Lock()
			calls = append(calls, report)
			mu.Unlock()
			return nil
		}

		// Hold past RecoveryNoticeAfter so the hold raises a notice.
		if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
			t.Fatalf("first Inspect: %v", err)
		}
		now = fixedNow.Add(defaultRecoveryNoticeAfter)
		if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
			t.Fatalf("Inspect at notice bound: %v", err)
		}

		// Pass the check after its starting Inspect returns so the resolve is
		// still pending when the recovery-launching Inspect runs.
		passing := &stallingStartAuthority{
			id: testInvoke, reached: make(chan struct{}), release: make(chan struct{}),
		}
		d.authority = passing
		if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
			t.Fatalf("Inspect starting passing check = %+v, %v; want running", status, err)
		}
		<-passing.reached
		close(passing.release)
		d.recoveries.Wait()

		// Hold the resolve hook open; synctest.Wait lets any already-launched
		// recovery goroutine run to completion, proving none launched before
		// the resolve was heard.
		inspectDone := make(chan error, 1)
		go func() {
			_, err := d.Inspect(ctx, testInvoke)
			inspectDone <- err
		}()
		<-resolveEntered
		synctest.Wait()
		launchedDuringResolve := launched.Load()

		releaseResolve()
		if err := <-inspectDone; err != nil {
			t.Fatalf("Inspect after check passed: %v", err)
		}
		d.recoveries.Wait()

		if launchedDuringResolve != 0 {
			t.Fatalf("recoveries launched before hold resolve returned = %d, want 0", launchedDuringResolve)
		}
		if got := launched.Load(); got != 1 {
			t.Fatalf("recoveries launched after hold resolved = %d, want 1", got)
		}
		mu.Lock()
		gotCalls := append([]RecoveryStall(nil), calls...)
		mu.Unlock()
		if len(gotCalls) != 2 || !gotCalls[0].Stalled || !gotCalls[0].CurrentCheck ||
			gotCalls[1] != (RecoveryStall{InvocationID: testInvoke}) {
			t.Fatalf("notices = %+v, want CurrentCheck raise then resolve", gotCalls)
		}
	})
}

// TestRestartCurrentCheckEndedContextLeavesHoldUnchanged proves a check whose
// context ended neither starts a hold nor ends an active one (#3654).
func TestRestartCurrentCheckEndedContextLeavesHoldUnchanged(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	now := fixedNow
	d.now = func() time.Time { return now }
	notices := &recoveryStallRecorder{}
	d.recoveryStall = notices.hook
	orphan(t, d, phaseRunning, nil)
	unavailable := fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)

	// Ended context before any hold starts no hold.
	stallingFail := &stallingStartAuthority{
		stubAuthority: stubAuthority{startErr: unavailable},
		id:            testInvoke, reached: make(chan struct{}), release: make(chan struct{}),
	}
	d.authority = stallingFail
	ctx1, cancel1 := context.WithCancel(context.Background())
	if status, err := d.Inspect(ctx1, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting canceled check = %+v, %v; want running", status, err)
	}
	<-stallingFail.reached
	cancel1()
	close(stallingFail.release)
	d.recoveries.Wait()
	d.mu.Lock()
	_, held := d.currentCheckHolds[testInvoke]
	d.mu.Unlock()
	if held {
		t.Fatal("ended-context check started a hold")
	}

	// Establish a noticed hold, then run a check whose context ends even when
	// the authority returns nil: the hold must stay active and unresolved.
	d.authority = stubAuthority{startErr: unavailable}
	if _, err := inspectChecked(t, context.Background(), d, testInvoke); err != nil {
		t.Fatalf("Inspect starting hold: %v", err)
	}
	now = fixedNow.Add(defaultRecoveryNoticeAfter)
	if _, err := inspectChecked(t, context.Background(), d, testInvoke); err != nil {
		t.Fatalf("Inspect raising notice: %v", err)
	}
	if calls := notices.snapshot(); len(calls) != 1 || !calls[0].Stalled {
		t.Fatalf("notices after raise = %+v, want one raise", calls)
	}

	stallingPass := &stallingStartAuthority{
		id: testInvoke, reached: make(chan struct{}), release: make(chan struct{}),
	}
	d.authority = stallingPass
	ctx2, cancel2 := context.WithCancel(context.Background())
	if status, err := d.Inspect(ctx2, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect starting second canceled check = %+v, %v; want running", status, err)
	}
	<-stallingPass.reached
	cancel2()
	close(stallingPass.release)
	d.recoveries.Wait()

	d.mu.Lock()
	_, held = d.currentCheckHolds[testInvoke]
	d.mu.Unlock()
	if !held {
		t.Fatal("ended-context check cleared an active hold")
	}
	// Another Inspect triggers resolveRecoveryNotices; nothing should resolve.
	if _, err := d.Inspect(context.Background(), quarantineSecond); !errors.Is(err, exec.ErrUnknownInvocation) {
		t.Fatalf("Inspect of unknown invocation = %v, want unknown", err)
	}
	if calls := notices.snapshot(); len(calls) != 1 {
		t.Fatalf("notices after ended-context check = %+v, want only the original raise", calls)
	}
}

// TestRestartCurrentCheckRaiseRacingTerminalResolvesAfterRaise covers the
// window where a held re-check's notice raise is writing outside mu and the
// invocation turns terminal and is inspected before the raise returns: no
// resolve may run and forget the invocation while the raise is in flight, and
// once the raise lands the resolve follows (#3654).
func TestRestartCurrentCheckRaiseRacingTerminalResolvesAfterRaise(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gate := &stubGate{
		cancelFn:       func(string) error { return ward.ErrJournalRecordNotFound },
		handoffStarted: func(string) (bool, error) { return false, nil },
	}
	d := newTestDriver(t, gate, newStubExports())
	now := fixedNow
	d.now = func() time.Time { return now }
	orphan(t, d, phaseRunning, nil)
	d.authority = stubAuthority{startErr: fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)}

	var (
		mu           sync.Mutex
		calls        []RecoveryStall
		raiseEntered = make(chan struct{})
		raiseRelease = make(chan struct{})
		blockOnce    sync.Once
	)
	d.recoveryStall = func(_ context.Context, report RecoveryStall) error {
		mu.Lock()
		calls = append(calls, report)
		mu.Unlock()
		if report.Stalled {
			blockOnce.Do(func() {
				close(raiseEntered)
				<-raiseRelease
			})
		}
		return nil
	}
	snapshotCalls := func() []RecoveryStall {
		mu.Lock()
		defer mu.Unlock()
		return append([]RecoveryStall(nil), calls...)
	}

	// Start the hold at t=0.
	if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
		t.Fatalf("first Inspect: %v", err)
	}
	// At the notice bound, start the check and pause inside the raise hook.
	now = fixedNow.Add(defaultRecoveryNoticeAfter)
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect at notice bound = %+v, %v; want running", status, err)
	}
	<-raiseEntered

	// While the raise is in flight, turn the intent terminal and inspect it.
	if err := d.Cancel(ctx, testInvoke); err != nil {
		t.Fatalf("Cancel during in-flight raise: %v", err)
	}
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusCanceled {
		t.Fatalf("Inspect during in-flight raise = %+v, %v; want canceled", status, err)
	}
	if got := snapshotCalls(); len(got) != 1 || !got[0].Stalled || !got[0].CurrentCheck {
		t.Fatalf("notices while raise is still in flight = %+v, want only the in-flight raise", got)
	}

	// Releasing the raise lets it finish and immediately resolve the ended hold.
	close(raiseRelease)
	d.recoveries.Wait()

	got := snapshotCalls()
	if len(got) != 2 || !got[0].Stalled || !got[0].CurrentCheck || got[1] != (RecoveryStall{InvocationID: testInvoke}) {
		t.Fatalf("notices after raise returned = %+v, want raise followed by resolve", got)
	}
	d.mu.Lock()
	_, holdLeft := d.currentCheckHolds[testInvoke]
	_, noticeLeft := d.recoveryNotices[testInvoke]
	_, checkLeft := d.currentChecks[testInvoke]
	d.mu.Unlock()
	if holdLeft || noticeLeft || checkLeft {
		t.Fatalf("in-memory state left behind: hold=%v notice=%v check=%v", holdLeft, noticeLeft, checkLeft)
	}
}

// TestRestartCurrentCheckRaiseCancelsWithLifetime proves a held re-check's
// notice raise runs under checkCtx, so ending the driver's lifetime cancels an
// in-flight raise hook and lets Close return (#3654).
func TestRestartCurrentCheckRaiseCancelsWithLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		lifetime, cancelLifetime := context.WithCancel(ctx)
		defer cancelLifetime()
		d := newTestDriver(t, &stubGate{}, newStubExports())
		d.lifetime = lifetime
		now := fixedNow
		d.now = func() time.Time { return now }
		orphan(t, d, phaseRunning, nil)
		d.authority = stubAuthority{startErr: fmt.Errorf("api unreachable: %w", ErrAuthorityUnavailable)}

		raiseEntered := make(chan struct{})
		hookErr := make(chan error, 1)
		release := make(chan struct{})
		releaseOnce := sync.OnceFunc(func() { close(release) })
		defer releaseOnce()
		d.recoveryStall = func(hookCtx context.Context, report RecoveryStall) error {
			if !report.Stalled {
				return nil
			}
			close(raiseEntered)
			select {
			case <-hookCtx.Done():
				hookErr <- hookCtx.Err()
				return hookCtx.Err()
			case <-release:
				hookErr <- nil
				return nil
			}
		}

		if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
			t.Fatalf("first Inspect: %v", err)
		}
		now = fixedNow.Add(defaultRecoveryNoticeAfter)
		if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
			t.Fatalf("Inspect at notice bound = %+v, %v; want running", status, err)
		}
		<-raiseEntered

		cancelLifetime()
		closed := make(chan struct{})
		var closeErr error
		go func() {
			defer close(closed)
			closeErr = d.Close(context.Background())
		}()
		defer func() {
			releaseOnce()
			<-closed
		}()
		synctest.Wait()

		select {
		case <-closed:
			if closeErr != nil {
				t.Fatalf("Close: %v", closeErr)
			}
		default:
			t.Fatal("Close did not return after lifetime ended")
		}
		select {
		case err := <-hookErr:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("raise hook context error = %v, want context.Canceled", err)
			}
		default:
			t.Fatal("raise hook did not observe context cancellation")
		}
	})
}

// TestReconcileCurrentCheckHoldsNoDriverLock: while startup Reconcile's
// current-policy check of one intent hangs, an Inspect of another
// invocation still answers, because the check runs off the driver's lock
// (#3381).
func TestReconcileCurrentCheckHoldsNoDriverLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	launched := countRecoveryLaunches(d)
	orphan(t, d, phaseRunning, nil)
	authority := &stallingStartAuthority{id: testInvoke, reached: make(chan struct{}), release: make(chan struct{})}
	d.authority = authority
	release := sync.OnceFunc(func() { close(authority.release) })
	t.Cleanup(release)

	type outcome struct {
		report RecoveryReport
		err    error
	}
	reconciled := make(chan outcome, 1)
	go func() {
		report, err := d.Reconcile(ctx, nil)
		reconciled <- outcome{report, err}
	}()
	<-authority.reached
	returnsWithin(t, "another invocation's Inspect", func() {
		if _, err := d.Inspect(ctx, quarantineSecond); !errors.Is(err, exec.ErrUnknownInvocation) {
			t.Errorf("Inspect of another invocation = %v, want unknown", err)
		}
	})

	release()
	got := <-reconciled
	if got.err != nil || len(got.report.Held) != 0 || len(got.report.Quarantined) != 0 {
		t.Fatalf("Reconcile = %+v, %v; want a clean pass", got.report, got.err)
	}
	if n := launched.Load(); n != 1 {
		t.Fatalf("recoveries launched after the check = %d, want 1", n)
	}
}
