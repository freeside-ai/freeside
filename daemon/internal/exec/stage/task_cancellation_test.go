package stage

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestTaskCancellationRunningRecoveryKeepsRegistration(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(map[bool]string{false: "registered", true: "already-fenced"}[stopped], func(t *testing.T) {
			registered, cancellationRecorded := false, false
			gate := &stubGate{
				cancelFn: func(string) error { cancellationRecorded = true; return nil },
				recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
					if stopped && !cancellationRecorded {
						t.Fatal("fenced recovery entered ward without durable cancellation")
					}
					if !stopped && !registered {
						t.Fatal("running recovery escaped its task registration")
					}
					return &ward.RecoveryResult{Outcome: ward.RecoveryCanceled}, nil
				},
			}
			d := newTestDriver(t, gate, newStubExports())
			orphan(t, d, phaseRunning, nil)
			d.SetRecoveryLauncher(func(ctx context.Context, _ domain.RunID, launch func(context.Context) error) error {
				if stopped {
					return ErrTaskCancelled
				}
				registered = true
				defer func() { registered = false }()
				return launch(ctx)
			})
			reconcileClean(t, t.Context(), d)
			result, err := d.Collect(t.Context(), testInvoke)
			if err != nil || result.Status != exec.StatusCanceled {
				t.Fatalf("recovered outcome = %+v, %v", result, err)
			}
		})
	}
}

func TestTaskCancellationEndsThePipelineButTheRequestContextDoesNot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handoffCtx := make(chan context.Context, 1)
		gate := &stubGate{handoffCtxFn: func(ctx context.Context, _ ward.HandoffSpec) (*ward.HandoffResult, error) {
			handoffCtx <- ctx
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		d := newTestDriver(t, gate, newStubExports())
		t.Cleanup(func() { _ = d.Close(context.Background()) })
		request, endRequest := context.WithCancel(context.Background())
		task, cancelTask := context.WithCancel(context.Background())
		spec := testStartSpec()
		inputs := stageInputs(t, &spec)
		if err := d.StartWithInputs(WithTaskCancellation(request, task), testInvoke, spec,
			func(context.Context) (exec.StageInputs, error) { return inputs, nil }); err != nil {
			t.Fatal(err)
		}
		running := <-handoffCtx
		endRequest()
		synctest.Wait()
		if running.Err() != nil {
			t.Fatal("the request context's end canceled the pipeline")
		}
		cancelTask()
		synctest.Wait()
		if running.Err() == nil {
			t.Fatal("the task's cancellation left the pipeline running")
		}
	})
}

func TestDriverLifetimeEndsThePipeline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handoffCtx := make(chan context.Context, 1)
		gate := &stubGate{handoffCtxFn: func(ctx context.Context, _ ward.HandoffSpec) (*ward.HandoffResult, error) {
			handoffCtx <- ctx
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		d := newTestDriver(t, gate, newStubExports())
		lifetime, endLifetime := context.WithCancel(context.Background())
		d.lifetime = lifetime
		t.Cleanup(func() { _ = d.Close(context.Background()) })
		spec := testStartSpec()
		inputs := stageInputs(t, &spec)
		if err := d.StartWithInputs(context.Background(), testInvoke, spec,
			func(context.Context) (exec.StageInputs, error) { return inputs, nil }); err != nil {
			t.Fatal(err)
		}
		running := <-handoffCtx
		endLifetime()
		synctest.Wait()
		if running.Err() == nil {
			t.Fatal("the driver's lifetime ended and left the pipeline running")
		}
	})
}

func TestTaskCancellationDuringRecoveryDoesNotRepeatStaleIntent(t *testing.T) {
	calls := 0
	gate := &stubGate{
		cancelFn: func(string) error { t.Fatal("repeated entered recovery as a fresh cancellation"); return nil },
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			calls++
			return nil, context.Canceled
		},
	}
	d := newTestDriver(t, gate, newStubExports())
	orphan(t, d, phaseRunning, nil)
	d.SetRecoveryLauncher(func(ctx context.Context, _ domain.RunID, launch func(context.Context) error) error {
		if err := launch(ctx); err == nil {
			t.Fatal("fixture recovery did not fail")
		}
		return ErrTaskCancelled // The engine normalizes task-local cancellation.
	})
	if err := reconcileHeld(t, t.Context(), d); !errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("interrupted recovery = %v", err)
	}
	if calls != 1 {
		t.Fatalf("recovery called %d times", calls)
	}
}

