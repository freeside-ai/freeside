package daemoncompose

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type fakeCordonLauncher struct {
	mu        sync.Mutex
	launchFn  func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error)
	checkFn   func(context.Context, cordon.CheckRequest) (cordon.CheckResult, error)
	checks    []cordon.CheckRequest
	recover   cordon.RecoveryResult
	export    cordon.ExportResult
	writers   []*runnerio.ACPWriterLaunch
	hold      *cordon.DeviceHold
	holdErr   error
	readFn    func(context.Context, string, int64, int) ([]byte, error)
	reads     int
	callFn    func(context.Context, cordon.AntigravityCallRequest) (cordon.AntigravityAnswer, error)
	calls     []cordon.AntigravityCallRequest
	writeFn   func(context.Context, cordon.AntigravityWriterRequest) (cordon.LaunchResult, error)
	writes    []cordon.AntigravityWriterRequest
	gone      bool
	releaseFn func([]string) error
	startErr  error
	err       error
	requests  []cordon.LaunchRequest
	detached  chan struct{}
	once      sync.Once
}

func newFakeCordonLauncher() *fakeCordonLauncher {
	return &fakeCordonLauncher{detached: make(chan struct{})}
}

func (f *fakeCordonLauncher) Launch(ctx context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	if f.launchFn != nil {
		return f.launchFn(ctx, req)
	}
	return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, f.err
}

func (f *fakeCordonLauncher) Export(_ context.Context, req cordon.ExportRequest) (cordon.ExportResult, error) {
	f.mu.Lock()
	f.writers = append(f.writers, req.Writer)
	f.mu.Unlock()
	return f.export, f.err
}

func (f *fakeCordonLauncher) AntigravityCall(
	ctx context.Context, req cordon.AntigravityCallRequest,
) (cordon.AntigravityAnswer, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.mu.Unlock()
	if f.callFn != nil {
		return f.callFn(ctx, req)
	}
	return cordon.AntigravityAnswer{}, f.err
}

func (f *fakeCordonLauncher) AntigravityWriter(
	ctx context.Context, req cordon.AntigravityWriterRequest,
) (cordon.LaunchResult, error) {
	f.mu.Lock()
	f.writes = append(f.writes, req)
	f.mu.Unlock()
	return f.writeFn(ctx, req)
}

func (f *fakeCordonLauncher) Started(context.Context, string) (bool, error) {
	return !f.gone, cmp.Or(f.startErr, f.err)
}

func (f *fakeCordonLauncher) RequestCancellation(context.Context, string) error { return f.err }

func (f *fakeCordonLauncher) Recover(_ context.Context, req cordon.RecoverRequest) (cordon.RecoveryResult, error) {
	f.mu.Lock()
	f.writers = append(f.writers, req.Export.Writer)
	f.mu.Unlock()
	return f.recover, f.err
}

func (f *fakeCordonLauncher) AuthenticateReleasedExport(
	_ context.Context, _, _ string, writer *runnerio.ACPWriterLaunch,
) error {
	f.mu.Lock()
	f.writers = append(f.writers, writer)
	f.mu.Unlock()
	return f.err
}

func (f *fakeCordonLauncher) ReleaseFinished(_ context.Context, runIDs []string) error {
	if f.releaseFn != nil {
		return f.releaseFn(runIDs)
	}
	return f.err
}

func (f *fakeCordonLauncher) SendMessage(context.Context, string, int64, string, string) error {
	return f.err
}

func (f *fakeCordonLauncher) Leftovers(context.Context) (cordon.Leftovers, error) {
	return cordon.Leftovers{}, f.err
}

func (f *fakeCordonLauncher) ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error) {
	f.mu.Lock()
	f.reads++
	read := f.readFn
	f.mu.Unlock()
	if read == nil {
		return nil, f.err
	}
	return read(ctx, runID, offset, maxBytes)
}

func (f *fakeCordonLauncher) DeviceHold(context.Context, string) (*cordon.DeviceHold, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hold, f.holdErr
}

func (f *fakeCordonLauncher) Check(ctx context.Context, req cordon.CheckRequest) (cordon.CheckResult, error) {
	f.mu.Lock()
	f.checks = append(f.checks, req)
	f.mu.Unlock()
	if f.checkFn != nil {
		return f.checkFn(ctx, req)
	}
	return cordon.CheckResult{EndedBy: cordon.EndedByExited}, f.err
}

