package stage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

type blockingSeeder struct {
	entered chan struct{}
	release chan struct{}
}

type recoveryGitSeeder struct{ repo string }

func (s recoveryGitSeeder) FetchBase(ctx context.Context, _, _, baseSHA, dir string) error {
	if err := runRecoveryGit(ctx, s.repo, "clone", "-q", "--no-hardlinks", ".", dir); err != nil {
		return err
	}
	return runRecoveryGit(ctx, dir, "checkout", "-q", "--detach", baseSHA)
}

func (s recoveryGitSeeder) FetchBaseWorktree(
	ctx context.Context, repo, baseRef, baseSHA, dir string,
) error {
	return s.FetchBase(ctx, repo, baseRef, baseSHA, dir)
}

func runRecoveryGit(ctx context.Context, dir string, args ...string) error {
	_, err := runRecoveryGitOutput(ctx, dir, args...)
	return err
}

func runRecoveryGitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := osexec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: test-owned fixture paths and fixed arguments
	cmd.Env = append(gitenv.Scrubbed(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=fixture",
		"GIT_AUTHOR_EMAIL=fixture@test.invalid",
		"GIT_AUTHOR_DATE=1700000000 +0000",
		"GIT_COMMITTER_NAME=fixture",
		"GIT_COMMITTER_EMAIL=fixture@test.invalid",
		"GIT_COMMITTER_DATE=1700000000 +0000",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func (s blockingSeeder) FetchBase(context.Context, string, string, string, string) error {
	close(s.entered)
	<-s.release
	return errors.New("stop after observing recovered phase")
}

func (s blockingSeeder) FetchBaseWorktree(
	context.Context, string, string, string, string,
) error {
	close(s.entered)
	<-s.release
	return errors.New("stop after observing recovered phase")
}

// orphan writes a durable intent in the given phase with no live pipeline:
// exactly what a crashed daemon leaves behind.
func orphan(t *testing.T, d *Driver, ph phase, released *releasedExport) intent {
	t.Helper()
	spec := testStartSpec()
	return orphanWithSpec(t, d, ph, released, spec)
}

func orphanWithSpec(
	t *testing.T, d *Driver, ph phase, released *releasedExport, spec exec.StartSpec,
) intent {
	t.Helper()
	return orphanInvocation(t, d, testInvoke, ph, released, spec)
}

// orphanInvocation is orphanWithSpec for invocation id, so a test can leave
// several orphans in one driver directory. spec must name id's workspace.
func orphanInvocation(
	t *testing.T, d *Driver, id domain.InvocationID, ph phase, released *releasedExport, spec exec.StartSpec,
) intent {
	t.Helper()
	inputs := stageInputs(t, &spec)
	instructions, err := ward.VendorInstructionsFromStageInputs(inputs)
	if err != nil {
		t.Fatalf("vendor instructions: %v", err)
	}
	prompt, err := renderPrompt(inputs)
	if err != nil {
		t.Fatalf("render prompt: %v", err)
	}
	if released != nil && released.RecordedAt.IsZero() {
		released.RecordedAt = fixedNow
	}
	in := intent{
		InvocationID: id, RunID: testRunIDFor(id), Phase: ph, Spec: spec,
		Seed: filepath.Join(d.seedRoot, testRunIDFor(id)), Prompt: prompt, PromptDelivery: PromptFileV8,
		Inputs: durableInputsFrom(inputs), Instructions: instructions, Export: released,
		RecordedAt: fixedNow, CommitDate: fixedNow,
	}
	if err := d.saveIntent(in); err != nil {
		t.Fatalf("save orphan intent: %v", err)
	}
	return in
}

var stageDurableTransitionMatrix = []struct {
	name  string
	side  string
	phase phase
}{
	{"seed_handoff", "before", phaseSeeding},
	{"seed_handoff", "after", phaseRunning},
	{"execution_export", "before", phaseRunning},
	{"execution_export", "after", phaseExported},
}

// TestStageDurableTransitionMatrixRegistersCrashPhases keeps the stage-owned
// boundaries enumerable beside the deeper recovery fixtures below. Each phase
// is the exact durable state a killed process leaves on that side of the
// boundary; the per-phase tests exercise convergence and duplicate handoff,
// credential-mount, export, and outcome suppression.
func TestStageDurableTransitionMatrixRegistersCrashPhases(t *testing.T) {
	for _, transition := range stageDurableTransitionMatrix {
		t.Run(transition.name+"/"+transition.side, func(t *testing.T) {
			exports := newStubExports()
			d := newTestDriver(t, &stubGate{}, exports)
			var released *releasedExport
			if transition.phase == phaseExported {
				released = &releasedExport{
					Dir: filepath.Join(os.TempDir(),
						"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-matrix"),
					Manifest: export.Manifest{
						Version: export.ManifestVersion,
						Entries: []export.Entry{},
					},
					ObservedBaseSHA: testBase.BaseSHA,
				}
			}
			want := orphan(t, d, transition.phase, released)
			got, err := d.loadIntent(t.Context(), testInvoke)
			if err != nil {
				t.Fatal(err)
			}
			if got.InvocationID != want.InvocationID || got.RunID != want.RunID ||
				got.Phase != transition.phase || !reflect.DeepEqual(got.Export, released) {
				t.Fatalf("registered restart state = %#v, want %#v", got, want)
			}
			if len(exports.records) != 0 || len(exports.outcomes) != 0 {
				t.Fatalf("phase registration caused effects: records=%d outcomes=%d",
					len(exports.records), len(exports.outcomes))
			}
		})
	}
}

// TestRecoveryErrorPreservesTheRunningIntent is the regression for treating
// an operational ward recovery error as a terminal stage failure. Until ward
// returns an explicit exported or loss outcome, the credential-bearing writer
// may still exist; committing a failure would skip every future teardown.
func TestRecoveryErrorPreservesTheRunningIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	recoveryErr := errors.New("temporary journal read failure")
	gate := &stubGate{
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			return nil, recoveryErr
		},
	}
	d := newTestDriver(t, gate, newStubExports())
	orphan(t, d, phaseRunning, nil)

	if err := reconcileHeld(t, ctx, d); !errors.Is(err, ErrRecoveryRetryable) ||
		!errors.Is(err, recoveryErr) {
		t.Fatalf("held recovery error = %v, want retryable ward error", err)
	}
	reconstructed, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatalf("load running intent: %v", err)
	}
	if reconstructed.Phase != phaseRunning || reconstructed.Result != nil {
		t.Fatalf("intent after recovery error = %#v, want uncommitted running phase", reconstructed)
	}
	if _, err := d.Collect(ctx, testInvoke); !errors.Is(err, exec.ErrResultNotReady) {
		t.Fatalf("Collect after recovery error = %v, want ErrResultNotReady", err)
	}
}

// TestRecoveredLossLogsItsCause covers the one place a refused adoption's
// cause can surface: a lost outcome carries no summary, so the driver logs it.
func TestRecoveredLossLogsItsCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const cause = "adoption failed at the export verification: output scan refused the export: " +
		`workspace file "key.pem" matched credential rule pem_private_key`
	gate := &stubGate{
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			return &ward.RecoveryResult{Outcome: ward.RecoveryLoss, LossCause: cause}, nil
		},
	}
	d := newTestDriver(t, gate, newStubExports())
	handler := &captureHandler{}
	d.logger = slog.New(handler)
	orphan(t, d, phaseRunning, nil)

	reconcileClean(t, ctx, d)
	if _, err := d.Collect(ctx, testInvoke); !errors.Is(err, exec.ErrNoResult) {
		t.Fatalf("Collect after recovered loss = %v, want ErrNoResult", err)
	}
	for _, rec := range handler.snapshot() {
		if rec.level == slog.LevelError && rec.attrs["cause"] == cause &&
			rec.attrs["invocation"] == string(testInvoke) {
			return
		}
	}
	t.Fatalf("no error log carried the loss cause; logs = %+v", handler.snapshot())
}

func TestRecoveredWriterFailureCommitsCanonicalOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	outcomes := newStubExports()
	gate := &stubGate{
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			return &ward.RecoveryResult{
				Outcome: ward.RecoveryFailed, FailureStatus: 7,
			}, nil
		},
	}
	d := newTestDriver(t, gate, outcomes)
	orphan(t, d, phaseRunning, nil)

	reconcileClean(t, ctx, d)
	result, err := d.Collect(ctx, testInvoke)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Status != exec.StatusFailed || !strings.Contains(result.Summary, "status 7") {
		t.Fatalf("result = %+v, want failed status 7", result)
	}
	outcome, found, err := outcomes.LookupExecutionOutcome(ctx, testInvoke)
	if err != nil || !found {
		t.Fatalf("LookupExecutionOutcome = (%+v, %v, %v)", outcome, found, err)
	}
	if outcome.Status != domain.ExecutionOutcomeFailed {
		t.Fatalf("outcome = %+v, want failed", outcome)
	}
}

// The pre-agent preparation sentinel must recover as a named preparation
// failure, not the bare status line, so the operator triages an environment
// fault (the hydration helper exited nonzero) apart from an agent failure.
func TestRecoveredPreparationFailureNamesTheEnvironmentFault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	outcomes := newStubExports()
	gate := &stubGate{
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			return &ward.RecoveryResult{
				Outcome: ward.RecoveryFailed, FailureStatus: testPrepareFailedStatus,
			}, nil
		},
	}
	d := newTestDriver(t, gate, outcomes)
	orphan(t, d, phaseRunning, nil)

	reconcileClean(t, ctx, d)
	result, err := d.Collect(ctx, testInvoke)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Status != exec.StatusFailed ||
		!strings.Contains(result.Summary, "Workspace preparation failed") {
		t.Fatalf("result = %+v, want a named preparation failure", result)
	}
}

func TestRecoveredCancellationCommitsCanonicalOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	outcomes := newStubExports()
	gate := &stubGate{
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			return &ward.RecoveryResult{Outcome: ward.RecoveryCanceled}, nil
		},
	}
	d := newTestDriver(t, gate, outcomes)
	orphan(t, d, phaseRunning, nil)

	reconcileClean(t, ctx, d)
	result, err := d.Collect(ctx, testInvoke)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Status != exec.StatusCanceled {
		t.Fatalf("result = %+v, want canceled", result)
	}
	outcome, found, err := outcomes.LookupExecutionOutcome(ctx, testInvoke)
	if err != nil || !found {
		t.Fatalf("LookupExecutionOutcome = (%+v, %v, %v)", outcome, found, err)
	}
	if outcome.Status != domain.ExecutionOutcomeCanceled {
		t.Fatalf("outcome = %+v, want canceled", outcome)
	}
}