func TestCancelOrphanDoesNotResumePreJournalWork(t *testing.T) {
	for _, phase := range []phase{phaseSeeding, phaseRunning} {
		t.Run(string(phase), func(t *testing.T) {
			gate := &stubGate{
				cancelFn:       func(string) error { return ward.ErrJournalRecordNotFound },
				handoffStarted: func(string) (bool, error) { return false, nil },
			}
			d := newTestDriver(t, gate, newStubExports())
			orphan(t, d, phase, nil)
			if err := d.Cancel(t.Context(), testInvoke); err != nil {
				t.Fatal(err)
			}
			result, err := d.Collect(t.Context(), testInvoke)
			if err != nil || result.Status != exec.StatusCanceled {
				t.Fatalf("orphan cancellation = %+v, %v", result, err)
			}
			reconcileClean(t, t.Context(), d)
			if err := d.CancelAndConfirm(t.Context(), testInvoke); !errors.Is(err, ErrRecoveryRetryable) {
				t.Fatalf("orphan host process acquired a false absence proof: %v", err)
			}
		})
	}
}

func TestCancelOrphanRecordsIntentBeforeWardRecovery(t *testing.T) {
	cancelled := false
	gate := &stubGate{
		cancelFn: func(string) error { cancelled = true; return nil },
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			if !cancelled {
				t.Fatal("recovery ran before durable cancellation")
			}
			return &ward.RecoveryResult{Outcome: ward.RecoveryCanceled}, nil
		},
	}
	d := newTestDriver(t, gate, newStubExports())
	orphan(t, d, phaseRunning, nil)
	if err := d.Cancel(t.Context(), testInvoke); err != nil {
		t.Fatal(err)
	}
	result, err := d.Collect(t.Context(), testInvoke)
	if err != nil || result.Status != exec.StatusCanceled {
		t.Fatalf("orphan cancellation = %+v, %v", result, err)
	}
}

func TestCancelOfAReleasedExportAsksWardNothing(t *testing.T) {
	t.Parallel()
	asked := false
	gate := &stubGate{
		cancelFn: func(string) error { asked = true; return nil },
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			t.Error("cancel of a released export asked ward to recover it")
			return nil, errors.New("unexpected recovery")
		},
	}
	d := newTestDriver(t, gate, newStubExports())
	orphan(t, d, phaseExported, &releasedExport{
		Dir: survivingExportDir(t), Manifest: export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	_ = d.Cancel(t.Context(), testInvoke)
	if asked {
		t.Fatal("cancel of a released export asked ward for a cancellation")
	}
	if result, _ := d.Collect(t.Context(), testInvoke); result.Status == exec.StatusCanceled {
		t.Fatal("cancel replaced the released export with a canceled result")
	}
}

func TestPreJournalCancellationLeavesAnOutracingExportItsDisposition(t *testing.T) {
	t.Parallel()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	orphan(t, d, phaseExported, &releasedExport{
		Dir: survivingExportDir(t), Manifest: export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	d.mu.Lock()
	committed, err := d.commitPreJournalCancellationLocked(testInvoke, exec.StageResult{
		InvocationID: testInvoke, Status: exec.StatusCanceled, Summary: "canceled",
	})
	d.mu.Unlock()
	if err != nil || committed {
		t.Fatalf("pre-journal cancellation = committed %t, %v; want the export left to recovery", committed, err)
	}
	in, err := d.loadIntent(t.Context(), testInvoke)
	if err != nil || in.Phase != phaseExported || len(exports.outcomes) != 0 {
		t.Fatalf("intent = %q, %v, outcomes %v; want the exported phase and no outcome", in.Phase, err, exports.outcomes)
	}
}

func TestCancelBoundedWaitDoesNotInventTermination(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newTestDriver(t, &stubGate{}, newStubExports())
		orphan(t, d, phaseRunning, nil)
		cancelled := false
		done := make(chan struct{})
		d.running[testInvoke] = &session{cancel: func() { cancelled = true }, done: done}
		defer close(done)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := d.Cancel(ctx, testInvoke); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("nonresponsive child cancellation = %v", err)
		}
		if !cancelled {
			t.Fatal("child never received cancellation")
		}
		in, err := d.loadIntent(t.Context(), testInvoke)
		if err != nil || in.Phase != phaseRunning || in.Result != nil {
			t.Fatalf("timeout invented a terminal result: %+v, %v", in, err)
		}
	})
}

