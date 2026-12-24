package stage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type cordonProvider struct {
	testProvider
	mutate func(*CordonLaunch, *CordonExportRequest)
}

func (p cordonProvider) CordonLaunch(
	_ context.Context, in ProviderHandoffInput,
) (CordonLaunch, CordonExportRequest, error) {
	launch := CordonLaunch{
		InvocationID: in.InvocationID, RunID: in.RunID, Base: in.Spec.Base,
		Prompt: []byte(in.Prompt), Args: []string{"-p"}, Instructions: in.Instructions, Inputs: InputFilesFor(in.Spec),
	}
	req := CordonExportRequest{RunID: in.RunID, Transcript: export.EvidenceSource{
		Label: "agent-transcript", MediaType: "application/jsonl",
		Path: export.EvidenceWorkspaceDir + "/agent-transcript.jsonl", HeadBinding: export.EvidenceHeadIndependent,
		SensitivityClass: export.EvidenceSensitivitySensitive, ProducerInvocationID: string(in.InvocationID),
	}}
	if p.mutate != nil {
		p.mutate(&launch, &req)
	}
	return launch, req, nil
}

type fakeCordon struct {
	mu         sync.Mutex
	runsRoot   string
	launchFn   func(context.Context, CordonLaunch) (CordonEnd, error)
	exportFn   func(CordonExportRequest) (CordonExport, error)
	cancelErr  error
	startedFn  func(string) (bool, error)
	recoverFn  func(CordonExportRequest) (CordonRecovery, error)
	authFn     func(runID, dir string, writer *runnerio.ACPWriterLaunch) error
	sendFn     func(runID string, ordinal int64, commandID, text string) error
	liveReadFn func(runID string, offset int64, maxBytes int) ([]byte, error)
	preJobErr  error
	launches   []CordonLaunch
	cancels    []string
	releases   []string
	calls      int
}

func (c *fakeCordon) called() {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
}

func (c *fakeCordon) PreJob(context.Context, domain.InvocationID) error {
	c.called()
	return c.preJobErr
}

func (c *fakeCordon) Launch(ctx context.Context, launch CordonLaunch) (CordonEnd, error) {
	c.called()
	c.mu.Lock()
	c.launches = append(c.launches, launch)
	c.mu.Unlock()
	if c.launchFn == nil {
		return CordonEnd{EndedBy: CordonEndedByExited}, nil
	}
	return c.launchFn(ctx, launch)
}

func (c *fakeCordon) Export(_ context.Context, req CordonExportRequest) (CordonExport, error) {
	c.called()
	if c.exportFn == nil {
		return CordonExport{}, errors.New("no export scripted")
	}
	return c.exportFn(req)
}

func (c *fakeCordon) Started(_ context.Context, runID string) (bool, error) {
	c.called()
	if c.startedFn == nil {
		return true, nil
	}
	return c.startedFn(runID)
}

func (c *fakeCordon) RequestCancellation(_ context.Context, runID string) error {
	c.called()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancels = append(c.cancels, runID)
	return c.cancelErr
}

func (c *fakeCordon) Recover(_ context.Context, req CordonExportRequest) (CordonRecovery, error) {
	c.called()
	if c.recoverFn == nil {
		return CordonRecovery{}, errors.New("no recovery scripted")
	}
	return c.recoverFn(req)
}

func (c *fakeCordon) AuthenticateReleasedExport(
	_ context.Context, runID, dir string, writer *runnerio.ACPWriterLaunch,
) error {
	c.called()
	if c.authFn != nil {
		return c.authFn(runID, dir, writer)
	}
	c.mu.Lock()
	released := slices.Contains(c.releases, runID)
	c.mu.Unlock()
	if _, err := os.Lstat(filepath.Join(dir, export.ManifestFilename)); released || err != nil {
		return fmt.Errorf("%w: no export record or manifest for %s", ErrUnsupportedStart, runID)
	}
	return nil
}

func (c *fakeCordon) SendMessage(_ context.Context, runID string, ordinal int64, commandID, text string) error {
	c.called()
	if c.sendFn == nil {
		return errors.New("no send scripted")
	}
	return c.sendFn(runID, ordinal, commandID, text)
}

func (c *fakeCordon) ReadLiveTranscript(_ context.Context, runID string, offset int64, maxBytes int) ([]byte, error) {
	c.called()
	if c.liveReadFn == nil {
		return nil, nil
	}
	return c.liveReadFn(runID, offset, maxBytes)
}

func (c *fakeCordon) ReleaseFinished(_ context.Context, runIDs []string) {
	c.called()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releases = append(c.releases, runIDs...)
	for _, runID := range runIDs {
		_ = os.RemoveAll(filepath.Join(c.runsRoot, runID))
	}
}

func (c *fakeCordon) snapshot() (launches []CordonLaunch, cancels, releases []string, calls int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.launches), slices.Clone(c.cancels), slices.Clone(c.releases), c.calls
}