func TestDurableOutcomeRestoresBeforeMutablePolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		initial    phase
		outcome    domain.ExecutionOutcomeStatus
		summary    string
		wantPhase  phase
		wantStatus exec.Status
	}{
		{"seeding failed", phaseSeeding, domain.ExecutionOutcomeFailed, "input materialization failed", phaseCommitted, exec.StatusFailed},
		{"exported failed", phaseExported, domain.ExecutionOutcomeFailed, "export failed", phaseCommitted, exec.StatusFailed},
		{"exported canceled", phaseExported, domain.ExecutionOutcomeCanceled, "daemon stopped", phaseCommitted, exec.StatusCanceled},
		{"import pending failed", phaseImportPending, domain.ExecutionOutcomeFailed, "import failed", phaseCommitted, exec.StatusFailed},
		{"running lost", phaseRunning, domain.ExecutionOutcomeLost, "", phaseLost, ""},
		{"exported lost", phaseExported, domain.ExecutionOutcomeLost, "", phaseLost, ""},
		{"import pending lost", phaseImportPending, domain.ExecutionOutcomeLost, "", phaseLost, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			outcomes := newStubExports()
			d := newTestDriver(t, &stubGate{}, outcomes)
			var released *releasedExport
			if tc.initial == phaseExported || tc.initial == phaseImportPending {
				released = &releasedExport{Dir: filepath.Join(os.TempDir(),
					"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-stale")}
			}
			orphan(t, d, tc.initial, released)
			if err := outcomes.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
				InvocationID: testInvoke,
				AdmissionID:  testStartSpec().AdmissionID,
				Status:       tc.outcome,
				Summary:      tc.summary,
				Cause:        domain.CanonicalFailureCause(tc.outcome, ""),
				RecordedAt:   fixedNow,
			}); err != nil {
				t.Fatal(err)
			}
			d.authority = stubAuthority{startErr: domain.ErrTrustProfileSuperseded}

			reconcileClean(t, ctx, d)
			body, err := os.ReadFile(d.intentPath(testRunIDFor(testInvoke)))
			if err != nil {
				t.Fatal(err)
			}
			reconstructed, err := decodeIntent(body)
			if err != nil {
				t.Fatal(err)
			}
			if reconstructed.Phase != tc.wantPhase || reconstructed.Export != nil {
				t.Fatalf("reconstructed intent = %#v, want phase %q without export", reconstructed, tc.wantPhase)
			}
			if tc.wantPhase == phaseCommitted &&
				(reconstructed.Result == nil ||
					reconstructed.Result.Status != tc.wantStatus ||
					reconstructed.Result.Summary != tc.summary) {
				t.Fatalf("reconstructed result = %#v, want %q", reconstructed.Result, tc.wantStatus)
			}
			if tc.wantPhase == phaseLost && reconstructed.Result != nil {
				t.Fatalf("lost intent carries result %#v", reconstructed.Result)
			}
			if _, err := d.loadIntent(ctx, testInvoke); err != nil {
				t.Fatalf("terminal history re-applied mutable policy: %v", err)
			}
		})
	}
}

// TestLiveHandoffErrorRetriesRecoveryWithoutRestart closes the gap between
// preserving phaseRunning and actually driving it again. The engine calls
// Inspect on every pass; a transient ward error must hold the invocation
// running, and a later explicit loss must converge without restarting the
// daemon.
func TestLiveHandoffErrorRetriesRecoveryWithoutRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	recoveryCalls := 0
	gate := &stubGate{
		handoffFn: func(ward.HandoffSpec) (*ward.HandoffResult, error) {
			return nil, errors.New("handoff returned before teardown was proven")
		},
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			recoveryCalls++
			if recoveryCalls == 1 {
				return nil, errors.New("temporary journal read failure")
			}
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

	if status, err := inspectRecovered(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect after transient recovery = %q, %v; want running", status.Status, err)
	}
	if recoveryCalls != 1 {
		t.Fatalf("recovery calls after first Inspect = %d, want 1", recoveryCalls)
	}
	if status, err := inspectRecovered(t, ctx, d, testInvoke); err != nil || status.Status != exec.StatusGone {
		t.Fatalf("Inspect after proven loss = %q, %v; want gone", status.Status, err)
	}
	if _, err := d.Collect(ctx, testInvoke); !errors.Is(err, exec.ErrNoResult) {
		t.Fatalf("Collect after proven loss = %v, want ErrNoResult", err)
	}
}

// TestHandoffReturnPersistenceRetriesBeforeClosedJournalRecovery covers the
// last closed-journal crash window: once Handoff returns, its full return must
// survive before authentication or validation runs. A local state-write
// failure retains that exact exported intent in process; the next Inspect
// retries the write and never asks ward to recover its already-closed record.
func TestHandoffReturnPersistenceRetriesBeforeClosedJournalRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	authErr := errors.New("temporary journal read failure")
	recovered := false
	now := fixedNow
	completedAt := fixedNow.Add(5 * time.Minute)
	var (
		d       *Driver
		outDir  string
		release func() error
	)
	gate := &stubGate{
		handoffFn: func(ward.HandoffSpec) (*ward.HandoffResult, error) {
			manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
			body, err := manifest.Encode()
			if err != nil {
				return nil, err
			}
			outDir, err = os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(outDir, export.ManifestFilename), body, 0o600); err != nil {
				return nil, err
			}
			if release, err = holdIntentRecord(d, testRunIDFor(testInvoke)); err != nil {
				return nil, err
			}
			now = completedAt
			return &ward.HandoffResult{
				ExportDir: outDir, Manifest: manifest,
				Workspace: ward.WorkspaceObservation{ObservedBaseSHA: testBase.BaseSHA},
			}, nil
		},
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			recovered = true
			return nil, errors.New("closed journal must not be recovered")
		},
		authenticateFn: func(string, string) error { return authErr },
	}
	d = newTestDriver(t, gate, newStubExports())
	d.now = func() time.Time { return now }
	t.Cleanup(func() {
		if outDir != "" {
			_ = os.RemoveAll(outDir)
		}
	})
	spec := testStartSpec()
	inputs := stageInputs(t, &spec)
	if err := d.StartWithInputs(ctx, testInvoke, spec,
		func(context.Context) (exec.StageInputs, error) { return inputs, nil },
	); err != nil {
		t.Fatalf("StartWithInputs: %v", err)
	}

	d.mu.Lock()
	sess := d.running[testInvoke]
	d.mu.Unlock()
	if sess == nil {
		t.Fatal("returned handoff was not retained after the state write failed")
	}
	<-sess.done
	if sess.pendingIntent == nil {
		t.Fatal("returned handoff was not retained after the state write failed")
	}

	now = completedAt.Add(time.Hour)
	if err := release(); err != nil {
		t.Fatalf("restore driver intent record: %v", err)
	}
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect after persistence retry = %q, %v; want running", status.Status, err)
	}
	body, err := os.ReadFile(d.intentPath(testRunIDFor(testInvoke)))
	if err != nil {
		t.Fatalf("read retried intent: %v", err)
	}
	in, err := decodeIntent(body)
	if err != nil {
		t.Fatalf("decode retried intent: %v", err)
	}
	if in.Phase != phaseExported || in.Export == nil || in.Export.Dir != outDir {
		t.Fatalf("retried intent = %#v, want exact exported handoff", in)
	}
	if !in.Export.RecordedAt.Equal(completedAt) {
		t.Fatalf("retried export time = %v, want original stamp %v", in.Export.RecordedAt, completedAt)
	}
	if recovered {
		t.Fatal("driver asked ward to recover a handoff whose return was retained")
	}
}

// TestRecoveryReturnPersistenceRetriesBeforeClosedJournalRecovery covers the
// sibling closed-journal window after ward recovery itself returns an export.
// The exact return is retained when its first exported-phase write fails, so
// the next inspection persists it without calling Recover a second time.
func TestRecoveryReturnPersistenceRetriesBeforeClosedJournalRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	authErr := errors.New("temporary journal read failure")
	recoveryCalls := 0
	now := fixedNow
	completedAt := fixedNow.Add(5 * time.Minute)
	var (
		d       *Driver
		outDir  string
		release func() error
	)
	gate := &stubGate{
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			recoveryCalls++
			manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
			body, err := manifest.Encode()
			if err != nil {
				return nil, err
			}
			outDir, err = os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(outDir, export.ManifestFilename), body, 0o600); err != nil {
				return nil, err
			}
			if release, err = holdIntentRecord(d, testRunIDFor(testInvoke)); err != nil {
				return nil, err
			}
			now = completedAt
			return &ward.RecoveryResult{
				Outcome: ward.RecoveryExported, ExportDir: outDir, Manifest: manifest,
				Workspace: ward.WorkspaceObservation{ObservedBaseSHA: testBase.BaseSHA},
			}, nil
		},
		authenticateFn: func(string, string) error { return authErr },
	}
	d = newTestDriver(t, gate, newStubExports())
	d.now = func() time.Time { return now }
	t.Cleanup(func() {
		if outDir != "" {
			_ = os.RemoveAll(outDir)
		}
	})
	orphan(t, d, phaseRunning, nil)

	if err := reconcileHeld(t, ctx, d); !errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("held recovery after state-write failure = %v, want retryable", err)
	}
	d.mu.Lock()
	sess := d.running[testInvoke]
	pending := sess != nil && sess.pendingIntent != nil
	d.mu.Unlock()
	if !pending {
		t.Fatal("recovery return was not retained after the state write failed")
	}

	now = completedAt.Add(time.Hour)
	if err := release(); err != nil {
		t.Fatalf("restore driver intent record: %v", err)
	}
	if status, err := d.Inspect(ctx, testInvoke); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("Inspect after persistence retry = %q, %v; want running", status.Status, err)
	}
	body, err := os.ReadFile(d.intentPath(testRunIDFor(testInvoke)))
	if err != nil {
		t.Fatalf("read retried intent: %v", err)
	}
	in, err := decodeIntent(body)
	if err != nil {
		t.Fatalf("decode retried intent: %v", err)
	}
	if in.Phase != phaseExported || in.Export == nil || in.Export.Dir != outDir {
		t.Fatalf("retried recovery intent = %#v, want exact exported handoff", in)
	}
	if !in.Export.RecordedAt.Equal(completedAt) {
		t.Fatalf("retried export time = %v, want original stamp %v", in.Export.RecordedAt, completedAt)
	}
	if recoveryCalls != 1 {
		t.Fatalf("ward Recover calls = %d, want 1", recoveryCalls)
	}
}