func (f *fakeCordonLauncher) RecoverCheck(context.Context, cordon.CheckRecoverRequest) (cordon.CheckResult, error) {
	return cordon.CheckResult{EndedBy: cordon.EndedByLost, ExitCode: -1, Reason: "no supervisor"}, f.err
}

func (f *fakeCordonLauncher) checked() []cordon.CheckRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]cordon.CheckRequest(nil), f.checks...)
}

func (f *fakeCordonLauncher) Detach() { f.once.Do(func() { close(f.detached) }) }

func (f *fakeCordonLauncher) launched() []cordon.LaunchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]cordon.LaunchRequest(nil), f.requests...)
}

const testCordonInvocation = domain.InvocationID("inv-cordon-gate")

func testCordonAdmission() domain.ExecutionAdmission {
	return domain.ExecutionAdmission{
		Backend: string(domain.BackendCordonedHostProcess), OperatingMode: domain.ModeAttendedDev,
		AgentBinding: &domain.AdmissionAgentBinding{
			EnrollmentID: "enrollment-cordon", EnrollmentGeneration: 3,
		},
	}
}

type tokenRead struct {
	enrollment domain.ClientEnrollmentID
	generation int
}

func newTestCordonGate(t *testing.T, backend *fakeCordonLauncher, unattended bool) (*cordonGate, *[]tokenRead) {
	t.Helper()
	var reads []tokenRead
	gate := &cordonGate{
		backend: backend, host: domain.DaemonHostID,
		probe: func(context.Context, domain.RunnerBackendClass) error {
			return errors.New("the class is not declared")
		},
		settle:     func(context.Context, domain.RunnerBackendClass, error) error { return nil },
		deviceHold: func(context.Context, string, *cordon.DeviceHold) error { return nil },
		desktop:    newHostDesktop(nil, domain.DaemonHostID),
		lost:       func(context.Context) (bool, error) { return false, nil },
		admission: func(_ context.Context, id domain.InvocationID) (domain.ExecutionAdmission, error) {
			if id != testCordonInvocation {
				return domain.ExecutionAdmission{}, fmt.Errorf("no admission for %s", id)
			}
			return testCordonAdmission(), nil
		},
		readToken: func(_ context.Context, id domain.ClientEnrollmentID, generation int) (runnerio.SetupToken, error) {
			reads = append(reads, tokenRead{id, generation})
			return runnerio.NewSetupToken([]byte(authAddTestToken))
		},
		inputBlobs: testGateInputBlobs{},
		unattended: unattended,
		scanRoot:   filepath.Join(t.TempDir(), "scan"),
		logger:     slog.New(slog.DiscardHandler),
	}
	return gate, &reads
}

const testGateInstruction = "the operator's host instruction\n"

type testGateInputBlobs struct{}

func (testGateInputBlobs) OpenContext(_ context.Context, digest domain.Digest) (io.ReadCloser, error) {
	for _, body := range []string{"png", "notes"} {
		if digest == domain.Digest(contentaddr.Sum([]byte(body))) {
			return io.NopCloser(strings.NewReader(body)), nil
		}
	}
	return nil, errors.New("no such input file")
}

func testGateLaunch() stage.CordonLaunch {
	return stage.CordonLaunch{
		InvocationID: testCordonInvocation, RunID: "run-cordon-gate",
		Base: domain.BaseRevision{
			Repo: "freeside-ai/candidate", BaseRef: "refs/heads/main", BaseSHA: strings.Repeat("a", 40),
		},
		Prompt: []byte("do the work"), Args: []string{"-p"},
		Instructions: runnerio.VendorInstructions{
			Vendor: domain.AgentVendorClaude, Delivery: domain.VendorInstructionDeliveryAppendFile,
			Present: true, Digest: domain.Digest(contentaddr.Sum([]byte(testGateInstruction))), Body: []byte(testGateInstruction),
		},
		Inputs: []runnerio.InputFile{
			{Name: "task/shot.png", Digest: domain.Digest(contentaddr.Sum([]byte("png"))), SizeBytes: 3},
			{Name: "discussion/2/1.bin", Digest: domain.Digest(contentaddr.Sum([]byte("notes"))), SizeBytes: 5},
		},
		AskUsage: true,
	}
}

