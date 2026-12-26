package daemoncompose

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const testWriterHost = domain.ExecutionHostID("h0123456789abcdef")

func testWriterAdmission() domain.ExecutionAdmission {
	admission := testCordonAdmission()
	admission.ID = domain.Digest(contentaddr.Sum([]byte("admission")))
	admission.InvocationID, admission.RunID = testCordonInvocation, "workflow-run"
	admission.Base = testGateLaunch().Base
	admission.Base.RepositoryID = 7
	admission.ExecutionHostID = testWriterHost
	admission.AgentBinding.HarnessClient = domain.HarnessClientAntigravityCLI
	admission.AgentBinding.RouteModelID, admission.AgentBinding.NativeEffort = "gemini-4-neon", "high"
	admission.AgentBinding.AuthStoreVolume = cordon.NewAntigravityHome().Locator()
	return admission
}

func testWriterLaunch() stage.CordonLaunch {
	launch, admission := testGateLaunch(), testWriterAdmission()
	launch.Args, launch.AskUsage, launch.Base = nil, false, admission.Base
	launch.Writer = &runnerio.ACPWriterLaunch{
		InvocationID: admission.InvocationID, RunID: launch.RunID, WorkflowRunID: admission.RunID, AdmissionID: admission.ID,
		Base: admission.Base, Host: testWriterHost, Class: domain.BackendCordonedHostProcess,
		Harness: domain.HarnessClientAntigravityCLI, Model: "gemini-4-neon", Effort: "high",
		PromptDelivery: runnerio.AntigravityACPPromptDelivery, PromptDigest: domain.Digest(contentaddr.Sum(launch.Prompt)),
		InputsDigest: runnerio.InputFilesDigest(launch.Inputs),
	}
	return launch
}

func newTestWriterGate(t *testing.T, backend *fakeCordonLauncher, admission domain.ExecutionAdmission) (*cordonGate, *[]tokenRead) {
	t.Helper()
	gate, reads := newTestCordonGate(t, backend, false)
	gate.host = testWriterHost
	gate.admission = func(context.Context, domain.InvocationID) (domain.ExecutionAdmission, error) { return admission, nil }
	gate.antigravity = antigravityWriters{
		homes:  antigravityHomes{store: namedHostStore(t), now: func() time.Time { return time.Now().UTC() }},
		public: func(context.Context, int64) error { return nil },
	}
	return gate, reads
}

type writerGateFixture struct {
	st        *store.Store
	backend   *fakeCordonLauncher
	gate      *cordonGate
	reads     *[]tokenRead
	admission domain.ExecutionAdmission
	launch    stage.CordonLaunch
	home      cordon.AntigravityHome
}

func newWriterGateFixture(t *testing.T, host domain.ExecutionHostID, kinds ...domain.AntigravityCallKind) *writerGateFixture {
	t.Helper()
	f := &writerGateFixture{backend: newFakeCordonLauncher(), admission: testWriterAdmission(), launch: testWriterLaunch()}
	f.gate, f.reads = newTestWriterGate(t, f.backend, f.admission)
	f.st = f.gate.antigravity.homes.store
	at := time.Now().UTC().Add(-time.Hour)
	f.home = seedAntigravityEnrollment(t, f.st, antigravityTestIdentity, antigravityTestEnrollment, at, kinds...)
	generation := 1
	if host != domain.DaemonHostID {
		f.home = cordon.NewAntigravityHome()
		generation = storetest.SignInAntigravity(t, f.st, antigravityTestEnrollment, host, f.home.Locator(), at, kinds...).Ordinal
	}
	identity := antigravityTestIdentity
	f.admission.AuthIdentityID, f.admission.ExecutionHostID = &identity, host
	f.admission.AgentBinding.EnrollmentID = antigravityTestEnrollment
	f.admission.AgentBinding.EnrollmentGeneration = generation
	f.admission.AgentBinding.AuthStoreVolume = f.home.Locator()
	f.launch.Writer.Host, f.launch.ProtectedPaths = host, []string{".github"}
	f.gate.host = host
	f.gate.admission = func(context.Context, domain.InvocationID) (domain.ExecutionAdmission, error) { return f.admission, nil }
	f.gate.probe = func(context.Context, domain.RunnerBackendClass) error { return nil }
	f.backend.gone = true
	f.backend.writeFn = func(_ context.Context, req cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
		f.backend.gone = false
		return cordon.LaunchResult{EndedBy: cordon.EndedByExited, Writer: testWriterEvidence(req.Launch)}, nil
	}
	return f
}