func TestLiveImportPhasePersistenceRetriesBeforeCurrentPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	drift := errors.New("current import policy changed")
	recordImportCalls := 0
	var (
		d         *Driver
		outDir    string
		protected bool
		release   func() error
	)
	gate := &stubGate{
		handoffFn: func(ward.HandoffSpec) (*ward.HandoffResult, error) {
			manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
			body, err := manifest.Encode()
			if err != nil {
				return nil, err
			}
			outDir, err = os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(outDir, export.ManifestFilename), body, 0o600); err != nil {
				return nil, err
			}
			return &ward.HandoffResult{
				ExportDir: outDir, Manifest: manifest,
				Workspace: ward.WorkspaceObservation{ObservedBaseSHA: testBase.BaseSHA},
			}, nil
		},
		authenticateFn: func(string, string) error {
			if protected {
				return nil
			}
			protected = true
			d.authority = stubAuthority{startErr: drift, importErr: drift, recordImportCalls: &recordImportCalls}
			var err error
			release, err = holdIntentRecord(d, testRunIDFor(testInvoke)) // force the phase write to fail
			return err
		},
	}
	d = newTestDriver(t, gate, newStubExports())
	t.Cleanup(func() {
		if outDir != "" {
			_ = os.RemoveAll(outDir)
		}
	})
	spec := testStartSpec()
	inputs := stageInputs(t, &spec)
	if err := d.StartWithInputs(ctx, testInvoke, spec,
		func(context.Context) (exec.StageInputs, error) { return inputs, nil },
	); err != nil {
		t.Fatalf("StartWithInputs: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		d.mu.Lock()
		sess := d.running[testInvoke]
		pending := sess != nil && sess.pendingIntent != nil
		finished := false
		if sess != nil {
			select {
			case <-sess.done:
				finished = true
			default:
			}
		}
		d.mu.Unlock()
		if pending && finished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("current-policy phase was not retained after its write failed")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := release(); err != nil {
		t.Fatalf("restore driver intent record: %v", err)
	}
	if _, err := inspectChecked(t, ctx, d, testInvoke); !errors.Is(err, drift) {
		t.Fatalf("Inspect after phase-write retry = %v, want current-policy refusal", err)
	}
	persisted, err := d.loadIntentAdmission(ctx, testInvoke)
	if err != nil {
		t.Fatalf("load retried import intent: %v", err)
	}
	if persisted.Phase != phaseImportPending || persisted.Export == nil {
		t.Fatalf("retried import intent = %#v, want current-policy import pending", persisted)
	}
	if recordImportCalls != 0 {
		t.Fatalf("admission-bound import-option calls = %d, want none", recordImportCalls)
	}
}

func TestRecoveredImportPhasePersistenceRetriesBeforeCurrentPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	drift := errors.New("current recovered-import policy changed")
	recordImportCalls := 0
	var (
		d         *Driver
		outDir    string
		protected bool
		release   func() error
	)
	gate := &stubGate{
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
			body, err := manifest.Encode()
			if err != nil {
				return nil, err
			}
			outDir, err = os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(outDir, export.ManifestFilename), body, 0o600); err != nil {
				return nil, err
			}
			return &ward.RecoveryResult{
				Outcome: ward.RecoveryExported, ExportDir: outDir, Manifest: manifest,
				Workspace: ward.WorkspaceObservation{ObservedBaseSHA: testBase.BaseSHA},
			}, nil
		},
		authenticateFn: func(string, string) error {
			if protected {
				return nil
			}
			protected = true
			d.authority = stubAuthority{startErr: drift, importErr: drift, recordImportCalls: &recordImportCalls}
			var err error
			release, err = holdIntentRecord(d, testRunIDFor(testInvoke)) // force the phase write to fail
			return err
		},
	}
	d = newTestDriver(t, gate, newStubExports())
	t.Cleanup(func() {
		if outDir != "" {
			_ = os.RemoveAll(outDir)
		}
	})
	orphan(t, d, phaseRunning, nil)

	if err := reconcileHeld(t, ctx, d); !errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("held recovery after phase-write failure = %v, want retryable", err)
	}
	if err := release(); err != nil {
		t.Fatalf("restore driver intent record: %v", err)
	}
	// Reconcile is retryable whether or not the write landed, so only the
	// record proves the import phase is still owed to the retry.
	body, err := os.ReadFile(d.intentPath(testRunIDFor(testInvoke)))
	if err != nil {
		t.Fatalf("read intent after failed phase write: %v", err)
	}
	if failed, err := decodeIntent(body); err != nil || failed.Phase == phaseImportPending {
		t.Fatalf("intent after failed phase write = %#v, %v; want the import phase unpersisted", failed, err)
	}
	if _, err := inspectChecked(t, ctx, d, testInvoke); !errors.Is(err, drift) {
		t.Fatalf("Inspect after recovered phase-write retry = %v, want current-policy refusal", err)
	}
	persisted, err := d.loadIntentAdmission(ctx, testInvoke)
	if err != nil {
		t.Fatalf("load retried recovered import intent: %v", err)
	}
	if persisted.Phase != phaseImportPending || persisted.Export == nil {
		t.Fatalf("retried recovered import intent = %#v, want current-policy import pending", persisted)
	}
	if recordImportCalls != 0 {
		t.Fatalf("admission-bound import-option calls = %d, want none", recordImportCalls)
	}
}

// TestPreHandoffCrashRerunsInsteadOfRecovering: with no gate call made, no
// ward object and no journal record exist, so the work is rerun-safe and
// must not be handed to a recovery that has nothing to find.
func TestPreHandoffCrashRerunsInsteadOfRecovering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	recovered := false
	gate := &stubGate{
		handoffStarted: func(string) (bool, error) {
			return false, nil
		},
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			recovered = true
			return nil, errors.New("no journal record")
		},
		handoffFn: func(ward.HandoffSpec) (*ward.HandoffResult, error) {
			return nil, errors.New("handoff refused in this test")
		},
	}
	d := newTestDriver(t, gate, newStubExports())
	orphan(t, d, phaseSeeding, nil)

	reconcileClean(t, ctx, d)
	waitSessionDone(t, d, testInvoke)
	if recovered {
		t.Error("a pre-handoff intent was sent to gate recovery, which has no record to find")
	}
	if len(gate.specs) == 0 {
		t.Error("a pre-handoff intent was not re-run through the gate")
	}
	reconstructed, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatalf("load rerun intent: %v", err)
	}
	if reconstructed.Phase != phaseRunning || reconstructed.Result != nil {
		t.Fatalf("rerun handoff failure = %#v, want running recovery state", reconstructed)
	}

	if status, err := inspectRecovered(t, ctx, d, testInvoke); err != nil {
		t.Fatalf("Inspect pre-journal refusal: %v", err)
	} else if status.Status != exec.StatusRunning {
		t.Fatalf("Inspect status = %q, want running rerun", status.Status)
	}
	waitSessionDone(t, d, testInvoke)
	if recovered {
		t.Error("a confirmed pre-journal refusal was sent to gate recovery")
	}
	if len(gate.specs) < 2 {
		t.Fatalf("gate handoff calls = %d, want the refused handoff rerun", len(gate.specs))
	}
}

func TestCurrentPolicyRequiredForWorkAndImportRetries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	drift := errors.New("current admission policy changed")

	for _, preterminalPhase := range []phase{phaseSeeding, phaseRunning, phaseImportPending} {
		t.Run(string(preterminalPhase), func(t *testing.T) {
			t.Parallel()
			d := newTestDriver(t, &stubGate{}, newStubExports())
			var released *releasedExport
			if preterminalPhase == phaseImportPending {
				released = &releasedExport{
					Dir: filepath.Join(os.TempDir(),
						"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-current-import"),
					Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
					ObservedBaseSHA: testBase.BaseSHA,
				}
			}
			orphan(t, d, preterminalPhase, released)
			if preterminalPhase == phaseImportPending {
				if err := d.recordCurrentImportStart(ctx, intent{
					InvocationID: testInvoke,
					Spec:         testStartSpec(),
				}); err != nil {
					t.Fatalf("record current import start: %v", err)
				}
			}
			d.authority = stubAuthority{startErr: drift, importErr: drift}
			// The listing checks admission only; Reconcile runs the
			// current-policy check per intent off the driver's lock.
			if failure := reconcileQuarantined(t, ctx, d); failure.Entry != testIntentEntry ||
				failure.Cause != QuarantineUnauthenticated || !errors.Is(failure.Err, drift) {
				t.Fatalf("reconcile %s intent = %+v, want current-policy refusal",
					preterminalPhase, failure)
			}
		})
	}

	for _, terminalPhase := range []phase{phaseCommitted, phaseLost} {
		t.Run(string(terminalPhase), func(t *testing.T) {
			t.Parallel()
			d := newTestDriver(t, &stubGate{}, newStubExports())
			switch terminalPhase {
			case phaseCommitted:
				orphan(t, d, phaseSeeding, nil)
				if err := d.commitResult(testInvoke, exec.StageResult{
					InvocationID: testInvoke,
					Status:       exec.StatusFailed,
					Summary:      "failed",
				}); err != nil {
					t.Fatalf("commit failed result: %v", err)
				}
			case phaseLost:
				orphan(t, d, phaseRunning, nil)
				if err := d.commitLost(ctx, testInvoke, nil); err != nil {
					t.Fatalf("commit lost result: %v", err)
				}
			case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
				t.Fatalf("test table contains nonterminal phase %q", terminalPhase)
			}

			d.authority = stubAuthority{startErr: drift}
			reconcileClean(t, ctx, d)
			_, err := d.Collect(ctx, testInvoke)
			if terminalPhase == phaseLost {
				if !errors.Is(err, exec.ErrNoResult) {
					t.Fatalf("Collect lost intent = %v, want ErrNoResult", err)
				}
			} else if err != nil {
				t.Fatalf("Collect committed intent after conformance drift: %v", err)
			}
		})
	}
}

func TestCurrentImportStartReturnedBindingIsReauthenticated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-untrusted-marker"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	exports.importStarts[testInvoke] = domain.CurrentImportStart{
		InvocationID: testInvoke,
		AdmissionID:  "sha256:other",
	}
	if failure := listFailure(t, ctx, d, testIntentEntry); !errors.Is(failure.err, domain.ErrParentKeyMismatch) {
		t.Fatalf("list intent with foreign import marker = %v, want parent mismatch", failure.err)
	}
}

func TestGoneExportConvergesToLostAfterCurrentPolicyDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone-after-drift"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	d.authority = stubAuthority{startErr: errors.New("current backend conformance changed")}

	reconcileClean(t, ctx, d)
	if status, err := d.Inspect(ctx, in.InvocationID); err != nil || status.Status != exec.StatusGone {
		t.Fatalf("Inspect after recovered loss = %#v, %v; want gone", status, err)
	}
	if _, err := d.Collect(ctx, in.InvocationID); !errors.Is(err, exec.ErrNoResult) {
		t.Fatalf("Collect after recovered loss = %v, want ErrNoResult", err)
	}
	reconcileClean(t, ctx, d)
}

func TestSurvivingExportCompletesFromAdmissionAfterCurrentPolicyDrift(t *testing.T) {
	t.Parallel()
	testSurvivingExportAfterDrift(t, false)
}

func TestStartedImportCompletesAfterBackendDrift(t *testing.T) {
	t.Parallel()
	testSurvivingExportAfterDrift(t, true)
}