func TestCordonGateLaunchUsesTheAdmittedGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		daemon       bool
		admission    domain.OperatingMode
		requireProof bool
	}{
		{"attended", false, domain.ModeAttendedDev, false},
		{"unattended daemon", true, domain.ModeAttendedDev, true},
		{"unattended admission", false, domain.ModeUnattended, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backend := newFakeCordonLauncher()
			gate, reads := newTestCordonGate(t, backend, tc.daemon)
			gate.admission = func(context.Context, domain.InvocationID) (domain.ExecutionAdmission, error) {
				admission := testCordonAdmission()
				admission.OperatingMode = tc.admission
				return admission, nil
			}
			end, err := gate.Launch(context.Background(), testGateLaunch())
			if err != nil || end.EndedBy != stage.CordonEndedByExited || end.ExitCode != 0 {
				t.Fatalf("Launch = %+v, %v; want a clean exit", end, err)
			}
			if want := []tokenRead{{"enrollment-cordon", 3}}; len(*reads) != 1 || (*reads)[0] != want[0] {
				t.Fatalf("token reads = %+v, want %+v", *reads, want)
			}
			requests := backend.launched()
			launch := testGateLaunch()
			if len(requests) != 1 {
				t.Fatalf("launches = %d, want 1", len(requests))
			}
			req := requests[0]
			if req.RunID != launch.RunID || req.Repository != launch.Base.Repo || req.BaseRef != launch.Base.BaseRef ||
				req.BaseSHA != launch.Base.BaseSHA || string(req.Prompt) != string(launch.Prompt) ||
				req.RequireProof != tc.requireProof || req.Class != domain.BackendCordonedHostProcess ||
				!reflect.DeepEqual(req.HostInstructions, launch.Instructions) || !req.AskUsage {
				t.Fatalf("launch request = %+v, want the launch's run, base, prompt, instructions, usage read, and class, proof %v",
					req, tc.requireProof)
			}
			if !slices.Equal(req.Inputs, launch.Inputs) || req.InputBlobs != (testGateInputBlobs{}) {
				t.Fatalf("launch request carries input files %+v from %T, want the launch's from the gate's source", req.Inputs, req.InputBlobs)
			}
			if err := gate.PreJob(context.Background(), testCordonInvocation); (err != nil) != tc.requireProof {
				t.Fatalf("PreJob = %v; it probes exactly when the launch requires the proof", err)
			}
		})
	}
}

func TestCordonGateSettlesAfterAFailedProvenLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		unattended bool
		launchErr  error
		settles    int
	}{
		{"failed proven launch", true, errors.New("the probe refused"), 1},
		{"failed attended launch", false, errors.New("the launch failed"), 0},
		{"attended pin failure", false, &cordon.ConformanceFailure{Check: cordon.CheckAgentCLIPin, Reason: "changed"}, 1},
		{"clean proven launch", true, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backend := newFakeCordonLauncher()
			backend.err = tc.launchErr
			gate, _ := newTestCordonGate(t, backend, tc.unattended)
			settles := 0
			gate.settle = func(_ context.Context, class domain.RunnerBackendClass, failed error) error {
				if !errors.Is(failed, tc.launchErr) {
					t.Errorf("settled after %v, want the launch's error", failed)
				}
				if class != domain.BackendCordonedHostProcess {
					t.Errorf("settled class %s, want the launch's", class)
				}
				settles++
				return nil
			}
			if _, err := gate.Launch(context.Background(), testGateLaunch()); (err != nil) != (tc.launchErr != nil) {
				t.Fatalf("Launch = %v, want the launch's error %v", err, tc.launchErr)
			}
			if settles != tc.settles {
				t.Fatalf("settles = %d, want %d", settles, tc.settles)
			}
		})
	}
}

func TestCordonGateRefusesAnUnboundAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*domain.ExecutionAdmission)
	}{
		{"warded backend", func(a *domain.ExecutionAdmission) { a.Backend = "" }},
		{"no binding", func(a *domain.ExecutionAdmission) { a.AgentBinding = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backend := newFakeCordonLauncher()
			gate, reads := newTestCordonGate(t, backend, true)
			gate.admission = func(context.Context, domain.InvocationID) (domain.ExecutionAdmission, error) {
				admission := testCordonAdmission()
				tc.edit(&admission)
				return admission, nil
			}
			if _, err := gate.Launch(context.Background(), testGateLaunch()); err == nil {
				t.Fatal("Launch accepted an admission that binds no cordoned generation")
			}
			if len(*reads) != 0 || len(backend.launched()) != 0 {
				t.Fatalf("token reads %d, launches %d; want neither", len(*reads), len(backend.launched()))
			}
		})
	}
}