func (f *writerGateFixture) signInAgain(t *testing.T, host domain.ExecutionHostID) error {
	t.Helper()
	return f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		now := time.Now().UTC()
		_, err := tx.AcquireCLIHeldHomeLease(t.Context(), antigravityTestEnrollment, host,
			cordon.NewAntigravityHome().Locator(), "sign-in", now, now.Add(time.Minute))
		return err
	})
}

func (f *writerGateFixture) requireHeld(t *testing.T, want bool, when string) {
	t.Helper()
	var held *store.HomeReadHeldError
	if err := f.signInAgain(t, f.gate.host); errors.As(err, &held) != want || (!want && err != nil) {
		t.Fatalf("a sign-in %s = %v, want it refused %t", when, err, want)
	}
}

func (f *writerGateFixture) withdraw(t *testing.T) {
	t.Helper()
	if err := f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.EndAntigravityCallApprovals(t.Context(), antigravityTestEnrollment, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *writerGateFixture) approvedOn(t *testing.T, host domain.ExecutionHostID) error {
	t.Helper()
	return f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.AntigravityCallApproved(t.Context(), antigravityTestEnrollment, host, domain.AntigravityCallWriter)
		return err
	})
}

func (f *writerGateFixture) exportRequest() stage.CordonExportRequest {
	return stage.CordonExportRequest{RunID: f.launch.RunID, Writer: f.launch.Writer}
}

func testWriterEvidence(launch runnerio.ACPWriterLaunch) *runnerio.ACPWriterEvidence {
	return &runnerio.ACPWriterEvidence{
		Version: runnerio.ACPWriterEvidenceVersion, Launch: launch, End: cordon.ACPWriterEnd(cordon.EndedByExited, 0),
		SignedOut: new(false),
		Relay:     acp.Result{Turns: []acp.TurnResult{{Ordinal: 1, Outcome: acp.OutcomeCompleted, StopReason: "end_turn"}}},
	}
}

func TestCordonGateRefusesAMismatchedAntigravityWriter(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*stage.CordonLaunch, *domain.ExecutionAdmission){
		"another effort": func(l *stage.CordonLaunch, a *domain.ExecutionAdmission) {
			l.Writer.Model, a.AgentBinding.RouteModelID = "gemini-4-neon-low", "gemini-4-neon-low"
		},
		"no binding":        func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.Writer = nil },
		"another run":       func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.RunID = "run-other" },
		"another base":      func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.Base.BaseSHA = strings.Repeat("b", 40) },
		"a CLI's arguments": func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.Args = []string{"-p"} },
		"a usage read":      func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.AskUsage = true },
		"another prompt":    func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.Prompt = []byte("other work") },
		"fewer inputs":      func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.Inputs = l.Inputs[:1] },
		"a volume for a home": func(_ *stage.CordonLaunch, a *domain.ExecutionAdmission) {
			a.AgentBinding.AuthStoreVolume = "freeside-auth-claude"
		},
		"a Claude admission": func(_ *stage.CordonLaunch, a *domain.ExecutionAdmission) {
			a.AgentBinding.HarnessClient = domain.HarnessClientClaudeCode
		},
		"a Codex admission": func(_ *stage.CordonLaunch, a *domain.ExecutionAdmission) {
			a.AgentBinding.HarnessClient = domain.HarnessClientCodexCLI
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWriterGateFixture(t, namedTestHost, domain.AntigravityCallWriter)
			edit(&f.launch, &f.admission)
			if end, err := f.gate.Launch(t.Context(), f.launch); err == nil {
				t.Fatalf("Launch = %+v, want a refusal", end)
			}
			if len(*f.reads) != 0 || len(f.backend.launched()) != 0 || len(f.backend.calls) != 0 || len(f.backend.writes) != 0 {
				t.Fatal("a refused writer read a token or reached the backend")
			}
		})
	}
}