func TestMarkedImportRequiresAuthenticatedRelease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	gate := &stubGate{authenticateFn: func(string, string) error {
		return ward.ErrInvalidJournalRecord
	}}
	exports := newStubExports()
	d := newTestDriver(t, gate, exports)
	in := orphan(t, d, phaseImportPending, &releasedExport{
		Dir:             filepath.Join(os.TempDir(), "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-unproven"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	if err := d.recordCurrentImportStart(ctx, in); err != nil {
		t.Fatal(err)
	}
	if failure := reconcileQuarantined(t, ctx, d); !errors.Is(failure.Err, ward.ErrInvalidJournalRecord) {
		t.Fatalf("unproven released output accepted: %v", failure.Err)
	}
	if len(exports.records) != 0 || len(gate.specs) != 0 {
		t.Fatal("unproven release imported or started provider work")
	}
}

func testSurvivingExportAfterDrift(t *testing.T, currentImport bool) {
	t.Helper()
	ctx := context.Background()
	repo := t.TempDir()
	if err := runRecoveryGit(ctx, repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := runRecoveryGit(ctx, repo, "commit", "-q", "--allow-empty", "-m", "base"); err != nil {
		t.Fatal(err)
	}
	baseSHA, err := runRecoveryGitOutput(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("read fixture head: %v", err)
	}

	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("recovered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outDir, err := os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outDir) })
	manifest, err := export.Export(os.DirFS(workspace), outDir, export.Options{})
	if err != nil {
		t.Fatalf("export fixture workspace: %v", err)
	}

	exports := newStubExports()
	gate := &stubGate{}
	d := newTestDriver(t, gate, exports)
	d.seeder = recoveryGitSeeder{repo: repo}
	currentCalls, recordedCalls := 0, 0
	authority := stubAuthority{
		startErr:           errors.New("current backend conformance changed"),
		currentImportCalls: &currentCalls, recordImportCalls: &recordedCalls,
	}
	if !currentImport {
		authority.importErr = errors.New("current import policy changed")
	}
	d.authority = authority
	spec := testStartSpec()
	spec.Base.BaseSHA = baseSHA
	in := orphanWithSpec(t, d, phaseExported, &releasedExport{
		Dir: outDir, Manifest: manifest, ObservedBaseSHA: spec.Base.BaseSHA,
	}, spec)
	if currentImport {
		if err := d.recordCurrentImportStart(ctx, in); err != nil {
			t.Fatal(err)
		}
		if err := d.advance(&in, phaseImportPending, nil); err != nil {
			t.Fatal(err)
		}
	}

	reconcileClean(t, ctx, d)
	if currentImport && (currentCalls == 0 || recordedCalls != 0) {
		t.Fatalf("marked recovery used current=%d, recorded=%d import calls", currentCalls, recordedCalls)
	}
	if !currentImport && (recordedCalls == 0 || currentCalls != 0) {
		t.Fatalf("legacy recovery used current=%d, recorded=%d import calls", currentCalls, recordedCalls)
	}
	result, err := d.Collect(ctx, in.InvocationID)
	if err != nil {
		t.Fatalf("Collect recovered export: %v", err)
	}
	if result.Status != exec.StatusCompleted || result.HeadSHA == "" {
		t.Fatalf("recovered result = %#v, want completed candidate", result)
	}
	if len(exports.records) != 1 {
		t.Fatalf("durable exports = %d, want one", len(exports.records))
	}
	if len(gate.specs) != 0 {
		t.Fatal("export recovery started new agent work")
	}
	reconcileClean(t, ctx, d)
	if len(exports.records) != 1 || len(gate.specs) != 0 {
		t.Fatal("repeated recovery changed the export or started agent work")
	}
}

func TestLiveImportRefusalRemainsBoundToCurrentPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	drift := errors.New("current import policy changed")
	currentImportCalls := 0
	recordImportCalls := 0
	manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
	manifestBody, err := manifest.Encode()
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	outDir, err := os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
	if err != nil {
		t.Fatalf("create released export: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outDir) })
	if err := os.WriteFile(filepath.Join(outDir, export.ManifestFilename), manifestBody, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	gate := &stubGate{handoffFn: func(ward.HandoffSpec) (*ward.HandoffResult, error) {
		return &ward.HandoffResult{
			ExportDir: outDir, Manifest: manifest,
			Workspace: ward.WorkspaceObservation{ObservedBaseSHA: testBase.BaseSHA},
		}, nil
	}}
	d := newTestDriver(t, gate, newStubExports())
	d.authority = stubAuthority{
		startErr: drift, importErr: drift, currentImportCalls: &currentImportCalls,
		recordImportCalls: &recordImportCalls,
	}
	in := orphan(t, d, phaseSeeding, nil)

	if _, err := d.handoffAndImport(ctx, in); !errors.Is(err, ErrRecoveryRetryable) ||
		!errors.Is(err, drift) {
		t.Fatalf("live import error = %v, want retryable current-policy refusal", err)
	}
	persisted, err := d.loadIntentAdmission(ctx, testInvoke)
	if err != nil {
		t.Fatalf("load refused import intent: %v", err)
	}
	if persisted.Phase != phaseImportPending || persisted.Export == nil {
		t.Fatalf("refused import intent = %#v, want current-policy import pending", persisted)
	}
	// The private phase is replay data. Rolling it back must not erase the
	// independent store authority that current-policy import already began.
	persisted.Phase = phaseExported
	if err := d.saveIntent(persisted); err != nil {
		t.Fatalf("tamper import phase: %v", err)
	}
	if _, err := inspectChecked(t, ctx, d, testInvoke); !errors.Is(err, drift) {
		t.Fatalf("Inspect after private phase rollback = %v, want same current refusal", err)
	}
	if currentImportCalls != 1 {
		t.Fatalf("current import-option calls = %d, want the original live attempt only", currentImportCalls)
	}
	if recordImportCalls != 0 {
		t.Fatalf("admission-bound import-option calls = %d, want none", recordImportCalls)
	}
}

func TestReconcileCleansSeedAfterTerminalSaveCrashWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	in := orphan(t, d, phaseSeeding, nil)
	result := exec.StageResult{
		InvocationID: testInvoke,
		Status:       exec.StatusFailed,
		Summary:      "durable failure",
	}
	if err := d.recordOutcome(ctx, in, result); err != nil {
		t.Fatalf("record outcome: %v", err)
	}
	in.Phase = phaseCommitted
	in.Result = &result
	if err := d.saveIntent(in); err != nil {
		t.Fatalf("save terminal intent: %v", err)
	}
	for _, path := range []string{in.Seed, in.Seed + "-import"} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	reconcileClean(t, ctx, d)
	for _, path := range []string{in.Seed, in.Seed + "-import"} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("restart cleanup left %s: %v", path, err)
		}
	}
}

// TestPostHandoffCrashFinishesFromTheRecordedExport: once Handoff returns,
// ward closes its journal and refuses to recover the record, so the driver
// carries the released facts and finishes the pipeline itself. With the
// released directory gone, the durable export record still names the head,
// which is enough to commit the same result rather than discard the work.
func TestPostHandoffCrashFinishesFromTheRecordedExport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)

	head := strings.Repeat("c", 40)
	manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
	manifestBody, err := manifest.Encode()
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	artifactDigest := domain.Digest("sha256:" + strings.Repeat("66", 32))
	evidence := export.EvidenceManifest{
		Version: export.EvidenceManifestVersion,
		Entries: []export.EvidenceEntry{{
			Label: "agent-transcript", MediaType: "application/jsonl",
			Size: 1, Digest: export.Digest(artifactDigest),
			Provenance: export.EvidenceProvenance{
				ProducerClass:        export.EvidenceProducerAgent,
				ProducerInvocationID: string(testInvoke),
				HeadBinding:          export.EvidenceHeadIndependent,
				SensitivityClass:     export.EvidenceSensitivityNormal,
			},
		}},
	}
	evidenceBody, err := evidence.Encode()
	if err != nil {
		t.Fatalf("encode evidence: %v", err)
	}
	evidenceDigest := digestOf(evidenceBody)
	record, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: testInvoke, AdmissionID: domain.Digest("sha256:" + strings.Repeat("44", 32)),
		ObservedBaseSHA: testBase.BaseSHA, HeadSHA: head,
		ManifestDigest:         digestOf(manifestBody),
		EvidenceManifestDigest: &evidenceDigest,
		RecordedAt:             fixedNow,
	})
	if err != nil {
		t.Fatalf("new execution export: %v", err)
	}
	if err := exports.RecordExecutionExport(ctx, record, ExecutionReplay{}); err != nil {
		t.Fatalf("record export: %v", err)
	}
	// The released directory did not survive the crash.
	orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone"),
		Manifest: manifest, Evidence: evidence, EvidencePresent: true,
		ObservedBaseSHA: testBase.BaseSHA, Replay: &executionReplay{},
	})

	reconcileClean(t, ctx, d)
	result, err := d.Collect(ctx, testInvoke)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Status != exec.StatusCompleted || result.HeadSHA != head ||
		len(result.Artifacts) != 1 || result.Artifacts[0] != artifactDigest {
		t.Fatalf("recovered result = %#v, want the recorded head and evidence", result)
	}
	d.authority = stubAuthority{startErr: errors.New("current policy drift")}
	replay, err := d.LoadExecutionReplay(ctx, testInvoke)
	if err != nil {
		t.Fatalf("LoadExecutionReplay after current drift: %v", err)
	}
	if replay.HeadSHA != head || replay.ManifestDigest != record.ManifestDigest ||
		replay.EvidenceManifestDigest == nil || *replay.EvidenceManifestDigest != evidenceDigest {
		t.Fatalf("execution replay = %#v, want the immutable recorded export", replay)
	}

	original, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatalf("load completed intent: %v", err)
	}
	tamperings := []struct {
		name   string
		mutate func(*exec.StageResult)
	}{
		{"head", func(result *exec.StageResult) { result.HeadSHA = strings.Repeat("d", 40) }},
		{"artifacts", func(result *exec.StageResult) { result.Artifacts = nil }},
		{"status", func(result *exec.StageResult) { result.Status = exec.StatusFailed }},
	}
	for _, tc := range tamperings {
		t.Run("tampered committed "+tc.name, func(t *testing.T) {
			tampered := original
			copyResult := *original.Result
			copyResult.Artifacts = append([]domain.Digest(nil), original.Result.Artifacts...)
			tc.mutate(&copyResult)
			tampered.Result = &copyResult
			body, err := json.Marshal(tampered)
			if err != nil {
				t.Fatalf("encode tampered intent: %v", err)
			}
			if err := os.WriteFile(d.intentPath(testRunIDFor(testInvoke)), body, 0o600); err != nil {
				t.Fatalf("write tampered intent: %v", err)
			}
			if _, err := d.Collect(ctx, testInvoke); !errors.Is(err, ErrUnsupportedStart) {
				t.Fatalf("Collect accepted tampered result: %v", err)
			}
		})
	}
	t.Run("tampered completed phase", func(t *testing.T) {
		tampered := original
		tampered.Phase = phaseLost
		tampered.Result = nil
		body, err := json.Marshal(tampered)
		if err != nil {
			t.Fatalf("encode tampered intent: %v", err)
		}
		if err := os.WriteFile(d.intentPath(testRunIDFor(testInvoke)), body, 0o600); err != nil {
			t.Fatalf("write tampered intent: %v", err)
		}
		if _, err := d.Collect(ctx, testInvoke); !errors.Is(err, ErrUnsupportedStart) {
			t.Fatalf("Collect accepted a suppressed completed result: %v", err)
		}
	})
}

func TestRecordedExportOutranksAStaleReleasedDirectory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)

	head := strings.Repeat("c", 40)
	manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
	manifestBody, err := manifest.Encode()
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	record, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: testInvoke, AdmissionID: testStartSpec().AdmissionID,
		ObservedBaseSHA: testBase.BaseSHA, HeadSHA: head,
		ManifestDigest: digestOf(manifestBody), RecordedAt: fixedNow,
	})
	if err != nil {
		t.Fatalf("new execution export: %v", err)
	}
	if err := exports.RecordExecutionExport(ctx, record, ExecutionReplay{}); err != nil {
		t.Fatalf("record export: %v", err)
	}
	dir, err := os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
	if err != nil {
		t.Fatalf("create stale release: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(
		filepath.Join(dir, export.ManifestFilename), []byte("tampered"), 0o600,
	); err != nil {
		t.Fatalf("write stale manifest: %v", err)
	}
	orphan(t, d, phaseExported, &releasedExport{
		Dir: dir, Manifest: manifest, ObservedBaseSHA: testBase.BaseSHA,
	})
	d.authority = stubAuthority{startErr: errors.New("current conformance lapsed")}

	reconcileClean(t, ctx, d)
	result, err := d.Collect(ctx, testInvoke)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Status != exec.StatusCompleted || result.HeadSHA != head {
		t.Fatalf("recovered result = %#v, want completed head %s", result, head)
	}
	if len(exports.outcomes) != 0 {
		t.Fatalf("recorded %d outcomes beside completed export, want none", len(exports.outcomes))
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale released directory remains with error %v", err)
	}
}