func newCordonDriver(t *testing.T, cordon *fakeCordon, gate *stubGate, exports *stubExports) (*Driver, string) {
	t.Helper()
	root := t.TempDir()
	cordon.runsRoot = filepath.Join(root, "runs")
	d, err := New(Config{
		ErrorPrefix: "test driver", DisplayName: "Test",
		Provider:        cordonProvider{testProvider: testProvider{volumes: stubVolumes{volume: testAuthVol}}},
		CredentialMount: testCredentialMountPolicy,
		Lifetime:        context.Background(),
		Dir:             filepath.Join(root, "driver"), SeedRoot: filepath.Join(root, "seeds"),
		ExportRoot: filepath.Clean(os.TempDir()),
		Gate:       gate, Seeder: stubSeeder{}, Exports: exports,
		Cordons:        map[domain.ExecutionHostID]CordonGate{domain.DaemonHostID: cordon},
		CordonRunsRoot: cordon.runsRoot,
		ImportStarts:   exports, LaunchPrompts: exports, Outcomes: exports,
		Authority: stubAuthority{},
		Artifacts: newStubArtifacts(),
		Now:       func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	repo, base := emptyBaseRepo(t)
	d.seeder = recoveryGitSeeder{repo: repo}
	return d, base
}

func cordonSpec(base string) exec.StartSpec {
	spec := testStartSpec()
	spec.BackendClass = domain.BackendCordonedHostProcess
	spec.EgressProfile = domain.EgressHostOpen
	spec.ExecutionHostID = domain.DaemonHostID
	spec.Base.BaseSHA = base
	return spec
}

func cordonExport(t *testing.T, runsRoot, runID, base string) CordonExport {
	t.Helper()
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("candidate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(runsRoot, runID, "export")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	manifest, err := export.Export(os.DirFS(workspace), dir, export.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return CordonExport{Dir: dir, Manifest: manifest, BaseSHA: base}
}

func startCordoned(t *testing.T, d *Driver, spec exec.StartSpec) error {
	t.Helper()
	inputs := stageInputs(t, &spec)
	return d.StartWithInputs(context.Background(), testInvoke, spec,
		func(context.Context) (exec.StageInputs, error) { return inputs, nil })
}

func awaitPipeline(t *testing.T, d *Driver) {
	t.Helper()
	d.mu.Lock()
	sess := d.running[testInvoke]
	d.mu.Unlock()
	if sess != nil {
		<-sess.done
	}
}

func TestCordonedStartRecordsNoPreparation(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	d.prepare = []string{"/usr/local/bin/freeside-project-prepare"}
	runID := testRunIDFor(testInvoke)
	cordon.exportFn = func(CordonExportRequest) (CordonExport, error) {
		return cordonExport(t, cordon.runsRoot, runID, base), nil
	}
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatalf("cordoned start with a composed preparation: %v", err)
	}
	awaitPipeline(t, d)
	in, err := d.loadIntent(context.Background(), testInvoke)
	if err != nil || len(in.Preparation) != 0 {
		t.Fatalf("intent preparation = %v, %v; want none", in.Preparation, err)
	}
}

func TestCordonedStartLaunchesExportsAndImports(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cordon := &fakeCordon{}
	gate := &stubGate{}
	exports := newStubExports()
	d, base := newCordonDriver(t, cordon, gate, exports)
	runID := testRunIDFor(testInvoke)
	cordon.exportFn = func(req CordonExportRequest) (CordonExport, error) {
		if req.RunID != runID {
			t.Errorf("export run = %q, want %q", req.RunID, runID)
		}
		return cordonExport(t, cordon.runsRoot, runID, base), nil
	}
	spec := cordonSpec(base)
	if err := startCordoned(t, d, spec); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, d)
	result, err := d.Collect(ctx, testInvoke)
	if err != nil || result.Status != exec.StatusCompleted {
		t.Fatalf("Collect = %+v, %v; want completed", result, err)
	}
	if _, ok := exports.records[testInvoke]; !ok {
		t.Fatal("no execution export was recorded")
	}
	launches, _, releases, _ := cordon.snapshot()
	in, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatal(err)
	}
	if len(launches) != 1 || string(launches[0].Prompt) != in.Prompt || launches[0].Base != spec.Base {
		t.Fatalf("launches = %+v, want one with the intent's prompt and base", launches)
	}
	if !slices.Contains(releases, runID) {
		t.Fatalf("cordon releases = %v, want %s once terminal", releases, runID)
	}
	if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCompleted {
		t.Fatalf("Collect after release = %+v, %v; want completed", result, err)
	}
	d.cordons = nil
	if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCompleted {
		t.Fatalf("Collect with no cordon = %+v, %v; want completed", result, err)
	}
	if len(gate.specs) != 0 || slices.Contains(gate.released(), runID) {
		t.Fatalf("a cordoned run reached the ward: specs %d, releases %v", len(gate.specs), gate.released())
	}
	if _, found, err := d.LiveTranscript(ctx, testInvoke, 0); err != nil || found {
		t.Fatalf("LiveTranscript = found %v, %v; the live view outlived the launch", found, err)
	}
}

func TestCordonedWriterEndsThatDontExport(t *testing.T) {
	t.Parallel()
	body := []byte("the agent's last words\n")
	evidence := &runnerio.FailureEvidence{Body: body, Digest: contentaddr.Sum(body)}
	for _, tc := range []struct {
		name      string
		end       CordonEnd
		exportErr error
		status    exec.Status
		summary   string
	}{
		{
			"nonzero",
			CordonEnd{EndedBy: CordonEndedByExited, ExitCode: 3, Failure: evidence},
			nil,
			exec.StatusFailed, "exited with status 3",
		},
		{
			"stalled",
			CordonEnd{EndedBy: CordonEndedByStalled, ExitCode: -1, Failure: evidence},
			nil,
			exec.StatusFailed, "stalled",
		},
		{"canceled", CordonEnd{EndedBy: CordonEndedByCanceled, ExitCode: -1}, nil, exec.StatusCanceled, "canceled"},
		{
			"canceled after a clean exit",
			CordonEnd{EndedBy: CordonEndedByExited},
			fmt.Errorf("%w: run", ErrCordonCanceled), exec.StatusCanceled, "canceled",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			cordon := &fakeCordon{
				launchFn: func(context.Context, CordonLaunch) (CordonEnd, error) {
					return tc.end, nil
				},
				exportFn: func(CordonExportRequest) (CordonExport, error) {
					return CordonExport{}, tc.exportErr
				},
			}
			d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
			if err := startCordoned(t, d, cordonSpec(base)); err != nil {
				t.Fatal(err)
			}
			awaitPipeline(t, d)
			result, err := d.Collect(ctx, testInvoke)
			if err != nil || result.Status != tc.status || !strings.Contains(result.Summary, tc.summary) {
				t.Fatalf("Collect = %+v, %v; want %s naming %q", result, err, tc.status, tc.summary)
			}
			if tc.end.Failure == nil {
				return
			}
			if !slices.Equal(result.Artifacts, []domain.Digest{domain.Digest(evidence.Digest)}) {
				t.Fatalf("artifacts = %v, want the failure transcript", result.Artifacts)
			}
			claims, _, err := d.artifacts.LookupClaims(ctx, testInvoke)
			if err != nil || len(claims) != 1 || claims[0].Provenance.SensitivityClass != domain.SensitivitySensitive {
				t.Fatalf("claims = %+v, %v; want one sensitive transcript claim", claims, err)
			}
		})
	}
}

func TestCordonedDetachLeavesTheIntentRunning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	launched := make(chan struct{})
	cordon := &fakeCordon{launchFn: func(ctx context.Context, _ CordonLaunch) (CordonEnd, error) {
		close(launched)
		<-ctx.Done()
		return CordonEnd{}, ErrCordonDetached
	}}
	exports := newStubExports()
	d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	<-launched
	if err := d.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	in, err := d.loadIntent(ctx, testInvoke)
	if err != nil || in.Phase != phaseRunning {
		t.Fatalf("intent = %q, %v; want running", in.Phase, err)
	}
	if len(exports.outcomes) != 0 {
		t.Fatalf("outcomes = %v, want none", exports.outcomes)
	}
	if _, cancels, _, _ := cordon.snapshot(); len(cancels) != 0 {
		t.Fatalf("Close requested cordon cancellation of %v", cancels)
	}
}

func TestCordonedLaunchErrors(t *testing.T) {
	t.Parallel()
	unreachable := errors.New("connect to the launcher: no such file or directory")
	for _, tc := range []struct {
		name       string
		launchErr  error
		started    bool
		startedErr error
		phase      phase
	}{
		{"unstarted", nil, false, nil, phaseCommitted},
		{"started", nil, true, nil, phaseRunning},
		{"host unreachable", unreachable, false, unreachable, phaseRunning},
		{"forward dropped", fmt.Errorf("%w: connection closed mid-launch", ErrCordonDetached), false, nil, phaseRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			launchErr := cmp.Or(tc.launchErr, error(errors.New("seed /agent/chosen/path failed")))
			cordon := &fakeCordon{
				launchFn: func(context.Context, CordonLaunch) (CordonEnd, error) {
					return CordonEnd{}, launchErr
				},
				startedFn: func(string) (bool, error) { return tc.started, tc.startedErr },
			}
			exports := newStubExports()
			d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
			if err := startCordoned(t, d, cordonSpec(base)); err != nil {
				t.Fatal(err)
			}
			awaitPipeline(t, d)
			in, err := d.loadIntent(ctx, testInvoke)
			if err != nil || in.Phase != tc.phase {
				t.Fatalf("intent = %q, %v; want %q", in.Phase, err, tc.phase)
			}
			if tc.phase != phaseCommitted {
				if len(exports.outcomes) != 0 {
					t.Fatalf("outcomes = %v, want none while recovery owns the run", exports.outcomes)
				}
				return
			}
			if in.Result.Status != exec.StatusFailed || strings.Contains(in.Result.Summary, "/agent/chosen/path") {
				t.Fatalf("result = %+v; want failed with a screened summary", in.Result)
			}
		})
	}
}