// TestCancelLiveHandoffCommitsBeforeReturning: StageDriver.Cancel promises a
// committed canceled result. A live handoff that unwinds canceled leaves the
// intent phaseRunning, so Cancel recovers ward's closed journal before it
// returns and the result is collectable at once.
func TestCancelLiveHandoffCommitsBeforeReturning(t *testing.T) {
	entered := make(chan struct{})
	cancellationRecorded := false
	recoveryCalls := 0
	gate := &stubGate{
		cancelFn: func(string) error {
			cancellationRecorded = true
			return nil
		},
		handoffCtxFn: func(ctx context.Context, _ ward.HandoffSpec) (*ward.HandoffResult, error) {
			close(entered)
			<-ctx.Done()
			return nil, ward.ErrHandoffCanceled
		},
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			recoveryCalls++
			return &ward.RecoveryResult{Outcome: ward.RecoveryCanceled}, nil
		},
	}
	d := newTestDriver(t, gate, newStubExports())
	spec := testStartSpec()
	inputs := stageInputs(t, &spec)
	if err := d.StartWithInputs(t.Context(), testInvoke, spec,
		func(context.Context) (exec.StageInputs, error) { return inputs, nil }); err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := d.Cancel(t.Context(), testInvoke); err != nil {
		t.Fatal(err)
	}
	if !cancellationRecorded {
		t.Fatal("Cancel did not record ward cancellation intent")
	}
	result, err := d.Collect(t.Context(), testInvoke)
	if err != nil || result.Status != exec.StatusCanceled {
		t.Fatalf("Cancel returned before committing a canceled result: %+v, %v", result, err)
	}
	if recoveryCalls != 1 {
		t.Fatalf("recoveries = %d, want the one that read ward's canceled journal", recoveryCalls)
	}
}

// TestCloseKeepsLiveHandoffRunningForRecovery: daemon shutdown is not a
// cancellation instruction. Close unwinds a live handoff but leaves its
// intent phaseRunning, with no inline recovery, for the next process.
func TestCloseKeepsLiveHandoffRunningForRecovery(t *testing.T) {
	entered := make(chan struct{})
	recoveryCalls := 0
	gate := &stubGate{
		handoffCtxFn: func(ctx context.Context, _ ward.HandoffSpec) (*ward.HandoffResult, error) {
			close(entered)
			<-ctx.Done()
			return nil, ward.ErrHandoffCanceled
		},
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			recoveryCalls++
			return &ward.RecoveryResult{Outcome: ward.RecoveryCanceled}, nil
		},
	}
	d := newTestDriver(t, gate, newStubExports())
	spec := testStartSpec()
	inputs := stageInputs(t, &spec)
	if err := d.StartWithInputs(t.Context(), testInvoke, spec,
		func(context.Context) (exec.StageInputs, error) { return inputs, nil }); err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := d.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	in, err := d.loadIntent(t.Context(), testInvoke)
	if err != nil || in.Phase != phaseRunning || in.Result != nil {
		t.Fatalf("Close advanced the live intent: %+v, %v", in, err)
	}
	if recoveryCalls != 0 {
		t.Fatalf("Close ran %d recoveries, want none", recoveryCalls)
	}
}