func TestConflictingDurableExportFailsRecoveryWithoutTerminalizing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	manifest := export.Manifest{
		Version: export.ManifestVersion,
		Entries: []export.Entry{},
	}
	manifestBody, err := manifest.Encode()
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	record, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: testInvoke, AdmissionID: testStartSpec().AdmissionID,
		ObservedBaseSHA: testBase.BaseSHA, HeadSHA: strings.Repeat("c", 40),
		ManifestDigest: digestOf(append(manifestBody, '\n')), RecordedAt: fixedNow,
	})
	if err != nil {
		t.Fatalf("new conflicting export: %v", err)
	}
	if err := exports.RecordExecutionExport(ctx, record, ExecutionReplay{}); err != nil {
		t.Fatalf("record conflicting export: %v", err)
	}
	orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone-conflict"),
		Manifest: manifest, ObservedBaseSHA: testBase.BaseSHA,
	})

	if failure := reconcileQuarantined(t, ctx, d); !errors.Is(failure.Err, errExportAuthorityConflict) ||
		failure.Cause != QuarantineExportConflict {
		t.Fatalf("quarantined %+v, want durable-authority conflict", failure)
	}
	if len(exports.outcomes) != 0 {
		t.Fatalf("authority conflict recorded %d contradictory outcomes", len(exports.outcomes))
	}
	body, err := os.ReadFile(d.intentPath(testRunIDFor(testInvoke)))
	if err != nil {
		t.Fatalf("read preserved conflict: %v", err)
	}
	reconstructed, err := decodeIntent(body)
	if err != nil {
		t.Fatalf("decode preserved conflict: %v", err)
	}
	if reconstructed.Phase != phaseExported || reconstructed.Result != nil {
		t.Fatalf("intent = %#v, want preserved exported conflict", reconstructed)
	}
}

func TestInspectReportsARecoveryFailureOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newTestDriver(t, lostRecoveryGate("", nil), newStubExports())
	orphan(t, d, phaseRunning, nil)
	recoveryErr := errors.New("recovery failed")
	d.mu.Lock()
	d.recoveryFailures[testInvoke] = recoveryErr
	d.mu.Unlock()

	if _, err := d.Inspect(ctx, testInvoke); !errors.Is(err, recoveryErr) {
		t.Fatalf("first Inspect = %v, want the recovery failure", err)
	}
	got, err := d.Inspect(ctx, testInvoke)
	d.recoveries.Wait()
	if err != nil || got != (exec.Inspection{Status: exec.StatusRunning}) {
		t.Fatalf("second Inspect = %+v, %v; want running", got, err)
	}
}

func TestExportRecoveryNoticeBoundAtTheGraceRaisesNoNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	d.seeder = stubSeeder{err: errors.New("fetch import base: network down")}
	now := fixedNow
	d.now = func() time.Time { return now }
	notices := &recoveryStallRecorder{}
	d.recoveryStall = notices.hook
	d.recoveryNoticeAfter = d.recoveryGrace
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir: survivingExportDir(t), Manifest: export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})

	for _, at := range []time.Duration{0, d.recoveryGrace} {
		now = fixedNow.Add(at)
		if _, err := inspectRecovered(t, ctx, d, in.InvocationID); err != nil {
			t.Fatalf("Inspect at %s: %v", at, err)
		}
	}
	if insp, err := d.Inspect(ctx, in.InvocationID); err != nil || insp.Status != exec.StatusFailed {
		t.Fatalf("Inspect after the grace = %+v, %v; want failed", insp, err)
	}
	if calls := notices.snapshot(); len(calls) != 0 {
		t.Fatalf("notices = %+v, want none when abandonment comes first", calls)
	}
}

// TestCommitResultPreservesTheDurableExportedIntent is the regression for a
// successful fresh handoff whose pipeline caller still held its original
// seeding-phase value. A terminal commit must advance the durable exported
// intent, not overwrite it with an older caller copy that has no Export.
func TestCommitResultPreservesTheDurableExportedIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)

	head := strings.Repeat("c", 40)
	manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
	manifestBody, err := manifest.Encode()
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	record, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: testInvoke, AdmissionID: testStartSpec().AdmissionID,
		ObservedBaseSHA: testBase.BaseSHA, HeadSHA: head,
		ManifestDigest: digestOf(manifestBody), RecordedAt: fixedNow,
	})
	if err != nil {
		t.Fatalf("new execution export: %v", err)
	}
	if err := exports.RecordExecutionExport(ctx, record, ExecutionReplay{}); err != nil {
		t.Fatalf("record export: %v", err)
	}
	orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-consumed"),
		Manifest: manifest, ObservedBaseSHA: testBase.BaseSHA,
	})

	if err := d.commitResult(testInvoke, exec.StageResult{
		InvocationID: testInvoke, Status: exec.StatusCompleted, HeadSHA: head,
		Summary: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	result, err := d.Collect(ctx, testInvoke)
	if err != nil {
		t.Fatalf("Collect rejected the committed success: %v", err)
	}
	if result.Status != exec.StatusCompleted || result.HeadSHA != head {
		t.Fatalf("result = %#v, want completed head %s", result, head)
	}
}

func TestRecoveredExportRecordsHandoffCompletionTime(t *testing.T) {
	for _, delta := range []time.Duration{5 * time.Minute, -5 * time.Minute} {
		t.Run(delta.String(), func(t *testing.T) {
			testRecoveredExportCompletionTime(t, fixedNow.Add(delta))
		})
	}
}

func testRecoveredExportCompletionTime(t *testing.T, completedAt time.Time) {
	t.Parallel()
	ctx := context.Background()
	repo, base := emptyBaseRepo(t)
	released := timestampTestExport(t, base)
	now := fixedNow
	gate := &stubGate{recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
		now = completedAt
		return &ward.RecoveryResult{
			Outcome: ward.RecoveryExported, ExportDir: released.Dir, Manifest: released.Manifest,
			Workspace: ward.WorkspaceObservation{ObservedBaseSHA: base},
		}, nil
	}}
	exports := newStubExports()
	d := newTestDriver(t, gate, exports)
	d.seeder = recoveryGitSeeder{repo: repo}
	d.now = func() time.Time { return now }
	spec := testStartSpec()
	spec.Base.BaseSHA = base
	in := orphanWithSpec(t, d, phaseRunning, nil, spec)
	reconcileClean(t, ctx, d)
	if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCompleted {
		t.Fatalf("Collect = %+v, %v; want completed", result, err)
	}
	record := exports.records[testInvoke]
	want := completedAt
	if want.Before(fixedNow) {
		want = fixedNow
	}
	if !record.RecordedAt.Equal(want) {
		t.Fatalf("export time = %v, start = %v; want completion %v", record.RecordedAt, in.RecordedAt, want)
	}
	if err := domain.ValidateExportBinding(domain.ExecutionAdmission{
		ID: spec.AdmissionID, InvocationID: testInvoke, Base: spec.Base, AdmittedAt: fixedNow,
	}, record); err != nil {
		t.Fatalf("completion violates admission binding: %v", err)
	}
}

func TestExportRecordedAtSurvivesRestartAndReplay(t *testing.T) {
	for _, stamped := range []bool{true, false} {
		t.Run(fmt.Sprintf("stamped=%t", stamped), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			repo, base := emptyBaseRepo(t)
			released := timestampTestExport(t, base)
			want := fixedNow
			if stamped {
				want = fixedNow.Add(5 * time.Minute)
				released.RecordedAt = want
			}
			exports := newStubExports()
			d := newTestDriver(t, &stubGate{}, exports)
			d.seeder = recoveryGitSeeder{repo: repo}
			spec := testStartSpec()
			spec.Base.BaseSHA = base
			orphanWithSpec(t, d, phaseExported, released, spec)
			in, err := d.loadIntent(ctx, testInvoke)
			if err != nil {
				t.Fatal(err)
			}
			now := fixedNow.Add(time.Hour)
			clockCalls := 0
			d.now = func() time.Time { clockCalls++; return now }
			for attempt := range 2 {
				// Re-run the import-and-record crash window against the same
				// immutable row, keeping the released directory until both finish.
				result, err := d.finish(ctx, in, in.Export.outcome(), d.authority.ImportOptionsRecord, nil, nil)
				if err != nil || result.Status != exec.StatusCompleted {
					t.Fatalf("finish attempt %d = %+v, %v; want completed", attempt, result, err)
				}
				if got := exports.records[testInvoke].RecordedAt; !got.Equal(want) {
					t.Fatalf("export time = %v, want pinned time %v", got, want)
				}
				now = now.Add(time.Hour)
			}
			reconcileClean(t, ctx, d)
			if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCompleted {
				t.Fatalf("Collect replay = %+v, %v; want completed", result, err)
			}
			if clockCalls != 0 {
				t.Fatalf("export replay read the clock %d times", clockCalls)
			}
		})
	}
}

func TestRecoveredExportPhaseIsDurableBeforeImportResumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := intent{}
	var outDir string
	gate := &stubGate{recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
		manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
		body, err := manifest.Encode()
		if err != nil {
			return nil, err
		}
		outDir, err = os.MkdirTemp("", "freeside-handoff-"+in.RunID+"-out-")
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(outDir, export.ManifestFilename), body, 0o600); err != nil {
			return nil, err
		}
		return &ward.RecoveryResult{
			Outcome: ward.RecoveryExported, ExportDir: outDir, Manifest: manifest,
			Workspace: ward.WorkspaceObservation{ObservedBaseSHA: testBase.BaseSHA},
		}, nil
	}}
	d := newTestDriver(t, gate, newStubExports())
	seeder := blockingSeeder{entered: make(chan struct{}), release: make(chan struct{})}
	d.seeder = seeder
	in = orphan(t, d, phaseRunning, nil)

	done := make(chan error, 1)
	go func() { done <- d.recoverIntent(ctx, in) }()
	<-seeder.entered
	reconstructed, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatalf("load intent while recovered import is blocked: %v", err)
	}
	if reconstructed.Phase != phaseImportPending || reconstructed.Export == nil {
		t.Fatalf("recovered intent = %#v, want durable current-policy import phase", reconstructed)
	}
	close(seeder.release)
	if err := <-done; !errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("recover intent = %v, want retryable finish failure", err)
	}
	if _, err := os.Stat(outDir); err != nil {
		t.Fatalf("recovered export was not preserved: %v", err)
	}
}

func TestExportLookupErrorLeavesRecoveryRetryable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	exports.lookupErr = errors.New("temporary store failure")
	d := newTestDriver(t, &stubGate{}, exports)
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})

	if err := reconcileHeld(t, ctx, d); !errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("held recovery error = %v, want retryable recovery", err)
	}
	exports.lookupErr = nil
	reconstructed, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatalf("load retryable intent: %v", err)
	}
	if reconstructed.Phase != phaseExported {
		t.Fatalf("phase = %q, want exported", reconstructed.Phase)
	}
	reconcileClean(t, ctx, d)
	if _, err := d.Collect(ctx, in.InvocationID); !errors.Is(err, exec.ErrNoResult) {
		t.Fatalf("Collect after confirmed absence = %v, want ErrNoResult", err)
	}
}

