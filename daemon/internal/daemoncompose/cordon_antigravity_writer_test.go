package daemoncompose

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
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
	return gate, reads
}

func testWriterEvidence(launch runnerio.ACPWriterLaunch) *runnerio.ACPWriterEvidence {
	return &runnerio.ACPWriterEvidence{
		Version: runnerio.ACPWriterEvidenceVersion, Launch: launch, End: cordon.ACPWriterEnd(cordon.EndedByExited, 0),
		SignedOut: new(false),
		Relay:     acp.Result{Turns: []acp.TurnResult{{Ordinal: 1, Outcome: acp.OutcomeCompleted, StopReason: "end_turn"}}},
	}
}

func TestCordonGateStillRefusesAnAntigravityWriter(t *testing.T) {
	t.Parallel()
	const disabled = "which this cordon gate does not launch"
	for name, tc := range map[string]struct {
		edit     func(*stage.CordonLaunch, *domain.ExecutionAdmission)
		disabled bool
	}{
		"a matching launch": {func(*stage.CordonLaunch, *domain.ExecutionAdmission) {}, true},
		"no binding":        {func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.Writer = nil }, false},
		"another run":       {func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.RunID = "run-other" }, false},
		"another base":      {func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.Base.BaseSHA = strings.Repeat("b", 40) }, false},
		"a CLI's arguments": {func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.Args = []string{"-p"} }, false},
		"a usage read":      {func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.AskUsage = true }, false},
		"another prompt":    {func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.Prompt = []byte("other work") }, false},
		"fewer inputs":      {func(l *stage.CordonLaunch, _ *domain.ExecutionAdmission) { l.Inputs = l.Inputs[:1] }, false},
		"a volume for a home": {func(_ *stage.CordonLaunch, a *domain.ExecutionAdmission) {
			a.AgentBinding.AuthStoreVolume = "freeside-auth-claude"
		}, false},
		"a Claude admission": {func(_ *stage.CordonLaunch, a *domain.ExecutionAdmission) {
			a.AgentBinding.HarnessClient = domain.HarnessClientClaudeCode
		}, false},
		"a Codex admission": {func(_ *stage.CordonLaunch, a *domain.ExecutionAdmission) {
			a.AgentBinding.HarnessClient = domain.HarnessClientCodexCLI
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			launch, admission := testWriterLaunch(), testWriterAdmission()
			tc.edit(&launch, &admission)
			backend := newFakeCordonLauncher()
			gate, reads := newTestWriterGate(t, backend, admission)
			_, err := gate.Launch(context.Background(), launch)
			if err == nil || strings.Contains(err.Error(), disabled) != tc.disabled {
				t.Fatalf("Launch = %v; want a refusal, the disabled launch's %v", err, tc.disabled)
			}
			if len(*reads) != 0 || len(backend.launched()) != 0 || len(backend.calls) != 0 {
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
	backend := newFakeCordonLauncher()
	backend.export = cordon.ExportResult{Writer: testWriterEvidence(writer)}
	backend.recover = cordon.RecoveryResult{
		Outcome: cordon.RecoveryExported, EndedBy: cordon.EndedByExited, Export: backend.export, Writer: backend.export.Writer,
	}
	gate, _ := newTestWriterGate(t, backend, testWriterAdmission())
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
	failed.End.ExitCode, failed.SignedOut = 3, new(true)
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