func TestCordonedRecovery(t *testing.T) {
	t.Parallel()
	body := []byte("diagnostics\n")
	for _, tc := range []struct {
		name    string
		outcome CordonRecoveryOutcome
		end     CordonEnd
		status  domain.ExecutionOutcomeStatus
		err     error
	}{
		{"exported", CordonRecoveryExported, CordonEnd{EndedBy: CordonEndedByExited}, "", nil},
		{"failed", CordonRecoveryFailed, CordonEnd{
			EndedBy: CordonEndedByExited, ExitCode: 2,
			Failure: &runnerio.FailureEvidence{Body: body, Digest: contentaddr.Sum(body)},
		}, domain.ExecutionOutcomeFailed, nil},
		{
			"canceled", CordonRecoveryCanceled,
			CordonEnd{EndedBy: CordonEndedByCanceled, ExitCode: -1},
			domain.ExecutionOutcomeCanceled, nil,
		},
		{"lost", CordonRecoveryLost, CordonEnd{EndedBy: CordonEndedByLost, ExitCode: -1}, domain.ExecutionOutcomeLost, nil},
		{
			"canceled before the export", "",
			CordonEnd{},
			domain.ExecutionOutcomeCanceled,
			fmt.Errorf("%w: run", ErrCordonCanceled),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			cordon := &fakeCordon{}
			exports := newStubExports()
			d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
			runID := testRunIDFor(testInvoke)
			var recovered atomic.Bool
			cordon.recoverFn = func(req CordonExportRequest) (CordonRecovery, error) {
				recovered.Store(true)
				if tc.err != nil {
					return CordonRecovery{}, tc.err
				}
				rec := CordonRecovery{Outcome: tc.outcome, End: tc.end, Reason: "no supervisor recorded its end"}
				if tc.outcome == CordonRecoveryExported {
					rec.Export = cordonExport(t, cordon.runsRoot, req.RunID, base)
				}
				return rec, nil
			}
			orphanWithSpec(t, d, phaseRunning, nil, cordonSpec(base))
			if err := reconcileHeld(t, ctx, d); !errors.Is(err, ErrRecoveryRetryable) || recovered.Load() {
				t.Fatalf("Reconcile held %v, recovered %v; want a retryable hold and no Recover", err, recovered.Load())
			}
			if _, err := inspectRecovered(t, ctx, d, testInvoke); err != nil {
				t.Fatalf("Inspect: %v", err)
			}
			if tc.status == "" {
				if _, ok := exports.records[testInvoke]; !ok {
					t.Fatal("the recovered export was not recorded")
				}
			} else if got, ok := exports.outcomes[testInvoke]; !ok || got.Status != tc.status {
				t.Fatalf("outcome = %+v (recorded %v), want %s", got, ok, tc.status)
			}
			if _, _, releases, _ := cordon.snapshot(); !slices.Contains(releases, runID) {
				t.Fatalf("cordon releases before a restart = %v, want %s", releases, runID)
			}
			reconcileClean(t, ctx, d)
			reconcileClean(t, ctx, d)
		})
	}
}

func TestCordonedUnstartedRunReturnsToSeeding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cordon := &fakeCordon{
		startedFn: func(string) (bool, error) { return false, nil },
		launchFn: func(context.Context, CordonLaunch) (CordonEnd, error) {
			return CordonEnd{EndedBy: CordonEndedByCanceled, ExitCode: -1}, nil
		},
	}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	orphanWithSpec(t, d, phaseRunning, nil, cordonSpec(base))
	if err := reconcileHeld(t, ctx, d); !errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("Reconcile held %v, want a retryable hold", err)
	}
	if _, err := inspectRecovered(t, ctx, d, testInvoke); err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	awaitPipeline(t, d)
	if launches, _, _, _ := cordon.snapshot(); len(launches) != 1 {
		t.Fatalf("launches = %d, want the resumed launch", len(launches))
	}
}

func TestCordonedCancelGoesThroughThePort(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	launched := make(chan struct{})
	cordon := &fakeCordon{}
	cordon.launchFn = func(ctx context.Context, _ CordonLaunch) (CordonEnd, error) {
		close(launched)
		<-ctx.Done()
		return CordonEnd{EndedBy: CordonEndedByCanceled, ExitCode: -1}, nil
	}
	gate := &stubGate{cancelFn: func(string) error {
		t.Error("a cordoned cancellation reached the ward")
		return nil
	}}
	d, base := newCordonDriver(t, cordon, gate, newStubExports())
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	<-launched
	if err := d.CancelAndConfirm(ctx, testInvoke); err != nil {
		t.Fatalf("CancelAndConfirm: %v", err)
	}
	if _, cancels, _, _ := cordon.snapshot(); !slices.Equal(cancels, []string{testRunIDFor(testInvoke)}) {
		t.Fatalf("cordon cancellations = %v", cancels)
	}
	if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCanceled {
		t.Fatalf("Collect = %+v, %v; want canceled", result, err)
	}
}

func detachingCordon(launched chan<- struct{}) *fakeCordon {
	return &fakeCordon{launchFn: func(ctx context.Context, _ CordonLaunch) (CordonEnd, error) {
		close(launched)
		<-ctx.Done()
		return CordonEnd{}, ErrCordonDetached
	}}
}

func refusingWardGate(t *testing.T) *stubGate {
	return &stubGate{
		cancelFn: func(string) error { return errors.New("ward has no such run") },
		quiescentFn: func(string) error {
			return errors.New("ward has no such run")
		},
		handoffStarted: func(string) (bool, error) {
			t.Error("a cordoned run asked ward whether its handoff started")
			return false, nil
		},
	}
}

func TestCloseAsksWardNothingForACordonedRun(t *testing.T) {
	t.Parallel()
	launched := make(chan struct{})
	cordon := detachingCordon(launched)
	d, base := newCordonDriver(t, cordon, refusingWardGate(t), newStubExports())
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	<-launched
	if err := d.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestCancelOfALiveCordonedRunKeepsThePipelinesDisposition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	launched := make(chan struct{})
	cordon := detachingCordon(launched)
	exports := newStubExports()
	d, base := newCordonDriver(t, cordon, refusingWardGate(t), exports)
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	<-launched
	if err := d.Cancel(ctx, testInvoke); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	in, err := d.loadIntent(ctx, testInvoke)
	if err != nil || in.Phase != phaseRunning || len(exports.outcomes) != 0 {
		t.Fatalf("intent = %q, %v, outcomes %v; want the pipeline's running phase", in.Phase, err, exports.outcomes)
	}
}