func TestCordonGateHoldsAWritersResultToItsAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	writer := *testWriterLaunch().Writer
	ask := func(gate *cordonGate, w runnerio.ACPWriterLaunch) map[string]error {
		export := stage.CordonExportRequest{RunID: w.RunID, Writer: &w}
		_, exported := gate.Export(ctx, export)
		_, recovered := gate.Recover(ctx, export)
		return map[string]error{
			"Export": exported, "Recover": recovered,
			"AuthenticateReleasedExport": gate.AuthenticateReleasedExport(ctx, w.RunID, "/x", &w),
		}
	}
	f := newWriterGateFixture(t, namedTestHost, domain.AntigravityCallWriter)
	if _, err := f.gate.Launch(ctx, f.launch); err != nil {
		t.Fatal(err)
	}
	backend, gate := f.backend, f.gate
	backend.export = cordon.ExportResult{Writer: testWriterEvidence(writer)}
	backend.recover = cordon.RecoveryResult{
		Outcome: cordon.RecoveryExported, EndedBy: cordon.EndedByExited, Export: backend.export, Writer: backend.export.Writer,
	}
	for name, err := range ask(gate, writer) {
		if err != nil {
			t.Errorf("%s of the admitted launch: %v", name, err)
		}
	}
	if len(backend.writers) != 3 {
		t.Fatalf("the backend saw %d bindings, want each call's", len(backend.writers))
	}

	for name, edit := range map[string]func(*domain.ExecutionAdmission){
		"invocation": func(a *domain.ExecutionAdmission) { a.InvocationID = "inv-other" },
		"run":        func(a *domain.ExecutionAdmission) { a.RunID = "workflow-other" },
		"admission":  func(a *domain.ExecutionAdmission) { a.ID = domain.Digest(contentaddr.Sum([]byte("another"))) },
		"base":       func(a *domain.ExecutionAdmission) { a.Base.BaseSHA = strings.Repeat("b", 40) },
		"host":       func(a *domain.ExecutionAdmission) { a.ExecutionHostID = domain.DaemonHostID },
		"class":      func(a *domain.ExecutionAdmission) { a.Backend = string(domain.BackendUncordonedSimulatorHostProcess) },
		"harness":    func(a *domain.ExecutionAdmission) { a.AgentBinding.HarnessClient = domain.HarnessClientClaudeCode },
		"model":      func(a *domain.ExecutionAdmission) { a.AgentBinding.RouteModelID = "gemini-4-pro" },
		"effort":     func(a *domain.ExecutionAdmission) { a.AgentBinding.NativeEffort = "low" },
		"agent":      func(a *domain.ExecutionAdmission) { a.AgentBinding = nil },
	} {
		admission := testWriterAdmission()
		edit(&admission)
		refused := newFakeCordonLauncher()
		gate, _ := newTestWriterGate(t, refused, admission)
		for call, err := range ask(gate, writer) {
			if !errors.Is(err, runnerio.ErrACPWriterUnproven) && !errors.Is(err, stage.ErrUnsupportedStart) {
				t.Errorf("%s under another %s = %v, want a refusal", call, name, err)
			}
			var final *stage.CordonExportRefusal
			if call == "Recover" && errors.As(err, &final) {
				t.Errorf("Recover under another %s ended a run whose process it never asked about: %v", name, err)
			}
		}
		if len(refused.writers) != 0 {
			t.Errorf("another %s reached the backend", name)
		}
	}
	elsewhere := newFakeCordonLauncher()
	gate, _ = newTestWriterGate(t, elsewhere, testWriterAdmission())
	gate.host = "hfedcba9876543210"
	for call, err := range ask(gate, writer) {
		if err == nil {
			t.Errorf("%s on another host's gate was accepted", call)
		}
	}
	if len(elsewhere.writers) != 0 {
		t.Error("another host's gate reached its backend")
	}
}