func TestCordonGateLaunchesAClassOnlyWhereItMayRun(t *testing.T) {
	t.Parallel()
	for _, host := range []domain.ExecutionHostID{domain.DaemonHostID, "mini"} {
		for _, class := range domain.AllRunnerBackendClasses {
			want := class == domain.BackendCordonedHostProcess ||
				(class.Uncordoned() && host == "mini")
			t.Run(fmt.Sprintf("%s on %s", class, host), func(t *testing.T) {
				t.Parallel()
				backend := newFakeCordonLauncher()
				gate, reads := newTestCordonGate(t, backend, true)
				gate.host = host
				gate.admission = func(context.Context, domain.InvocationID) (domain.ExecutionAdmission, error) {
					admission := testCordonAdmission()
					admission.Backend = string(class)
					return admission, nil
				}
				_, err := gate.Launch(context.Background(), testGateLaunch())
				if (err == nil) != want || (len(*reads) == 1) != want {
					t.Fatalf("Launch = %v after %d token reads; want launched %v", err, len(*reads), want)
				}
				if launched := backend.launched(); (len(launched) == 1) != want || (want && launched[0].Class != class) {
					t.Fatalf("launched %+v, want %s launched %v", launched, class, want)
				}
			})
		}
	}
}

func TestCordonGateDetachKeepsTheRunAlive(t *testing.T) {
	t.Parallel()
	for _, detachFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("detach first=", detachFirst), func(t *testing.T) {
			t.Parallel()
			backend := newFakeCordonLauncher()
			started := make(chan struct{})
			canceled := make(chan bool, 1)
			backend.launchFn = func(ctx context.Context, _ cordon.LaunchRequest) (cordon.LaunchResult, error) {
				close(started)
				select {
				case <-ctx.Done():
					canceled <- true
					return cordon.LaunchResult{EndedBy: cordon.EndedByCanceled, ExitCode: -1}, nil
				case <-backend.detached:
					canceled <- false
					return cordon.LaunchResult{}, fmt.Errorf("%w: run keeps running", cordon.ErrDetached)
				}
			}
			gate, _ := newTestCordonGate(t, backend, false)
			ctx, cancel := context.WithCancel(context.Background())
			lifetime := cordonDriverLifetime(ctx, gate.Detach)
			sessionCtx, cancelSession := context.WithCancel(lifetime)
			defer cancelSession()
			done := make(chan error, 1)
			go func() {
				_, err := gate.Launch(sessionCtx, testGateLaunch())
				done <- err
			}()
			<-started
			if detachFirst {
				cancel()
			} else {
				defer cancel()
				cancelSession()
			}
			err := <-done
			if got := <-canceled; got == detachFirst {
				t.Fatalf("launch context canceled = %v with detach first %v", got, detachFirst)
			}
			if detachFirst != errors.Is(err, stage.ErrCordonDetached) {
				t.Fatalf("Launch = %v; want detached exactly when shutdown detached", err)
			}
		})
	}
}

func TestCordonGateShutdownDuringTheTokenRead(t *testing.T) {
	t.Parallel()
	backend := newFakeCordonLauncher()
	gate, _ := newTestCordonGate(t, backend, false)
	gate.readToken = func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error) {
		gate.Detach()
		return runnerio.SetupToken{}, context.Canceled
	}
	if _, err := gate.Launch(context.Background(), testGateLaunch()); !errors.Is(err, stage.ErrCordonDetached) {
		t.Fatalf("Launch = %v, want detached", err)
	}
	if len(backend.launched()) != 0 {
		t.Fatal("a detached gate launched a run")
	}
}

func TestCordonDriverLifetimeEndsAfterDetach(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	var lifetime context.Context
	liveAtDetach := make(chan bool, 1)
	lifetime = cordonDriverLifetime(ctx, func() { liveAtDetach <- lifetime.Err() == nil })
	cancel()
	<-lifetime.Done()
	if !<-liveAtDetach {
		t.Fatal("the driver's lifetime ended before the cordon detached")
	}
}