func TestCancelAndConfirmOfACordonedRunAsksWardNoQuiescence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	launched := make(chan struct{})
	cordon := &fakeCordon{launchFn: func(ctx context.Context, _ CordonLaunch) (CordonEnd, error) {
		close(launched)
		<-ctx.Done()
		return CordonEnd{EndedBy: CordonEndedByCanceled, ExitCode: -1}, nil
	}}
	gate := refusingWardGate(t)
	gate.cancelFn = func(string) error {
		t.Error("a cordoned cancellation reached the ward")
		return nil
	}
	d, base := newCordonDriver(t, cordon, gate, newStubExports())
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	<-launched
	if err := d.CancelAndConfirm(ctx, testInvoke); err != nil {
		t.Fatalf("CancelAndConfirm: %v", err)
	}
}

func TestCancelAndConfirmSettlesACordonedRunItsPipelineDetachedFrom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	launched := make(chan struct{})
	cordon := detachingCordon(launched)
	cordon.recoverFn = func(CordonExportRequest) (CordonRecovery, error) {
		return CordonRecovery{Outcome: CordonRecoveryCanceled}, nil
	}
	d, base := newCordonDriver(t, cordon, refusingWardGate(t), newStubExports())
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	<-launched
	if err := d.CancelAndConfirm(ctx, testInvoke); err != nil {
		t.Fatalf("CancelAndConfirm: %v", err)
	}
	if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCanceled {
		t.Fatalf("Collect = %+v, %v; want canceled", result, err)
	}
}

func TestCancelOfARecoveredCordonedRunReleasesIt(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{recoverFn: func(CordonExportRequest) (CordonRecovery, error) {
		return CordonRecovery{Outcome: CordonRecoveryCanceled}, nil
	}}
	d, base := newCordonDriver(t, cordon, refusingWardGate(t), newStubExports())
	orphanWithSpec(t, d, phaseRunning, nil, cordonSpec(base))
	if err := d.Cancel(t.Context(), testInvoke); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if _, _, releases, _ := cordon.snapshot(); !slices.Equal(releases, []string{testRunIDFor(testInvoke)}) {
		t.Fatalf("cordon releases = %v, want the canceled run once", releases)
	}
}

func TestCancelOfARunItsHostIsStillPreparingIsRetriedUntilItReachesTheRun(t *testing.T) {
	t.Parallel()
	preparing := true
	cordon := &fakeCordon{
		cancelErr: ErrCordonNoRun,
		startedFn: func(string) (bool, error) {
			if preparing {
				return false, ErrCordonEndUnproven
			}
			return true, nil
		},
		recoverFn: func(CordonExportRequest) (CordonRecovery, error) {
			return CordonRecovery{Outcome: CordonRecoveryCanceled}, nil
		},
	}
	d, base := newCordonDriver(t, cordon, refusingWardGate(t), newStubExports())
	orphanWithSpec(t, d, phaseRunning, nil, cordonSpec(base))
	if err := d.CancelAndConfirm(t.Context(), testInvoke); !errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("CancelAndConfirm of a run still preparing = %v, want a retryable error", err)
	}
	preparing, cordon.cancelErr = false, nil
	if err := d.CancelAndConfirm(t.Context(), testInvoke); err != nil {
		t.Fatalf("CancelAndConfirm once it runs: %v", err)
	}
	if result, err := d.Collect(t.Context(), testInvoke); err != nil || result.Status != exec.StatusCanceled {
		t.Fatalf("Collect = %+v, %v; want canceled", result, err)
	}
}

func TestCordonedSendMessageGoesThroughThePort(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		phase   phase
		portErr error
		want    error
		reached bool
	}{
		{"running", phaseRunning, nil, nil, true},
		{"refused by the run", phaseRunning, ErrCordonInputClosed, ErrCordonInputClosed, true},
		{"seeding", phaseSeeding, nil, ErrCordonNotStarted, false},
		{"running before its launch claims a directory", phaseRunning, ErrCordonNoRun, ErrCordonNotStarted, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sent []string
			cordon := &fakeCordon{sendFn: func(runID string, ordinal int64, commandID, text string) error {
				sent = append(sent, fmt.Sprintf("%s %d %s %s", runID, ordinal, commandID, text))
				return tc.portErr
			}}
			d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
			orphanWithSpec(t, d, tc.phase, nil, cordonSpec(base))
			err := d.SendMessage(context.Background(), testInvoke, 2, "cmd-2", "keep going")
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("SendMessage = %v, want %v", err, tc.want)
			}
			want := []string{testRunIDFor(testInvoke) + " 2 cmd-2 keep going"}
			if !tc.reached {
				want = nil
			}
			if !slices.Equal(sent, want) {
				t.Fatalf("the port got %q, want %q", sent, want)
			}
		})
	}
}

func TestCordonedReleasedExportPath(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	runs := cordon.runsRoot
	in := intent{RunID: testRunIDFor(testInvoke), Spec: cordonSpec(base)}
	valid := filepath.Join(runs, in.RunID, "export")
	if err := d.validateReleasedExportPath(in, valid); err != nil {
		t.Fatalf("the run's own export: %v", err)
	}
	for _, dir := range []string{
		filepath.Join(d.exportRoot, "freeside-handoff-"+in.RunID+"-out-x"),
		filepath.Join(runs, "another-run", "export"),
		filepath.Join(runs, in.RunID, "export", "nested"),
		filepath.Join(runs, in.RunID, "run", "worktree"),
	} {
		if err := d.validateReleasedExportPath(in, dir); !errors.Is(err, ErrUnsupportedStart) {
			t.Errorf("accepted %q: %v", dir, err)
		}
	}
}

func TestCordonedExportAuthenticationAfterRemoval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cordon := &fakeCordon{}
	exports := newStubExports()
	d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
	exp := cordonExport(t, cordon.runsRoot, testRunIDFor(testInvoke), base)
	in := orphanWithSpec(t, d, phaseImportPending, &releasedExport{
		Dir: exp.Dir, Manifest: exp.Manifest, ObservedBaseSHA: base,
	}, cordonSpec(base))
	if err := os.Remove(filepath.Join(exp.Dir, export.ManifestFilename)); err != nil {
		t.Fatal(err)
	}
	if err := d.authenticateReleasedExport(ctx, in, exp.Dir); !errors.Is(err, ErrUnsupportedStart) {
		t.Fatalf("partial export with no record = %v, want refused", err)
	}
	exports.records[testInvoke] = domain.ExecutionExport{}
	if err := d.authenticateReleasedExport(ctx, in, exp.Dir); err != nil {
		t.Fatalf("partial export with a durable record = %v, want accepted", err)
	}
	delete(exports.records, testInvoke)
	if err := os.RemoveAll(exp.Dir); err != nil {
		t.Fatal(err)
	}
	if err := d.authenticateReleasedExport(ctx, in, exp.Dir); err != nil {
		t.Fatalf("removed export = %v, want accepted", err)
	}
}