func TestCordonGateCarriesAndRechecksAWritersResult(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	writer := *testWriterLaunch().Writer
	export := stage.CordonExportRequest{RunID: writer.RunID, Writer: &writer}
	backend := newFakeCordonLauncher()
	gate, _ := newTestWriterGate(t, backend, testWriterAdmission())
	var refusal *stage.CordonExportRefusal
	if _, err := gate.Export(ctx, export); !errors.As(err, &refusal) || !errors.Is(err, runnerio.ErrACPWriterUnproven) {
		t.Fatalf("an export with no result = %v, want a refusal that never retries", err)
	}

	failed := testWriterEvidence(writer)
	failed.End.ExitCode = 3
	backend.recover = cordon.RecoveryResult{Outcome: cordon.RecoveryFailed, EndedBy: cordon.EndedByExited, ExitCode: 3, Writer: failed}
	got, err := gate.Recover(ctx, export)
	if err != nil || !reflect.DeepEqual(got.End.Writer, failed) {
		t.Fatalf("Recover = %+v, %v; want the failed end's result", got, err)
	}

	backend.launchFn = func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
		return cordon.LaunchResult{EndedBy: cordon.EndedByExited, Writer: failed}, nil
	}
	gate, _ = newTestCordonGate(t, backend, false)
	end, err := gate.Launch(ctx, testGateLaunch())
	if err != nil || !reflect.DeepEqual(end.Writer, failed) {
		t.Fatalf("Launch = %+v, %v; want the result handed to the stage, which refuses it", end, err)
	}
}

func TestCordonGateLaunchesAnAdmittedWriterOnItsHost(t *testing.T) {
	t.Parallel()
	for name, host := range map[string]domain.ExecutionHostID{"the daemon's": domain.DaemonHostID, "a named": namedTestHost} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWriterGateFixture(t, host, domain.AntigravityCallWriter)
			run := f.backend.writeFn
			f.backend.writeFn = func(ctx context.Context, req cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
				f.requireHeld(t, true, "beside the writer")
				return run(ctx, req)
			}
			end, err := f.gate.Launch(t.Context(), f.launch)
			if err != nil || end.EndedBy != stage.CordonEndedByExited || end.ExitCode != 0 || end.Writer == nil {
				t.Fatalf("Launch = %+v, %v; want a clean end with its evidence", end, err)
			}
			if len(f.backend.writes) != 1 || len(*f.reads) != 0 || len(f.backend.launched()) != 0 {
				t.Fatalf("the backend saw %d writers, %d Claude launches, and %d token reads",
					len(f.backend.writes), len(f.backend.launched()), len(*f.reads))
			}
			got := f.backend.writes[0]
			if got.Launch != *f.launch.Writer || got.Home != f.home || !got.RequireProof ||
				!reflect.DeepEqual(got.Prompt, f.launch.Prompt) || !reflect.DeepEqual(got.Inputs, f.launch.Inputs) ||
				!reflect.DeepEqual(got.ProtectedPaths, f.launch.ProtectedPaths) {
				t.Fatalf("the backend was asked for %+v", got)
			}
			f.requireHeld(t, true, "before its result is kept")
			f.gate.ReleaseFinished(t.Context(), []string{f.launch.RunID})
			f.requireHeld(t, true, "while the host still holds the run")
			f.backend.startErr = cordon.ErrRunEndUnproven
			f.gate.ReleaseFinished(t.Context(), []string{f.launch.RunID})
			f.requireHeld(t, true, "while the host can't say whether it runs")
			f.backend.startErr = nil
			f.backend.releaseFn = func(runIDs []string) error {
				f.backend.gone = slices.Contains(runIDs, f.launch.RunID)
				return nil
			}
			f.gate.ReleaseFinished(t.Context(), []string{"another-run"})
			f.requireHeld(t, false, "after the run is gone and the next release retried it")
		})
	}
}