// TestOperationalFinishFailurePreservesTheExport is the regression for
// deleting phaseExported replay state when fetch, import, persistence, or
// shutdown failed after the gate had already returned completed work.
func TestOperationalFinishFailurePreservesTheExport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	operationalErr := errors.New("temporary import-base fetch failure")
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	d.seeder = stubSeeder{err: operationalErr}

	manifest := export.Manifest{
		Version: export.ManifestVersion,
		Entries: []export.Entry{},
	}
	body, err := manifest.Encode()
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	dir, err := os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
	if err != nil {
		t.Fatalf("create released export: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(filepath.Join(dir, export.ManifestFilename), body, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	orphan(t, d, phaseExported, &releasedExport{
		Dir: dir, Manifest: manifest, ObservedBaseSHA: testBase.BaseSHA,
	})

	if err := reconcileHeld(t, ctx, d); !errors.Is(err, ErrRecoveryRetryable) ||
		!errors.Is(err, operationalErr) {
		t.Fatalf("held recovery error = %v, want retryable finish failure", err)
	}
	if _, err := os.Stat(filepath.Join(dir, export.ManifestFilename)); err != nil {
		t.Fatalf("released export was not preserved: %v", err)
	}
	reconstructed, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatalf("load retryable intent: %v", err)
	}
	if reconstructed.Phase != phaseExported || reconstructed.Result != nil {
		t.Fatalf("intent = %#v, want replayable exported phase", reconstructed)
	}
	if len(exports.outcomes) != 0 {
		t.Fatalf("operational failure recorded %d terminal outcomes", len(exports.outcomes))
	}
}

// TestManifestsArePersistedBeforeTheExportIsRemoved: the ExecutionExport
// names both manifest digests, so both byte streams must outlive the export
// directory or the audit record asserts objects nothing can fetch.
func TestManifestsArePersistedBeforeTheExportIsRemoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	artifacts := newStubArtifacts()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	d.artifacts = artifacts

	dir := t.TempDir()
	manifestBody := []byte(`{"version":"freeside.export.manifest/v1","entries":[]}`)
	evidenceBody := []byte(`{"version":"freeside.export.evidence/v1","entries":[]}`)
	if err := os.WriteFile(filepath.Join(dir, export.ManifestFilename), manifestBody, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, export.EvidenceFilename), evidenceBody, 0o600); err != nil {
		t.Fatalf("write evidence manifest: %v", err)
	}
	manifestDigest := digestOf(manifestBody)
	evidenceDigest := digestOf(evidenceBody)
	record, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: testInvoke, AdmissionID: domain.Digest("sha256:" + strings.Repeat("44", 32)),
		ObservedBaseSHA: testBase.BaseSHA, HeadSHA: strings.Repeat("c", 40),
		ManifestDigest: manifestDigest, EvidenceManifestDigest: &evidenceDigest,
		RecordedAt: fixedNow,
	})
	if err != nil {
		t.Fatalf("new execution export: %v", err)
	}
	if err := d.persistManifests(ctx, exportOutcome{dir: dir}, record); err != nil {
		t.Fatalf("persistManifests: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove export dir: %v", err)
	}
	for name, digest := range map[string]domain.Digest{
		"repo manifest": manifestDigest, "evidence manifest": evidenceDigest,
	} {
		if _, ok := artifacts.blobs[digest]; !ok {
			t.Errorf("%s the export record names did not survive the export directory", name)
		}
	}
}

// TestManifestDigestMismatchFailsTheStage: a released manifest that does not
// hash to the digest the record names is never stored under it.
func TestManifestDigestMismatchFailsTheStage(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, export.ManifestFilename), []byte("{}"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	record := domain.ExecutionExport{
		InvocationID:   testInvoke,
		ManifestDigest: domain.Digest("sha256:" + strings.Repeat("ab", 32)),
	}
	if err := d.persistManifests(context.Background(), exportOutcome{dir: dir}, record); err == nil {
		t.Fatal("a manifest that does not match its recorded digest was stored")
	}
}

// survivingExportDir writes a valid empty-manifest export directory the driver
// can authenticate, so recovery fails on the import rather than on the export
// shape. The directory is cleaned up with the test.
func survivingExportDir(t *testing.T) string {
	t.Helper()
	manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
	body, err := manifest.Encode()
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	dir, err := os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
	if err != nil {
		t.Fatalf("create released export: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(filepath.Join(dir, export.ManifestFilename), body, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return dir
}

// recoveryStallRecorder records the driver's RecoveryStall calls and fails
// each one while fail is set.
type recoveryStallRecorder struct {
	mu    sync.Mutex
	calls []RecoveryStall
	fail  error
}

func (r *recoveryStallRecorder) hook(_ context.Context, report RecoveryStall) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, report)
	return r.fail
}

func (r *recoveryStallRecorder) snapshot() []RecoveryStall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]RecoveryStall(nil), r.calls...)
}

func (r *recoveryStallRecorder) setFail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = err
}

// TestStrandedExportRecoveryAbandonsAfterGrace is the regression for the
// wave-7 deadlock (issue #1181): a released export whose import keeps failing
// retryably was retried forever, permanently holding the identity's only
// execution slot with nothing logged. The driver now reports running while the
// grace has not elapsed, then commits a failed outcome once it has, which frees
// the slot and raises the operator's execution_failure card through the
// ordinary collection path. The export directory is retained either way.
//
// The operator hears of the stall before the grace ends (#3428): once
// recovery has failed for the notice bound the driver raises one notice,
// later passes raise none even when the error changes, and abandonment
// resolves it.
func TestStrandedExportRecoveryAbandonsAfterGrace(t *testing.T) {
	for _, ph := range []phase{phaseExported, phaseImportPending} {
		t.Run(string(ph), func(t *testing.T) {
			ctx := context.Background()
			importErr := errors.New("fetch import base: network down")
			exports := newStubExports()
			d := newTestDriver(t, &stubGate{}, exports)
			d.seeder = stubSeeder{err: importErr}
			handler := &captureHandler{}
			d.logger = slog.New(handler)
			now := fixedNow
			d.now = func() time.Time { return now }
			notices := &recoveryStallRecorder{}
			d.recoveryStall = notices.hook

			dir := survivingExportDir(t)
			in := orphan(t, d, ph, &releasedExport{
				Dir: dir, Manifest: export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
				ObservedBaseSHA: testBase.BaseSHA,
			})

			// Before the grace elapses the invocation is still running and no
			// terminal outcome is recorded. Recovery passes before the notice
			// bound, then at it, then with a changed error after it.
			passes := []struct {
				at  time.Duration
				err error
			}{
				{0, importErr},
				{0, importErr},
				{defaultRecoveryNoticeAfter - time.Second, importErr},
				{defaultRecoveryNoticeAfter, importErr},
				{defaultRecoveryNoticeAfter + time.Minute, errors.New("fetch import base: disk full")},
				{defaultRecoveryNoticeAfter + 2*time.Minute, importErr},
			}
			for i, pass := range passes {
				now = fixedNow.Add(pass.at)
				d.seeder = stubSeeder{err: pass.err}
				insp, err := inspectRecovered(t, ctx, d, in.InvocationID)
				if err != nil {
					t.Fatalf("Inspect before grace: %v", err)
				}
				if insp.Status != exec.StatusRunning {
					t.Fatalf("status before grace = %v, want running", insp.Status)
				}
				calls := notices.snapshot()
				if pass.at < defaultRecoveryNoticeAfter && len(calls) != 0 {
					t.Fatalf("pass %d at %s raised %+v before the notice bound", i, pass.at, calls)
				}
			}
			calls := notices.snapshot()
			if len(calls) != 1 {
				t.Fatalf("notices before grace = %+v, want one raise", calls)
			}
			want := RecoveryStall{
				InvocationID: in.InvocationID, RunID: in.RunID, Phase: string(ph),
				Elapsed: defaultRecoveryNoticeAfter, Grace: defaultRecoveryGrace,
				Error: calls[0].Error, Stalled: true,
			}
			if calls[0] != want || !strings.HasSuffix(calls[0].Error, importErr.Error()) {
				t.Fatalf("raised notice = %+v, want %+v", calls[0], want)
			}
			if len(exports.outcomes) != 0 {
				t.Fatalf("terminal outcome recorded before grace: %d", len(exports.outcomes))
			}

			// Past the grace the driver commits a failed outcome.
			now = fixedNow.Add(defaultRecoveryGrace + time.Minute)
			insp, err := inspectRecovered(t, ctx, d, in.InvocationID)
			if err != nil {
				t.Fatalf("Inspect after grace: %v", err)
			}
			if insp.Status != exec.StatusFailed {
				t.Fatalf("status after grace = %v, want failed", insp.Status)
			}

			outcome, found, err := exports.LookupExecutionOutcome(ctx, in.InvocationID)
			if err != nil || !found {
				t.Fatalf("LookupExecutionOutcome = (%+v, %v, %v)", outcome, found, err)
			}
			if outcome.Status != domain.ExecutionOutcomeFailed {
				t.Fatalf("outcome = %+v, want failed", outcome)
			}

			result, err := d.Collect(ctx, in.InvocationID)
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if result.Status != exec.StatusFailed {
				t.Fatalf("result = %+v, want failed", result)
			}
			if !strings.Contains(result.Summary, importErr.Error()) ||
				!strings.Contains(result.Summary, dir) {
				t.Fatalf("summary %q must name the last error and the retained directory %q",
					result.Summary, dir)
			}

			// The agent's work survives on disk.
			if _, err := os.Stat(filepath.Join(dir, export.ManifestFilename)); err != nil {
				t.Fatalf("export directory was not retained: %v", err)
			}

			var sawWarn, sawError bool
			for _, rec := range handler.snapshot() {
				if rec.level == slog.LevelWarn && rec.msg == "stage recovery deferred" {
					sawWarn = true
				}
				if rec.level == slog.LevelError && rec.msg == "stage recovery abandoned after grace" {
					sawError = true
					if rec.attrs["invocation"] != string(in.InvocationID) ||
						rec.attrs["phase"] != string(ph) {
						t.Errorf("abandonment attrs = %#v, want invocation %q phase %q",
							rec.attrs, in.InvocationID, ph)
					}
				}
			}
			if !sawWarn {
				t.Error("no deferral warning was logged")
			}
			if !sawError {
				t.Error("no abandonment error was logged")
			}
			// Abandonment resolves the notice; the execution-failure card
			// takes over.
			calls = notices.snapshot()
			if len(calls) != 2 || calls[1] != (RecoveryStall{InvocationID: in.InvocationID}) {
				t.Fatalf("notices after abandonment = %+v, want the raise then one resolve", calls)
			}
		})
	}
}