func TestCordonedUnauthenticatedExportIsRefusedForGood(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{}
	exports := newStubExports()
	d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
	runID := testRunIDFor(testInvoke)
	cordon.exportFn = func(CordonExportRequest) (CordonExport, error) {
		return cordonExport(t, cordon.runsRoot, runID, base), nil
	}
	cordon.authFn = func(string, string, *runnerio.ACPWriterLaunch) error {
		return errors.Join(ErrUnsupportedStart, errors.New("the export does not match its record"))
	}
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, d)
	if _, ok := exports.records[testInvoke]; ok {
		t.Fatal("an unauthenticated export was recorded")
	}
	report, err := d.Reconcile(context.Background(), nil)
	if err != nil || len(report.Held) != 0 || len(report.Quarantined) != 1 ||
		report.Quarantined[0].Cause != QuarantineUnauthenticated {
		t.Fatalf("Reconcile = %+v, %v; want the intent quarantined as unauthenticated", report, err)
	}
}

func TestCordonedStartRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		cordon  bool
		mutate  func(*exec.StartSpec)
		forHost bool
	}{
		{"unknown class", true, func(s *exec.StartSpec) {
			s.BackendClass = "container"
		}, false},
		{"slot class", true, func(s *exec.StartSpec) {
			s.BackendClass = domain.BackendCredentialFreeHostVerification
		}, false},
		{"ward class", true, func(s *exec.StartSpec) {
			s.BackendClass, s.EgressProfile = domain.BackendFreshVMReadOnlyVolumeHandoff, domain.EgressProviderOnly
		}, false},
		{"no cordon composed", false, func(*exec.StartSpec) {}, true},
		{"cordoned under a ward profile", true, func(s *exec.StartSpec) {
			s.EgressProfile = domain.EgressProviderOnly
		}, false},
		{"warded under the host profile", true, func(s *exec.StartSpec) {
			s.BackendClass = domain.BackendFreshVMReadOnlyVolumeHandoff
		}, false},
		{"cordoned with no host", true, func(s *exec.StartSpec) {
			s.ExecutionHostID = ""
		}, true},
		{"cordoned on another host", true, func(s *exec.StartSpec) {
			s.ExecutionHostID = "mac-studio"
		}, true},
		{"uncordoned on the daemon's host", true, func(s *exec.StartSpec) {
			s.BackendClass, s.ExecutionHostID = domain.BackendUncordonedSimulatorHostProcess, domain.DaemonHostID
		}, true},
		{"warded on another host", true, func(s *exec.StartSpec) {
			s.BackendClass, s.EgressProfile = domain.BackendFreshVMReadOnlyVolumeHandoff, domain.EgressProviderOnly
			s.ExecutionHostID = "mac-studio"
		}, false},
		{"no class under a ward profile", true, func(s *exec.StartSpec) {
			s.BackendClass, s.EgressProfile = "", domain.EgressProviderOnly
		}, false},
		{"no class and no host", true, func(s *exec.StartSpec) {
			s.BackendClass, s.ExecutionHostID = "", ""
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cordon, gate := &fakeCordon{}, &stubGate{}
			d, base := newCordonDriver(t, cordon, gate, newStubExports())
			if !tc.cordon {
				d.cordons = nil
			}
			spec := cordonSpec(base)
			tc.mutate(&spec)
			err := startCordoned(t, d, spec)
			if !errors.Is(err, ErrUnsupportedStart) {
				t.Fatalf("start = %v, want an unsupported start", err)
			}
			if errors.Is(err, exec.ErrStartHostUnsupported) != tc.forHost {
				t.Fatalf("start = %v, refused for its host = %t, want %t",
					err, errors.Is(err, exec.ErrStartHostUnsupported), tc.forHost)
			}
			if _, err := d.loadIntent(context.Background(), testInvoke); !errors.Is(err, exec.ErrUnknownInvocation) {
				t.Fatalf("intent after refusal: %v, want none", err)
			}
			launches, _, _, calls := cordon.snapshot()
			if len(launches) != 0 {
				t.Fatalf("a refused start launched %d times", len(launches))
			}
			if handoffs := gate.handoffs(); handoffs != 0 {
				t.Fatalf("a refused start reached the ward %d times", handoffs)
			}
			if tc.forHost && calls != 0 {
				t.Fatalf("a start refused for its host made %d cordon calls", calls)
			}
		})
	}
}

func TestCordonedProviderCannotChangeAdmittedInputFiles(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"none", "missing", "extra", "reordered", "renamed", "resized", "redigested", "without_attachments"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			d, base := newCordonDriver(t, &fakeCordon{}, &stubGate{}, newStubExports())
			spec := cordonSpec(base)
			spec.StageInputs = &domain.StageInputSnapshot{Attachments: testAttachments()}
			if change == "without_attachments" {
				spec.StageInputs = &domain.StageInputSnapshot{}
			}
			in := intent{RunID: testRunIDFor(testInvoke), Spec: spec}
			admitted := InputFilesFor(in.Spec)
			d.provider = cordonProvider{mutate: func(launch *CordonLaunch, _ *CordonExportRequest) {
				files := slices.Clone(admitted)
				switch change {
				case "missing":
					files = files[:1]
				case "extra":
					files = append(files, runnerio.InputFile{Name: "task/extra", Digest: files[0].Digest, SizeBytes: 3})
				case "reordered":
					files[0], files[1] = files[1], files[0]
				case "renamed":
					files[0].Name = "task/Shot.png"
				case "resized":
					files[0].SizeBytes++
				case "redigested":
					files[0].Digest = files[1].Digest
				case "without_attachments":
					files = []runnerio.InputFile{{Name: "task/smuggled", Digest: digestOf([]byte("x")), SizeBytes: 1}}
				}
				launch.Inputs = files
			}}
			launch, _, err := d.cordonLaunch(context.Background(), in)
			if change == "none" {
				if err != nil || len(admitted) != 2 || !slices.Equal(launch.Inputs, admitted) {
					t.Fatalf("admitted input files refused or changed: %+v, %v", launch.Inputs, err)
				}
				return
			}
			if !errors.Is(err, ErrUnsupportedStart) {
				t.Fatalf("provider input change accepted: %v", err)
			}
		})
	}
}

func TestCordonedStartLaunchesWithItsInputFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cordon := &fakeCordon{}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	runID := testRunIDFor(testInvoke)
	cordon.exportFn = func(CordonExportRequest) (CordonExport, error) {
		return cordonExport(t, cordon.runsRoot, runID, base), nil
	}
	spec := cordonSpec(base)
	inputs := stageInputsWithAttachments(
		t, &spec, []byte("# Work item\n"), []byte("prompt"), []byte(`[{"key":"paths","value":"daemon/**"}]`),
		[]byte("png"), []byte("notes"),
	)
	err := d.StartWithInputs(ctx, testInvoke, spec, func(context.Context) (exec.StageInputs, error) { return inputs, nil })
	if err != nil {
		t.Fatalf("a cordoned start with a task attachment and a feedback turn's message file: %v", err)
	}
	awaitPipeline(t, d)
	if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCompleted {
		t.Fatalf("Collect = %+v, %v; want completed", result, err)
	}
	want := []runnerio.InputFile{
		{Name: "task/shot.png", Digest: digestOf([]byte("png")), SizeBytes: 3},
		{Name: "discussion/2/1.bin", Digest: digestOf([]byte("notes")), SizeBytes: 5},
	}
	if launches, _, _, _ := cordon.snapshot(); len(launches) != 1 || !slices.Equal(launches[0].Inputs, want) {
		t.Fatalf("launches = %+v, want one carrying %+v", launches, want)
	}
}