func TestTaskCancellationLiveHandoffCommitsCanceledResult(t *testing.T) {
	entered := make(chan struct{})
	cancellationRecorded := false
	journalClosed := false
	absenceErr := errors.New("fixture owned runtime still present")
	recoveryCalls := 0
	gate := &stubGate{
		cancelFn: func(string) error {
			cancellationRecorded = true
			return nil
		},
		handoffCtxFn: func(ctx context.Context, _ ward.HandoffSpec) (*ward.HandoffResult, error) {
			close(entered)
			<-ctx.Done()
			if !cancellationRecorded {
				t.Fatal("writer stopped before cancellation intent")
			}
			journalClosed = true
			return nil, ward.ErrHandoffCanceled
		},
		quiescentFn: func(string) error {
			if !journalClosed {
				t.Fatal("absence proof preceded journal closure")
			}
			return absenceErr
		},
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			recoveryCalls++
			if !journalClosed {
				t.Fatal("recovery preceded journal closure")
			}
			return &ward.RecoveryResult{Outcome: ward.RecoveryCanceled}, nil
		},
	}
	records := newStubExports()
	d := newTestDriver(t, gate, records)
	fencedRecoveryCalls := 0
	d.SetRecoveryLauncher(func(context.Context, domain.RunID, func(context.Context) error) error {
		fencedRecoveryCalls++
		return ErrTaskCancelled
	})
	spec := testStartSpec()
	inputs := stageInputs(t, &spec)
	if err := d.StartWithInputs(t.Context(), testInvoke, spec,
		func(context.Context) (exec.StageInputs, error) { return inputs, nil }); err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := d.CancelAndConfirm(t.Context(), testInvoke); !errors.Is(err, absenceErr) {
		t.Fatalf("unproven absence confirmed Stop: %v", err)
	}
	in, err := d.loadIntent(t.Context(), testInvoke)
	if err != nil || in.Phase != phaseRunning || in.Result != nil || recoveryCalls != 0 {
		t.Fatalf("failed absence proof advanced stage: %+v, recoveries=%d, err=%v", in, recoveryCalls, err)
	}
	absenceErr = nil
	writeErr := errors.New("fixture terminal write unavailable")
	records.outcomeErr = writeErr
	if err := d.CancelAndConfirm(t.Context(), testInvoke); !errors.Is(err, writeErr) {
		t.Fatalf("failed terminal write confirmed Stop: %v", err)
	}
	in, err = d.loadIntent(t.Context(), testInvoke)
	if err != nil || in.Phase != phaseRunning || in.Result != nil {
		t.Fatalf("failed terminal write advanced stage: %+v, %v", in, err)
	}
	records.outcomeErr = nil
	if err := d.CancelAndConfirm(t.Context(), testInvoke); err != nil {
		t.Fatal(err)
	}
	result, err := d.Collect(t.Context(), testInvoke)
	if err != nil || result.Status != exec.StatusCanceled {
		t.Fatalf("live cancellation did not commit a collectable result: %+v, %v", result, err)
	}
	if err := d.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(Config{
		ErrorPrefix: "test driver", DisplayName: "Test",
		Provider:        testProvider{volumes: stubVolumes{volume: testAuthVol}},
		CredentialMount: testCredentialMountPolicy, Lifetime: context.Background(),
		Dir: d.dir, SeedRoot: d.seedRoot, ExportRoot: d.exportRoot,
		Gate: gate, Seeder: stubSeeder{}, Exports: records,
		ImportStarts: records, Outcomes: records, Authority: stubAuthority{},
		Artifacts: newStubArtifacts(), Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close(context.Background()) })
	reconcileClean(t, t.Context(), reopened)
	result, err = reopened.Collect(t.Context(), testInvoke)
	if err != nil || result.Status != exec.StatusCanceled || recoveryCalls != 2 || fencedRecoveryCalls != 2 {
		t.Fatalf("reopened cancellation = %+v, err=%v, ward recoveries=%d, fenced recoveries=%d", result, err, recoveryCalls, fencedRecoveryCalls)
	}
}