// evidenceExportDir writes a valid export directory whose evidence manifest is
// present on disk, so the released export authenticates and validates and its
// usage is extracted from authenticated evidence.
func evidenceExportDir(t *testing.T, evidence export.EvidenceManifest) string {
	t.Helper()
	dir := survivingExportDir(t)
	body, err := evidence.Encode()
	if err != nil {
		t.Fatalf("encode evidence manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, export.EvidenceFilename), body, 0o600); err != nil {
		t.Fatalf("write evidence manifest: %v", err)
	}
	return dir
}

// TestStrandedExportRecoveryPreservesAuthenticatedUsage is the regression for
// the abandoned-recovery telemetry gap (issue #1181), done safely: the usage is
// extracted from the authenticated, validated export on the import-failure pass
// and carried into the deferral, so the failed outcome the grace commits
// reports the cost the invocation incurred. The whole path runs through Inspect.
func TestStrandedExportRecoveryPreservesAuthenticatedUsage(t *testing.T) {
	ctx := context.Background()
	want := []exec.UsageMeasurement{{
		Source:     domain.UsageSourceAdapterTranscript,
		Kind:       domain.UsageMeasurementReportedUsage,
		Metric:     "input_tokens",
		Unit:       "tokens",
		Quantity:   42,
		Sequence:   1,
		ObservedAt: fixedNow,
	}}
	d := newTestDriver(t, &stubGate{}, newStubExports())
	d.seeder = stubSeeder{err: errors.New("fetch import base: network down")}
	d.provider = testProvider{usageExtractor: func(
		string, export.EvidenceManifest, time.Time,
	) ([]exec.UsageMeasurement, error) {
		return want, nil
	}}
	now := fixedNow
	d.now = func() time.Time { return now }

	evidence := export.EvidenceManifest{Version: export.EvidenceManifestVersion, Entries: []export.EvidenceEntry{}}
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir:             evidenceExportDir(t, evidence),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		Evidence:        evidence,
		EvidencePresent: true,
		ObservedBaseSHA: testBase.BaseSHA,
	})

	// Under the grace the import keeps failing and the invocation stays running,
	// but the authenticated usage is recorded into the deferral.
	if insp, err := inspectRecovered(t, ctx, d, in.InvocationID); err != nil || insp.Status != exec.StatusRunning {
		t.Fatalf("Inspect before grace = %#v, %v; want running", insp, err)
	}
	// Past the grace the driver abandons the recovery as failed, carrying the
	// authenticated usage onto the terminal.
	now = now.Add(defaultRecoveryGrace + time.Minute)
	if insp, err := inspectRecovered(t, ctx, d, in.InvocationID); err != nil || insp.Status != exec.StatusFailed {
		t.Fatalf("Inspect after grace = %#v, %v; want failed", insp, err)
	}

	result, err := d.Collect(ctx, in.InvocationID)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Status != exec.StatusFailed {
		t.Fatalf("result = %+v, want failed", result)
	}
	if !reflect.DeepEqual(result.Usage, want) {
		t.Fatalf("abandoned recovery usage = %#v, want %#v", result.Usage, want)
	}
}

// TestStrandedExportRecoveryDoesNotExtractUnauthenticatedUsage is the trust-
// boundary regression (issue #1181): the abandonment path must never extract
// usage from the decoded export itself. When no recovery pass authenticated the
// export (for example the retryable failure was the release authentication), no
// usage was recorded into the deferral, so the abandoned outcome carries none,
// even though the export advertises evidence and the provider would yield
// measurements if the path ever read it. A corrupted intent could otherwise
// point at an attacker-chosen transcript and inject measurements.
func TestStrandedExportRecoveryDoesNotExtractUnauthenticatedUsage(t *testing.T) {
	ctx := context.Background()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	// A provider that would yield usage if the abandonment path ever extracted
	// from the decoded export.
	d.provider = testProvider{usageExtractor: func(
		string, export.EvidenceManifest, time.Time,
	) ([]exec.UsageMeasurement, error) {
		return []exec.UsageMeasurement{{
			Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementReportedUsage,
			Metric: "input_tokens", Unit: "tokens", Quantity: 99, Sequence: 1, ObservedAt: fixedNow,
		}}, nil
	}}
	now := fixedNow
	d.now = func() time.Time { return now }

	evidence := export.EvidenceManifest{Version: export.EvidenceManifestVersion, Entries: []export.EvidenceEntry{}}
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir:             evidenceExportDir(t, evidence),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		Evidence:        evidence,
		EvidencePresent: true,
		ObservedBaseSHA: testBase.BaseSHA,
	})

	// No recordDeferredUsage call precedes this: it stands for a recovery whose
	// passes never authenticated the export (the cause is a release-authentication
	// failure), so no authenticated usage exists to carry forward.
	cause := fmt.Errorf("%w: authenticate released export: journal read error", ErrRecoveryRetryable)
	if err := d.deferExportRecovery(ctx, in, cause); !errors.Is(err, cause) {
		t.Fatalf("deferExportRecovery before grace = %v, want the retryable cause", err)
	}
	now = now.Add(defaultRecoveryGrace + time.Minute)
	if err := d.deferExportRecovery(ctx, in, cause); err != nil {
		t.Fatalf("deferExportRecovery after grace = %v, want nil", err)
	}

	result, err := d.Collect(ctx, in.InvocationID)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Status != exec.StatusFailed {
		t.Fatalf("result = %+v, want failed", result)
	}
	if len(result.Usage) != 0 {
		t.Fatalf("abandoned outcome carried unauthenticated usage: %#v", result.Usage)
	}
}

// TestStrandedExportRecoveryRetriesTerminalCommitWithoutResettingGrace is the
// regression for a residual indefinite-slot-hold path (issue #1181): when the
// post-grace terminal commit fails transiently (a held intent record stands
// in for a brief intent-file write error), the deferral and
// its original first-seen timestamp must survive so the next pass retries the
// commit immediately. Resetting the grace on every such failure would keep the
// slot held for another full recoveryGrace and, on recurring failures, forever.
func TestStrandedExportRecoveryRetriesTerminalCommitWithoutResettingGrace(t *testing.T) {
	ctx := context.Background()
	records := newStubExports()
	d := newTestDriver(t, &stubGate{}, records)
	handler := &captureHandler{}
	d.logger = slog.New(handler)
	abandonmentLogs := func() int {
		n := 0
		for _, rec := range handler.snapshot() {
			if rec.level == slog.LevelError && rec.msg == "stage recovery abandoned after grace" {
				n++
			}
		}
		return n
	}
	t0 := fixedNow
	now := t0
	d.now = func() time.Time { return now }

	in := orphan(t, d, phaseExported, &releasedExport{
		Dir:             survivingExportDir(t),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	cause := fmt.Errorf("%w: fetch import base: network down", ErrRecoveryRetryable)

	// A first pass under the grace records the deferral at t0.
	if err := d.deferExportRecovery(ctx, in, cause); !errors.Is(err, cause) {
		t.Fatalf("deferExportRecovery before grace = %v, want the retryable cause", err)
	}

	// Past the grace, a transient terminal-commit failure must retain the
	// deferral without moving its first-seen timestamp.
	now = t0.Add(defaultRecoveryGrace + time.Minute)
	release := holdIntentAfterOutcome(t, d, records, in.RunID)
	commitErr := d.deferExportRecovery(ctx, in, cause)
	release()
	if !errors.Is(commitErr, ErrRecoveryRetryable) {
		t.Fatalf("transient commit failure = %v, want a retryable error", commitErr)
	}
	d.mu.Lock()
	entry, retained := d.deferred[in.InvocationID]
	d.mu.Unlock()
	if !retained || !entry.first.Equal(t0) {
		t.Fatalf("deferral after failed commit = (%+v, retained %t), want first %v retained",
			entry, retained, t0)
	}
	// The invocation is not abandoned until the commit lands, so a failed retry
	// must not emit the terminal-sounding abandonment error (which the ~10 Hz
	// reconcile loop would otherwise spam during a persistence outage).
	if n := abandonmentLogs(); n != 0 {
		t.Fatalf("abandonment errors after failed commit = %d, want 0", n)
	}

	// The next pass, at the same instant, must commit immediately rather than
	// deferring afresh: the grace was never reset.
	if err := d.deferExportRecovery(ctx, in, cause); err != nil {
		t.Fatalf("deferExportRecovery retry = %v, want nil (committed)", err)
	}
	if n := abandonmentLogs(); n != 1 {
		t.Fatalf("abandonment errors after successful commit = %d, want exactly 1", n)
	}
	d.mu.Lock()
	_, stillDeferred := d.deferred[in.InvocationID]
	d.mu.Unlock()
	if stillDeferred {
		t.Fatal("deferral survived a successful terminal commit")
	}
	result, err := d.Collect(ctx, in.InvocationID)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Status != exec.StatusFailed {
		t.Fatalf("result = %+v, want failed", result)
	}
}

// TestInspectClearsLeakedDeferralOnReconstructedTerminal covers the partial-
// failure window in the abandonment path (issue #1181): when the outcome write
// lands but the intent-file write fails, the deferral is retained, and the next
// Inspect reconstructs the terminal from the durable outcome without re-entering
// reconcileIntent. That reconstruction must still drop the lingering deferral so
// the map does not leak an entry for the daemon's lifetime.
func TestInspectClearsLeakedDeferralOnReconstructedTerminal(t *testing.T) {
	ctx := context.Background()
	outcomes := newStubExports()
	d := newTestDriver(t, &stubGate{}, outcomes)
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir:             survivingExportDir(t),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})

	// The abandonment's outcome write landed (the slot is freed) even though its
	// intent-file write failed, so a deferral still lingers.
	if err := outcomes.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
		InvocationID: in.InvocationID,
		AdmissionID:  testStartSpec().AdmissionID,
		Status:       domain.ExecutionOutcomeFailed,
		Cause:        domain.FailureCauseUnknown,
		Summary:      "recovery of the released export failed",
		RecordedAt:   fixedNow,
	}); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.deferred[in.InvocationID] = recoveryDeferral{first: fixedNow, phase: phaseExported, lastError: "boom"}
	d.mu.Unlock()

	insp, err := d.Inspect(ctx, in.InvocationID)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if insp.Status != exec.StatusFailed {
		t.Fatalf("status = %v, want failed", insp.Status)
	}
	d.mu.Lock()
	_, leaked := d.deferred[in.InvocationID]
	d.mu.Unlock()
	if leaked {
		t.Fatal("Inspect left a deferral for a reconstructed terminal invocation")
	}
}