func TestCordonGateFailureEvidence(t *testing.T) {
	t.Parallel()
	credential := "remote: https://ghp_" + strings.Repeat("b", 36) + "@github.com/x/y\n"
	googleAccess := `{"access_token":"ya29.` + strings.Repeat("c", 40) + `"}` + "\n"
	googleRefresh := `{"refresh_token":"1//` + "0" + strings.Repeat("d", 60) + `"}` + "\n"
	for _, tc := range []struct {
		name        string
		transcript  *string
		stderr      string
		end         cordon.EndedBy
		exit        int
		want        string
		unavailable bool
	}{
		{
			"nonzero exit keeps transcript and stderr", ptr("{\"type\":\"result\"}\n"), "boom\n",
			cordon.EndedByExited, 2, "{\"type\":\"result\"}\nboom\n", false,
		},
		{"stall keeps the transcript", ptr("partial\n"), "", cordon.EndedByStalled, -1, "partial\n", false},
		{"no transcript", nil, "boom\n", cordon.EndedByExited, 1, "", true},
		{"a credential withholds it", ptr(credential), "", cordon.EndedByExited, 1, "", true},
		{"a Google access token withholds it", ptr(googleAccess), "", cordon.EndedByExited, 1, "", true},
		{"a Google refresh token withholds it", ptr(googleRefresh), "", cordon.EndedByExited, 1, "", true},
		{"invalid UTF-8", ptr("\xff\xfe"), "", cordon.EndedByExited, 1, "", true},
		{
			"transcript and stderr past the bound together", ptr(strings.Repeat("a", runnerio.MaxFailureTranscriptBytes)), "boom\n",
			cordon.EndedByExited, 1, "", true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			transcript, stderr := filepath.Join(dir, "transcript"), filepath.Join(dir, "stderr")
			if tc.transcript != nil {
				writeFixture(t, transcript, *tc.transcript)
			}
			writeFixture(t, stderr, tc.stderr)
			backend := newFakeCordonLauncher()
			backend.launchFn = func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
				return cordon.LaunchResult{
					EndedBy: tc.end, ExitCode: tc.exit, TranscriptPath: transcript, StderrPath: stderr,
				}, nil
			}
			gate, _ := newTestCordonGate(t, backend, false)
			end, err := gate.Launch(context.Background(), testGateLaunch())
			if err != nil || end.Failure == nil {
				t.Fatalf("Launch = %+v, %v; want failure evidence", end, err)
			}
			if tc.unavailable {
				if !end.Failure.Unavailable || len(end.Failure.Body) != 0 || end.Failure.Digest != "" {
					t.Fatalf("evidence = %+v, want unavailable", end.Failure)
				}
				return
			}
			if string(end.Failure.Body) != tc.want || end.Failure.Digest != contentaddr.Sum([]byte(tc.want)) {
				t.Fatalf("evidence = %q (%s), want %q", end.Failure.Body, end.Failure.Digest, tc.want)
			}
		})
	}
}

func TestCordonGateRecoverReadsAFailedRunsEvidence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	transcript := filepath.Join(dir, "transcript")
	writeFixture(t, transcript, "last words\n")
	backend := newFakeCordonLauncher()
	backend.recover = cordon.RecoveryResult{
		Outcome: cordon.RecoveryFailed, EndedBy: cordon.EndedByExited, ExitCode: 4,
		TranscriptPath: transcript, StderrPath: filepath.Join(dir, "absent"),
	}
	gate, _ := newTestCordonGate(t, backend, false)
	got, err := gate.Recover(context.Background(), stage.CordonExportRequest{RunID: "run-cordon-gate"})
	if err != nil || got.Outcome != stage.CordonRecoveryFailed || got.End.ExitCode != 4 ||
		got.End.Failure == nil || string(got.End.Failure.Body) != "last words\n" {
		t.Fatalf("Recover = %+v, %v; want a failed end with its transcript", got, err)
	}
}