func TestCordonGateRefusesAWriterItsSignInDoesNotCover(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		kinds []domain.AntigravityCallKind
		edit  func(*testing.T, *writerGateFixture)
		want  error
	}{
		"no approval": {want: domain.ErrAntigravityCallNotApproved},
		"a review's approval": {
			kinds: []domain.AntigravityCallKind{domain.AntigravityCallReview, domain.AntigravityCallProofLaunch},
			want:  domain.ErrAntigravityCallNotApproved,
		},
		"a withdrawn approval": {
			edit: func(t *testing.T, f *writerGateFixture) { f.withdraw(t) },
			want: domain.ErrAntigravityCallNotApproved,
		},
		"an older sign-in": {
			edit: func(t *testing.T, f *writerGateFixture) {
				storetest.SignInAntigravity(t, f.st, antigravityTestEnrollment, namedTestHost,
					cordon.NewAntigravityHome().Locator(), time.Now().UTC(), domain.AntigravityCallWriter)
			},
			want: domain.ErrNoAntigravitySignIn,
		},
		"another host's sign-in": {
			edit: func(_ *testing.T, f *writerGateFixture) { f.admission.AgentBinding.EnrollmentGeneration = 1 },
			want: domain.ErrNoAntigravitySignIn,
		},
		"a signed-out sign-in": {
			edit: func(t *testing.T, f *writerGateFixture) {
				if err := f.gate.antigravity.homes.recordSignedOut(t.Context(), antigravityTestEnrollment,
					f.admission.AgentBinding.EnrollmentGeneration); err != nil {
					t.Fatal(err)
				}
			},
			want: domain.ErrNoAntigravitySignIn,
		},
		"another identity": {
			edit: func(_ *testing.T, f *writerGateFixture) {
				f.admission.AuthIdentityID = new(domain.AuthIdentityID("auth-other"))
			},
			want: domain.ErrEnrollmentPairing,
		},
		"another home": {
			edit: func(_ *testing.T, f *writerGateFixture) {
				f.admission.AgentBinding.AuthStoreVolume = cordon.NewAntigravityHome().Locator()
			},
			want: domain.ErrEnrollmentPairing,
		},
		"a private repository": {
			edit: func(_ *testing.T, f *writerGateFixture) {
				f.gate.antigravity.public = func(context.Context, int64) error { return errAntigravityPrivateContent }
			},
			want: errAntigravityPrivateContent,
		},
		"a run its host can't rule out": {
			edit: func(_ *testing.T, f *writerGateFixture) { f.backend.startErr = cordon.ErrRunEndUnproven },
			want: cordon.ErrRunEndUnproven,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kinds := tc.kinds
			if tc.edit != nil {
				kinds = []domain.AntigravityCallKind{domain.AntigravityCallWriter}
			}
			f := newWriterGateFixture(t, namedTestHost, kinds...)
			if tc.edit != nil {
				tc.edit(t, f)
			}
			if end, err := f.gate.Launch(t.Context(), f.launch); !errors.Is(err, tc.want) {
				t.Fatalf("Launch = %+v, %v; want %v", end, err, tc.want)
			}
			if len(f.backend.writes) != 0 {
				t.Fatal("a refused writer reached its host")
			}
		})
	}
}

func TestAWriterThatAlreadyRunsIsNeverLaunchedAgain(t *testing.T) {
	t.Parallel()
	f := newWriterGateFixture(t, namedTestHost, domain.AntigravityCallWriter)
	f.backend.gone = false
	if end, err := f.gate.Launch(t.Context(), f.launch); err == nil || len(f.backend.writes) != 0 {
		t.Fatalf("Launch = %+v, %v; want a refusal that starts nothing", end, err)
	}
}