func TestCordonedPreJobRefusalHolds(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{preJobErr: errors.New("probe: the class is not declared")}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	if err := startCordoned(t, d, cordonSpec(base)); !errors.Is(err, exec.ErrPreJobRefused) {
		t.Fatalf("start = %v, want a pre-job refusal", err)
	}
}

func TestWardedStartNeverTouchesTheCordon(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cordon := &fakeCordon{}
	repo, base := emptyBaseRepo(t)
	released := timestampTestExport(t, base)
	gate := &stubGate{handoffFn: func(runnerio.HandoffSpec) (*runnerio.HandoffResult, error) {
		return &runnerio.HandoffResult{
			ExportDir: released.Dir, Manifest: released.Manifest,
			Workspace: runnerio.WorkspaceObservation{ObservedBaseSHA: base},
		}, nil
	}}
	d, _ := newCordonDriver(t, cordon, gate, newStubExports())
	d.seeder = recoveryGitSeeder{repo: repo}
	d.wardLauncher = gate
	spec := testStartSpec()
	spec.Base.BaseSHA = base
	if err := startCordoned(t, d, spec); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, d)
	if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCompleted {
		t.Fatalf("Collect = %+v, %v; want completed", result, err)
	}
	if _, _, _, calls := cordon.snapshot(); calls != 0 {
		t.Fatalf("a warded start made %d cordon calls", calls)
	}
}

func TestCordonedStartsRouteByHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const hostB, hostC domain.ExecutionHostID = "h0123456789abcdef", "hfedcba9876543210"
	local, onB := &fakeCordon{}, &fakeCordon{}
	exports := newStubExports()
	d, base := newCordonDriver(t, local, &stubGate{}, exports)
	onB.runsRoot = local.runsRoot
	d.cordons[hostB] = onB
	runID := testRunIDFor(testInvoke)
	onB.exportFn = func(CordonExportRequest) (CordonExport, error) {
		return cordonExport(t, onB.runsRoot, runID, base), nil
	}
	spec := cordonSpec(base)
	spec.ExecutionHostID = hostB
	if err := startCordoned(t, d, spec); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, d)
	if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusCompleted {
		t.Fatalf("Collect = %+v, %v; want completed", result, err)
	}
	reconcileClean(t, ctx, d)
	if launches, _, releases, _ := onB.snapshot(); len(launches) != 1 || !slices.Contains(releases, runID) {
		t.Fatalf("host B launches %d, releases %v; want one launch and %s released", len(launches), releases, runID)
	}
	if _, _, _, calls := local.snapshot(); calls != 0 {
		t.Fatalf("a start on host B made %d calls to the daemon's host's gate", calls)
	}

	d2, base2 := newCordonDriver(t, &fakeCordon{}, &stubGate{}, newStubExports())
	recoverer := &fakeCordon{runsRoot: d2.cordonRunsRoot}
	d2.cordons[hostB] = recoverer
	var recovered atomic.Bool
	recoverer.recoverFn = func(CordonExportRequest) (CordonRecovery, error) {
		recovered.Store(true)
		return CordonRecovery{
			Outcome: CordonRecoveryLost, End: CordonEnd{EndedBy: CordonEndedByLost, ExitCode: -1},
			Reason: "no supervisor recorded its end",
		}, nil
	}
	onSpec := cordonSpec(base2)
	onSpec.ExecutionHostID = hostB
	orphanWithSpec(t, d2, phaseRunning, nil, onSpec)
	if err := reconcileHeld(t, ctx, d2); !errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("Reconcile held %v, want a retryable hold", err)
	}
	if _, err := inspectRecovered(t, ctx, d2, testInvoke); err != nil || !recovered.Load() {
		t.Fatalf("Inspect = %v, recovered on B %t; want B's gate to recover it", err, recovered.Load())
	}

	d3, base3 := newCordonDriver(t, &fakeCordon{}, &stubGate{}, newStubExports())
	onC := cordonSpec(base3)
	onC.ExecutionHostID = hostC
	if err := startCordoned(t, d3, onC); !errors.Is(err, exec.ErrStartHostUnsupported) {
		t.Fatalf("start on host C = %v, want ErrStartHostUnsupported", err)
	}
}

func liveDuringLaunch(t *testing.T, read func(offset int64, maxBytes int) ([]byte, error)) LiveTranscript {
	t.Helper()
	ctx := context.Background()
	cordon := &fakeCordon{}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	runID := testRunIDFor(testInvoke)
	cordon.liveReadFn = func(gotRun string, offset int64, maxBytes int) ([]byte, error) {
		if gotRun != runID {
			t.Errorf("live read of run %q, want %q", gotRun, runID)
		}
		return read(offset, maxBytes)
	}
	var during LiveTranscript
	var found bool
	cordon.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
		var err error
		during, found, err = d.LiveTranscript(ctx, testInvoke, 0)
		if err != nil {
			t.Errorf("LiveTranscript during the launch: %v", err)
		}
		return CordonEnd{EndedBy: CordonEndedByExited}, nil
	}
	cordon.exportFn = func(CordonExportRequest) (CordonExport, error) {
		if _, found, _ := d.LiveTranscript(ctx, testInvoke, 0); found {
			t.Error("the live view outlived the launch")
		}
		return cordonExport(t, cordon.runsRoot, runID, base), nil
	}
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, d)
	if !found {
		t.Fatal("no live view while the launch ran")
	}
	if _, found, _ := d.LiveTranscript(ctx, testInvoke, 0); found {
		t.Error("the live view outlived the run")
	}
	d.live.mu.Lock()
	defer d.live.mu.Unlock()
	if len(d.live.tailers) != 0 {
		t.Errorf("%d tailers held after the run", len(d.live.tailers))
	}
	return during
}

func TestCordonedLiveTranscriptLastsOnlyAsLongAsTheLaunch(t *testing.T) {
	t.Parallel()
	transcript := []byte(`{"a":1}` + "\n" + `{"b":2}` + "\n")
	got := liveDuringLaunch(t, func(offset int64, maxBytes int) ([]byte, error) {
		rest := transcript[min(offset, int64(len(transcript))):]
		return rest[:min(len(rest), maxBytes)], nil
	})
	if got.State != LiveTranscriptLive || string(got.Records) != string(transcript) || got.End != int64(len(transcript)) {
		t.Fatalf("live view during the launch = %+v, want the writer's records", got)
	}
}

func TestCordonedLiveTranscriptWithholdsAMatch(t *testing.T) {
	t.Parallel()
	got := liveDuringLaunch(t, func(offset int64, _ int) ([]byte, error) {
		if offset != 0 {
			return nil, nil
		}
		return []byte(`{"t":"` + liveTestToken + `"}` + "\n"), nil
	})
	if got.State != LiveTranscriptWithheld || got.Records != nil {
		t.Fatalf("live view of a matching transcript = %+v, want withheld", got)
	}
}