func TestCordonPortError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		is      error
		refusal bool
	}{
		{"detached", fmt.Errorf("%w: run", cordon.ErrDetached), stage.ErrCordonDetached, false},
		{"end unproven", &cordon.BlockedError{RunID: "r", Err: cordon.ErrRunEndUnproven}, stage.ErrCordonEndUnproven, false},
		{"no run", fmt.Errorf("%w: r", cordon.ErrNoRun), stage.ErrCordonNoRun, false},
		{"scan", &cordon.ScanRefusalError{Reason: "github_token in candidate.txt"}, runnerio.ErrOutputScanRefused, true},
		{"worktree replaced", cordon.ErrWorktreeReplaced, cordon.ErrWorktreeReplaced, true},
		{"not exportable", fmt.Errorf("%w: r stalled", cordon.ErrNotExportable), cordon.ErrNotExportable, true},
		{"writer unproven", fmt.Errorf("%w: signed out", runnerio.ErrACPWriterUnproven), runnerio.ErrACPWriterUnproven, true},
		{"canceled", fmt.Errorf("%w: %w: r", cordon.ErrCanceled, cordon.ErrNotExportable), stage.ErrCordonCanceled, false},
		{"already exported", cordon.ErrAlreadyExported, cordon.ErrAlreadyExported, false},
		{"run ended", fmt.Errorf("%w: r", cordon.ErrRunEnded), stage.ErrCordonRunEnded, false},
		{"input closed", fmt.Errorf("%w: r", cordon.ErrInputClosed), stage.ErrCordonInputClosed, false},
		{"not streamed", fmt.Errorf("%w: r", cordon.ErrNotStreamed), stage.ErrCordonNotStreamed, false},
		{"not taken", fmt.Errorf("%w: r", cordon.ErrNotTaken), stage.ErrCordonNotTaken, false},
		{"not started", fmt.Errorf("%w: r", cordon.ErrNotStarted), stage.ErrCordonNotStarted, false},
		{"host export refused", fmt.Errorf("%w: too many entries", cordonhost.ErrExportRefused), cordonhost.ErrExportRefused, true},
		{"host export cut", fmt.Errorf("%w: the export ended mid-chunk", cordonhost.ErrProtocol), cordonhost.ErrProtocol, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := cordonPortError(tc.err)
			var refusal *stage.CordonExportRefusal
			if !errors.Is(err, tc.is) || errors.As(err, &refusal) != tc.refusal {
				t.Fatalf("cordonPortError(%v) = %v; want %v, refusal %v", tc.err, err, tc.is, tc.refusal)
			}
		})
	}
	backend := newFakeCordonLauncher()
	backend.err = fmt.Errorf("%w: dir", cordon.ErrExportUnauthenticated)
	gate, _ := newTestCordonGate(t, backend, false)
	if err := gate.AuthenticateReleasedExport(context.Background(), "r", "/x", nil); !errors.Is(err, stage.ErrUnsupportedStart) {
		t.Fatalf("AuthenticateReleasedExport = %v, want a refusal that never retries", err)
	}
}

func TestCordonGateReadLiveTranscript(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend := newFakeCordonLauncher()
	backend.readFn = func(_ context.Context, runID string, offset int64, maxBytes int) ([]byte, error) {
		if runID == "run-gone" {
			return nil, fmt.Errorf("%w: %s", cordon.ErrNoRun, runID)
		}
		return []byte(fmt.Sprintf("%s@%d+%d\n", runID, offset, maxBytes)), nil
	}
	gate, _ := newTestCordonGate(t, backend, false)
	if got, err := gate.ReadLiveTranscript(ctx, "run", 8, 64); err != nil || string(got) != "run@8+64\n" {
		t.Fatalf("ReadLiveTranscript = %q, %v", got, err)
	}
	if _, err := gate.ReadLiveTranscript(ctx, "run-gone", 0, 64); !errors.Is(err, stage.ErrCordonNoRun) {
		t.Fatalf("a run with no directory = %v, want ErrCordonNoRun", err)
	}

	for _, tc := range []struct {
		name string
		lost bool
		err  error
		want error
	}{
		{"lost", true, nil, stage.ErrCordonHostLost},
		{"unread", false, errors.New("database is locked"), stage.ErrCordonDetached},
	} {
		lostBackend := newFakeCordonLauncher()
		lostGate, _ := newTestCordonGate(t, lostBackend, false)
		lostGate.host = "h0123456789abcdef"
		lostGate.lost = func(context.Context) (bool, error) { return tc.lost, tc.err }
		if _, err := lostGate.ReadLiveTranscript(ctx, "run", 0, 64); !errors.Is(err, tc.want) {
			t.Errorf("%s: ReadLiveTranscript = %v, want %v", tc.name, err, tc.want)
		}
		if lostBackend.reads != 0 {
			t.Errorf("%s: the host got %d reads", tc.name, lostBackend.reads)
		}
	}

	silent := newFakeCordonLauncher()
	silent.readFn = func(ctx context.Context, _ string, _ int64, _ int) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	silentGate, _ := newTestCordonGate(t, silent, false)
	silentGate.host = "h0123456789abcdef"
	synctest.Test(t, func(t *testing.T) {
		if _, err := silentGate.ReadLiveTranscript(t.Context(), "run", 0, 64); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a host that never answers = %v, want the read's deadline", err)
		}
	})
}