func TestAWriterWhoseEndIsUnprovenKeepsItsHome(t *testing.T) {
	t.Parallel()
	for _, lost := range []error{cordon.ErrDetached, cordon.ErrRunEndUnproven} {
		f := newWriterGateFixture(t, namedTestHost, domain.AntigravityCallWriter)
		f.backend.writeFn = func(context.Context, cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
			return cordon.LaunchResult{}, lost
		}
		if _, err := f.gate.Launch(t.Context(), f.launch); !errors.Is(err, lost) {
			t.Fatalf("Launch = %v, want %v", err, lost)
		}
		f.requireHeld(t, true, "after "+lost.Error())
	}
}

func TestAWritersResultNeedsTheApprovalItRanUnder(t *testing.T) {
	t.Parallel()
	f := newWriterGateFixture(t, namedTestHost, domain.AntigravityCallWriter)
	run := f.backend.writeFn
	f.backend.writeFn = func(ctx context.Context, req cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
		f.withdraw(t)
		return run(ctx, req)
	}
	if end, err := f.gate.Launch(t.Context(), f.launch); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("Launch = %+v, %v; want its result refused", end, err)
	}
	evidence := testWriterEvidence(*f.launch.Writer)
	f.backend.export = cordon.ExportResult{Writer: evidence}
	for _, outcome := range []cordon.RecoveryOutcome{cordon.RecoveryExported, cordon.RecoveryFailed} {
		f.backend.recover = cordon.RecoveryResult{
			Outcome: outcome, EndedBy: cordon.EndedByExited, Export: f.backend.export, Writer: evidence,
		}
		var refusal *stage.CordonExportRefusal
		if got, err := f.gate.Recover(t.Context(), f.exportRequest()); !errors.As(err, &refusal) || refusal.Writer != evidence {
			t.Fatalf("Recover of a run %s = %+v, %v; want a final refusal with its evidence", outcome, got, err)
		}
	}
}

func TestARecoveredWritersRefusedExportKeepsItsEvidence(t *testing.T) {
	t.Parallel()
	f := newWriterGateFixture(t, namedTestHost, domain.AntigravityCallWriter)
	evidence := testWriterEvidence(*f.launch.Writer)
	f.backend.err = &cordon.WriterExportError{Evidence: evidence, Err: cordon.ErrWriterConfiguration}
	var refusal *stage.CordonExportRefusal
	if got, err := f.gate.Recover(t.Context(), f.exportRequest()); !errors.As(err, &refusal) || refusal.Writer != evidence {
		t.Fatalf("Recover = %+v, %v; want the refusal with its evidence", got, err)
	}
}

func TestASignedOutWriterClosesOnlyItsHostsSignIn(t *testing.T) {
	t.Parallel()
	for name, unproven := range map[string]bool{"a result": false, "an error's evidence": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWriterGateFixture(t, namedTestHost, domain.AntigravityCallWriter)
			evidence := testWriterEvidence(*f.launch.Writer)
			evidence.SignedOut, evidence.Relay = new(true), acp.Result{}
			f.backend.writeFn = func(context.Context, cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
				if unproven {
					return cordon.LaunchResult{}, &cordon.UnprovenWriterError{Evidence: evidence, Err: runnerio.ErrACPWriterUnproven}
				}
				return cordon.LaunchResult{EndedBy: cordon.EndedByExited, Writer: evidence}, nil
			}
			end, err := f.gate.Launch(t.Context(), f.launch)
			if err != nil || !reflect.DeepEqual(end.Writer, evidence) {
				t.Fatalf("Launch = %+v, %v; want the signed-out evidence handed to the stage", end, err)
			}
			if err := f.approvedOn(t, namedTestHost); !errors.Is(err, domain.ErrNoAntigravitySignIn) {
				t.Fatalf("the host's sign-in after it was signed out = %v, want it closed", err)
			}
			if err := f.approvedOn(t, domain.DaemonHostID); err != nil {
				t.Fatalf("the daemon's own sign-in = %v, want it untouched", err)
			}
		})
	}
}