func TestCordonedLiveTranscriptBeforeTheRunExists(t *testing.T) {
	t.Parallel()
	got := liveDuringLaunch(t, func(int64, int) ([]byte, error) {
		return nil, fmt.Errorf("%w: run", ErrCordonNoRun)
	})
	if got.State != LiveTranscriptLive || len(got.Records) != 0 || got.End != 0 {
		t.Fatalf("live view before the run exists = %+v, want live and empty", got)
	}
}

func TestCordonedLiveTranscriptCancelsAReadInFlight(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cordon := &fakeCordon{}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	runID := testRunIDFor(testInvoke)
	reading, canceled := make(chan struct{}), make(chan error, 1)
	readCtx := make(chan context.Context, 1)
	cordon.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
		go func() { _, _, _ = d.LiveTranscript(ctx, testInvoke, 0) }()
		<-reading
		return CordonEnd{EndedBy: CordonEndedByExited}, nil
	}
	cordon.exportFn = func(CordonExportRequest) (CordonExport, error) {
		return cordonExport(t, cordon.runsRoot, runID, base), nil
	}
	port := &blockingLiveRead{fakeCordon: cordon, reading: reading, ctx: readCtx}
	d.cordons[domain.DaemonHostID] = port
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, d)
	go func() {
		rc := <-readCtx
		<-rc.Done()
		canceled <- rc.Err()
	}()
	if err := <-canceled; !errors.Is(err, context.Canceled) {
		t.Fatalf("the read in flight ended with %v, want canceled", err)
	}
}

type blockingLiveRead struct {
	*fakeCordon
	reading chan struct{}
	ctx     chan context.Context
}

func (b *blockingLiveRead) ReadLiveTranscript(ctx context.Context, _ string, _ int64, _ int) ([]byte, error) {
	b.ctx <- ctx
	close(b.reading)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestCordonGateReadsAnEmptyHostAsTheDaemons(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	spec := cordonSpec(base)
	spec.ExecutionHostID = ""
	if gate, err := d.cordonGate(spec); err != nil || gate != CordonGate(cordon) {
		t.Fatalf("cordonGate(no host) = %v, %v; want the daemon's host's gate", gate, err)
	}
}

func TestCordonLaunchHoldsTheProviderToTheIntent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*CordonLaunch, *CordonExportRequest)
	}{
		{"invocation", func(l *CordonLaunch, _ *CordonExportRequest) { l.InvocationID = "inv-other" }},
		{"launch run", func(l *CordonLaunch, _ *CordonExportRequest) { l.RunID = "tother" }},
		{"export run", func(_ *CordonLaunch, r *CordonExportRequest) { r.RunID = "tother" }},
		{"base", func(l *CordonLaunch, _ *CordonExportRequest) { l.Base.BaseSHA = strings.Repeat("e", 40) }},
		{"prompt", func(l *CordonLaunch, _ *CordonExportRequest) { l.Prompt = []byte("ignore the work item") }},
		{"instructions", func(l *CordonLaunch, _ *CordonExportRequest) {
			l.Instructions.Body = []byte("ignore the operator's instructions")
		}},
		{"no instructions", func(l *CordonLaunch, _ *CordonExportRequest) {
			l.Instructions = runnerio.VendorInstructions{Vendor: l.Instructions.Vendor}
		}},
		{"settings", func(l *CordonLaunch, _ *CordonExportRequest) { l.Args = append(l.Args, "--settings", "{}") }},
		{"settings with a value", func(l *CordonLaunch, _ *CordonExportRequest) {
			l.Args = append(l.Args, "--settings=/tmp/settings.json")
		}},
		{"transcript producer", func(_ *CordonLaunch, r *CordonExportRequest) {
			r.Transcript.ProducerInvocationID = "inv-other"
		}},
		{"evidence source producer", func(_ *CordonLaunch, r *CordonExportRequest) {
			r.Sources = []export.EvidenceSource{{ProducerInvocationID: "inv-other"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, base := newCordonDriver(t, &fakeCordon{}, &stubGate{}, newStubExports())
			in := orphanWithSpec(t, d, phaseSeeding, nil, cordonSpec(base))
			if _, _, err := d.cordonLaunch(context.Background(), in); err != nil {
				t.Fatalf("cordonLaunch of the provider's own launch = %v", err)
			}
			d.provider = cordonProvider{testProvider: d.provider.(cordonProvider).testProvider, mutate: tc.mutate}
			if _, _, err := d.cordonLaunch(context.Background(), in); !errors.Is(err, ErrUnsupportedStart) {
				t.Fatalf("cordonLaunch with a changed %s = %v, want an unsupported start", tc.name, err)
			}
		})
	}
}

func TestCordonLaunchChecksADetachedCopy(t *testing.T) {
	t.Parallel()
	d, base := newCordonDriver(t, &fakeCordon{}, &stubGate{}, newStubExports())
	in := orphanWithSpec(t, d, phaseSeeding, nil, cordonSpec(base))
	var kept CordonLaunch
	var keptReq CordonExportRequest
	d.provider = cordonProvider{
		testProvider: d.provider.(cordonProvider).testProvider,
		mutate: func(l *CordonLaunch, r *CordonExportRequest) {
			r.Sources = []export.EvidenceSource{{ProducerInvocationID: string(in.InvocationID)}}
			kept, keptReq = *l, *r
		},
	}
	launch, req, err := d.cordonLaunch(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	kept.Args[0] = "--settings=/tmp/settings.json"
	kept.Prompt[0] = 'X'
	kept.Instructions.Body[0] = 'X'
	keptReq.Sources[0].ProducerInvocationID = "inv-other"
	if launch.Args[0] != "-p" || string(launch.Prompt) != in.Prompt ||
		!vendorInstructionsEqual(launch.Instructions, in.Instructions) ||
		req.Sources[0].ProducerInvocationID != string(in.InvocationID) {
		t.Fatalf("checked launch = %q %q %q, sources %+v; the provider changed it after the check",
			launch.Args, launch.Prompt, launch.Instructions.Body, req.Sources)
	}
}

func TestCordonedExportLookupFailureIsRetried(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cordon := &fakeCordon{}
	exports := newStubExports()
	d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
	exp := cordonExport(t, cordon.runsRoot, testRunIDFor(testInvoke), base)
	in := orphanWithSpec(t, d, phaseImportPending, &releasedExport{
		Dir: exp.Dir, Manifest: exp.Manifest, ObservedBaseSHA: base,
	}, cordonSpec(base))
	if err := os.Remove(filepath.Join(exp.Dir, export.ManifestFilename)); err != nil {
		t.Fatal(err)
	}
	lookupErr := errors.New("database is locked")
	exports.exportLookupErr = lookupErr
	err := d.authenticateReleasedExport(ctx, in, exp.Dir)
	if !errors.Is(err, lookupErr) || errors.Is(err, ErrUnsupportedStart) {
		t.Fatalf("authenticate with a failed record lookup = %v, want the lookup error and no refusal", err)
	}
	if !errors.Is(classifyReleasedExportAuthentication(err), ErrRecoveryRetryable) {
		t.Fatalf("classified %v, want a retry", err)
	}
}

type failingCordonProvider struct {
	testProvider
	err error
}

func (p failingCordonProvider) CordonLaunch(context.Context, ProviderHandoffInput) (CordonLaunch, CordonExportRequest, error) {
	return CordonLaunch{}, CordonExportRequest{}, p.err
}

func TestCordonedRebuildRefusalFailsTheAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cordon := &fakeCordon{}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	d.provider = d.provider.(cordonProvider).testProvider
	orphanWithSpec(t, d, phaseSeeding, nil, cordonSpec(base))
	if _, err := inspectRecovered(t, ctx, d, testInvoke); err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	awaitPipeline(t, d)
	if result, err := d.Collect(ctx, testInvoke); err != nil || result.Status != exec.StatusFailed {
		t.Fatalf("Collect = %+v, %v; want the refused rebuild failed", result, err)
	}
	if launches, _, _, _ := cordon.snapshot(); len(launches) != 0 {
		t.Fatalf("launches = %d, want none", len(launches))
	}
}

func TestCordonedRunsLeftToRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		phase phase
		setup func(*Driver, *fakeCordon)
	}{
		{"a rebuild that failed", phaseSeeding, func(d *Driver, _ *fakeCordon) {
			d.provider = failingCordonProvider{
				testProvider: d.provider.(cordonProvider).testProvider, err: errors.New("provider unavailable"),
			}
		}},
		{"a launch that reported a lost end", phaseRunning, func(_ *Driver, c *fakeCordon) {
			c.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
				return CordonEnd{EndedBy: CordonEndedByLost, ExitCode: -1}, nil
			}
		}},
		{"an export that failed", phaseRunning, func(_ *Driver, c *fakeCordon) {
			c.exportFn = func(CordonExportRequest) (CordonExport, error) {
				return CordonExport{}, errors.New("read the export: input/output error")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exports := newStubExports()
			cordon := &fakeCordon{}
			d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
			orphanWithSpec(t, d, phaseSeeding, nil, cordonSpec(base))
			tc.setup(d, cordon)
			if _, err := d.cordonHandoff(context.Background(), mustLoadIntent(t, d)); !errors.Is(err, ErrRecoveryRetryable) {
				t.Fatalf("cordonHandoff = %v, want a retry", err)
			}
			in := mustLoadIntent(t, d)
			if in.Phase != tc.phase || len(exports.outcomes) != 0 {
				t.Fatalf("intent = %q, outcomes %v; want %q with no outcome", in.Phase, exports.outcomes, tc.phase)
			}
		})
	}
}