func ptr(s string) *string { return &s }

func writeFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCordonGateRefusesEveryLaunchAndRecoverAfterDetach(t *testing.T) {
	t.Parallel()
	backend := newFakeCordonLauncher()
	backend.err = errors.New("the backend was asked")
	read := false
	backend.readFn = func(context.Context, string, int64, int) ([]byte, error) {
		read = true
		return []byte("live"), nil
	}
	gate, reads := newTestCordonGate(t, backend, false)
	if err := gate.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-backend.detached:
	default:
		t.Fatal("Close didn't detach the backend")
	}
	if _, err := gate.Launch(t.Context(), testGateLaunch()); !errors.Is(err, stage.ErrCordonDetached) {
		t.Fatalf("Launch after detach = %v, want detached", err)
	}
	if len(backend.launched()) != 0 || len(*reads) != 0 {
		t.Fatalf("a detached gate launched %d runs after %d token reads", len(backend.launched()), len(*reads))
	}
	if _, err := gate.Recover(t.Context(), stage.CordonExportRequest{RunID: "run-cordon-gate"}); !errors.Is(err, stage.ErrCordonDetached) {
		t.Fatalf("Recover after detach = %v, want detached", err)
	}
	if err := gate.SendMessage(t.Context(), "run-cordon-gate", 1, "command", "text"); !errors.Is(err, backend.err) {
		t.Fatalf("SendMessage after detach = %v, want it sent to the backend", err)
	}
	if data, err := gate.ReadLiveTranscript(t.Context(), "run-cordon-gate", 0, 16); err != nil || !read || string(data) != "live" {
		t.Fatalf("ReadLiveTranscript after detach = %q, %v; want it read from the backend", data, err)
	}
}

func TestCordonGateReturnsTheLaunchsErrorWhenSettleFails(t *testing.T) {
	t.Parallel()
	backend := newFakeCordonLauncher()
	backend.err = errors.New("the probe refused")
	gate, _ := newTestCordonGate(t, backend, true)
	settleErr := errors.New("the condition couldn't be written")
	gate.settle = func(context.Context, domain.RunnerBackendClass, error) error { return settleErr }
	_, err := gate.Launch(t.Context(), testGateLaunch())
	if !errors.Is(err, backend.err) || errors.Is(err, settleErr) {
		t.Fatalf("Launch = %v, want the launch's own error", err)
	}
}

type cordonGateSilentStart struct{ *fakeCordonLauncher }

func (cordonGateSilentStart) Started(ctx context.Context, _ string) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

func TestCordonGateStartedGivesUpOnAHostThatNeverAnswers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate, _ := newTestCordonGate(t, newFakeCordonLauncher(), false)
		gate.backend = cordonGateSilentStart{newFakeCordonLauncher()}
		began := time.Now()
		_, err := gate.Started(t.Context(), "run-cordon-gate")
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != hostHelloTimeout {
			t.Fatalf("Started = %v after %s, want it given up after %s", err, time.Since(began), hostHelloTimeout)
		}
	})
}

func TestCordonGateReadBoundedRefusesALinkAndAnOversizedFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	small := filepath.Join(dir, "small")
	writeFixture(t, small, "kept\n")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(small, link); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(dir, "large")
	writeFixture(t, large, strings.Repeat("a", runnerio.MaxFailureTranscriptBytes+1))
	for name, path := range map[string]string{
		"a link": link, "a file past the bound": large, "a directory": dir, "an absent file": filepath.Join(dir, "absent"),
	} {
		if body, ok, err := readBounded(path); ok || err != nil {
			t.Errorf("readBounded of %s = %q, %t, %v; want it unavailable", name, body, ok, err)
		}
	}
	if body, ok, err := readBounded(small); !ok || err != nil || string(body) != "kept\n" {
		t.Fatalf("readBounded of a small file = %q, %t, %v", body, ok, err)
	}
}