// TestTransientExportRecoveryClearsBeforeGrace proves the grace only abandons a
// persistent fault: a retryable import failure that clears before the grace
// elapses completes normally with no failed outcome.
func TestTransientExportRecoveryClearsBeforeGrace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := t.TempDir()
	if err := runRecoveryGit(ctx, repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := runRecoveryGit(ctx, repo, "commit", "-q", "--allow-empty", "-m", "base"); err != nil {
		t.Fatal(err)
	}
	baseSHA, err := runRecoveryGitOutput(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("read fixture head: %v", err)
	}

	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("recovered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outDir, err := os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outDir) })
	manifest, err := export.Export(os.DirFS(workspace), outDir, export.Options{})
	if err != nil {
		t.Fatalf("export fixture workspace: %v", err)
	}

	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	d.seeder = stubSeeder{err: errors.New("temporary import-base fetch failure")}
	now := fixedNow
	d.now = func() time.Time { return now }
	spec := testStartSpec()
	spec.Base.BaseSHA = baseSHA
	in := orphanWithSpec(t, d, phaseExported, &releasedExport{
		Dir: outDir, Manifest: manifest, ObservedBaseSHA: spec.Base.BaseSHA,
	}, spec)

	notices := &recoveryStallRecorder{}
	d.recoveryStall = notices.hook

	// A first pass under the grace records the deferral and keeps running.
	if insp, err := inspectRecovered(t, ctx, d, in.InvocationID); err != nil || insp.Status != exec.StatusRunning {
		t.Fatalf("Inspect during transient failure = %#v, %v; want running", insp, err)
	}

	// Past the notice bound the raise fails; it is advisory, so recovery
	// still reports running, and the next pass raises again.
	now = now.Add(defaultRecoveryNoticeAfter)
	notices.setFail(errors.New("store busy"))
	for range 2 {
		if insp, err := inspectRecovered(t, ctx, d, in.InvocationID); err != nil || insp.Status != exec.StatusRunning {
			t.Fatalf("Inspect past the notice bound = %#v, %v; want running", insp, err)
		}
		notices.setFail(nil)
	}
	if calls := notices.snapshot(); len(calls) != 2 || !calls[0].Stalled || !calls[1].Stalled {
		t.Fatalf("notices past the bound = %+v, want a failed raise and its retry", calls)
	}

	// The fault clears while still under the grace; recovery now completes
	// and resolves the notice.
	now = now.Add(defaultRecoveryGrace / 2)
	d.seeder = recoveryGitSeeder{repo: repo}
	if insp, err := inspectRecovered(t, ctx, d, in.InvocationID); err != nil {
		t.Fatalf("Inspect after fault cleared: %v", err)
	} else if insp.Status != exec.StatusCompleted {
		t.Fatalf("status after fault cleared = %v, want completed", insp.Status)
	}
	result, err := d.Collect(ctx, in.InvocationID)
	if err != nil {
		t.Fatalf("Collect after fault cleared: %v", err)
	}
	if result.Status != exec.StatusCompleted || result.HeadSHA == "" {
		t.Fatalf("recovered result = %#v, want completed candidate", result)
	}
	if len(exports.outcomes) != 0 {
		t.Fatalf("a cleared transient failure recorded %d failed outcomes", len(exports.outcomes))
	}
	if calls := notices.snapshot(); len(calls) != 3 || calls[2] != (RecoveryStall{InvocationID: in.InvocationID}) {
		t.Fatalf("notices after recovery = %+v, want the raises then one resolve", calls)
	}
}

// TestRunningRecoveryIsNeverTerminalizedByGrace keeps the grace out of the
// running window: ward owns teardown recovery there (#385), so a phaseRunning
// intent whose ward recovery keeps failing retryably is never turned into a
// failed outcome by the grace, no matter how much time passes.
func TestRunningRecoveryIsNeverTerminalizedByGrace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	recoveryErr := errors.New("temporary journal read failure")
	gate := &stubGate{
		recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
			return nil, recoveryErr
		},
	}
	exports := newStubExports()
	d := newTestDriver(t, gate, exports)
	now := fixedNow
	d.now = func() time.Time { return now }
	orphan(t, d, phaseRunning, nil)

	now = now.Add(defaultRecoveryGrace * 4)
	if insp, err := d.Inspect(ctx, testInvoke); err != nil || insp.Status != exec.StatusRunning {
		t.Fatalf("Inspect of running intent after grace = %#v, %v; want running", insp, err)
	}
	reconstructed, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatalf("load running intent: %v", err)
	}
	if reconstructed.Phase != phaseRunning || reconstructed.Result != nil {
		t.Fatalf("intent after grace = %#v, want uncommitted running phase", reconstructed)
	}
	if len(exports.outcomes) != 0 {
		t.Fatalf("grace terminalized a running intent: %d outcomes", len(exports.outcomes))
	}
}

// TestMissingReleasedContentConcludesAtOnce: a released export that lacks a
// blob its manifest stores, or its manifest file, can never import, so
// recovery concludes the stage failed instead of retrying it for the whole
// grace (#3428). The export directory is retained and no stall notice is
// raised. While the export record can't be read, the record and not the
// directory decides, so recovery stays retryable until it answers.
func TestMissingReleasedContentConcludesAtOnce(t *testing.T) {
	t.Parallel()
	for name, remove := range map[string]string{
		"blob":     filepath.Join("blobs", "sha256", "*"),
		"manifest": export.ManifestFilename,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			repo := t.TempDir()
			if err := runRecoveryGit(ctx, repo, "init", "-q"); err != nil {
				t.Fatal(err)
			}
			if err := runRecoveryGit(ctx, repo, "commit", "-q", "--allow-empty", "-m", "base"); err != nil {
				t.Fatal(err)
			}
			baseSHA, err := runRecoveryGitOutput(ctx, repo, "rev-parse", "HEAD")
			if err != nil {
				t.Fatalf("read fixture head: %v", err)
			}
			workspace := t.TempDir()
			if err := os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("recovered\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			outDir, err := os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(outDir) })
			manifest, err := export.Export(os.DirFS(workspace), outDir, export.Options{})
			if err != nil {
				t.Fatalf("export fixture workspace: %v", err)
			}
			removed, err := filepath.Glob(filepath.Join(outDir, remove))
			if err != nil || len(removed) != 1 {
				t.Fatalf("exported %s = %v, %v; want one", remove, removed, err)
			}
			if err := os.Remove(removed[0]); err != nil {
				t.Fatal(err)
			}

			exports := newStubExports()
			exports.exportLookupErr = errors.New("database is locked")
			d := newTestDriver(t, &stubGate{}, exports)
			d.seeder = recoveryGitSeeder{repo: repo}
			notices := &recoveryStallRecorder{}
			d.recoveryStall = notices.hook
			spec := testStartSpec()
			spec.Base.BaseSHA = baseSHA
			in := orphanWithSpec(t, d, phaseExported, &releasedExport{
				Dir: outDir, Manifest: manifest, ObservedBaseSHA: spec.Base.BaseSHA,
			}, spec)

			if insp, err := inspectRecovered(t, ctx, d, in.InvocationID); err != nil || insp.Status != exec.StatusRunning {
				t.Fatalf("Inspect with the export record unread = %#v, %v; want running", insp, err)
			}
			exports.mu.Lock()
			exports.exportLookupErr = nil
			exports.mu.Unlock()
			insp, err := inspectRecovered(t, ctx, d, in.InvocationID)
			if err != nil || insp.Status != exec.StatusFailed {
				t.Fatalf("Inspect of an export missing its %s = %#v, %v; want failed", name, insp, err)
			}
			result, err := d.Collect(ctx, in.InvocationID)
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if result.Status != exec.StatusFailed ||
				!strings.Contains(result.Summary, "released export is missing content the import needs") ||
				!strings.Contains(result.Summary, "export retained at "+outDir) {
				t.Fatalf("result = %#v, want a failure naming the missing content and the retained export", result)
			}
			if _, err := os.Stat(outDir); err != nil {
				t.Fatalf("export directory was not retained: %v", err)
			}
			if calls := notices.snapshot(); len(calls) != 0 {
				t.Fatalf("a concluded export raised notices %+v", calls)
			}
		})
	}
}

// TestMissingReleasedContentClass keeps an operating-system failure to open
// a blob retryable: the importer wraps it in ErrMissingBlob too, and only a
// file that is not there proves the export lacks it.
func TestMissingReleasedContentClass(t *testing.T) {
	t.Parallel()
	_, readErr := readDigestedFile(filepath.Join(t.TempDir(), "absent"), domain.Digest("sha256:"+strings.Repeat("ab", 32)))
	cases := []struct {
		name    string
		err     error
		missing bool
	}{
		{"importer audit", fmt.Errorf("repository manifest stores x but the handoff does not hold it: %w", importer.ErrMissingBlob), true},
		{"blob not found", fmt.Errorf("open blob x: %w: %w", importer.ErrMissingBlob, syscall.ENOENT), true},
		{"descriptor exhaustion", fmt.Errorf("open blob x: %w: %w", importer.ErrMissingBlob, syscall.EMFILE), false},
		{"stat I/O error", fmt.Errorf("open blob x: %w: %w", importer.ErrMissingBlob,
			&os.PathError{Op: "fstat", Path: "x", Err: syscall.EIO}), false},
		{"released file absent", readErr, true},
		{"released read I/O error", releasedReadError(&os.PathError{Op: "read", Path: "x", Err: syscall.EIO}), false},
		{"other import failure", errors.New("fetch import base: network down"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := classifyExportCompletion(t.TempDir(), exec.StageResult{}, tc.err)
			if retryable := errors.Is(err, ErrRecoveryRetryable); retryable == tc.missing {
				t.Fatalf("classify(%v) = %v; retryable %v, want %v", tc.err, err, retryable, !tc.missing)
			}
		})
	}
}

func TestRecoveryEndedByShutdownRecordsCanceledNotFailed(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
	outDir, err := os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outDir) })
	gate := &stubGate{recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
		cancel()
		return &ward.RecoveryResult{
			Outcome: ward.RecoveryExported, ExportDir: outDir, Manifest: manifest,
			Workspace: ward.WorkspaceObservation{ObservedBaseSHA: testBase.BaseSHA},
		}, nil
	}}
	exports := newStubExports()
	d := newTestDriver(t, gate, exports)
	orphan(t, d, phaseRunning, nil)

	if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	d.recoveries.Wait()
	result, err := d.Collect(context.Background(), testInvoke)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Status != exec.StatusCanceled {
		t.Fatalf("result = %#v, want canceled by the shutdown", result)
	}
	if outcome := exports.outcomes[testInvoke]; outcome.Status != domain.ExecutionOutcomeCanceled {
		t.Fatalf("outcome = %#v, want canceled", outcome)
	}
}

func TestRecoveryAuthorityConflictIsReportedByTheNextInspect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, base := emptyBaseRepo(t)
	released := timestampTestExport(t, base)
	gate := &stubGate{recoverFn: func(string, ward.HandoffSpec) (*ward.RecoveryResult, error) {
		return &ward.RecoveryResult{
			Outcome: ward.RecoveryExported, ExportDir: released.Dir, Manifest: released.Manifest,
			Workspace: ward.WorkspaceObservation{ObservedBaseSHA: base},
		}, nil
	}}
	exports := newStubExports()
	d := newTestDriver(t, gate, exports)
	d.seeder = recoveryGitSeeder{repo: repo}
	spec := testStartSpec()
	spec.Base.BaseSHA = base
	manifestBody, err := released.Manifest.Encode()
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	conflicting, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: testInvoke, AdmissionID: spec.AdmissionID,
		ObservedBaseSHA: base, HeadSHA: strings.Repeat("c", 40),
		ManifestDigest: digestBytes(manifestBody), RecordedAt: fixedNow,
	})
	if err != nil {
		t.Fatalf("new conflicting export: %v", err)
	}
	if err := exports.RecordExecutionExport(ctx, conflicting, ExecutionReplay{}); err != nil {
		t.Fatalf("record conflicting export: %v", err)
	}
	orphanWithSpec(t, d, phaseRunning, nil, spec)

	if _, err := inspectChecked(t, ctx, d, testInvoke); err != nil {
		t.Fatalf("Inspect that starts recovery: %v", err)
	}
	d.recoveries.Wait()
	if _, err := d.Inspect(ctx, testInvoke); !errors.Is(err, errExportAuthorityConflict) {
		t.Fatalf("Inspect after recovery = %v, want the recovery's authority conflict", err)
	}
	got, err := d.Inspect(ctx, testInvoke)
	d.recoveries.Wait()
	if err != nil || got != (exec.Inspection{Status: exec.StatusRunning}) {
		t.Fatalf("second Inspect after recovery = %+v, %v; want running", got, err)
	}
	if len(exports.outcomes) != 0 {
		t.Fatalf("authority conflict recorded outcomes %#v, want none", exports.outcomes)
	}
}