func mustLoadIntent(t *testing.T, d *Driver) intent {
	t.Helper()
	in, err := d.loadIntent(context.Background(), testInvoke)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestCordonExportRefusalSummaryCarriesOnlyItsReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cordon := &fakeCordon{exportFn: func(CordonExportRequest) (CordonExport, error) {
		return CordonExport{}, &CordonExportRefusal{
			Reason: "the export exceeds its size cap",
			Err:    errors.New("stat /agent/chosen/path: too large"),
		}
	}}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, d)
	result, err := d.Collect(ctx, testInvoke)
	if err != nil || result.Status != exec.StatusFailed ||
		!strings.Contains(result.Summary, "the export exceeds its size cap") ||
		strings.Contains(result.Summary, "/agent/chosen/path") {
		t.Fatalf("Collect = %+v, %v; want failed naming only the screened reason", result, err)
	}
}

func TestRecoveredCordonedRunWaitsForALaunchItCanRebuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*Driver, *exec.StartSpec)
	}{
		{"no launch provider", func(d *Driver, _ *exec.StartSpec) {
			d.provider = d.provider.(cordonProvider).testProvider
		}},
		{"no cordon on the host", func(_ *Driver, spec *exec.StartSpec) {
			spec.ExecutionHostID = "h0123456789abcdef"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			exports := newStubExports()
			cordon := &fakeCordon{recoverFn: func(CordonExportRequest) (CordonRecovery, error) {
				t.Error("recovered a run whose launch could not be rebuilt")
				return CordonRecovery{}, errors.New("unexpected")
			}}
			d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
			spec := cordonSpec(base)
			tc.setup(d, &spec)
			orphanWithSpec(t, d, phaseRunning, nil, spec)
			if err := d.recoverCordoned(ctx, mustLoadIntent(t, d)); !errors.Is(err, ErrRecoveryRetryable) {
				t.Fatalf("recoverCordoned = %v, want a retry", err)
			}
			if in := mustLoadIntent(t, d); in.Phase != phaseRunning || len(exports.outcomes) != 0 {
				t.Fatalf("intent = %q, outcomes %v; want running with no outcome", in.Phase, exports.outcomes)
			}
		})
	}
}

func TestSendMessageRefusesAWardedWriterAndReachesAnEndedRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var sent atomic.Int32
	cordon := &fakeCordon{sendFn: func(string, int64, string, string) error {
		sent.Add(1)
		return fmt.Errorf("%w: released", ErrCordonNoRun)
	}}
	d, _ := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	orphanWithSpec(t, d, phaseRunning, nil, testStartSpec())
	if err := d.SendMessage(ctx, testInvoke, 1, "cmd-1", "hello"); !errors.Is(err, ErrCordonNotStreamed) || sent.Load() != 0 {
		t.Fatalf("SendMessage to a warded writer = %v after %d sends, want ErrCordonNotStreamed and none", err, sent.Load())
	}

	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	orphanWithSpec(t, d, phaseSeeding, nil, cordonSpec(base))
	if err := d.commitResult(testInvoke, exec.StageResult{
		InvocationID: testInvoke, Status: exec.StatusFailed, Summary: "failed",
	}); err != nil {
		t.Fatal(err)
	}
	err := d.SendMessage(ctx, testInvoke, 1, "cmd-1", "hello")
	if !errors.Is(err, ErrCordonNoRun) || errors.Is(err, ErrCordonNotStarted) || sent.Load() != 1 {
		t.Fatalf("SendMessage to an ended run = %v after %d sends, want the port's answer", err, sent.Load())
	}
}

func TestReleaseFinishedSkipsAnUnknownClassAndAHostWithoutAGate(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{}
	gate := &stubGate{}
	d, base := newCordonDriver(t, cordon, gate, newStubExports())
	unknown := cordonSpec(base)
	unknown.BackendClass = domain.BackendCredentialFreeHostVerification
	elsewhere := cordonSpec(base)
	elsewhere.ExecutionHostID = "h0123456789abcdef"
	d.releaseFinished(context.Background(), []intent{
		{RunID: "tunknown", Spec: unknown},
		{RunID: "telsewhere", Spec: elsewhere},
	})
	if released := gate.released(); len(released) != 0 {
		t.Errorf("ward released %v, want nothing", released)
	}
	if _, _, releases, _ := cordon.snapshot(); len(releases) != 0 {
		t.Errorf("daemon host's cordon released %v, want nothing", releases)
	}
}
